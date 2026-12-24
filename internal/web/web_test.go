package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steven754/InkContacts/internal/auth"
	"github.com/steven754/InkContacts/internal/store"
)

func TestAccountUpdateFlow(t *testing.T) {
	dir := t.TempDir()
	pwFile := filepath.Join(dir, "initial_admin_password")
	_ = os.WriteFile(pwFile, []byte("old-secret"), 0o600)
	au, err := auth.LoadWithInitialPassword(dir, pwFile)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put("admin", "c1", []byte("BEGIN:VCARD\r\nUID:c1\r\nFN:Test\r\nEND:VCARD\r\n")); err != nil {
		t.Fatal(err)
	}
	h, err := New(st, au)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	post := func(user, pass string, form url.Values) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/account", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetBasicAuth(user, pass)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	// 当前密码错误：拒绝且不改名
	resp := post("admin", "old-secret", url.Values{
		"current_password": {"wrong"}, "new_username": {"mary"},
	})
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "err=current") {
		t.Fatalf("当前密码错误应拒绝，Location=%s", loc)
	}
	if contacts, _ := st.List("admin"); len(contacts) != 1 {
		t.Fatal("拒绝后数据不应迁移")
	}
	// 改名+改密成功
	resp = post("admin", "old-secret", url.Values{
		"current_password": {"old-secret"}, "new_username": {"mary"},
		"new_password": {"new-secret"}, "confirm_password": {"new-secret"},
	})
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "ok=1") {
		t.Fatalf("改名改密应成功，Location=%s", loc)
	}
	if contacts, _ := st.List("mary"); len(contacts) != 1 {
		t.Fatal("联系人应随改名迁移到 mary")
	}
	// 旧账号密码失效，新账号密码可登录同步页
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/sync", nil)
	req.SetBasicAuth("admin", "old-secret")
	if resp, _ := client.Do(req); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("旧账号应 401，得到 %d", resp.StatusCode)
	}
	req.SetBasicAuth("mary", "new-secret")
	resp2, err := client.Do(req)
	if err != nil || resp2.StatusCode != http.StatusOK {
		t.Fatalf("新账号应能打开同步页，得到 %v %v", resp2, err)
	}
	resp2.Body.Close()
}
