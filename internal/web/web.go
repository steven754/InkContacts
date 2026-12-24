// Package web 提供简单网页管理界面（内嵌 HTML），复用 Basic Auth。
package web

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/steven754/InkContacts/internal/auth"
	"github.com/steven754/InkContacts/internal/store"
	"github.com/steven754/InkContacts/internal/vcard"
)

//go:embed templates/index.html
var indexHTML string

//go:embed templates/sync.html
var syncHTML string

// SyncInfoProvider 提供最近一次 CardDAV 同步信息（由 carddav.Handler 实现）。
type SyncInfoProvider interface {
	LastSync(user string) (time.Time, string, bool)
}

// Handler 是网页管理界面处理器。
type Handler struct {
	Store *store.Store
	Auth  *auth.Authenticator
	// Port 是 CardDAV TCP 监听端口（同步设置页展示用），由 main 传入。
	Port string
	// Sync 提供最近同步时间（可选）。
	Sync SyncInfoProvider

	tmpl     *template.Template
	syncTmpl *template.Template
}

func New(s *store.Store, a *auth.Authenticator) (*Handler, error) {
	tmpl, err := template.New("index").Parse(indexHTML)
	if err != nil {
		return nil, err
	}
	syncTmpl, err := template.New("sync").Parse(syncHTML)
	if err != nil {
		return nil, err
	}
	return &Handler{Store: s, Auth: a, tmpl: tmpl, syncTmpl: syncTmpl}, nil
}

// Register 把网页路由挂到 mux（/、/import、/export、/delete）。
// prefixes 为网关路径前缀（如 /app/inkcontacts），不剥前缀注册，
// 这样模板里拼出的链接自带前缀，网关下不会跳到域名根路径。
func (h *Handler) Register(mux *http.ServeMux, prefixes ...string) {
	if len(prefixes) == 0 {
		prefixes = []string{""}
	}
	for _, prefix := range prefixes {
		mux.HandleFunc("GET "+prefix+"/{$}", h.Auth.RequireAuth(h.index))
		mux.HandleFunc("POST "+prefix+"/import", h.Auth.RequireAuth(h.importVCF))
		mux.HandleFunc("GET "+prefix+"/export", h.Auth.RequireAuth(h.exportVCF))
		mux.HandleFunc("GET "+prefix+"/sync", h.Auth.RequireAuth(h.syncPage))
		mux.HandleFunc("POST "+prefix+"/delete", h.Auth.RequireAuth(h.deleteContact))
		if prefix != "" {
			mux.HandleFunc("GET "+prefix, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, prefix+"/", http.StatusMovedPermanently)
			})
		}
	}
}

type row struct {
	UID    string
	FN     string
	Tels   []string
	Emails []string
}

func (h *Handler) currentUser(r *http.Request) string {
	if user, ok := auth.UserFromContext(r); ok { // 飞牛网关可信身份
		return user
	}
	user, _ := h.Auth.Authenticate(r)
	return user
}

// basePath 返回当前入口的路径前缀：直连为 ""，网关为 "/app/inkcontacts"。
// 网页内链接/表单都拼这个前缀，避免写死根路径导致网关下跳错。
func basePath(r *http.Request) string {
	path := strings.TrimSuffix(r.URL.Path, "/")
	for _, suffix := range []string{"/import", "/export", "/delete", "/sync"} {
		path = strings.TrimSuffix(path, suffix)
	}
	return path
}

func (h *Handler) index(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	contacts, err := h.Store.List(user)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	rows := make([]row, 0, len(contacts))
	for _, c := range contacts {
		rw := row{UID: c.UID, FN: c.UID}
		if cards := vcard.Parse(string(c.Data)); len(cards) > 0 {
			if cards[0].FN != "" {
				rw.FN = cards[0].FN
			}
			rw.Tels = cards[0].Tels
			rw.Emails = cards[0].Emails
		}
		rows = append(rows, rw)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = h.tmpl.Execute(w, map[string]any{"User": user, "Contacts": rows, "Base": basePath(r)})
}

// importVCF 导入 .vcf 文件（可含多张卡片）；无 UID 的卡片按内容哈希生成 UID。
func (h *Handler) importVCF(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	file, _, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "missing file", http.StatusBadRequest)
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 20<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	for _, card := range vcard.Parse(string(data)) {
		uid := sanitizeUID(card.UID)
		if uid == "" {
			sum := sha256.Sum256([]byte(card.Raw))
			uid = "imported-" + hex.EncodeToString(sum[:8])
		}
		if _, err := h.Store.Put(user, uid, []byte(card.Raw)); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	http.Redirect(w, r, basePath(r)+"/", http.StatusSeeOther)
}

func (h *Handler) exportVCF(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	contacts, err := h.Store.List(user)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/vcard; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="inkcontacts.vcf"`)
	for _, c := range contacts {
		_, _ = w.Write(c.Data)
		if !strings.HasSuffix(string(c.Data), "\n") {
			fmt.Fprintln(w)
		}
	}
}

func (h *Handler) deleteContact(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	uid := r.FormValue("uid")
	if uid == "" {
		http.Error(w, "missing uid", http.StatusBadRequest)
		return
	}
	if err := h.Store.Delete(user, uid); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, basePath(r)+"/", http.StatusSeeOther)
}

func sanitizeUID(uid string) string {
	var b strings.Builder
	for _, ch := range uid {
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9',
			ch == '-', ch == '_', ch == '.':
			b.WriteRune(ch)
		default:
			b.WriteRune('-')
		}
	}
	return strings.Trim(b.String(), ".-")
}

// syncPage 展示同步设置：服务器地址/端口/用户名、设备配置步骤与同步状态。
func (h *Handler) syncPage(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	contacts, err := h.Store.List(user)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	host := r.Host
	if hostname, _, err := net.SplitHostPort(host); err == nil {
		host = hostname
	}
	if host == "" {
		host = "<NAS 的 IP>"
	}
	port := h.Port
	if port == "" {
		port = "38471"
	}
	server := host + ":" + port
	data := map[string]any{
		"User":   user,
		"Base":   basePath(r),
		"Server": server,
		"Port":   port,
		"URL":    "http://" + server + "/dav/",
		"Count":  len(contacts),
	}
	if h.Sync != nil {
		if at, ua, ok := h.Sync.LastSync(user); ok {
			data["LastSync"] = at.Format("2006-01-02 15:04:05")
			data["LastDevice"] = ua
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = h.syncTmpl.Execute(w, data)
}
