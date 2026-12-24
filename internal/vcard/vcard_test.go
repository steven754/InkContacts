package vcard

import "testing"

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
