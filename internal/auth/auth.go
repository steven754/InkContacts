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
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

type Device struct {
	Name           string `json:"name"`
	PasswordSHA256 string `json:"password_sha256"`
}

type User struct {
	ID      string   `json:"id"`
	Devices []Device `json:"devices"`
}

type fileFormat struct {
	Users []User `json:"users"`
}

// Authenticator 持有用户表，做 HTTP Basic Auth 校验。
type Authenticator struct {
	mu    sync.Mutex
	users map[string][]Device
	path  string // users.json 路径，网关新用户自动建档时回写
}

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
		log.Printf("已按应用设置重置管理员 admin 的密码")
	}
	return a, nil
}

// setAdminPassword 把 admin 的设备密码重置为单一新密码并持久化。
func (a *Authenticator) setAdminPassword(password string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.users["admin"] = []Device{{Name: "initial", PasswordSHA256: HashPassword(password)}}
	return a.saveLocked()
}

func (a *Authenticator) saveLocked() error {
	if a.path == "" {
		return nil
	}
	f := fileFormat{}
	for id, devices := range a.users {
		f.Users = append(f.Users, User{ID: id, Devices: devices})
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
	if err := a.saveLocked(); err != nil {
		log.Printf("自动建档用户 %s 失败: %v", id, err)
	}
}

func fromFile(f fileFormat) *Authenticator {
	a := &Authenticator{users: make(map[string][]Device)}
	for _, u := range f.Users {
		a.users[u.ID] = u.Devices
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
		ID:      "admin",
		Devices: []Device{{Name: "initial", PasswordSHA256: HashPassword(password)}},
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
	matched := false
	for _, d := range devices {
		if subtle.ConstantTimeCompare([]byte(hash), []byte(d.PasswordSHA256)) == 1 {
			matched = true
		}
	}
	if !matched {
		return "", false
	}
	return user, true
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
// 飞牛管理员映射到已有 admin（与 CardDAV 数据同目录，避免网页看到空通讯录）；
// 普通用户用其飞牛用户名（不合法字符时退化为 fnos-<uid>）。
func GatewayUserID(r *http.Request) (string, bool) {
	username := strings.TrimSpace(r.Header.Get("X-Trim-Username"))
	uid := strings.TrimSpace(r.Header.Get("X-Trim-Userid"))
	if username == "" && uid == "" {
		return "", false
	}
	if strings.EqualFold(r.Header.Get("X-Trim-Isadmin"), "true") {
		return "admin", true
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
		if user, ok := GatewayUserID(r); ok {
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
