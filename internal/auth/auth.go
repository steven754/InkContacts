// Package auth 提供设备密码认证。
//
// 用户与设备密码保存在数据目录的 users.json，密码只存 SHA-256 哈希：
//
//	{"users":[{"id":"admin","devices":[{"name":"iPhone","password_sha256":"<hex>"}]}]}
//
// 首次启动若无 users.json，自动生成 admin 用户：优先用安装向导设置的初始密码
// （initial_admin_password 明文文件，用后删除），否则生成随机密码并打印到日志。
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type Device struct {
	Name           string `json:"name"`
	PasswordSHA256 string `json:"password_sha256"`
	// CreatedAt / LastUsedAt 为设备专用密码的创建与最近使用时间（RFC3339，可空）。
	CreatedAt  string `json:"created_at,omitempty"`
	LastUsedAt string `json:"last_used_at,omitempty"`
}

type User struct {
	ID string `json:"id"`
	// Primary 标记主账号：飞牛管理员经网关映射到它，应用设置重置密码也重置它。
	// 改用户名后标记跟随账号，不再写死 admin。旧文件无此字段时取第一个用户。
	Primary bool `json:"primary,omitempty"`
	// CreatedAt 是账号创建时间（RFC3339）；旧版 users.json 无此字段，显示为「—」。
	CreatedAt string   `json:"created_at,omitempty"`
	Devices   []Device `json:"devices"`
}

type fileFormat struct {
	Users []User `json:"users"`
	// SharedEnabled / SharedPerms 是家庭共享通讯录开关与成员权限（read/edit），
	// 由主账号在网页管理；未开启时 CardDAV 不暴露共享集合。
	SharedEnabled bool              `json:"shared_enabled,omitempty"`
	SharedPerms   map[string]string `json:"shared_perms,omitempty"`
}

// Authenticator 持有用户表，做 HTTP Basic Auth 校验。
type Authenticator struct {
	mu      sync.Mutex
	users   map[string][]Device
	created map[string]string // 用户 ID -> 创建时间（RFC3339，可空）
	order   []string          // 用户顺序，保存 users.json 时保持稳定
	primary string            // 主账号 ID（默认 admin，可改名）
	path    string            // users.json 路径，网关新用户自动建档时回写

	sharedEnabled bool
	sharedPerms   map[string]string // 用户 ID -> read/edit
}

var (
	ErrInvalidUsername     = errors.New("用户名须为 2-32 位字母、数字、下划线或连字符")
	ErrUsernameTaken       = errors.New("该用户名已被占用")
	ErrUserNotFound        = errors.New("用户不存在")
	ErrPasswordTooShort    = errors.New("密码至少 6 位")
	ErrCannotDeletePrimary = errors.New("不能删除主账号")
)

var validUsername = regexp.MustCompile(`^[A-Za-z0-9_-]{2,32}$`)

// ValidUsername 校验可设置的用户名格式。
func ValidUsername(name string) bool { return validUsername.MatchString(name) }

// HashPassword 计算密码的 SHA-256 十六进制哈希（写入 users.json 用）。
func HashPassword(password string) string {
	sum := sha256.Sum256([]byte(password))
	return hex.EncodeToString(sum[:])
}

// Load 从 dataDir/users.json 读取用户表；文件不存在时生成 admin。
// 初始密码优先取 dataDir/initial_admin_password（安装向导写入，用后删除），
// 没有则生成随机密码打印到日志。
func Load(dataDir string) (*Authenticator, error) {
	return LoadWithPasswordFiles(dataDir,
		filepath.Join(dataDir, "initial_admin_password"),
		filepath.Join(dataDir, "reset_admin_password"))
}

// LoadWithInitialPassword 同 Load，但初始密码明文文件路径可指定
// （飞牛 FPK 中该文件在应用 var 目录，不在 data 目录）。
func LoadWithInitialPassword(dataDir, initialPasswordFile string) (*Authenticator, error) {
	return LoadWithPasswordFiles(dataDir, initialPasswordFile, "")
}

// LoadWithPasswordFiles 处理两种密码文件，语义不同：
//   - initialPasswordFile（安装向导）：仅首次启动（无 users.json）时作为 admin 密码；
//     users.json 已存在时忽略并删除残留明文（覆盖升级不改密码）。
//   - resetPasswordFile（应用设置「重置管理员密码」）：强制重置，
//     即使 users.json 已存在也更新 admin 密码哈希，覆盖升级用户靠它改密码。
//
// 两种明文文件用后都删除。
func LoadWithPasswordFiles(dataDir, initialPasswordFile, resetPasswordFile string) (*Authenticator, error) {
	path := filepath.Join(dataDir, "users.json")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		// 首次启动：重置文件若存在同样可作为初始密码
		if pw, ok := readInitialPassword(resetPasswordFile); ok {
			_ = os.Remove(resetPasswordFile)
			return bootstrapWithPassword(path, pw, "安装向导中设置的密码")
		}
		return bootstrap(path, initialPasswordFile)
	}
	if err != nil {
		return nil, err
	}
	_ = os.Remove(initialPasswordFile) // 覆盖升级：安装向导密码不覆盖已有密码
	var f fileFormat
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	a := fromFile(f)
	a.path = path
	if pw, ok := readInitialPassword(resetPasswordFile); ok {
		_ = os.Remove(resetPasswordFile)
		if err := a.setAdminPassword(pw); err != nil {
			return nil, err
		}
		log.Printf("已按应用设置重置主账号 %s 的密码", a.PrimaryUser())
	}
	return a, nil
}

// setAdminPassword 把主账号（默认 admin，改名后跟随）的设备密码重置为
// 单一新密码并持久化。应用设置向导的重置走这里，忘记密码时用。
func (a *Authenticator) setAdminPassword(password string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	id := a.primary
	if id == "" {
		id = "admin"
		a.primary = id
	}
	if _, ok := a.users[id]; !ok {
		a.order = append([]string{id}, a.order...)
	}
	a.users[id] = replaceInitial(a.users[id], password)
	return a.saveLocked()
}

// replaceInitial 只替换主密码（initial 设备），保留设备专用密码不失效。
func replaceInitial(devices []Device, password string) []Device {
	out := []Device{{Name: "initial", PasswordSHA256: HashPassword(password),
		CreatedAt: time.Now().UTC().Format(time.RFC3339)}}
	for _, d := range devices {
		if d.Name != "initial" {
			out = append(out, d)
		}
	}
	return out
}

// PrimaryUser 返回主账号 ID（飞牛管理员网关映射与向导重置密码的目标）。
func (a *Authenticator) PrimaryUser() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.primary != "" {
		return a.primary
	}
	if len(a.order) > 0 {
		return a.order[0]
	}
	return "admin"
}

// HasPassword 报告用户是否已设置同步密码（网关自动建档的普通用户没有）。
func (a *Authenticator) HasPassword(user string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.users[user]) > 0
}

// IsPrimary 报告 user 是否为主账号（管理员）。用户管理权限以此为准：
// 飞牛管理员经网关映射到主账号，TCP 直连时主账号本身登录也是管理员；
// 普通用户（网关自动建档或管理员新建）都不是主账号，不能管理其他用户。
func (a *Authenticator) IsPrimary(user string) bool {
	return user != "" && user == a.PrimaryUser()
}

// UserInfo 是用户管理页展示用的账号摘要（不含密码哈希）。
type UserInfo struct {
	ID          string
	Primary     bool
	CreatedAt   string // RFC3339，旧账号可能为空
	HasPassword bool
}

// ListUsers 按创建顺序返回全部账号摘要。
func (a *Authenticator) ListUsers() []UserInfo {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]UserInfo, 0, len(a.order))
	for _, id := range a.order {
		out = append(out, UserInfo{
			ID:          id,
			Primary:     id == a.primary,
			CreatedAt:   a.created[id],
			HasPassword: len(a.users[id]) > 0,
		})
	}
	return out
}

// CreateUser 新建账号（管理员在用户管理页操作）：用户名格式与改名规则一致，
// 初始密码至少 6 位。创建后该用户可直接用此账号密码配 CardDAV / 网页登录；
// 若飞牛里有同名账号，其经网关打开墨联时自动对应到这个账号。
func (a *Authenticator) CreateUser(id, password string) error {
	if !ValidUsername(id) {
		return ErrInvalidUsername
	}
	if len([]rune(password)) < 6 {
		return ErrPasswordTooShort
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, taken := a.users[id]; taken {
		return ErrUsernameTaken
	}
	if a.created == nil {
		a.created = make(map[string]string)
	}
	a.users[id] = []Device{{Name: "initial", PasswordSHA256: HashPassword(password)}}
	a.created[id] = time.Now().UTC().Format(time.RFC3339)
	a.order = append(a.order, id)
	if err := a.saveLocked(); err != nil {
		delete(a.users, id)
		delete(a.created, id)
		a.order = a.order[:len(a.order)-1]
		return err
	}
	return nil
}

// ResetUserPassword 管理员重置某用户密码（不需旧密码），全部设备密码统一更新。
func (a *Authenticator) ResetUserPassword(id, password string) error {
	if len([]rune(password)) < 6 {
		return ErrPasswordTooShort
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	old, exists := a.users[id]
	if !exists {
		return ErrUserNotFound
	}
	a.users[id] = replaceInitial(old, password)
	if err := a.saveLocked(); err != nil {
		a.users[id] = old
		return err
	}
	return nil
}

// DeleteUser 删除账号（不含数据目录，调用方负责清数据）。主账号不可删。
func (a *Authenticator) DeleteUser(id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	devices, exists := a.users[id]
	if !exists {
		return ErrUserNotFound
	}
	if id == a.primary {
		return ErrCannotDeletePrimary
	}
	created := a.created[id]
	delete(a.users, id)
	delete(a.created, id)
	idx := -1
	for i, x := range a.order {
		if x == id {
			idx = i
			a.order = append(a.order[:i], a.order[i+1:]...)
			break
		}
	}
	if err := a.saveLocked(); err != nil {
		a.users[id] = devices
		if a.created == nil {
			a.created = make(map[string]string)
		}
		a.created[id] = created
		if idx >= 0 {
			a.order = append(a.order, "")
			copy(a.order[idx+1:], a.order[idx:])
			a.order[idx] = id
		}
		return err
	}
	return nil
}

// VerifyPassword 校验某用户的当前密码（改账号密码前的安全验证）。
func (a *Authenticator) VerifyPassword(user, password string) bool {
	a.mu.Lock()
	devices, exists := a.users[user]
	a.mu.Unlock()
	if !exists {
		return false
	}
	hash := HashPassword(password)
	matched := false
	for _, d := range devices {
		if subtle.ConstantTimeCompare([]byte(hash), []byte(d.PasswordSHA256)) == 1 {
			matched = true
		}
	}
	return matched
}

// ChangeCredentials 修改用户名和/或密码（newPassword 为空表示不改密码）。
// 改密码时全部设备密码统一更新为新密码，旧密码立即失效——取舍是简单明确，
// 代价是其他设备需用新密码重新配置（与改名提示一致）。
// 调用方负责在改名前迁移数据目录，并在失败时回滚目录。
func (a *Authenticator) ChangeCredentials(oldID, newID, newPassword string) error {
	if !ValidUsername(newID) {
		return ErrInvalidUsername
	}
	if newPassword != "" && len([]rune(newPassword)) < 6 {
		return ErrPasswordTooShort
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	devices, exists := a.users[oldID]
	if !exists {
		return ErrUserNotFound
	}
	if newID != oldID {
		if _, taken := a.users[newID]; taken {
			return ErrUsernameTaken
		}
	}
	// 先改内存，保存失败则回滚
	oldDevices := devices
	if newPassword != "" {
		devices = replaceInitial(devices, newPassword)
	}
	if a.created == nil {
		a.created = make(map[string]string)
	}
	if newID != oldID {
		delete(a.users, oldID)
		a.created[newID] = a.created[oldID]
		delete(a.created, oldID)
		for i, id := range a.order {
			if id == oldID {
				a.order[i] = newID
			}
		}
		if a.primary == oldID {
			a.primary = newID
		}
	}
	a.users[newID] = devices
	if err := a.saveLocked(); err != nil {
		delete(a.users, newID)
		a.users[oldID] = oldDevices
		if newID != oldID {
			a.created[oldID] = a.created[newID]
			delete(a.created, newID)
		}
		for i, id := range a.order {
			if id == newID {
				a.order[i] = oldID
			}
		}
		if a.primary == newID {
			a.primary = oldID
		}
		return err
	}
	return nil
}

func (a *Authenticator) saveLocked() error {
	if a.path == "" {
		return nil
	}
	f := fileFormat{SharedEnabled: a.sharedEnabled, SharedPerms: a.sharedPerms}
	for _, id := range a.order {
		f.Users = append(f.Users, User{ID: id, Primary: id == a.primary,
			CreatedAt: a.created[id], Devices: a.users[id]})
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(a.path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(a.path, append(data, '\n'), 0o600)
}

// EnsureUser 确保用户存在（飞牛网关身份首次访问时自动建档，无设备密码，
// 只能经网关网页访问；CardDAV 仍需在 users.json 中配置设备密码）。
func (a *Authenticator) EnsureUser(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.users[id]; ok {
		return
	}
	a.users[id] = nil
	if a.created == nil {
		a.created = make(map[string]string)
	}
	a.created[id] = time.Now().UTC().Format(time.RFC3339)
	a.order = append(a.order, id)
	if err := a.saveLocked(); err != nil {
		log.Printf("自动建档用户 %s 失败: %v", id, err)
	}
}

func fromFile(f fileFormat) *Authenticator {
	a := &Authenticator{users: make(map[string][]Device), created: make(map[string]string),
		sharedEnabled: f.SharedEnabled, sharedPerms: f.SharedPerms}
	for _, u := range f.Users {
		if _, dup := a.users[u.ID]; !dup {
			a.order = append(a.order, u.ID)
		}
		a.users[u.ID] = u.Devices
		a.created[u.ID] = u.CreatedAt
		if u.Primary {
			a.primary = u.ID
		}
	}
	if a.primary == "" && len(a.order) > 0 {
		a.primary = a.order[0] // 旧版 users.json 无 primary 标记：第一个用户即主账号
	}
	return a
}

func bootstrap(path, initialPasswordFile string) (*Authenticator, error) {
	password, fromWizard := readInitialPassword(initialPasswordFile)
	if fromWizard {
		_ = os.Remove(initialPasswordFile)
		return bootstrapWithPassword(path, password, "安装向导中设置的密码")
	}
	password, err := randomPassword(16)
	if err != nil {
		return nil, err
	}
	a, err := bootstrapWithPassword(path, password, "")
	if err == nil {
		log.Printf("首次启动：已生成示例用户 admin，初始设备密码为 %s （请尽快在应用设置中重置）", password)
	}
	return a, err
}

func bootstrapWithPassword(path, password, source string) (*Authenticator, error) {
	f := fileFormat{Users: []User{{
		ID:        "admin",
		Primary:   true,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Devices:   []Device{{Name: "initial", PasswordSHA256: HashPassword(password)}},
	}}}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return nil, err
	}
	if source != "" {
		log.Printf("首次启动：已生成管理员用户 admin，密码为%s", source)
	}
	a := fromFile(f)
	a.path = path
	return a, nil
}

// readInitialPassword 读取安装向导写入的明文初始密码；文件不存在或为空返回 false。
func readInitialPassword(file string) (string, bool) {
	if file == "" {
		return "", false
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return "", false
	}
	password := strings.TrimRight(string(data), "\r\n")
	if password == "" {
		return "", false
	}
	return password, true
}

func randomPassword(n int) (string, error) {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789"
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	for i, b := range buf {
		buf[i] = alphabet[int(b)%len(alphabet)]
	}
	return string(buf), nil
}

// Authenticate 校验 Basic Auth，成功返回用户 ID。
// 用户名即用户 ID，密码须匹配该用户任一台设备的密码。
func (a *Authenticator) Authenticate(r *http.Request) (string, bool) {
	user, password, ok := r.BasicAuth()
	if !ok {
		return "", false
	}
	a.mu.Lock()
	devices, exists := a.users[user]
	a.mu.Unlock()
	if !exists {
		return "", false
	}
	hash := HashPassword(password)
	matched := ""
	for _, d := range devices {
		if subtle.ConstantTimeCompare([]byte(hash), []byte(d.PasswordSHA256)) == 1 {
			matched = d.Name
		}
	}
	if matched == "" {
		return "", false
	}
	a.touchDevice(user, matched)
	return user, true
}

// touchDevice 记录设备密码最近使用时间（节流：1 分钟内不重复写盘）。
func (a *Authenticator) touchDevice(user, name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	devices := a.users[user]
	for i, d := range devices {
		if d.Name != name {
			continue
		}
		if t, err := time.Parse(time.RFC3339, d.LastUsedAt); err == nil && time.Since(t) < time.Minute {
			return
		}
		devices[i].LastUsedAt = time.Now().UTC().Format(time.RFC3339)
		a.users[user] = devices
		_ = a.saveLocked()
		return
	}
}

// RequireAuth 是中间件：未认证返回 401 并带 WWW-Authenticate 挑战。
func (a *Authenticator) RequireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := UserFromContext(r); ok {
			next(w, r)
			return
		}
		if _, ok := a.Authenticate(r); !ok {
			Challenge(w)
			return
		}
		next(w, r)
	}
}

// --- 飞牛统一网关身份 ---
//
// 网关校验飞牛登录态后经 Unix Socket 转发，并注入可信身份头
// X-Trim-Userid / X-Trim-Isadmin / X-Trim-Username（官方文档：统一网关）。
// 这些头只能在 Unix Socket 入口信任；TCP 入口绝不能信任（可伪造），
// 因此只有 GatewayMiddleware（仅挂在 socket 监听上）会读取它们，
// 并把解析出的用户 ID 放进请求 context，RequireAuth 优先认 context。

type contextKey struct{}

var safeUserID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// GatewayUserID 把网关身份头映射为墨联用户 ID：
// 飞牛管理员映射到主账号（默认 admin，改名后跟随，与 CardDAV 数据同目录）；
// 普通用户用其飞牛用户名（不合法字符时退化为 fnos-<uid>）。
func (a *Authenticator) GatewayUserID(r *http.Request) (string, bool) {
	username := strings.TrimSpace(r.Header.Get("X-Trim-Username"))
	uid := strings.TrimSpace(r.Header.Get("X-Trim-Userid"))
	if username == "" && uid == "" {
		return "", false
	}
	if strings.EqualFold(r.Header.Get("X-Trim-Isadmin"), "true") {
		return a.PrimaryUser(), true
	}
	if safeUserID.MatchString(username) && !strings.Contains(username, "..") {
		return username, true
	}
	if uid != "" && safeUserID.MatchString(uid) {
		return "fnos-" + uid, true
	}
	return "", false
}

// GatewayMiddleware 仅用于 Unix Socket（网关）入口：解析身份头、自动建档、注入 context。
// 无身份头时不拦截，落到 Basic Auth（同源 iframe 内浏览器会弹认证框）。
func (a *Authenticator) GatewayMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, ok := a.GatewayUserID(r); ok {
			a.EnsureUser(user)
			r = r.WithContext(context.WithValue(r.Context(), contextKey{}, user))
		}
		next.ServeHTTP(w, r)
	})
}

// UserFromContext 返回网关中间件注入的可信用户 ID。
func UserFromContext(r *http.Request) (string, bool) {
	user, ok := r.Context().Value(contextKey{}).(string)
	return user, ok && user != ""
}

// Challenge 写出 401 响应。
func Challenge(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="InkContacts", charset="UTF-8"`)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}
