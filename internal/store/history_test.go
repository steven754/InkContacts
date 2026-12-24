package store

import "testing"

func TestHistoryRecordAndList(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	vcf := []byte("BEGIN:VCARD\r\nUID:c1\r\nFN:张三\r\nEND:VCARD\r\n")
	if _, err := s.PutWithSource("admin", "c1", vcf, "web"); err != nil {
		t.Fatal(err)
	}
	vcf2 := []byte("BEGIN:VCARD\r\nUID:c1\r\nFN:张三丰\r\nEND:VCARD\r\n")
	if _, err := s.PutWithSource("admin", "c1", vcf2, "carddav"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteWithSource("admin", "c1", "web"); err != nil {
		t.Fatal(err)
	}
	hist, err := s.ListHistory("admin", "c1")
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 3 {
		t.Fatalf("应有 3 条历史，实际 %d: %+v", len(hist), hist)
	}
	// 最新在前：delete / update(carddav) / create(web)
	if hist[0].Op != "delete" || hist[0].Name != "张三丰" {
		t.Fatalf("删除记录不对: %+v", hist[0])
	}
	if hist[1].Op != "update" || hist[1].Source != "carddav" {
		t.Fatalf("修改记录不对: %+v", hist[1])
	}
	if hist[2].Op != "create" || hist[2].Source != "web" || hist[2].Name != "张三" {
		t.Fatalf("新建记录不对: %+v", hist[2])
	}
	// 用户隔离
	other, _ := s.ListHistory("mama", "c1")
	if len(other) != 0 {
		t.Fatalf("其他用户不应看到历史: %+v", other)
	}
	// 导入来源
	if _, err := s.PutWithSource("admin", "c2", vcf, "import"); err != nil {
		t.Fatal(err)
	}
	h2, _ := s.ListHistory("admin", "c2")
	if len(h2) != 1 || h2[0].Op != "import" {
		t.Fatalf("导入记录不对: %+v", h2)
	}
	// 回收站恢复也记录
	items, _ := s.ListTrash("admin")
	if len(items) != 1 {
		t.Fatalf("回收站应有 1 条，实际 %d", len(items))
	}
	if err := s.RestoreTrash("admin", items[0].ID); err != nil {
		t.Fatal(err)
	}
	hist, _ = s.ListHistory("admin", "c1")
	if len(hist) != 4 || hist[0].Op != "restore" {
		t.Fatalf("恢复记录不对: %+v", hist)
	}
}
