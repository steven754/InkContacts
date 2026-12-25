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
	"sort"
	"strings"
	"time"

	"github.com/steven754/InkContacts/internal/auth"
	"github.com/steven754/InkContacts/internal/csvio"
	"github.com/steven754/InkContacts/internal/pinyin"
	"github.com/steven754/InkContacts/internal/store"
	"github.com/steven754/InkContacts/internal/vcard"
)

//go:embed templates/layout.html
var layoutHTML string

//go:embed templates/index.html
var indexHTML string

//go:embed templates/sync.html
var syncHTML string

//go:embed templates/users.html
var usersHTML string

//go:embed templates/trash.html
var trashHTML string

//go:embed templates/organize.html
var organizeHTML string

//go:embed templates/shared.html
var sharedHTML string

//go:embed templates/detail.html
var detailHTML string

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
	// IPv6 表示同步端口是否开启 IPv6 双栈监听（同步设置页展示用），由 main 传入。
	IPv6 bool
	// Sync 提供最近同步时间（可选）。
	Sync SyncInfoProvider

	tmpl         *template.Template
	syncTmpl     *template.Template
	usersTmpl    *template.Template
	trashTmpl    *template.Template
	organizeTmpl *template.Template
	sharedTmpl   *template.Template
	detailTmpl   *template.Template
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
	usersTmpl, err := template.New("users").Parse(layoutHTML + usersHTML)
	if err != nil {
		return nil, err
	}
	trashTmpl, err := template.New("trash").Parse(layoutHTML + trashHTML)
	if err != nil {
		return nil, err
	}
	organizeTmpl, err := template.New("organize").Parse(layoutHTML + organizeHTML)
	if err != nil {
		return nil, err
	}
	sharedTmpl, err := template.New("shared").Parse(layoutHTML + sharedHTML)
	if err != nil {
		return nil, err
	}
	detailTmpl, err := template.New("detail").Parse(layoutHTML + detailHTML)
	if err != nil {
		return nil, err
	}
	return &Handler{Store: s, Auth: a, tmpl: tmpl, syncTmpl: syncTmpl, usersTmpl: usersTmpl,
		trashTmpl: trashTmpl, organizeTmpl: organizeTmpl, sharedTmpl: sharedTmpl, detailTmpl: detailTmpl}, nil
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
		mux.HandleFunc("GET "+prefix+"/users", h.Auth.RequireAuth(h.requirePrimary(h.usersPage)))
		mux.HandleFunc("POST "+prefix+"/users/create", h.Auth.RequireAuth(h.requirePrimary(h.userCreate)))
		mux.HandleFunc("POST "+prefix+"/users/reset", h.Auth.RequireAuth(h.requirePrimary(h.userResetPassword)))
		mux.HandleFunc("POST "+prefix+"/users/delete", h.Auth.RequireAuth(h.requirePrimary(h.userDelete)))
		mux.HandleFunc("GET "+prefix+"/trash", h.Auth.RequireAuth(h.trashPage))
		mux.HandleFunc("POST "+prefix+"/trash/restore", h.Auth.RequireAuth(h.trashAction))
		mux.HandleFunc("POST "+prefix+"/trash/purge", h.Auth.RequireAuth(h.trashAction))
		mux.HandleFunc("POST "+prefix+"/trash/empty", h.Auth.RequireAuth(h.trashAction))
		mux.HandleFunc("POST "+prefix+"/snapshot/create", h.Auth.RequireAuth(h.snapshotAction))
		mux.HandleFunc("POST "+prefix+"/snapshot/restore", h.Auth.RequireAuth(h.snapshotAction))
		mux.HandleFunc("POST "+prefix+"/snapshot/delete", h.Auth.RequireAuth(h.snapshotAction))
		mux.HandleFunc("GET "+prefix+"/organize", h.Auth.RequireAuth(h.organizePage))
		mux.HandleFunc("POST "+prefix+"/organize/merge", h.Auth.RequireAuth(h.organizeMerge))
		mux.HandleFunc("POST "+prefix+"/organize/normalize", h.Auth.RequireAuth(h.organizeNormalize))
		mux.HandleFunc("POST "+prefix+"/organize/clean-invalid", h.Auth.RequireAuth(h.organizeCleanInvalid))
		mux.HandleFunc("POST "+prefix+"/bulk", h.Auth.RequireAuth(h.bulkAction))
		mux.HandleFunc("POST "+prefix+"/contact/favorite", h.Auth.RequireAuth(h.toggleFavorite))
		mux.HandleFunc("GET "+prefix+"/contact", h.Auth.RequireAuth(h.detailPage))
		mux.HandleFunc("GET "+prefix+"/contact/photo", h.Auth.RequireAuth(h.contactPhoto))
		mux.HandleFunc("POST "+prefix+"/alert/dismiss", h.Auth.RequireAuth(h.dismissAlert))
		mux.HandleFunc("POST "+prefix+"/devices/create", h.Auth.RequireAuth(h.deviceCreate))
		mux.HandleFunc("POST "+prefix+"/devices/revoke", h.Auth.RequireAuth(h.deviceRevoke))
		mux.HandleFunc("GET "+prefix+"/shared", h.Auth.RequireAuth(h.sharedPage))
		mux.HandleFunc("POST "+prefix+"/shared/save", h.Auth.RequireAuth(h.sharedSave))
		mux.HandleFunc("POST "+prefix+"/shared/delete", h.Auth.RequireAuth(h.sharedDelete))
		mux.HandleFunc("POST "+prefix+"/shared/config", h.Auth.RequireAuth(h.requirePrimary(h.sharedConfig)))
		if prefix != "" {
			mux.HandleFunc("GET "+prefix, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, prefix+"/", http.StatusMovedPermanently)
			})
		}
	}
}

type row struct {
	UID        string   `json:"uid"`
	FN         string   `json:"fn"`
	Nickname   string   `json:"nickname"`
	Title      string   `json:"title"`
	Address    string   `json:"address"`
	HasPhoto   bool     `json:"hasPhoto"`
	Tels       []string `json:"tels"`
	Emails     []string `json:"emails"`
	Org        string   `json:"org"`
	Bday       string   `json:"bday"`
	Note       string   `json:"note"`
	Categories []string `json:"categories"`
	Favorite   bool     `json:"favorite"`
	Initial    string   `json:"-"`
	Color      int      `json:"-"`
	Search     string   `json:"-"`
	Tags       string   `json:"-"` // 空格分隔，供前端标签筛选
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
	for _, suffix := range []string{"/users/create", "/users/reset", "/users/delete", "/users",
		"/trash/restore", "/trash/purge", "/trash/empty", "/trash",
		"/snapshot/create", "/snapshot/restore", "/snapshot/delete",
		"/organize/merge", "/organize/normalize", "/organize/clean-invalid", "/organize",
		"/shared/save", "/shared/delete", "/shared/config", "/shared",
		"/devices/create", "/devices/revoke", "/bulk", "/contact/favorite", "/alert/dismiss",
		"/contact/photo", "/contact",
		"/import", "/export", "/delete", "/sync", "/account", "/contact/save"} {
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
		rw.Nickname, rw.Title, rw.Address = card.Nickname, card.Title, card.Address
		rw.HasPhoto = card.Photo != ""
		rw.Categories = card.Categories
		if rw.Categories == nil {
			rw.Categories = []string{}
		}
		rw.Favorite = card.Favorite
		rw.Tags = strings.Join(card.Categories, " ")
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
		rw.Search = strings.ToLower(strings.Join(append([]string{rw.FN, rw.Nickname, rw.Org, rw.Title, rw.Address, pinyin.Initials(rw.FN), pinyin.Initials(rw.Nickname)},
			append(append(rw.Tels, rw.Emails...), rw.Categories...)...), " "))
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
		"IsAdmin":      h.Auth.IsPrimary(user),
		"ContactsJSON": template.JS(contactsJSON),
	}
	switch r.URL.Query().Get("ok") {
	case "saved":
		data["Notice"] = "联系人已保存，手机端会自动同步。"
	case "deleted":
		data["Notice"] = "联系人已移入回收站。"
	case "imported":
		data["Notice"] = "导入完成。"
	case "bulk-deleted":
		data["Notice"] = "已批量删除 " + r.URL.Query().Get("n") + " 位联系人（进回收站，可恢复）。"
	case "bulk-shared":
		data["Notice"] = "已把 " + r.URL.Query().Get("n") + " 位联系人复制到家庭共享通讯录。"
	case "bulk-tagged":
		data["Notice"] = "已为 " + r.URL.Query().Get("n") + " 位联系人打上标签。"
	}
	if r.URL.Query().Get("err") == "bulk" {
		data["Error"] = "请先勾选联系人再操作。"
	}
	// 标签集合、生日提醒、批量删除告警
	tagSet := map[string]bool{}
	for _, rw := range rows {
		for _, tag := range rw.Categories {
			tagSet[tag] = true
		}
	}
	var tags []string
	for tag := range tagSet {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	data["Tags"] = tags
	data["Birthdays"] = upcomingBirthdays(rows, time.Now(), 30)
	if alert, ok := h.Store.GetAlert(user); ok {
		data["Alert"] = alert.Message
		data["AlertAt"] = alert.At.Local().Format("2006-01-02 15:04")
	}
	if enabled, _ := h.Auth.SharedConfig(); enabled || h.Auth.IsPrimary(user) {
		data["ShowShared"] = true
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
	// 头像上传走 multipart；普通表单 ParseMultipartForm 会报错，忽略后 ParseForm 兜底
	_ = r.ParseMultipartForm(12 << 20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	fields := vcard.Fields{
		FN:         strings.TrimSpace(r.FormValue("fn")),
		Nickname:   r.FormValue("nickname"),
		Tels:       r.Form["tel"],
		Emails:     r.Form["email"],
		Org:        r.FormValue("org"),
		Title:      r.FormValue("title"),
		Address:    r.FormValue("address"),
		Bday:       r.FormValue("bday"),
		Note:       r.FormValue("note"),
		Categories: parseTags(r.FormValue("categories")),
		Favorite:   r.FormValue("favorite") == "on",
	}
	if r.FormValue("remove_photo") == "on" {
		fields.PhotoSet = true
		fields.Photo = ""
	}
	if file, header, err := r.FormFile("photo"); err == nil && header.Size > 0 {
		photo, err := processAvatar(file)
		file.Close()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		fields.PhotoSet = true
		fields.Photo = photo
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
	if _, err := h.Store.PutWithSource(user, uid, []byte(data), "web"); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, base+"/?ok=saved", http.StatusSeeOther)
}

// importVCF 导入 .vcf（可含多张卡片）或 .csv 文件；无 UID 的卡片按内容哈希生成 UID。
func (h *Handler) importVCF(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	file, header, err := r.FormFile("file")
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
	if strings.HasSuffix(strings.ToLower(header.Filename), ".csv") {
		fieldsList, err := csvio.Parse(data)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, fields := range fieldsList {
			var b [8]byte
			if _, err := rand.Read(b[:]); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			uid := "csv-" + hex.EncodeToString(b[:])
			if _, err := h.Store.PutWithSource(user, uid, []byte(vcard.New(uid, fields)), "import"); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		http.Redirect(w, r, basePath(r)+"/?ok=imported", http.StatusSeeOther)
		return
	}
	for _, card := range vcard.Parse(string(data)) {
		uid := sanitizeUID(card.UID)
		if uid == "" {
			sum := sha256.Sum256([]byte(card.Raw))
			uid = "imported-" + hex.EncodeToString(sum[:8])
		}
		if _, err := h.Store.PutWithSource(user, uid, []byte(card.Raw), "import"); err != nil {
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
	if r.URL.Query().Get("format") == "csv" {
		var cards []vcard.Card
		for _, c := range contacts {
			if parsed := vcard.Parse(string(c.Data)); len(parsed) > 0 {
				cards = append(cards, parsed[0])
			}
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="inkcontacts.csv"`)
		_ = csvio.Write(w, cards)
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
	if err := h.Store.DeleteWithSource(user, uid, "web"); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, basePath(r)+"/?ok=deleted", http.StatusSeeOther)
}

// parseTags 解析标签输入（逗号/空格/顿号分隔）。
func parseTags(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, tag := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == '，' || r == '、' || r == ' ' || r == '\t'
	}) {
		if tag != "" && !seen[tag] {
			seen[tag] = true
			out = append(out, tag)
		}
	}
	return out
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
	h.renderSync(w, r, nil)
}

// renderSync 渲染同步设置页，extra 覆盖/补充模板数据（设备密码生成结果等）。
func (h *Handler) renderSync(w http.ResponseWriter, r *http.Request, extra map[string]any) {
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
		"User":     user,
		"Base":     basePath(r),
		"Server":   server,
		"Port":     port,
		"URL":      "http://" + server + "/dav/",
		"Count":    len(rows),
		"BadCount": bad,
		"Active":   "sync",
		"IPv6":     h.IPv6,
		"IsAdmin":  h.Auth.IsPrimary(user),
	}
	switch r.URL.Query().Get("ok") {
	case "1":
		data["Notice"] = "账号已更新。iPhone 等设备需用新用户名/新密码重新配置 CardDAV 账户后才能继续同步。"
	}
	if msg, ok := accountErrors[r.URL.Query().Get("err")]; ok {
		data["Error"] = msg
	}
	data["HasPassword"] = h.Auth.HasPassword(user)
	data["Devices"] = h.Auth.ListDevices(user)
	if enabled, _ := h.Auth.SharedConfig(); enabled || h.Auth.IsPrimary(user) {
		data["ShowShared"] = true
	}
	for k, v := range extra {
		data[k] = v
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

// --- 用户管理（仅主账号/管理员） ---

// requirePrimary 校验当前用户为主账号；普通用户（网关自动建档、管理员新建、
// TCP 直连）一律 403，不能查看或操作其他用户。
func (h *Handler) requirePrimary(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.Auth.IsPrimary(h.currentUser(r)) {
			http.Error(w, "无权访问：用户管理仅主账号可用", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

type userRow struct {
	ID          string
	Primary     bool
	IsSelf      bool
	HasPassword bool
	Count       int
	Created     string
	LastSync    string
	Initial     string
	Color       int
}

var userErrors = map[string]string{
	"username": "用户名须为 2-32 位字母、数字、下划线或连字符。",
	"taken":    "该用户名已被占用，未创建。",
	"short":    "密码至少 6 位。",
	"confirm":  "两次输入的密码不一致。",
	"notfound": "用户不存在，可能已被删除。",
	"primary":  "不能删除主账号。",
	"self":     "不能删除自己的账号。",
	"mismatch": "确认输入的用户名与要删除的用户不一致，未删除。",
	"server":   "操作失败，请稍后重试或查看应用日志。",
}

func (h *Handler) usersPage(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	infos := h.Auth.ListUsers()
	rows := make([]userRow, 0, len(infos))
	myCount := 0
	for _, info := range infos {
		contacts, _, err := h.loadRows(info.ID)
		count := 0
		if err == nil {
			count = len(contacts)
		}
		if info.ID == user {
			myCount = count
		}
		created := "—"
		if t, err := time.Parse(time.RFC3339, info.CreatedAt); err == nil {
			created = t.Local().Format("2006-01-02")
		}
		ur := userRow{
			ID: info.ID, Primary: info.Primary, IsSelf: info.ID == user,
			HasPassword: info.HasPassword, Count: count, Created: created,
		}
		if h.Sync != nil {
			if at, ua, ok := h.Sync.LastSync(info.ID); ok {
				ur.LastSync = at.Format("2006-01-02 15:04")
				if ua != "" {
					ur.LastSync += " · " + ua
				}
			}
		}
		runes := []rune(info.ID)
		if len(runes) > 0 {
			ur.Initial = strings.ToUpper(string(runes[0]))
		} else {
			ur.Initial = "?"
		}
		sum := 0
		for _, ch := range info.ID {
			sum += int(ch)
		}
		ur.Color = sum % 8
		rows = append(rows, ur)
	}
	data := map[string]any{
		"User": user, "Base": basePath(r), "Count": myCount,
		"Active": "users", "IsAdmin": true, "Users": rows, "ShowShared": true,
	}
	switch r.URL.Query().Get("ok") {
	case "created":
		name := r.URL.Query().Get("user")
		data["Notice"] = "账号「" + name + "」已创建。把用户名和你设置的初始密码发给对方，对方在手机添加 CardDAV 账户（服务器地址见「同步设置」页）即可同步；有同名飞牛账号时，登录飞牛打开墨联也会自动进这份通讯录。"
	case "reset":
		data["Notice"] = "密码已重置。对方设备需用新密码重新配置 CardDAV 账户后才能继续同步。"
	case "deleted":
		data["Notice"] = "用户及其全部联系人数据已删除。"
	}
	if msg, ok := userErrors[r.URL.Query().Get("err")]; ok {
		data["Error"] = msg
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = h.usersTmpl.Execute(w, data)
}

func (h *Handler) userCreate(w http.ResponseWriter, r *http.Request) {
	base := basePath(r)
	fail := func(code string) {
		http.Redirect(w, r, base+"/users?err="+code, http.StatusSeeOther)
	}
	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")
	if password != r.FormValue("confirm_password") {
		fail("confirm")
		return
	}
	if err := h.Auth.CreateUser(username, password); err != nil {
		switch err {
		case auth.ErrInvalidUsername:
			fail("username")
		case auth.ErrUsernameTaken:
			fail("taken")
		case auth.ErrPasswordTooShort:
			fail("short")
		default:
			fail("server")
		}
		return
	}
	if err := h.Store.EnsureUserDir(username); err != nil {
		_ = h.Auth.DeleteUser(username) // 回滚账号，避免半成品
		fail("server")
		return
	}
	http.Redirect(w, r, base+"/users?ok=created&user="+username, http.StatusSeeOther)
}

func (h *Handler) userResetPassword(w http.ResponseWriter, r *http.Request) {
	base := basePath(r)
	fail := func(code string) {
		http.Redirect(w, r, base+"/users?err="+code, http.StatusSeeOther)
	}
	username := strings.TrimSpace(r.FormValue("username"))
	if err := h.Auth.ResetUserPassword(username, r.FormValue("new_password")); err != nil {
		switch err {
		case auth.ErrPasswordTooShort:
			fail("short")
		case auth.ErrUserNotFound:
			fail("notfound")
		default:
			fail("server")
		}
		return
	}
	http.Redirect(w, r, base+"/users?ok=reset", http.StatusSeeOther)
}

// userDelete 删除用户：二次确认（前端 confirm + 输入用户名），
// 不能删主账号、不能删自己；账号与全部联系人数据（含回收站）一并清净。
func (h *Handler) userDelete(w http.ResponseWriter, r *http.Request) {
	base := basePath(r)
	fail := func(code string) {
		http.Redirect(w, r, base+"/users?err="+code, http.StatusSeeOther)
	}
	username := strings.TrimSpace(r.FormValue("username"))
	if username == h.currentUser(r) {
		fail("self")
		return
	}
	if h.Auth.IsPrimary(username) {
		fail("primary")
		return
	}
	if strings.TrimSpace(r.FormValue("confirm_username")) != username {
		fail("mismatch")
		return
	}
	exists := false
	for _, info := range h.Auth.ListUsers() {
		if info.ID == username {
			exists = true
		}
	}
	if !exists {
		fail("notfound")
		return
	}
	if err := h.Store.DeleteUser(username); err != nil {
		fail("server")
		return
	}
	if err := h.Auth.DeleteUser(username); err != nil {
		fail("server")
		return
	}
	http.Redirect(w, r, base+"/users?ok=deleted", http.StatusSeeOther)
}
