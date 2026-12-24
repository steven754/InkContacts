package carddav

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steven754/InkContacts/internal/auth"
	"github.com/steven754/InkContacts/internal/store"
)

func newFeatureServer(t *testing.T) (*httptest.Server, *Handler, *store.Store, *auth.Authenticator) {
	t.Helper()
	dir := t.TempDir()
	users := `{"users":[` +
		`{"id":"admin","primary":true,"devices":[{"name":"initial","password_sha256":"` + auth.HashPassword("secret") + `"}]},` +
		`{"id":"mama","devices":[{"name":"initial","password_sha256":"` + auth.HashPassword("mama-secret") + `"}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "users.json"), []byte(users), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	au, err := auth.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	dav := &Handler{Store: st, Auth: au}
	mux := http.NewServeMux()
	mux.Handle("/dav/", dav)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, dav, st, au
}

func doAs(t *testing.T, srv *httptest.Server, user, pass, method, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(user, pass)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}

func card(uid, fn string) string {
	return "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:" + uid + "\r\nFN:" + fn + "\r\nEND:VCARD\r\n"
}

const syncReport = `<?xml version="1.0"?><D:sync-collection xmlns:D="DAV:"><D:sync-token>%s</D:sync-token><D:sync-level>1</D:sync-level><D:prop><D:getetag/></D:prop></D:sync-collection>`

func extractToken(body string) string {
	m := syncTokenRe.FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	return m[1]
}

func TestIncrementalSyncCollection(t *testing.T) {
	srv, _, _, _ := newFeatureServer(t)
	base := "/dav/addressbooks/admin/default/"
	doAs(t, srv, "admin", "secret", http.MethodPut, base+"c1.vcf", card("c1", "张三"))
	doAs(t, srv, "admin", "secret", http.MethodPut, base+"c2.vcf", card("c2", "李四"))

	// 首次 sync-collection（空令牌）全量并拿到令牌
	status, body := doAs(t, srv, "admin", "secret", "REPORT", base, fmt.Sprintf(syncReport, ""))
	if status != 207 || !strings.Contains(body, "c1.vcf") || !strings.Contains(body, "c2.vcf") {
		t.Fatalf("首次应全量返回：%d %s", status, body)
	}
	token := extractToken(body)
	if token == "" {
		t.Fatal("应返回 sync-token")
	}
	// 无变更增量：空结果
	_, body = doAs(t, srv, "admin", "secret", "REPORT", base, fmt.Sprintf(syncReport, token))
	if strings.Contains(body, "c1.vcf") {
		t.Fatalf("无变更增量不应返回联系人：%s", body)
	}
	// 修改 c1、删除 c2、新增 c3 后增量只含这三项，c2 为 404 墓碑
	doAs(t, srv, "admin", "secret", http.MethodPut, base+"c1.vcf", card("c1", "张三丰"))
	doAs(t, srv, "admin", "secret", http.MethodDelete, base+"c2.vcf", "")
	doAs(t, srv, "admin", "secret", http.MethodPut, base+"c3.vcf", card("c3", "王五"))
	_, body = doAs(t, srv, "admin", "secret", "REPORT", base, fmt.Sprintf(syncReport, token))
	if !strings.Contains(body, "c1.vcf") || !strings.Contains(body, "c3.vcf") {
		t.Fatalf("增量应含变更 c1 与新增 c3：%s", body)
	}
	if !strings.Contains(body, "c2.vcf") || !strings.Contains(body, "404 Not Found") {
		t.Fatalf("增量应含 c2 删除墓碑：%s", body)
	}
}

func TestBulkDeleteProtection(t *testing.T) {
	srv, dav, st, _ := newFeatureServer(t)
	dav.DeleteLimit = 3 // 测试用小阈值
	base := "/dav/addressbooks/admin/default/"
	for i := 1; i <= 6; i++ {
		uid := fmt.Sprintf("c%d", i)
		doAs(t, srv, "admin", "secret", http.MethodPut, base+uid+".vcf", card(uid, "联系人"))
	}
	for i := 1; i <= 3; i++ {
		status, _ := doAs(t, srv, "admin", "secret", http.MethodDelete, fmt.Sprintf("%sc%d.vcf", base, i), "")
		if status != http.StatusNoContent {
			t.Fatalf("前 3 个删除应放行，第 %d 个得到 %d", i, status)
		}
	}
	status, _ := doAs(t, srv, "admin", "secret", http.MethodDelete, base+"c4.vcf", "")
	if status != http.StatusForbidden {
		t.Fatalf("超过阈值应拦截 403，得到 %d", status)
	}
	if contacts, _ := st.List("admin"); len(contacts) != 3 {
		t.Fatalf("被拦截的联系人应保留，剩余 %d", len(contacts))
	}
	if trash, _ := st.ListTrash("admin"); len(trash) != 3 {
		t.Fatalf("已删的应在回收站可恢复，得到 %d", len(trash))
	}
	if _, ok := st.GetAlert("admin"); !ok {
		t.Fatal("拦截后应记录告警供首页展示")
	}
}

func TestSharedAddressbookCardDAV(t *testing.T) {
	srv, _, st, au := newFeatureServer(t)
	// 未开启：共享集合 403，home 不列出
	status, _ := doAs(t, srv, "mama", "mama-secret", "PROPFIND", "/dav/addressbooks/mama/shared/", "")
	if status != http.StatusForbidden {
		t.Fatalf("未开启共享应 403，得到 %d", status)
	}
	if err := au.SetSharedConfig(true, map[string]string{"mama": "read"}); err != nil {
		t.Fatal(err)
	}
	// 管理员往共享通讯录写联系人（经自己的 shared 集合）
	status, _ = doAs(t, srv, "admin", "secret", http.MethodPut,
		"/dav/addressbooks/admin/shared/family1.vcf", card("family1", "物业"))
	if status != http.StatusCreated {
		t.Fatalf("管理员写共享应 201，得到 %d", status)
	}
	// mama 只读：能读不能写不能删
	status, body := doAs(t, srv, "mama", "mama-secret", http.MethodGet,
		"/dav/addressbooks/mama/shared/family1.vcf", "")
	if status != http.StatusOK || !strings.Contains(body, "物业") {
		t.Fatalf("只读成员应能读共享联系人：%d %s", status, body)
	}
	status, _ = doAs(t, srv, "mama", "mama-secret", http.MethodPut,
		"/dav/addressbooks/mama/shared/x.vcf", card("x", "x"))
	if status != http.StatusForbidden {
		t.Fatalf("只读成员写应 403，得到 %d", status)
	}
	status, _ = doAs(t, srv, "mama", "mama-secret", http.MethodDelete,
		"/dav/addressbooks/mama/shared/family1.vcf", "")
	if status != http.StatusForbidden {
		t.Fatalf("只读成员删应 403，得到 %d", status)
	}
	// home 列出共享集合；个人通讯录不受影响
	_, body = doAs(t, srv, "mama", "mama-secret", "PROPFIND", "/dav/addressbooks/mama/", "")
	if !strings.Contains(body, "家庭共享通讯录") {
		t.Fatalf("home 应列出共享集合：%s", body)
	}
	if contacts, _ := st.List("mama"); len(contacts) != 0 {
		t.Fatal("共享联系人不应进入个人通讯录")
	}
	// 改为 edit 后可写
	_ = au.SetSharedConfig(true, map[string]string{"mama": "edit"})
	status, _ = doAs(t, srv, "mama", "mama-secret", http.MethodPut,
		"/dav/addressbooks/mama/shared/family2.vcf", card("family2", "快递"))
	if status != http.StatusCreated {
		t.Fatalf("可编辑成员写共享应 201，得到 %d", status)
	}
}
