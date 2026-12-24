package web

import (
	"io"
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

func TestContactSaveEditDelete(t *testing.T) {
	dir := t.TempDir()
	pwFile := filepath.Join(dir, "initial_admin_password")
	_ = os.WriteFile(pwFile, []byte("secret1"), 0o600)
	au, err := auth.LoadWithInitialPassword(dir, pwFile)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	// 预置一张带未知字段的卡，验证编辑保真
	raw := "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:keep-1\r\nFN:旧名字\r\nTEL:111\r\nX-CUSTOM:保留我\r\nEND:VCARD\r\n"
	if _, err := st.Put("admin", "keep-1", []byte(raw)); err != nil {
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
	post := func(path string, form url.Values) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetBasicAuth("admin", "secret1")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	// 新建
	resp := post("/contact/save", url.Values{
		"fn": {"张三"}, "tel": {"13800000000", "13900000000"},
		"email": {"zhang@example.com"}, "org": {"墨联科技"},
		"bday": {"1990-01-02"}, "note": {"老朋友"},
	})
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "ok=saved") {
		t.Fatalf("新建应成功，Location=%s", loc)
	}
	contacts, _ := st.List("admin")
	if len(contacts) != 2 {
		t.Fatalf("应有 2 位联系人，得到 %d", len(contacts))
	}
	var created string
	for _, c := range contacts {
		if strings.Contains(string(c.Data), "FN:张三") {
			created = string(c.Data)
			if !strings.HasPrefix(c.UID, "ink-") {
				t.Fatalf("新建 UID 应自动生成，得到 %s", c.UID)
			}
		}
	}
	for _, want := range []string{"TEL;TYPE=CELL:13800000000", "EMAIL;TYPE=INTERNET:zhang@example.com",
		"ORG:墨联科技", "BDAY:19900102", "NOTE:老朋友"} {
		if !strings.Contains(created, want) {
			t.Fatalf("新建 vCard 缺 %q:\n%s", want, created)
		}
	}
	// 编辑预置卡：改名改电话，未知字段与 UID 保留
	resp = post("/contact/save", url.Values{
		"uid": {"keep-1"}, "fn": {"新名字"}, "tel": {"222"},
	})
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "ok=saved") {
		t.Fatalf("编辑应成功，Location=%s", loc)
	}
	edited, err := st.Get("admin", "keep-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"UID:keep-1", "FN:新名字", "TEL;TYPE=CELL:222", "X-CUSTOM:保留我"} {
		if !strings.Contains(string(edited.Data), want) {
			t.Fatalf("编辑后缺 %q:\n%s", want, edited.Data)
		}
	}
	if strings.Contains(string(edited.Data), "旧名字") {
		t.Fatal("编辑后不应残留旧姓名")
	}
	// 姓名为空拒绝
	resp = post("/contact/save", url.Values{"fn": {"  "}})
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "err=name") {
		t.Fatalf("空姓名应拒绝，Location=%s", loc)
	}
	// 删除进回收站
	resp = post("/delete", url.Values{"uid": {"keep-1"}})
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "ok=deleted") {
		t.Fatalf("删除应成功，Location=%s", loc)
	}
	if contacts, _ := st.List("admin"); len(contacts) != 1 {
		t.Fatalf("删除后应剩 1 位，得到 %d", len(contacts))
	}
	trash, _ := os.ReadDir(filepath.Join(dir, "admin", "trash"))
	if len(trash) != 1 {
		t.Fatalf("回收站应有 1 个文件，得到 %d", len(trash))
	}
	// 首页含新版关键结构
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
	req.SetBasicAuth("admin", "secret1")
	resp2, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	html := string(body)
	for _, want := range []string{"sidebar", "新建联系人", "张三", "avatar c", "同步设置"} {
		if !strings.Contains(html, want) {
			t.Fatalf("首页缺 %q", want)
		}
	}
}

// 计数与列表一致：分组卡不计数、无 FN 显示未命名、空/损坏文件不计数并提示。
func TestIndexCountMatchesVisibleRows(t *testing.T) {
	dir := t.TempDir()
	au, err := auth.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	put := func(uid, data string) {
		if _, err := st.Put("admin", uid, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	put("normal", "BEGIN:VCARD\r\nUID:normal\r\nFN:张三\r\nTEL:13800000000\r\nEND:VCARD\r\n")
	put("noname", "BEGIN:VCARD\r\nUID:noname\r\nTEL:13900000000\r\nEND:VCARD\r\n")
	put("group1", "BEGIN:VCARD\r\nUID:group1\r\nFN:家人\r\nX-ADDRESSBOOKSERVER-KIND:group\r\nEND:VCARD\r\n")
	put("empty", "")
	put("broken", "这不是 vCard")
	h, err := New(st, au)
	if err != nil {
		t.Fatal(err)
	}
	rows, bad, err := h.loadRows("admin")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("可见行应为 2（普通+未命名），实际 %d: %+v", len(rows), rows)
	}
	if bad != 2 {
		t.Fatalf("无法解析应为 2（空+损坏），实际 %d", bad)
	}
	foundUnnamed := false
	for _, r := range rows {
		if r.FN == "" {
			t.Fatal("不应出现无姓名的空白行")
		}
		if r.FN == "（未命名联系人）" && len(r.Tels) == 1 {
			foundUnnamed = true
		}
	}
	if !foundUnnamed {
		t.Fatal("无 FN 联系人应显示未命名并保留电话")
	}
}
