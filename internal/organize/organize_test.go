package organize

import (
	"testing"

	"github.com/steven754/InkContacts/internal/vcard"
)

func TestNormalizeTel(t *testing.T) {
	cases := map[string]string{
		"138 0000 1001":   "+8613800001001",
		"138-0000-1001":   "+8613800001001",
		"+86 13800001001": "+8613800001001",
		"008613800001001": "+8613800001001",
		"8613800001001":   "+8613800001001",
		"(010) 8888-6666": "01088886666",
		"+1 415 555 0100": "+14155550100",
		"+8613800001001":  "+8613800001001",
	}
	for in, want := range cases {
		if got := NormalizeTel(in); got != want {
			t.Errorf("NormalizeTel(%q)=%q，应为 %q", in, got, want)
		}
	}
}

func item(uid, fn string, tels, emails []string) Item {
	return Item{UID: uid, Card: vcard.Card{UID: uid, FN: fn, Tels: tels, Emails: emails}}
}

func TestFindDuplicatesAndMerge(t *testing.T) {
	items := []Item{
		item("a", "张三", []string{"13800001001"}, []string{"zs@example.com"}),
		item("b", "张三", []string{"+86 138-0000-1001", "13900002002"}, nil),
		item("c", "李四", []string{"13700003003"}, []string{"ZS@example.com"}),
		item("d", "王五", []string{"13600004004"}, nil),
		item("e", "王五", []string{"13500004004"}, nil), // 同名+后7位相同
	}
	groups := FindDuplicates(items)
	if len(groups) != 2 {
		t.Fatalf("应有 2 组重复，得到 %d 组：%+v", len(groups), groups)
	}
	var big *DuplicateGroup
	for i := range groups {
		if len(groups[i].Items) == 3 {
			big = &groups[i]
		}
	}
	if big == nil {
		t.Fatal("张三/李四应因电话+邮箱聚成一组 3 人")
	}
	f, merged := MergeFields(big.Items, "a")
	if len(merged) != 2 {
		t.Fatalf("应合并掉 2 个，得到 %v", merged)
	}
	if len(f.Tels) != 3 { // 138...1001 去重后 + 139... + 137...
		t.Fatalf("合并后电话应为 3 个，得到 %v", f.Tels)
	}
	if len(f.Emails) != 1 {
		t.Fatalf("合并后邮箱应去重为 1 个，得到 %v", f.Emails)
	}
}

func TestIsInvalid(t *testing.T) {
	if !IsInvalid(vcard.Card{}) {
		t.Fatal("空卡应为无效")
	}
	if IsInvalid(vcard.Card{FN: "张三"}) || IsInvalid(vcard.Card{Tels: []string{"123"}}) {
		t.Fatal("有姓名或电话不应为无效")
	}
}
