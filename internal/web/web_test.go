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

// 用户管理：仅主账号可用；管理员建号后新用户可认证且数据隔离；
// 重置密码、删用户清净、不能删主账号/自己。
func TestUserManagement(t *testing.T) {
	dir := t.TempDir()
	pwFile := filepath.Join(dir, "initial_admin_password")
	_ = os.WriteFile(pwFile, []byte("admin-secret"), 0o600)
	au, err := auth.LoadWithInitialPassword(dir, pwFile)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put("admin", "a1", []byte("BEGIN:VCARD\r\nUID:a1\r\nFN:管理员联系人\r\nEND:VCARD\r\n")); err != nil {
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
	do := func(method, path, user, pass string, form url.Values) (*http.Response, string) {
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, _ := http.NewRequest(method, srv.URL+path, body)
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if user != "" {
			req.SetBasicAuth(user, pass)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(data)
	}
	// 管理员建号 alice
	resp, _ := do(http.MethodPost, "/users/create", "admin", "admin-secret", url.Values{
		"username": {"alice"}, "password": {"alice-pass"}, "confirm_password": {"alice-pass"},
	})
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "ok=created") {
		t.Fatalf("建号应成功，Location=%s", loc)
	}
	// 重名拒绝
	resp, _ = do(http.MethodPost, "/users/create", "admin", "admin-secret", url.Values{
		"username": {"alice"}, "password": {"whatever1"}, "confirm_password": {"whatever1"},
	})
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "err=taken") {
		t.Fatalf("重名应拒绝，Location=%s", loc)
	}
	// 新用户可 CardDAV/网页认证（Authenticate 即 CardDAV 用的校验）
	req, _ := http.NewRequest(http.MethodGet, "/dav/", nil)
	req.SetBasicAuth("alice", "alice-pass")
	if user, ok := au.Authenticate(req); !ok || user != "alice" {
		t.Fatal("新建用户应能通过认证")
	}
	// 数据隔离：alice 给自己加联系人，互相看不到对方的
	if _, err := st.Put("alice", "b1", []byte("BEGIN:VCARD\r\nUID:b1\r\nFN:Alice联系人\r\nEND:VCARD\r\n")); err != nil {
		t.Fatal(err)
	}
	_, html := do(http.MethodGet, "/", "alice", "alice-pass", nil)
	if !strings.Contains(html, "Alice联系人") || strings.Contains(html, "管理员联系人") {
		t.Fatal("alice 首页应只看到自己的联系人")
	}
	if strings.Contains(html, "用户管理") {
		t.Fatal("普通用户侧边栏不应出现用户管理入口")
	}
	_, html = do(http.MethodGet, "/", "admin", "admin-secret", nil)
	if strings.Contains(html, "Alice联系人") || !strings.Contains(html, "用户管理") {
		t.Fatal("管理员首页不应看到 alice 联系人，且应有用户管理入口")
	}
	// 普通用户越权：看管理页、建号都 403
	if resp, _ := do(http.MethodGet, "/users", "alice", "alice-pass", nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("普通用户访问 /users 应 403，得到 %d", resp.StatusCode)
	}
	if resp, _ := do(http.MethodPost, "/users/create", "alice", "alice-pass", url.Values{
		"username": {"mallory"}, "password": {"mallory1"}, "confirm_password": {"mallory1"},
	}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("普通用户建号应 403，得到 %d", resp.StatusCode)
	}
	// 网关普通用户同样 403
	gmux := http.NewServeMux()
	h.Register(gmux, "/app/inkcontacts")
	gsrv := httptest.NewServer(au.GatewayMiddleware(gmux))
	defer gsrv.Close()
	greq, _ := http.NewRequest(http.MethodGet, gsrv.URL+"/app/inkcontacts/users", nil)
	greq.Header.Set("X-Trim-Username", "eve")
	greq.Header.Set("X-Trim-Userid", "1002")
	greq.Header.Set("X-Trim-Isadmin", "false")
	gresp, err := client.Do(greq)
	if err != nil {
		t.Fatal(err)
	}
	gresp.Body.Close()
	if gresp.StatusCode != http.StatusForbidden {
		t.Fatalf("网关普通用户访问用户管理应 403，得到 %d", gresp.StatusCode)
	}
	// 管理员列表页含 alice 与联系人数量
	_, html = do(http.MethodGet, "/users", "admin", "admin-secret", nil)
	for _, want := range []string{"alice", "主账号", "新建账号", "1 位联系人"} {
		if !strings.Contains(html, want) {
			t.Fatalf("用户管理页缺 %q", want)
		}
	}
	// 重置 alice 密码：旧失效、新可用
	resp, _ = do(http.MethodPost, "/users/reset", "admin", "admin-secret", url.Values{
		"username": {"alice"}, "new_password": {"alice-new-pass"},
	})
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "ok=reset") {
		t.Fatalf("重置密码应成功，Location=%s", loc)
	}
	if au.VerifyPassword("alice", "alice-pass") || !au.VerifyPassword("alice", "alice-new-pass") {
		t.Fatal("重置后旧密码应失效、新密码应可用")
	}
	// 不能删主账号/自己
	resp, _ = do(http.MethodPost, "/users/delete", "admin", "admin-secret", url.Values{
		"username": {"admin"}, "confirm_username": {"admin"},
	})
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "err=self") && !strings.Contains(loc, "err=primary") {
		t.Fatalf("删主账号/自己应拒绝，Location=%s", loc)
	}
	// 确认用户名不一致不删
	resp, _ = do(http.MethodPost, "/users/delete", "admin", "admin-secret", url.Values{
		"username": {"alice"}, "confirm_username": {"bob"},
	})
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "err=mismatch") {
		t.Fatalf("确认不一致应拒绝，Location=%s", loc)
	}
	// 正确删除 alice：账号与数据清净
	resp, _ = do(http.MethodPost, "/users/delete", "admin", "admin-secret", url.Values{
		"username": {"alice"}, "confirm_username": {"alice"},
	})
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "ok=deleted") {
		t.Fatalf("删用户应成功，Location=%s", loc)
	}
	if _, err := os.Stat(filepath.Join(dir, "alice")); !os.IsNotExist(err) {
		t.Fatal("删除后 alice 数据目录应不存在")
	}
	req.SetBasicAuth("alice", "alice-new-pass")
	if _, ok := au.Authenticate(req); ok {
		t.Fatal("删除后 alice 不应再能认证")
	}
	for _, info := range au.ListUsers() {
		if info.ID == "alice" {
			t.Fatal("删除后用户列表不应含 alice")
		}
	}
}
