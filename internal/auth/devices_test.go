package auth

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func loadTestAuth(t *testing.T) *Authenticator {
	t.Helper()
	dir := t.TempDir()
	pwFile := filepath.Join(dir, "initial_admin_password")
	_ = os.WriteFile(pwFile, []byte("main-secret"), 0o600)
	au, err := LoadWithInitialPassword(dir, pwFile)
	if err != nil {
		t.Fatal(err)
	}
	return au
}

func deviceReq(user, pass string) *http.Request {
	r, _ := http.NewRequest(http.MethodGet, "/dav/", nil)
	r.SetBasicAuth(user, pass)
	return r
}

func TestDevicePasswordLifecycle(t *testing.T) {
	au := loadTestAuth(t)
	pw, err := au.AddDevice("admin", "iPhone 15")
	if err != nil || pw == "" {
		t.Fatalf("生成设备密码失败：%v", err)
	}
	if _, ok := au.Authenticate(deviceReq("admin", pw)); !ok {
		t.Fatal("设备密码应可认证")
	}
	if _, err := au.AddDevice("admin", "iPhone 15"); err != ErrDeviceExists {
		t.Fatalf("同名设备应拒绝，得到 %v", err)
	}
	// 改主密码不影响设备密码
	if err := au.ChangeCredentials("admin", "admin", "new-main-secret"); err != nil {
		t.Fatal(err)
	}
	if _, ok := au.Authenticate(deviceReq("admin", "main-secret")); ok {
		t.Fatal("旧主密码应失效")
	}
	if _, ok := au.Authenticate(deviceReq("admin", pw)); !ok {
		t.Fatal("改主密码后设备密码应保留")
	}
	// 列表含主密码与设备，且记录了最近使用
	devices := au.ListDevices("admin")
	if len(devices) != 2 || !devices[0].IsMain {
		t.Fatalf("设备列表不对：%+v", devices)
	}
	used := false
	for _, d := range devices {
		if d.Name == "iPhone 15" && d.LastUsed != "" {
			used = true
		}
	}
	if !used {
		t.Fatal("设备密码应记录最近使用时间")
	}
	// 吊销后立即失效，主密码不可吊销
	if err := au.RevokeDevice("admin", "initial"); err != ErrCannotRevoke {
		t.Fatalf("主密码吊销应拒绝，得到 %v", err)
	}
	if err := au.RevokeDevice("admin", "iPhone 15"); err != nil {
		t.Fatal(err)
	}
	if _, ok := au.Authenticate(deviceReq("admin", pw)); ok {
		t.Fatal("吊销后设备密码应失效")
	}
	if _, ok := au.Authenticate(deviceReq("admin", "new-main-secret")); !ok {
		t.Fatal("吊销设备不应影响主密码")
	}
}

func TestSharedPermConfig(t *testing.T) {
	au := loadTestAuth(t)
	if err := au.CreateUser("mama", "mama-secret"); err != nil {
		t.Fatal(err)
	}
	if au.SharedPerm("mama") != "" || au.SharedPerm("admin") != "" {
		t.Fatal("未开启时任何人都不应有共享权限")
	}
	if err := au.SetSharedConfig(true, map[string]string{"mama": "read", "ghost": "edit", "admin": "bogus"}); err != nil {
		t.Fatal(err)
	}
	if au.SharedPerm("mama") != "read" {
		t.Fatal("mama 应为只读")
	}
	if au.SharedPerm("admin") != "edit" {
		t.Fatal("主账号开启后应可编辑")
	}
	enabled, perms := au.SharedConfig()
	if !enabled || perms["ghost"] != "" {
		t.Fatalf("不存在的用户权限应丢弃：%v %v", enabled, perms)
	}
	// 持久化：重新加载仍在
	au2, err := Load(filepath.Dir(au.path))
	if err != nil {
		t.Fatal(err)
	}
	if au2.SharedPerm("mama") != "read" {
		t.Fatal("共享权限应持久化到 users.json")
	}
}
