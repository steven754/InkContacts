package auth

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func basicReq(user, password string) *http.Request {
	r, _ := http.NewRequest(http.MethodGet, "/", nil)
	r.SetBasicAuth(user, password)
	return r
}

func TestBootstrapFromInitialPasswordFile(t *testing.T) {
	dir := t.TempDir()
	pwFile := filepath.Join(dir, "initial_admin_password")
	if err := os.WriteFile(pwFile, []byte("wizard-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	au, err := LoadWithInitialPassword(dir, pwFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := au.Authenticate(basicReq("admin", "wizard-secret")); !ok {
		t.Fatal("向导设置的密码应能登录 admin")
	}
	if _, ok := au.Authenticate(basicReq("admin", "wrong")); ok {
		t.Fatal("错误密码不应通过")
	}
	if _, err := os.Stat(pwFile); !os.IsNotExist(err) {
		t.Fatal("明文初始密码文件用后应被删除")
	}
	data, err := os.ReadFile(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) == "" || filepath.Base(string(data)) == "wizard-secret" {
		t.Fatal("users.json 不应存明文密码")
	}
}

func TestBootstrapRandomWithoutInitialPasswordFile(t *testing.T) {
	dir := t.TempDir()
	au, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := au.Authenticate(basicReq("admin", "")); ok {
		t.Fatal("空密码不应通过")
	}
	if _, err := os.Stat(filepath.Join(dir, "users.json")); err != nil {
		t.Fatal("应生成 users.json")
	}
	// 再次 Load 应读已有用户表，并清掉残留明文文件
	pwFile := filepath.Join(dir, "initial_admin_password")
	_ = os.WriteFile(pwFile, []byte("stale"), 0o600)
	if _, err := Load(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pwFile); !os.IsNotExist(err) {
		t.Fatal("users.json 已存在时应删除残留明文密码文件")
	}
}

func TestResetPasswordFileForcesUpdateOnUpgrade(t *testing.T) {
	dir := t.TempDir()
	initial := filepath.Join(dir, "initial_admin_password")
	reset := filepath.Join(dir, "reset_admin_password")
	// 首次启动：安装向导密码生效
	_ = os.WriteFile(initial, []byte("old-secret"), 0o600)
	au, err := LoadWithPasswordFiles(dir, initial, reset)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := au.Authenticate(basicReq("admin", "old-secret")); !ok {
		t.Fatal("初始密码应能登录")
	}
	// 覆盖升级：安装向导再填密码不应覆盖
	_ = os.WriteFile(initial, []byte("wizard-again"), 0o600)
	au, err = LoadWithPasswordFiles(dir, initial, reset)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := au.Authenticate(basicReq("admin", "wizard-again")); ok {
		t.Fatal("覆盖升级时安装向导密码不应覆盖已有密码")
	}
	if _, ok := au.Authenticate(basicReq("admin", "old-secret")); !ok {
		t.Fatal("旧密码应仍然有效")
	}
	// 应用设置重置：强制生效
	_ = os.WriteFile(reset, []byte("new-secret"), 0o600)
	au, err = LoadWithPasswordFiles(dir, initial, reset)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := au.Authenticate(basicReq("admin", "new-secret")); !ok {
		t.Fatal("重置后的新密码应能登录")
	}
	if _, ok := au.Authenticate(basicReq("admin", "old-secret")); ok {
		t.Fatal("重置后旧密码应失效")
	}
	if _, err := os.Stat(reset); !os.IsNotExist(err) {
		t.Fatal("明文重置密码文件用后应被删除")
	}
}

func TestGatewayIdentityMapping(t *testing.T) {
	dir0 := t.TempDir()
	au0, err := Load(dir0)
	if err != nil {
		t.Fatal(err)
	}
	// 飞牛管理员映射到主账号（默认 admin，与 CardDAV 数据同目录）
	r, _ := http.NewRequest(http.MethodGet, "/app/inkcontacts/", nil)
	r.Header.Set("X-Trim-Username", "steven")
	r.Header.Set("X-Trim-Userid", "1000")
	r.Header.Set("X-Trim-Isadmin", "true")
	if user, ok := au0.GatewayUserID(r); !ok || user != "admin" {
		t.Fatalf("管理员应映射到 admin，得到 %q %v", user, ok)
	}
	// 普通用户用飞牛用户名
	r.Header.Set("X-Trim-Isadmin", "false")
	if user, ok := au0.GatewayUserID(r); !ok || user != "steven" {
		t.Fatalf("普通用户应映射到用户名，得到 %q %v", user, ok)
	}
	// 无身份头不认
	r2, _ := http.NewRequest(http.MethodGet, "/", nil)
	if _, ok := au0.GatewayUserID(r2); ok {
		t.Fatal("无身份头不应解析出用户")
	}
	// RequireAuth 不经网关中间件时不信任伪造头（TCP 入口）
	dir := t.TempDir()
	au, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	called := false
	handler := au.RequireAuth(func(w http.ResponseWriter, r *http.Request) { called = true })
	r3, _ := http.NewRequest(http.MethodGet, "/", nil)
	r3.Header.Set("X-Trim-Username", "admin")
	r3.Header.Set("X-Trim-Isadmin", "true")
	rec := &fakeRW{header: http.Header{}}
	handler(rec, r3)
	if called || rec.code != http.StatusUnauthorized {
		t.Fatal("TCP 入口伪造身份头不应放行")
	}
	// 经网关中间件则免密放行并自动建档
	called = false
	gw := au.GatewayMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, ok := UserFromContext(r); ok && user == "admin" {
			called = true
		}
	}))
	gw.ServeHTTP(&fakeRW{header: http.Header{}}, r3)
	if !called {
		t.Fatal("网关身份应注入 context")
	}
}

type fakeRW struct {
	header http.Header
	code   int
}

func (f *fakeRW) Header() http.Header         { return f.header }
func (f *fakeRW) Write(b []byte) (int, error) { return len(b), nil }
func (f *fakeRW) WriteHeader(code int)        { f.code = code }

func TestChangeCredentialsRenameAndPassword(t *testing.T) {
	dir := t.TempDir()
	initial := filepath.Join(dir, "initial_admin_password")
	_ = os.WriteFile(initial, []byte("old-secret"), 0o600)
	au, err := LoadWithInitialPassword(dir, initial)
	if err != nil {
		t.Fatal(err)
	}
	au.EnsureUser("family")
	// 重名拒绝
	if err := au.ChangeCredentials("admin", "family", ""); err != ErrUsernameTaken {
		t.Fatalf("重名应拒绝，得到 %v", err)
	}
	// 格式拒绝
	if err := au.ChangeCredentials("admin", "a!", ""); err != ErrInvalidUsername {
		t.Fatalf("非法用户名应拒绝，得到 %v", err)
	}
	// 当前密码校验
	if au.VerifyPassword("admin", "wrong") || !au.VerifyPassword("admin", "old-secret") {
		t.Fatal("VerifyPassword 结果不对")
	}
	// 改名+改密
	if err := au.ChangeCredentials("admin", "mary", "new-secret"); err != nil {
		t.Fatal(err)
	}
	if _, ok := au.Authenticate(basicReq("admin", "old-secret")); ok {
		t.Fatal("旧用户名不应再能登录")
	}
	if _, ok := au.Authenticate(basicReq("mary", "old-secret")); ok {
		t.Fatal("旧密码应失效")
	}
	if _, ok := au.Authenticate(basicReq("mary", "new-secret")); !ok {
		t.Fatal("新用户名+新密码应能登录")
	}
	if au.PrimaryUser() != "mary" {
		t.Fatalf("主账号应跟随改名，得到 %s", au.PrimaryUser())
	}
	// 网关管理员映射到改名后的主账号
	r, _ := http.NewRequest(http.MethodGet, "/app/inkcontacts/", nil)
	r.Header.Set("X-Trim-Username", "steven")
	r.Header.Set("X-Trim-Isadmin", "true")
	if user, ok := au.GatewayUserID(r); !ok || user != "mary" {
		t.Fatalf("网关管理员应映射到 mary，得到 %q %v", user, ok)
	}
	// 重新加载后 primary 标记保留；向导重置重置的是 mary 而非 admin
	reset := filepath.Join(dir, "reset_admin_password")
	_ = os.WriteFile(reset, []byte("reset-secret"), 0o600)
	au2, err := LoadWithPasswordFiles(dir, initial, reset)
	if err != nil {
		t.Fatal(err)
	}
	if au2.PrimaryUser() != "mary" {
		t.Fatalf("重载后主账号应为 mary，得到 %s", au2.PrimaryUser())
	}
	if _, ok := au2.Authenticate(basicReq("mary", "reset-secret")); !ok {
		t.Fatal("向导重置应重置主账号 mary 的密码")
	}
	if _, ok := au2.Authenticate(basicReq("admin", "reset-secret")); ok {
		t.Fatal("不应生成写死的 admin 账号")
	}
}
