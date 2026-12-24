package vcard

import (
	"strings"
	"testing"
)

func TestParseMulti(t *testing.T) {
	data := "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:u1\r\nFN:张三\r\n" +
		"TEL;TYPE=CELL:13800000000\r\nTEL:010-12345678\r\nEMAIL:zhangsan@example.com\r\nEND:VCARD\r\n" +
		"BEGIN:VCARD\nVERSION:4.0\nUID:u2\nFN:李四\nitem1.EMAIL:lisi@example.com\nEND:VCARD\n"
	cards := Parse(data)
	if len(cards) != 2 {
		t.Fatalf("cards = %d", len(cards))
	}
	if cards[0].UID != "u1" || cards[0].FN != "张三" || len(cards[0].Tels) != 2 ||
		len(cards[0].Emails) != 1 || cards[0].Emails[0] != "zhangsan@example.com" {
		t.Fatalf("card0 mismatch: %+v", cards[0])
	}
	if cards[1].FN != "李四" || len(cards[1].Emails) != 1 {
		t.Fatalf("card1 mismatch: %+v", cards[1])
	}
	if cards[0].Raw == "" {
		t.Fatal("raw should be preserved")
	}
}

func TestParseGroupCard(t *testing.T) {
	cards := Parse("BEGIN:VCARD\r\nUID:g1\r\nFN:家人\r\nX-ADDRESSBOOKSERVER-KIND:group\r\nEND:VCARD\r\n" +
		"BEGIN:VCARD\r\nUID:u1\r\nFN:张三\r\nKIND:individual\r\nEND:VCARD\r\n")
	if len(cards) != 2 || !cards[0].Group || cards[1].Group {
		t.Fatalf("分组卡识别错误: %+v", cards)
	}
}

func TestNicknameAddressTitlePhotoRoundTrip(t *testing.T) {
	photo := "data:image/jpeg;base64," + strings.Repeat("QUJD", 40) // 足够长触发折行
	raw := New("u1", Fields{
		FN: "张三", Nickname: "三哥", Org: "墨联", Title: "工程师",
		Address: "北京市海淀区中关村大街1号", Photo: photo, PhotoSet: true,
		Categories: []string{"家人", "同事"}, Favorite: true,
	})
	cards := Parse(raw)
	if len(cards) != 1 {
		t.Fatal("应解析 1 张")
	}
	c := cards[0]
	if c.Nickname != "三哥" || c.Title != "工程师" || c.Address != "北京市海淀区中关村大街1号" {
		t.Fatalf("昵称/职位/地址丢失: %+v", c)
	}
	if c.Photo != photo {
		t.Fatalf("头像往返不一致: %q vs %q", c.Photo, photo)
	}
	if len(c.Categories) != 2 || !c.Favorite {
		t.Fatalf("标签/收藏解析不对: %+v", c)
	}
	// 编辑其他字段时头像保留
	updated := Update(raw, "u1", Fields{FN: "张三", Nickname: "三哥", Note: "新备注"})
	if got := Parse(updated)[0]; got.Photo != photo || got.Note != "新备注" {
		t.Fatalf("编辑应保留头像: %+v", got)
	}
	// PhotoSet 且为空 = 删除头像
	removed := Update(raw, "u1", Fields{FN: "张三", PhotoSet: true})
	if got := Parse(removed)[0]; got.Photo != "" {
		t.Fatalf("应删除头像: %q", got.Photo)
	}
	// iPhone 风格 ADR 多分量与 PHOTO data URI（4.0）
	iphone := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:u2\r\nFN:李四\r\n" +
		"ADR;TYPE=HOME:;;南京路100号;上海市;;200000;中国\r\n" +
		"PHOTO:data:image/png;base64,iVBORw0KGgo=\r\nEND:VCARD\r\n"
	c2 := Parse(iphone)[0]
	if c2.Address != "南京路100号 上海市 200000 中国" {
		t.Fatalf("ADR 分量拼接不对: %q", c2.Address)
	}
	if c2.Photo != "data:image/png;base64,iVBORw0KGgo=" {
		t.Fatalf("4.0 头像解析不对: %q", c2.Photo)
	}
}
