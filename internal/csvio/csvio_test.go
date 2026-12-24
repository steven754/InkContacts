package csvio

import (
	"bytes"
	"strings"
	"testing"

	"github.com/steven754/InkContacts/internal/vcard"
)

func TestParseChineseHeaders(t *testing.T) {
	data := "\xef\xbb\xbf姓名,昵称,手机,电话2,邮箱,公司,职位,地址,生日,标签,备注\n" +
		"张三,三哥,13800000001,010-12345678,zs@example.com,墨联科技,工程师,北京市海淀区中关村大街1号,1990/1/2,家人；同事,老同学\n" +
		",无名,13900000002,,,,,,,,\n"
	fields, err := Parse([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(fields) != 1 {
		t.Fatalf("应解析 1 位（无姓名行跳过），实际 %d", len(fields))
	}
	f := fields[0]
	if f.FN != "张三" || f.Nickname != "三哥" || len(f.Tels) != 2 || f.Tels[1] != "010-12345678" {
		t.Fatalf("字段不对: %+v", f)
	}
	if f.Org != "墨联科技" || f.Title != "工程师" || f.Address != "北京市海淀区中关村大街1号" {
		t.Fatalf("公司/职位/地址不对: %+v", f)
	}
	if f.Bday != "1990-01-02" || len(f.Categories) != 2 || f.Note != "老同学" {
		t.Fatalf("生日/标签/备注不对: %+v", f)
	}
}

func TestParseEnglishHeaders(t *testing.T) {
	data := "Name,Mobile,Email,Company,Address,Birthday\nLi Si,13700000003,ls@example.com,Acme,Shanghai,19850506\n"
	fields, err := Parse([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(fields) != 1 || fields[0].FN != "Li Si" || fields[0].Bday != "1985-05-06" {
		t.Fatalf("英文表头解析不对: %+v", fields)
	}
}

func TestParseNoNameColumn(t *testing.T) {
	if _, err := Parse([]byte("电话,邮箱\n138,x@y.z\n")); err == nil {
		t.Fatal("无姓名列应报错")
	}
}

func TestWriteRoundTrip(t *testing.T) {
	cards := []vcard.Card{{
		FN: "王五", Nickname: "五哥", Tels: []string{"13600000004", "021-87654321"},
		Emails: []string{"ww@example.com"}, Org: "飞牛", Title: "产品经理",
		Address: "深圳市南山区科技园", Bday: "1992-12-24",
		Categories: []string{"朋友"}, Note: "备注,带逗号",
	}}
	var buf bytes.Buffer
	if err := Write(&buf, cards); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(buf.Bytes(), []byte("\xef\xbb\xbf")) {
		t.Fatal("导出应带 BOM 防 Excel 乱码")
	}
	fields, err := Parse(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(fields) != 1 {
		t.Fatalf("往返应 1 位，实际 %d", len(fields))
	}
	f := fields[0]
	if f.FN != "王五" || f.Nickname != "五哥" || len(f.Tels) != 2 || f.Address != "深圳市南山区科技园" ||
		f.Bday != "1992-12-24" || f.Note != "备注,带逗号" || !strings.Contains(f.Org, "飞牛") {
		t.Fatalf("往返字段丢失: %+v", f)
	}
}
