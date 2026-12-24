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
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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
	users map[string][]Device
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
	return LoadWithInitialPassword(dataDir, filepath.Join(dataDir, "initial_admin_password"))
}

// LoadWithInitialPassword 同 Load，但初始密码明文文件路径可指定
// （飞牛 FPK 中该文件在应用 var 目录，不在 data 目录）。
func LoadWithInitialPassword(dataDir, initialPasswordFile string) (*Authenticator, error) {
	path := filepath.Join(dataDir, "users.json")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return bootstrap(path, initialPasswordFile)
	}
	// users.json 已存在时清掉可能残留的明文初始密码文件
	_ = os.Remove(initialPasswordFile)
	if err != nil {
		return nil, err
	}
	var f fileFormat
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	return fromFile(f), nil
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
	if !fromWizard {
		var err error
		password, err = randomPassword(16)
		if err != nil {
			return nil, err
		}
	}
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
	if fromWizard {
		_ = os.Remove(initialPasswordFile)
		log.Printf("首次启动：已生成管理员用户 admin，密码为安装向导中设置的密码")
	} else {
		log.Printf("首次启动：已生成示例用户 admin，初始设备密码为 %s （请尽快在 users.json 中更换）", password)
	}
	return fromFile(f), nil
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
	devices, exists := a.users[user]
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
		if _, ok := a.Authenticate(r); !ok {
			Challenge(w)
			return
		}
		next(w, r)
	}
}

// Challenge 写出 401 响应。
func Challenge(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="InkContacts", charset="UTF-8"`)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}
