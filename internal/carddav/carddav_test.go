package carddav

import (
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

const testVCF = "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:test-1\r\nFN:张三\r\nTEL:13800000000\r\nEND:VCARD\r\n"

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	dir := t.TempDir()
	users := `{"users":[{"id":"admin","devices":[{"name":"test","password_sha256":"` +
		auth.HashPassword("secret") + `"}]}]}`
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
	mux.HandleFunc("/.well-known/carddav", dav.WellKnown)
	mux.Handle("/dav/", dav)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func do(t *testing.T, srv *httptest.Server, method, path, body string, headers map[string]string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("admin", "secret")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(data)
}

func TestCardDAVFlow(t *testing.T) {
	srv := newTestServer(t)

	// 未认证 401。
	req, _ := http.NewRequest("PROPFIND", srv.URL+"/dav/", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated = %d, want 401", resp.StatusCode)
	}

	// 服务发现：PROPFIND /dav/ 给出 principal。
	code, _, body := do(t, srv, "PROPFIND", "/dav/", "", nil)
	if code != http.StatusMultiStatus || !strings.Contains(body, "current-user-principal") ||
		!strings.Contains(body, "/dav/principals/admin/") {
		t.Fatalf("root PROPFIND: %d %s", code, body)
	}

	// principal 给出 addressbook-home-set。
	code, _, body = do(t, srv, "PROPFIND", "/dav/principals/admin/", "", nil)
	if code != http.StatusMultiStatus || !strings.Contains(body, "addressbook-home-set") {
		t.Fatalf("principal PROPFIND: %d %s", code, body)
	}

	// OPTIONS 声明 DAV 能力。
	_, header, _ := do(t, srv, http.MethodOptions, "/dav/addressbooks/admin/default/", "", nil)
	if !strings.Contains(header.Get("DAV"), "addressbook") {
		t.Fatalf("DAV header = %q", header.Get("DAV"))
	}

	// PUT 新建联系人。
	contactPath := "/dav/addressbooks/admin/default/test-1.vcf"
	code, header, _ = do(t, srv, http.MethodPut, contactPath, testVCF,
		map[string]string{"If-None-Match": "*", "Content-Type": "text/vcard"})
	if code != http.StatusCreated || header.Get("ETag") == "" {
		t.Fatalf("PUT create: %d etag=%q", code, header.Get("ETag"))
	}
	etag := header.Get("ETag")

	// If-None-Match: * 重复创建应 412。
	code, _, _ = do(t, srv, http.MethodPut, contactPath, testVCF,
		map[string]string{"If-None-Match": "*"})
	if code != http.StatusPreconditionFailed {
		t.Fatalf("PUT duplicate = %d, want 412", code)
	}

	// If-Match 不匹配应 412，匹配则更新成功。
	code, _, _ = do(t, srv, http.MethodPut, contactPath, testVCF,
		map[string]string{"If-Match": `"stale"`})
	if code != http.StatusPreconditionFailed {
		t.Fatalf("PUT stale If-Match = %d, want 412", code)
	}
	code, _, _ = do(t, srv, http.MethodPut, contactPath, testVCF,
		map[string]string{"If-Match": etag})
	if code != http.StatusNoContent {
		t.Fatalf("PUT update = %d, want 204", code)
	}

	// GET 取回内容。
	code, header, body = do(t, srv, http.MethodGet, contactPath, "", nil)
	if code != http.StatusOK || body != testVCF || header.Get("ETag") != etag {
		t.Fatalf("GET: %d etag=%q body=%q", code, header.Get("ETag"), body)
	}

	// REPORT addressbook-query 返回 href+etag+address-data。
	report := `<?xml version="1.0"?><C:addressbook-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:prop><D:getetag/><C:address-data/></D:prop></C:addressbook-query>`
	code, _, body = do(t, srv, "REPORT", "/dav/addressbooks/admin/default/", report,
		map[string]string{"Depth": "1", "Content-Type": "application/xml"})
	if code != http.StatusMultiStatus || !strings.Contains(body, "test-1.vcf") ||
		!strings.Contains(body, "张三") {
		t.Fatalf("REPORT query: %d %s", code, body)
	}

	// REPORT sync-collection 返回 sync-token。
	syncReport := `<?xml version="1.0"?><D:sync-collection xmlns:D="DAV:"><D:sync-token/><D:prop><D:getetag/></D:prop></D:sync-collection>`
	code, _, body = do(t, srv, "REPORT", "/dav/addressbooks/admin/default/", syncReport,
		map[string]string{"Depth": "1"})
	if code != http.StatusMultiStatus || !strings.Contains(body, "sync-token") {
		t.Fatalf("REPORT sync: %d %s", code, body)
	}

	// 集合 PROPFIND 带 getctag。
	code, _, body = do(t, srv, "PROPFIND", "/dav/addressbooks/admin/default/", "",
		map[string]string{"Depth": "0"})
	if code != http.StatusMultiStatus || !strings.Contains(body, "getctag") {
		t.Fatalf("collection PROPFIND: %d %s", code, body)
	}

	// DELETE 后 GET 404。
	code, _, _ = do(t, srv, http.MethodDelete, contactPath, "", nil)
	if code != http.StatusNoContent {
		t.Fatalf("DELETE = %d", code)
	}
	code, _, _ = do(t, srv, http.MethodGet, contactPath, "", nil)
	if code != http.StatusNotFound {
		t.Fatalf("GET after delete = %d, want 404", code)
	}
}
