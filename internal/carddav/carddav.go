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
//	/dav/addressbooks/<user>/shared/             -> 家庭共享通讯录（开启且有权限时）
package carddav

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strconv"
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

	// 批量删除保护阈值（零值用默认）：窗口内删除数达到 DeleteLimit，
	// 或达到窗口开始时联系人总数的 DeleteRatio（且至少 5 个），后续删除被拦截。
	DeleteLimit  int
	DeleteWindow time.Duration
	DeleteRatio  float64

	mu       sync.Mutex
	lastSync map[string]syncRecord // 每用户最近一次 CardDAV 请求（内存，重启清零）
	deletes  map[string]*deleteWindow
}

type deleteWindow struct {
	start      time.Time
	count      int
	startTotal int // 窗口开始时的联系人总数（算比例用）
}

// checkDelete 判断本次 CardDAV 删除是否放行；拦截时记录告警。
// 只拦同步删除，网页端用户明确操作的多选删除不受此限。
func (h *Handler) checkDelete(user string, total int) bool {
	limit := h.DeleteLimit
	if limit <= 0 {
		limit = 20
	}
	window := h.DeleteWindow
	if window <= 0 {
		window = time.Minute
	}
	ratio := h.DeleteRatio
	if ratio <= 0 {
		ratio = 0.3
	}
	now := time.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.deletes == nil {
		h.deletes = make(map[string]*deleteWindow)
	}
	dw := h.deletes[user]
	if dw == nil || now.Sub(dw.start) > window {
		dw = &deleteWindow{start: now, startTotal: total}
		h.deletes[user] = dw
	}
	ratioLimit := int(float64(dw.startTotal) * ratio)
	if dw.count >= limit || (dw.count >= 5 && ratioLimit > 0 && dw.count >= ratioLimit) {
		msg := fmt.Sprintf("检测到短时间内大量删除联系人（%s 内已删 %d 个），已拦截后续同步删除以保护通讯录。被删联系人在回收站可恢复；如确为本人操作，请稍后再删或在网页端操作。",
			window, dw.count)
		h.Store.SetAlert(user, msg)
		log.Printf("carddav: 用户 %s 批量删除被拦截（窗口内已删 %d，总数 %d）", user, dw.count, dw.startTotal)
		return false
	}
	dw.count++
	return true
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
	case len(parts) == 2 && (parts[1] == "default" || parts[1] == "shared"):
		owner, ok := h.bookOwner(w, user, parts[1], false)
		if !ok {
			return
		}
		h.handleCollection(w, r, user, owner, parts[1])
	case len(parts) == 3 && (parts[1] == "default" || parts[1] == "shared") && strings.HasSuffix(parts[2], ".vcf"):
		uid := strings.TrimSuffix(parts[2], ".vcf")
		owner, ok := h.bookOwner(w, user, parts[1], r.Method == http.MethodPut || r.Method == http.MethodDelete)
		if !ok {
			return
		}
		h.handleContact(w, r, user, owner, parts[1], uid)
	default:
		http.NotFound(w, r)
	}
}

// bookOwner 把集合名映射到存储用户：default 是本人，shared 是家庭共享
// （需开启且有权限；write=true 时要求 edit 权限）。无权限写 403 并返回 ok=false。
func (h *Handler) bookOwner(w http.ResponseWriter, user, book string, write bool) (string, bool) {
	if book == "default" {
		return user, true
	}
	perm := h.Auth.SharedPerm(user)
	if perm == "" || (write && perm != "edit") {
		http.Error(w, "forbidden", http.StatusForbidden)
		return "", false
	}
	return store.SharedUser, true
}

// syncToken 生成增量同步令牌（载荷为变更日志序号）。
func (h *Handler) syncToken(owner string) string {
	return "http://inkcontacts/ns/sync/" + strconv.FormatInt(h.Store.CurrentSeq(owner), 10)
}

var syncTokenRe = regexp.MustCompile(`<[^>]*sync-token[^>]*>([^<]*)</`)

// parseSyncToken 从 REPORT 请求体提取客户端令牌序号；空/无法解析返回 -1（全量）。
func parseSyncToken(body string) int64 {
	m := syncTokenRe.FindStringSubmatch(body)
	if m == nil {
		return -1
	}
	token := strings.TrimSpace(m[1])
	idx := strings.LastIndex(token, "/")
	if idx < 0 {
		return -1
	}
	seq, err := strconv.ParseInt(token[idx+1:], 10, 64)
	if err != nil || seq < 0 {
		return -1
	}
	return seq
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
			resps = append(resps, h.collectionResponse(user, user, "default"))
			if h.Auth.SharedPerm(user) != "" {
				resps = append(resps, h.collectionResponse(user, store.SharedUser, "shared"))
			}
		}
		writeMultistatus(w, resps)
	default:
		methodNotAllowed(w)
	}
}

func (h *Handler) collectionResponse(user, owner, book string) response {
	ctag, _ := h.Store.CTag(owner)
	name := "墨联通讯录"
	if book == "shared" {
		name = "家庭共享通讯录"
	}
	return response{
		Href: "/dav/addressbooks/" + user + "/" + book + "/",
		Props: `<D:resourcetype><D:collection/><C:addressbook/></D:resourcetype>` +
			`<D:displayname>` + name + `</D:displayname>` +
			`<CS:getctag>` + esc(ctag) + `</CS:getctag>` +
			`<D:sync-token>` + esc(h.syncToken(owner)) + `</D:sync-token>` +
			`<C:supported-address-data><C:address-data-type content-type="text/vcard" version="3.0"/><C:address-data-type content-type="text/vcard" version="4.0"/></C:supported-address-data>`,
	}
}

func (h *Handler) handleCollection(w http.ResponseWriter, r *http.Request, user, owner, book string) {
	switch r.Method {
	case http.MethodOptions:
		w.Header().Set("Allow", "OPTIONS, PROPFIND, REPORT")
		w.WriteHeader(http.StatusOK)
	case "PROPFIND":
		resps := []response{h.collectionResponse(user, owner, book)}
		if depth(r) != "0" {
			contacts, err := h.Store.List(owner)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			for _, c := range contacts {
				resps = append(resps, contactResponse(user, book, c, false))
			}
		}
		writeMultistatus(w, resps)
	case "REPORT":
		h.handleReport(w, r, user, owner, book)
	default:
		methodNotAllowed(w)
	}
}

// handleReport 处理 addressbook-query 与 sync-collection。
// sync-collection 带有效 sync-token 时只返回令牌之后的变更与删除墓碑
// （墓碑为 404 状态的 response）；无令牌或令牌失效返回全量。
func (h *Handler) handleReport(w http.ResponseWriter, r *http.Request, user, owner, book string) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	wantData := strings.Contains(string(body), "address-data")
	isSync := strings.Contains(string(body), "sync-collection")

	if isSync {
		if seq := parseSyncToken(string(body)); seq >= 0 && seq <= h.Store.CurrentSeq(owner) {
			changed, deleted, _, err := h.Store.ChangesSince(owner, seq)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			resps := make([]response, 0, len(changed)+len(deleted))
			for _, c := range changed {
				resps = append(resps, contactResponse(user, book, c, wantData))
			}
			for _, uid := range deleted {
				resps = append(resps, response{
					Href:     "/dav/addressbooks/" + user + "/" + book + "/" + uid + ".vcf",
					NotFound: true,
				})
			}
			extra := `<D:sync-token>` + esc(h.syncToken(owner)) + `</D:sync-token>`
			writeMultistatusExtra(w, resps, extra)
			return
		}
	}

	contacts, err := h.Store.List(owner)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	resps := make([]response, 0, len(contacts))
	for _, c := range contacts {
		resps = append(resps, contactResponse(user, book, c, wantData))
	}
	extra := ""
	if isSync {
		extra = `<D:sync-token>` + esc(h.syncToken(owner)) + `</D:sync-token>`
	}
	writeMultistatusExtra(w, resps, extra)
}

func contactResponse(user, book string, c store.Contact, withData bool) response {
	props := `<D:getetag>` + esc(c.ETag) + `</D:getetag>` +
		`<D:getcontenttype>text/vcard; charset=utf-8</D:getcontenttype>` +
		`<D:resourcetype/>`
	if withData {
		props += `<C:address-data>` + esc(string(c.Data)) + `</C:address-data>`
	}
	return response{
		Href:  "/dav/addressbooks/" + user + "/" + book + "/" + c.UID + ".vcf",
		Props: props,
	}
}

func (h *Handler) handleContact(w http.ResponseWriter, r *http.Request, user, owner, book, uid string) {
	switch r.Method {
	case http.MethodOptions:
		w.Header().Set("Allow", "OPTIONS, GET, PUT, DELETE, PROPFIND")
		w.WriteHeader(http.StatusOK)
	case http.MethodGet, http.MethodHead:
		c, err := h.Store.Get(owner, uid)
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
		c, err := h.Store.Get(owner, uid)
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeMultistatus(w, []response{contactResponse(user, book, c, false)})
	case http.MethodPut:
		h.putContact(w, r, owner, uid)
	case http.MethodDelete:
		// 批量删除保护：短时间内删太多则拦截（共享通讯录同样保护，告警记在操作者名下）
		if contacts, err := h.Store.List(owner); err == nil {
			exists := false
			for _, c := range contacts {
				if c.UID == uid {
					exists = true
				}
			}
			if exists && !h.checkDelete(user, len(contacts)) {
				http.Error(w, "bulk delete blocked by InkContacts protection; see web UI alert", http.StatusForbidden)
				return
			}
		}
		if err := h.Store.DeleteWithSource(owner, uid, "carddav"); errors.Is(err, store.ErrNotFound) {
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

func (h *Handler) putContact(w http.ResponseWriter, r *http.Request, owner, uid string) {
	existing, err := h.Store.Get(owner, uid)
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
	c, err := h.Store.PutWithSource(owner, uid, data, "carddav")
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
	Href     string
	Props    string // 已拼好的 propstat 内层 XML
	NotFound bool   // 增量同步墓碑：404 状态，无 propstat
}

func writeMultistatus(w http.ResponseWriter, resps []response) {
	writeMultistatusExtra(w, resps, "")
}

func writeMultistatusExtra(w http.ResponseWriter, resps []response, extra string) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>` + "\n")
	b.WriteString(`<D:multistatus xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav" xmlns:CS="http://calendarserver.org/ns/">`)
	for _, resp := range resps {
		if resp.NotFound {
			fmt.Fprintf(&b, `<D:response><D:href>%s</D:href><D:status>HTTP/1.1 404 Not Found</D:status></D:response>`, esc(resp.Href))
			continue
		}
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
