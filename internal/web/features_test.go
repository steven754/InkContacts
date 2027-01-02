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
	"time"

	"github.com/steven754/InkContacts/internal/auth"
	"github.com/steven754/InkContacts/internal/store"
)

func newFeatureWeb(t *testing.T) (*httptest.Server, *store.Store, *auth.Authenticator) {
	t.Helper()
	dir := t.TempDir()
	pwFile := filepath.Join(dir, "initial_admin_password")
	_ = os.WriteFile(pwFile, []byte("secret"), 0o600)
	au, err := auth.LoadWithInitialPassword(dir, pwFile)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(st, au)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, st, au
}

func webDo(t *testing.T, srv *httptest.Server, user, pass, method, path string, form url.Values) (int, string) {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, _ := http.NewRequest(method, srv.URL+path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.SetBasicAuth(user, pass)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}

func seed(t *testing.T, st *store.Store, user, uid, vcf string) {
	t.Helper()
	if _, err := st.Put(user, uid, []byte(vcf)); err != nil {
		t.Fatal(err)
	}
}

func TestTrashAndSnapshotPages(t *testing.T) {
	srv, st, _ := newFeatureWeb(t)
	seed(t, st, "admin", "c1", "BEGIN:VCARD\r\nUID:c1\r\nFN:张三\r\nTEL:13800001001\r\nEND:VCARD\r\n")
	_ = st.Delete("admin", "c1")
	status, body := webDo(t, srv, "admin", "secret", http.MethodGet, "/trash", nil)
	if status != 200 || !strings.Contains(body, "张三") || !strings.Contains(body, "数据快照") {
		t.Fatalf("回收站页应显示已删联系人与快照区：%d", status)
	}
	items, _ := st.ListTrash("admin")
	webDo(t, srv, "admin", "secret", http.MethodPost, "/trash/restore", url.Values{"id": {items[0].ID}})
	if contacts, _ := st.List("admin"); len(contacts) != 1 {
		t.Fatal("网页恢复后联系人应回来")
	}
	// 手动快照 + 恢复
	webDo(t, srv, "admin", "secret", http.MethodPost, "/snapshot/create", url.Values{"label": {"测试快照"}})
	snaps, _ := st.ListSnapshots("admin")
	if len(snaps) != 1 {
		t.Fatal("应创建 1 份快照")
	}
	seed(t, st, "admin", "c2", "BEGIN:VCARD\r\nUID:c2\r\nFN:李四\r\nEND:VCARD\r\n")
	webDo(t, srv, "admin", "secret", http.MethodPost, "/snapshot/restore", url.Values{"id": {snaps[0].ID}})
	if contacts, _ := st.List("admin"); len(contacts) != 1 || contacts[0].UID != "c1" {
		t.Fatalf("快照恢复后应只有 c1，得到 %+v", contacts)
	}
}

func TestOrganizeMergeNormalizeClean(t *testing.T) {
	srv, st, _ := newFeatureWeb(t)
	seed(t, st, "admin", "a", "BEGIN:VCARD\r\nUID:a\r\nFN:张三\r\nTEL:138 0000 1001\r\nEND:VCARD\r\n")
	seed(t, st, "admin", "b", "BEGIN:VCARD\r\nUID:b\r\nFN:张三\r\nTEL:+8613800001001\r\nEMAIL:zs@example.com\r\nEND:VCARD\r\n")
	seed(t, st, "admin", "bad", "BEGIN:VCARD\r\nUID:bad\r\nEND:VCARD\r\n")
	status, body := webDo(t, srv, "admin", "secret", http.MethodGet, "/organize", nil)
	if status != 200 || !strings.Contains(body, "重复联系人") || !strings.Contains(body, "相同电话") {
		t.Fatalf("整理页应检出重复组：%d", status)
	}
	webDo(t, srv, "admin", "secret", http.MethodPost, "/organize/merge",
		url.Values{"keep": {"a"}, "uid": {"a", "b"}})
	contacts, _ := st.List("admin")
	found := map[string]bool{}
	for _, c := range contacts {
		found[c.UID] = true
		if c.UID == "a" && !strings.Contains(string(c.Data), "zs@example.com") {
			t.Fatal("合并后保留份应包含对方邮箱")
		}
	}
	if !found["a"] || found["b"] {
		t.Fatalf("合并后应保留 a、去掉 b，得到 %v", found)
	}
	if trash, _ := st.ListTrash("admin"); len(trash) != 1 {
		t.Fatal("被合并的应进回收站")
	}
	if snaps, _ := st.ListSnapshots("admin"); len(snaps) == 0 {
		t.Fatal("合并前应自动快照")
	}
	webDo(t, srv, "admin", "secret", http.MethodPost, "/organize/normalize", url.Values{})
	c, _ := st.Get("admin", "a")
	if !strings.Contains(string(c.Data), "+8613800001001") {
		t.Fatalf("号码应规范化为 +86 格式：%s", c.Data)
	}
	webDo(t, srv, "admin", "secret", http.MethodPost, "/organize/clean-invalid", url.Values{})
	if _, err := st.Get("admin", "bad"); err == nil {
		t.Fatal("无效联系人应被清理进回收站")
	}
}

func TestBulkTagFavoritePinyinBirthday(t *testing.T) {
	srv, st, _ := newFeatureWeb(t)
	bday := time.Now().AddDate(0, 0, 5)
	seed(t, st, "admin", "zs", "BEGIN:VCARD\r\nUID:zs\r\nFN:张三\r\nTEL:13800001001\r\nBDAY:"+bday.Format("20060102")+"\r\nEND:VCARD\r\n")
	seed(t, st, "admin", "ls", "BEGIN:VCARD\r\nUID:ls\r\nFN:李四\r\nTEL:13900002002\r\nEND:VCARD\r\n")
	// 批量打标签
	webDo(t, srv, "admin", "secret", http.MethodPost, "/bulk",
		url.Values{"action": {"tag"}, "tag": {"家人"}, "uid": {"zs", "ls"}})
	c, _ := st.Get("admin", "zs")
	if !strings.Contains(string(c.Data), "CATEGORIES:家人") {
		t.Fatalf("标签应写入 vCard：%s", c.Data)
	}
	// 收藏星标
	webDo(t, srv, "admin", "secret", http.MethodPost, "/contact/favorite", url.Values{"uid": {"zs"}})
	c, _ = st.Get("admin", "zs")
	if !strings.Contains(string(c.Data), "X-FAVORITE:1") {
		t.Fatal("收藏应写入 X-FAVORITE")
	}
	// 首页含拼音搜索串、标签、生日提醒
	_, body := webDo(t, srv, "admin", "secret", http.MethodGet, "/", nil)
	if !strings.Contains(body, "zs") || !strings.Contains(body, "未来 30 天生日") || !strings.Contains(body, "家人") {
		t.Fatal("首页应含拼音首字母、生日提醒与标签筛选")
	}
	// 批量选择：全选/反选/取消选择常驻可见（不勾选时也能用）
	for _, want := range []string{`id="pickAll"`, "全选", "反选", "取消选择", "function selectAll", "function invertPick", "function visiblePicks"} {
		if !strings.Contains(body, want) {
			t.Fatalf("首页应含批量选择控件 %q", want)
		}
	}
	// 批量导出所选
	_, body = webDo(t, srv, "admin", "secret", http.MethodPost, "/bulk",
		url.Values{"action": {"export"}, "uid": {"zs"}})
	if !strings.Contains(body, "张三") || strings.Contains(body, "李四") {
		t.Fatal("批量导出应只含所选联系人")
	}
	// 批量删除进回收站
	webDo(t, srv, "admin", "secret", http.MethodPost, "/bulk",
		url.Values{"action": {"delete"}, "uid": {"ls"}})
	if trash, _ := st.ListTrash("admin"); len(trash) != 1 {
		t.Fatal("批量删除应进回收站")
	}
}

func TestDevicePasswordWebAndSharedWeb(t *testing.T) {
	srv, st, au := newFeatureWeb(t)
	// 生成设备密码，页面显示一次
	_, body := webDo(t, srv, "admin", "secret", http.MethodPost, "/devices/create",
		url.Values{"device_name": {"iPhone 15"}})
	if !strings.Contains(body, "iPhone 15") || !strings.Contains(body, "设备密码") {
		t.Fatal("同步页应显示生成的设备密码")
	}
	if devices := au.ListDevices("admin"); len(devices) != 2 {
		t.Fatalf("应有主密码+设备密码，得到 %+v", devices)
	}
	webDo(t, srv, "admin", "secret", http.MethodPost, "/devices/revoke",
		url.Values{"device_name": {"iPhone 15"}})
	if devices := au.ListDevices("admin"); len(devices) != 1 {
		t.Fatal("吊销后应只剩主密码")
	}
	// 共享：管理员开启并给 mama 只读
	if err := au.CreateUser("mama", "mama-secret"); err != nil {
		t.Fatal(err)
	}
	webDo(t, srv, "admin", "secret", http.MethodPost, "/shared/config",
		url.Values{"enabled": {"on"}, "perm_mama": {"read"}})
	webDo(t, srv, "admin", "secret", http.MethodPost, "/shared/save",
		url.Values{"fn": {"物业前台"}, "tel": {"01088886666"}})
	if contacts, _ := st.List(store.SharedUser); len(contacts) != 1 {
		t.Fatal("共享联系人应存入共享通讯录")
	}
	// mama 只读：能看不能加
	_, body = webDo(t, srv, "mama", "mama-secret", http.MethodGet, "/shared", nil)
	if !strings.Contains(body, "物业前台") || !strings.Contains(body, "只读") {
		t.Fatal("只读成员应能查看共享联系人")
	}
	webDo(t, srv, "mama", "mama-secret", http.MethodPost, "/shared/save",
		url.Values{"fn": {"快递"}, "tel": {"123"}})
	if contacts, _ := st.List(store.SharedUser); len(contacts) != 1 {
		t.Fatal("只读成员不应能添加共享联系人")
	}
	// mama 不能改共享设置（非管理员 403）
	status, _ := webDo(t, srv, "mama", "mama-secret", http.MethodPost, "/shared/config",
		url.Values{"enabled": {"on"}})
	if status != http.StatusForbidden {
		t.Fatalf("普通用户改共享设置应 403，得到 %d", status)
	}
}
