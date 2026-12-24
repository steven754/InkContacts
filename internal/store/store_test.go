package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const sampleVCF = "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:u1\r\nFN:张三\r\nTEL:13800000000\r\nEND:VCARD\r\n"

func TestPutGetListDeleteTrash(t *testing.T) {
	root := t.TempDir()
	s, err := New(root)
	if err != nil {
		t.Fatal(err)
	}

	c, err := s.Put("alice", "u1", []byte(sampleVCF))
	if err != nil {
		t.Fatal(err)
	}
	if c.ETag != ETagOf([]byte(sampleVCF)) || c.ETag == "" {
		t.Fatalf("unexpected etag %q", c.ETag)
	}

	got, err := s.Get("alice", "u1")
	if err != nil || string(got.Data) != sampleVCF {
		t.Fatalf("get mismatch: %v %q", err, got.Data)
	}

	// 多用户隔离：bob 看不到 alice 的联系人。
	if _, err := s.Get("bob", "u1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for other user, got %v", err)
	}

	if _, err := s.Put("alice", "u2", []byte(sampleVCF)); err != nil {
		t.Fatal(err)
	}
	list, err := s.List("alice")
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %d, err = %v", len(list), err)
	}

	// 覆盖更新后 ETag 变化。
	updated := []byte("BEGIN:VCARD\r\nVERSION:3.0\r\nUID:u1\r\nFN:张三丰\r\nEND:VCARD\r\n")
	c2, err := s.Put("alice", "u1", updated)
	if err != nil || c2.ETag == c.ETag {
		t.Fatalf("etag should change after update: %v", err)
	}

	// 删除进回收站，不真删。
	if err := s.Delete("alice", "u1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("alice", "u1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted contact still readable: %v", err)
	}
	trash, err := os.ReadDir(filepath.Join(root, "alice", "trash"))
	if err != nil || len(trash) != 1 {
		t.Fatalf("trash entries = %v, err = %v", trash, err)
	}
	if err := s.Delete("alice", "u1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("double delete should be ErrNotFound, got %v", err)
	}
}

func TestCTagChanges(t *testing.T) {
	s, _ := New(t.TempDir())
	before, _ := s.CTag("alice")
	if _, err := s.Put("alice", "u1", []byte(sampleVCF)); err != nil {
		t.Fatal(err)
	}
	after, _ := s.CTag("alice")
	if before == after {
		t.Fatal("ctag should change after put")
	}
}

func TestRenameUserMigratesData(t *testing.T) {
	st, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put("admin", "c1", []byte("BEGIN:VCARD\r\nUID:c1\r\nFN:Test\r\nEND:VCARD\r\n")); err != nil {
		t.Fatal(err)
	}
	if err := st.Delete("admin", "c1"); err != nil { // 进回收站
		t.Fatal(err)
	}
	if _, err := st.Put("admin", "c2", []byte("BEGIN:VCARD\r\nUID:c2\r\nFN:Two\r\nEND:VCARD\r\n")); err != nil {
		t.Fatal(err)
	}
	if err := st.RenameUser("admin", "mary"); err != nil {
		t.Fatal(err)
	}
	contacts, err := st.List("mary")
	if err != nil || len(contacts) != 1 || contacts[0].UID != "c2" {
		t.Fatalf("改名后联系人应迁移，得到 %+v %v", contacts, err)
	}
	if old, _ := st.List("admin"); len(old) != 0 {
		t.Fatal("旧目录不应再有联系人")
	}
	// 目标已存在拒绝覆盖
	if err := st.RenameUser("mary", "mary"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put("other", "c3", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := st.RenameUser("mary", "other"); err == nil {
		t.Fatal("目标目录已存在应拒绝")
	}
}
