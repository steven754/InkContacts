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
