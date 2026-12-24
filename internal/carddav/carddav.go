// Package carddav 实现最小可用的 CardDAV 服务，目标是 iPhone 能添加账户并同步。
//
// 路径布局：
//
//	/.well-known/carddav                         -> 重定向 /dav/
//	/dav/                                        -> 服务根（current-user-principal）
//	/dav/principals/<user>/                      -> principal（addressbook-home-set）
//	/dav/addressbooks/<user>/                    -> 通讯录 home
//	/dav/addressbooks/<user>/default/            -> 默认通讯录集合
//	/dav/addressbooks/<user>/default/<uid>.vcf   -> 单个联系人
package carddav

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/steven754/InkContacts/internal/auth"
	"github.com/steven754/InkContacts/internal/store"
)

// Handler 是 CardDAV 处理器。
type Handler struct {
	Store *store.Store
	Auth  *auth.Authenticator

	mu       sync.Mutex
	lastSync map[string]syncRecord // 每用户最近一次 CardDAV 请求（内存，重启清零）
}

type syncRecord struct {
	at        time.Time
	userAgent string
}

// LastSync 返回该用户最近一次 CardDAV 请求时间与设备 User-Agent。
func (h *Handler) LastSync(user string) (time.Time, string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	rec, ok := h.lastSync[user]
	return rec.at, rec.userAgent, ok
}

func (h *Handler) recordSync(user, userAgent string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lastSync == nil {
		h.lastSync = make(map[string]syncRecord)
	}
	h.lastSync[user] = syncRecord{at: time.Now(), userAgent: userAgent}
}

const davHeader = "1, 3, addressbook"

// WellKnown 处理 /.well-known/carddav 服务发现重定向（无需认证）。
func (h *Handler) WellKnown(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/dav/", http.StatusMovedPermanently)
}

// ServeHTTP 处理 /dav/ 下全部请求。
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	user, ok := h.Auth.Authenticate(r)
	if !ok {
		auth.Challenge(w)
		return
	}
	w.Header().Set("DAV", davHeader)
	if r.Method != http.MethodOptions {
		h.recordSync(user, r.UserAgent())
	}

	path := r.URL.Path
	switch {
	case path == "/dav" || path == "/dav/":
		h.handleRoot(w, r, user)
	case strings.HasPrefix(path, "/dav/principals/"):
		h.handlePrincipal(w, r, user, strings.TrimPrefix(path, "/dav/principals/"))
	case strings.HasPrefix(path, "/dav/addressbooks/"):
		h.handleAddressbooks(w, r, user, strings.TrimPrefix(path, "/dav/addressbooks/"))
	default:
		http.NotFound(w, r)
	}
}

func (h *Handler) handleRoot(w http.ResponseWriter, r *http.Request, user string) {
	switch r.Method {
	case http.MethodOptions:
		w.WriteHeader(http.StatusOK)
	case "PROPFIND":
		writeMultistatus(w, []response{{
			Href: "/dav/",
			Props: `<D:resourcetype><D:collection/></D:resourcetype>` +
				`<D:current-user-principal><D:href>/dav/principals/` + esc(user) + `/</D:href></D:current-user-principal>`,
		}})
	default:
		methodNotAllowed(w)
	}
}

func (h *Handler) handlePrincipal(w http.ResponseWriter, r *http.Request, user, rest string) {
	owner := strings.Trim(rest, "/")
	if owner != user {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	switch r.Method {
	case http.MethodOptions:
		w.WriteHeader(http.StatusOK)
	case "PROPFIND":
		writeMultistatus(w, []response{{
			Href: "/dav/principals/" + user + "/",
			Props: `<D:resourcetype><D:principal/></D:resourcetype>` +
				`<D:displayname>` + esc(user) + `</D:displayname>` +
				`<C:addressbook-home-set><D:href>/dav/addressbooks/` + esc(user) + `/</D:href></C:addressbook-home-set>`,
		}})
	default:
		methodNotAllowed(w)
	}
}

func (h *Handler) handleAddressbooks(w http.ResponseWriter, r *http.Request, user, rest string) {
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	// parts: [user] / [user, default] / [user, default, uid.vcf]
	if len(parts) == 0 || parts[0] != user {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	switch {
	case len(parts) == 1:
		h.handleHome(w, r, user)
	case len(parts) == 2 && parts[1] == "default":
		h.handleCollection(w, r, user)
	case len(parts) == 3 && parts[1] == "default" && strings.HasSuffix(parts[2], ".vcf"):
		uid := strings.TrimSuffix(parts[2], ".vcf")
		h.handleContact(w, r, user, uid)
	default:
		http.NotFound(w, r)
	}
}

func (h *Handler) handleHome(w http.ResponseWriter, r *http.Request, user string) {
	switch r.Method {
	case http.MethodOptions:
		w.WriteHeader(http.StatusOK)
	case "PROPFIND":
		resps := []response{{
			Href:  "/dav/addressbooks/" + user + "/",
			Props: `<D:resourcetype><D:collection/></D:resourcetype><D:displayname>Address Books</D:displayname>`,
		}}
		if depth(r) != "0" {
			resps = append(resps, h.collectionResponse(user))
		}
		writeMultistatus(w, resps)
	default:
		methodNotAllowed(w)
	}
}

func (h *Handler) collectionResponse(user string) response {
	ctag, _ := h.Store.CTag(user)
	return response{
		Href: "/dav/addressbooks/" + user + "/default/",
		Props: `<D:resourcetype><D:collection/><C:addressbook/></D:resourcetype>` +
			`<D:displayname>墨联通讯录</D:displayname>` +
			`<CS:getctag>` + esc(ctag) + `</CS:getctag>` +
			`<D:sync-token>http://inkcontacts/ns/sync/` + esc(ctag) + `</D:sync-token>` +
			`<C:supported-address-data><C:address-data-type content-type="text/vcard" version="3.0"/><C:address-data-type content-type="text/vcard" version="4.0"/></C:supported-address-data>`,
	}
}

func (h *Handler) handleCollection(w http.ResponseWriter, r *http.Request, user string) {
	switch r.Method {
	case http.MethodOptions:
		w.Header().Set("Allow", "OPTIONS, PROPFIND, REPORT")
		w.WriteHeader(http.StatusOK)
	case "PROPFIND":
		resps := []response{h.collectionResponse(user)}
		if depth(r) != "0" {
			contacts, err := h.Store.List(user)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			for _, c := range contacts {
				resps = append(resps, contactResponse(user, c, false))
			}
		}
		writeMultistatus(w, resps)
	case "REPORT":
		h.handleReport(w, r, user)
	default:
		methodNotAllowed(w)
	}
}

// handleReport 处理 addressbook-query 与 sync-collection（基础版：返回全部）。
func (h *Handler) handleReport(w http.ResponseWriter, r *http.Request, user string) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	wantData := strings.Contains(string(body), "address-data")
	isSync := strings.Contains(string(body), "sync-collection")

	contacts, err := h.Store.List(user)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	resps := make([]response, 0, len(contacts))
	for _, c := range contacts {
		resps = append(resps, contactResponse(user, c, wantData))
	}
	extra := ""
	if isSync {
		ctag, _ := h.Store.CTag(user)
		extra = `<D:sync-token>http://inkcontacts/ns/sync/` + esc(ctag) + `</D:sync-token>`
	}
	writeMultistatusExtra(w, resps, extra)
}

func contactResponse(user string, c store.Contact, withData bool) response {
	props := `<D:getetag>` + esc(c.ETag) + `</D:getetag>` +
		`<D:getcontenttype>text/vcard; charset=utf-8</D:getcontenttype>` +
		`<D:resourcetype/>`
	if withData {
		props += `<C:address-data>` + esc(string(c.Data)) + `</C:address-data>`
	}
	return response{
		Href:  "/dav/addressbooks/" + user + "/default/" + c.UID + ".vcf",
		Props: props,
	}
}

func (h *Handler) handleContact(w http.ResponseWriter, r *http.Request, user, uid string) {
	switch r.Method {
	case http.MethodOptions:
		w.Header().Set("Allow", "OPTIONS, GET, PUT, DELETE, PROPFIND")
		w.WriteHeader(http.StatusOK)
	case http.MethodGet, http.MethodHead:
		c, err := h.Store.Get(user, uid)
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("ETag", c.ETag)
		w.Header().Set("Content-Type", "text/vcard; charset=utf-8")
		if r.Method == http.MethodGet {
			_, _ = w.Write(c.Data)
		}
	case "PROPFIND":
		c, err := h.Store.Get(user, uid)
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeMultistatus(w, []response{contactResponse(user, c, false)})
	case http.MethodPut:
		h.putContact(w, r, user, uid)
	case http.MethodDelete:
		if err := h.Store.Delete(user, uid); errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		} else if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		methodNotAllowed(w)
	}
}

func (h *Handler) putContact(w http.ResponseWriter, r *http.Request, user, uid string) {
	existing, err := h.Store.Get(user, uid)
	exists := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// 前置条件校验（RFC 4918 §10.4）：不满足返回 412。
	if v := r.Header.Get("If-None-Match"); v != "" {
		if (v == "*" && exists) || (exists && etagMatches(v, existing.ETag)) {
			http.Error(w, "precondition failed", http.StatusPreconditionFailed)
			return
		}
	}
	if v := r.Header.Get("If-Match"); v != "" {
		if !exists || (v != "*" && !etagMatches(v, existing.ETag)) {
			http.Error(w, "precondition failed", http.StatusPreconditionFailed)
			return
		}
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 10<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	c, err := h.Store.Put(user, uid, data)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("ETag", c.ETag)
	if exists {
		w.WriteHeader(http.StatusNoContent)
	} else {
		w.WriteHeader(http.StatusCreated)
	}
}

func etagMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		if strings.TrimSpace(part) == etag {
			return true
		}
	}
	return false
}

func depth(r *http.Request) string {
	if d := r.Header.Get("Depth"); d != "" {
		return d
	}
	return "1"
}

func methodNotAllowed(w http.ResponseWriter) {
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

// --- XML 输出（命名空间对 iOS 敏感，固定声明 D / C / CS） ---

type response struct {
	Href  string
	Props string // 已拼好的 propstat 内层 XML
}

func writeMultistatus(w http.ResponseWriter, resps []response) {
	writeMultistatusExtra(w, resps, "")
}

func writeMultistatusExtra(w http.ResponseWriter, resps []response, extra string) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>` + "\n")
	b.WriteString(`<D:multistatus xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav" xmlns:CS="http://calendarserver.org/ns/">`)
	for _, resp := range resps {
		fmt.Fprintf(&b, `<D:response><D:href>%s</D:href><D:propstat><D:prop>%s</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>`,
			esc(resp.Href), resp.Props)
	}
	b.WriteString(extra)
	b.WriteString(`</D:multistatus>`)
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = io.WriteString(w, b.String())
}

var xmlEscaper = strings.NewReplacer(
	"&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;",
)

func esc(s string) string { return xmlEscaper.Replace(s) }
