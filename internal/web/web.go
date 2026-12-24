// Package web 提供简单网页管理界面（内嵌 HTML），复用 Basic Auth。
package web

import (
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/steven754/InkContacts/internal/auth"
	"github.com/steven754/InkContacts/internal/store"
	"github.com/steven754/InkContacts/internal/vcard"
)

//go:embed templates/layout.html
var layoutHTML string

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
	tmpl, err := template.New("index").Parse(layoutHTML + indexHTML)
	if err != nil {
		return nil, err
	}
	syncTmpl, err := template.New("sync").Parse(layoutHTML + syncHTML)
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
		mux.HandleFunc("POST "+prefix+"/account", h.Auth.RequireAuth(h.accountUpdate))
		mux.HandleFunc("POST "+prefix+"/delete", h.Auth.RequireAuth(h.deleteContact))
		mux.HandleFunc("POST "+prefix+"/contact/save", h.Auth.RequireAuth(h.saveContact))
		if prefix != "" {
			mux.HandleFunc("GET "+prefix, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, prefix+"/", http.StatusMovedPermanently)
			})
		}
	}
}

type row struct {
	UID     string   `json:"uid"`
	FN      string   `json:"fn"`
	Tels    []string `json:"tels"`
	Emails  []string `json:"emails"`
	Org     string   `json:"org"`
	Bday    string   `json:"bday"`
	Note    string   `json:"note"`
	Initial string   `json:"-"`
	Color   int      `json:"-"`
	Search  string   `json:"-"`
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
	for _, suffix := range []string{"/import", "/export", "/delete", "/sync", "/account", "/contact/save"} {
		path = strings.TrimSuffix(path, suffix)
	}
	return path
}

// loadRows 把存储中的 .vcf 转成可见联系人行，保证计数与列表严格一致：
// 分组卡不算联系人；解析不出卡片（空/损坏文件）不计数并记录日志；
// 无姓名联系人显示「（未命名联系人）」，绝不出现看不见的行。
func (h *Handler) loadRows(user string) (rows []row, bad int, err error) {
	contacts, err := h.Store.List(user)
	if err != nil {
		return nil, 0, err
	}
	rows = make([]row, 0, len(contacts))
	for _, c := range contacts {
		cards := vcard.Parse(string(c.Data))
		if len(cards) == 0 {
			bad++
			log.Printf("web: 用户 %s 的联系人文件 %s.vcf 无法解析（空或损坏），已跳过", user, c.UID)
			continue
		}
		card := cards[0]
		if card.Group {
			continue
		}
		rw := row{UID: c.UID, FN: "（未命名联系人）", Tels: []string{}, Emails: []string{}}
		if strings.TrimSpace(card.FN) != "" {
			rw.FN = card.FN
		}
		if card.Tels != nil {
			rw.Tels = card.Tels
		}
		if card.Emails != nil {
			rw.Emails = card.Emails
		}
		rw.Org, rw.Bday, rw.Note = card.Org, card.Bday, card.Note
		runes := []rune(strings.TrimSpace(rw.FN))
		if len(runes) > 0 {
			rw.Initial = strings.ToUpper(string(runes[0]))
		} else {
			rw.Initial = "?"
		}
		sum := 0
		for _, ch := range rw.FN {
			sum += int(ch)
		}
		rw.Color = sum % 8
		rw.Search = strings.ToLower(strings.Join(append([]string{rw.FN, rw.Org},
			append(rw.Tels, rw.Emails...)...), " "))
		rows = append(rows, rw)
	}
	return rows, bad, nil
}

func (h *Handler) index(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	rows, bad, err := h.loadRows(user)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	contactsJSON, _ := json.Marshal(rows)
	data := map[string]any{
		"User": user, "Contacts": rows, "Base": basePath(r),
		"Count": len(rows), "BadCount": bad, "Active": "contacts",
		"ContactsJSON": template.JS(contactsJSON),
	}
	switch r.URL.Query().Get("ok") {
	case "saved":
		data["Notice"] = "联系人已保存，手机端会自动同步。"
	case "deleted":
		data["Notice"] = "联系人已移入回收站。"
	case "imported":
		data["Notice"] = "导入完成。"
	}
	if h.Sync != nil {
		if at, ua, ok := h.Sync.LastSync(user); ok {
			data["LastSync"] = at.Format("2006-01-02 15:04:05")
			data["LastDevice"] = ua
		}
	}
	if r.URL.Query().Get("err") == "name" {
		data["Error"] = "姓名不能为空，未保存。"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = h.tmpl.Execute(w, data)
}

// saveContact 新建或编辑联系人（uid 为空为新建）。编辑时基于原 vCard 修改，
// 保留 UID 与未知字段；删除走 deleteContact 进回收站。
func (h *Handler) saveContact(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	base := basePath(r)
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	fields := vcard.Fields{
		FN:     strings.TrimSpace(r.FormValue("fn")),
		Tels:   r.Form["tel"],
		Emails: r.Form["email"],
		Org:    r.FormValue("org"),
		Bday:   r.FormValue("bday"),
		Note:   r.FormValue("note"),
	}
	if fields.FN == "" {
		http.Redirect(w, r, base+"/?err=name", http.StatusSeeOther)
		return
	}
	uid := sanitizeUID(r.FormValue("uid"))
	var data string
	if uid == "" {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		uid = "ink-" + hex.EncodeToString(b[:])
		data = vcard.New(uid, fields)
	} else {
		existing, err := h.Store.Get(user, uid)
		if err != nil {
			http.Error(w, "联系人不存在", http.StatusNotFound)
			return
		}
		data = vcard.Update(string(existing.Data), uid, fields)
	}
	if _, err := h.Store.Put(user, uid, []byte(data)); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, base+"/?ok=saved", http.StatusSeeOther)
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
	http.Redirect(w, r, basePath(r)+"/?ok=imported", http.StatusSeeOther)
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
	http.Redirect(w, r, basePath(r)+"/?ok=deleted", http.StatusSeeOther)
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
	rows, bad, err := h.loadRows(user)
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
		"Count":  len(rows),
		"BadCount": bad,
		"Active": "sync",
	}
	switch r.URL.Query().Get("ok") {
	case "1":
		data["Notice"] = "账号已更新。iPhone 等设备需用新用户名/新密码重新配置 CardDAV 账户后才能继续同步。"
	}
	if msg, ok := accountErrors[r.URL.Query().Get("err")]; ok {
		data["Error"] = msg
	}
	data["HasPassword"] = h.Auth.HasPassword(user)
	if h.Sync != nil {
		if at, ua, ok := h.Sync.LastSync(user); ok {
			data["LastSync"] = at.Format("2006-01-02 15:04:05")
			data["LastDevice"] = ua
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = h.syncTmpl.Execute(w, data)
}

var accountErrors = map[string]string{
	"current":  "当前密码不正确，未做任何修改。",
	"username": "用户名须为 2-32 位字母、数字、下划线或连字符。",
	"taken":    "该用户名已被占用，未做任何修改。",
	"short":    "新密码至少 6 位。",
	"confirm":  "两次输入的新密码不一致。",
	"noop":     "用户名未变且未填写新密码，没有需要修改的内容。",
	"server":   "修改失败，请稍后重试或查看应用日志。",
}

// accountUpdate 修改当前用户的用户名和/或同步密码。
// 安全要求：改之前必须验证当前密码（网关免密入口防飞牛账号被借用时改掉同步密码，
// TCP Basic Auth 入口同样要求）。尚无同步密码的网关自动建档用户可直接设置。
func (h *Handler) accountUpdate(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	base := basePath(r)
	fail := func(code string) {
		http.Redirect(w, r, base+"/sync?err="+code+"#account", http.StatusSeeOther)
	}
	current := r.FormValue("current_password")
	newName := strings.TrimSpace(r.FormValue("new_username"))
	newPassword := r.FormValue("new_password")
	confirm := r.FormValue("confirm_password")
	if newName == "" {
		newName = user
	}
	if h.Auth.HasPassword(user) {
		if !h.Auth.VerifyPassword(user, current) {
			fail("current")
			return
		}
	}
	if !auth.ValidUsername(newName) {
		fail("username")
		return
	}
	if newPassword != "" {
		if len([]rune(newPassword)) < 6 {
			fail("short")
			return
		}
		if newPassword != confirm {
			fail("confirm")
			return
		}
	}
	if newName == user && newPassword == "" {
		fail("noop")
		return
	}
	renamed := false
	if newName != user {
		if err := h.Store.RenameUser(user, newName); err != nil {
			fail("taken")
			return
		}
		renamed = true
	}
	if err := h.Auth.ChangeCredentials(user, newName, newPassword); err != nil {
		if renamed {
			_ = h.Store.RenameUser(newName, user) // 回滚数据目录
		}
		switch err {
		case auth.ErrUsernameTaken:
			fail("taken")
		case auth.ErrInvalidUsername:
			fail("username")
		case auth.ErrPasswordTooShort:
			fail("short")
		default:
			fail("server")
		}
		return
	}
	http.Redirect(w, r, base+"/sync?ok=1#account", http.StatusSeeOther)
}
