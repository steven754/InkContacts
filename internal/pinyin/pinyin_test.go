package pinyin

import "testing"

func TestInitials(t *testing.T) {
	cases := map[string]string{
		"张三":    "zs",
		"李小红":   "lxh",
		"王小明":   "wxm",
		"刘德华":   "ldh",
		"欧阳娜娜":  "oynn",
		"Tom 张": "tomz",
		"韩素希":   "hsx",
		"李知恩":   "lze",
	}
	for in, want := range cases {
		if got := Initials(in); got != want {
			t.Errorf("Initials(%q)=%q，应为 %q", in, got, want)
		}
	}
}
