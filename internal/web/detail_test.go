package web

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestDetailPhotoAndHistoryFlow(t *testing.T) {
	srv, st, _ := newFeatureWeb(t)

	// 造一张 400×200 PNG 头像（非方形，验证裁剪压缩）
	img := image.NewRGBA(image.Rect(0, 0, 400, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 400; x++ {
			img.Set(x, y, color.RGBA{R: 192, G: 57, B: 43, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}

	// multipart 新建联系人：昵称/地址/职位/头像
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("fn", "张三")
	_ = mw.WriteField("nickname", "三哥")
	_ = mw.WriteField("tel", "13800001001")
	_ = mw.WriteField("org", "墨联科技")
	_ = mw.WriteField("title", "工程师")
	_ = mw.WriteField("address", "北京市海淀区中关村大街1号")
	fw, _ := mw.CreateFormFile("photo", "avatar.png")
	_, _ = fw.Write(pngBuf.Bytes())
	_ = mw.Close()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/contact/save", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.SetBasicAuth("admin", "secret")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("保存应 303，实际 %d", resp.StatusCode)
	}
	contacts, _ := st.List("admin")
	if len(contacts) != 1 {
		t.Fatalf("应有 1 位联系人，实际 %d", len(contacts))
	}
	uid := contacts[0].UID
	raw := string(contacts[0].Data)
	for _, want := range []string{"NICKNAME:三哥", "TITLE:工程师", "ADR;TYPE=HOME:;;北京市海淀区中关村大街1号;;;;", "PHOTO;ENCODING=b;TYPE=JPEG:"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("vCard 缺 %q:\n%s", want, raw)
		}
	}

	// 首页显示昵称与头像 img
	status, html := webDo(t, srv, "admin", "secret", http.MethodGet, "/", nil)
	if status != 200 || !strings.Contains(html, "三哥") || !strings.Contains(html, "/contact/photo?uid="+uid) {
		t.Fatalf("首页应显示昵称与头像: %d", status)
	}

	// 头像端点返回 JPEG
	req, _ = http.NewRequest(http.MethodGet, srv.URL+"/contact/photo?uid="+uid, nil)
	req.SetBasicAuth("admin", "secret")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	photoData, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/jpeg" ||
		len(photoData) < 3 || photoData[0] != 0xFF || photoData[1] != 0xD8 {
		t.Fatalf("头像端点应返回 JPEG: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	decoded, _, err := image.Decode(bytes.NewReader(photoData))
	if err != nil || decoded.Bounds().Dx() != 256 || decoded.Bounds().Dy() != 256 {
		t.Fatalf("头像应裁剪压缩为 256×256: %v", err)
	}

	// 详情页：全部字段 + 修改历史
	status, html = webDo(t, srv, "admin", "secret", http.MethodGet, "/contact?uid="+uid, nil)
	if status != 200 {
		t.Fatalf("详情页应 200，实际 %d", status)
	}
	for _, want := range []string{"张三", "三哥", "工程师", "北京市海淀区中关村大街1号", "修改历史", "新建", "网页"} {
		if !strings.Contains(html, want) {
			t.Fatalf("详情页缺 %q", want)
		}
	}

	// 编辑保留头像
	status, _ = webDo(t, srv, "admin", "secret", http.MethodPost, "/contact/save", url.Values{
		"uid": {uid}, "fn": {"张三"}, "nickname": {"三哥"}, "note": {"改了备注"},
	})
	if status != http.StatusSeeOther {
		t.Fatalf("编辑应 303，实际 %d", status)
	}
	c, _ := st.Get("admin", uid)
	if !strings.Contains(string(c.Data), "PHOTO;ENCODING=b") {
		t.Fatal("编辑后头像应保留")
	}
	// 删除头像
	webDo(t, srv, "admin", "secret", http.MethodPost, "/contact/save", url.Values{
		"uid": {uid}, "fn": {"张三"}, "remove_photo": {"on"},
	})
	c, _ = st.Get("admin", uid)
	if strings.Contains(string(c.Data), "PHOTO") {
		t.Fatal("勾选删除头像后不应有 PHOTO")
	}
	status, _ = webDo(t, srv, "admin", "secret", http.MethodGet, "/contact/photo?uid="+uid, nil)
	if status != http.StatusNotFound {
		t.Fatalf("无头像时端点应 404，实际 %d", status)
	}
}

func TestCSVImportExportFlow(t *testing.T) {
	srv, st, _ := newFeatureWeb(t)
	csvData := "姓名,手机,邮箱,公司,地址\n李四,13700001002,ls@example.com,飞牛,上海市浦东新区\n王五,13600001003,ww@example.com,,深圳市南山区\n"
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "contacts.csv")
	_, _ = fw.Write([]byte(csvData))
	_ = mw.Close()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/import", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.SetBasicAuth("admin", "secret")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("CSV 导入应 303，实际 %d", resp.StatusCode)
	}
	contacts, _ := st.List("admin")
	if len(contacts) != 2 {
		t.Fatalf("CSV 应导入 2 位，实际 %d", len(contacts))
	}
	// 历史记录来源为导入
	hist, _ := st.ListHistory("admin", contacts[0].UID)
	if len(hist) != 1 || hist[0].Op != "import" {
		t.Fatalf("导入历史不对: %+v", hist)
	}
	// 导出 CSV 带 BOM 与表头
	status, out := webDo(t, srv, "admin", "secret", http.MethodGet, "/export?format=csv", nil)
	if status != 200 || !strings.HasPrefix(out, "\xef\xbb\xbf") ||
		!strings.Contains(out, "姓名,昵称,电话") || !strings.Contains(out, "李四") {
		t.Fatalf("CSV 导出不对: %d %q", status, out[:min(80, len(out))])
	}
}
