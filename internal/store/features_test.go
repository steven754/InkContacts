package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func putCard(t *testing.T, s *Store, user, uid, fn string) {
	t.Helper()
	if _, err := s.Put(user, uid, []byte("BEGIN:VCARD\r\nUID:"+uid+"\r\nFN:"+fn+"\r\nEND:VCARD\r\n")); err != nil {
		t.Fatal(err)
	}
}

func TestTrashRestorePurgeCleanup(t *testing.T) {
	s, _ := New(t.TempDir())
	putCard(t, s, "admin", "c1", "张三")
	putCard(t, s, "admin", "c2", "李四")
	if err := s.Delete("admin", "c1"); err != nil {
		t.Fatal(err)
	}
	items, err := s.ListTrash("admin")
	if err != nil || len(items) != 1 || items[0].UID != "c1" {
		t.Fatalf("回收站应有 c1，得到 %+v err=%v", items, err)
	}
	// 恢复
	if err := s.RestoreTrash("admin", items[0].ID); err != nil {
		t.Fatal(err)
	}
	if contacts, _ := s.List("admin"); len(contacts) != 2 {
		t.Fatalf("恢复后应有 2 位联系人，得到 %d", len(contacts))
	}
	// 再删并彻底删除
	_ = s.Delete("admin", "c1")
	_ = s.Delete("admin", "c2")
	items, _ = s.ListTrash("admin")
	if len(items) != 2 {
		t.Fatalf("回收站应有 2 条，得到 %d", len(items))
	}
	if err := s.PurgeTrash("admin", items[0].ID); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.EmptyTrash("admin"); n != 1 {
		t.Fatalf("清空应删 1 条，得到 %d", n)
	}
	// 过期清理：造一条 40 天前的回收站文件
	putCard(t, s, "admin", "c3", "王五")
	_ = s.Delete("admin", "c3")
	items, _ = s.ListTrash("admin")
	old := items[0].DeletedAt.AddDate(0, 0, -40)
	oldName := "c3." + old.UTC().Format("20060102T150405.000000000Z") + ".vcf"
	dir := filepath.Join(s.root, "admin", "trash")
	if err := os.Rename(filepath.Join(dir, items[0].ID+".vcf"), filepath.Join(dir, oldName)); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CleanupTrash("admin", 30*24*time.Hour); n != 1 {
		t.Fatalf("过期清理应删 1 条，得到 %d", n)
	}
	// 路径穿越拒绝
	if err := s.PurgeTrash("admin", "../users"); err == nil {
		t.Fatal("回收站 id 路径穿越应拒绝")
	}
}

func TestSnapshotCreateRestoreDaily(t *testing.T) {
	s, _ := New(t.TempDir())
	putCard(t, s, "admin", "c1", "张三")
	snap, err := s.CreateSnapshot("admin", "手动", false)
	if err != nil || snap.Count != 1 {
		t.Fatalf("快照应含 1 位联系人：%+v %v", snap, err)
	}
	// 之后改动：删 c1、加 c2
	_ = s.Delete("admin", "c1")
	putCard(t, s, "admin", "c2", "李四")
	if err := s.RestoreSnapshot("admin", snap.ID); err != nil {
		t.Fatal(err)
	}
	contacts, _ := s.List("admin")
	if len(contacts) != 1 || contacts[0].UID != "c1" {
		t.Fatalf("恢复后应只有 c1，得到 %+v", contacts)
	}
	// 恢复前自动备份存在（含 c2 的状态）
	snaps, _ := s.ListSnapshots("admin")
	foundBackup := false
	for _, sn := range snaps {
		if sn.Label == "恢复前自动备份" && sn.Count == 1 {
			foundBackup = true
		}
	}
	if !foundBackup {
		t.Fatalf("应有恢复前自动备份，得到 %+v", snaps)
	}
	// 每日快照：首次新建，第二次不重复
	created, err := s.EnsureDailySnapshot("admin", 7)
	if err != nil || !created {
		t.Fatalf("每日快照应新建：%v %v", created, err)
	}
	created, _ = s.EnsureDailySnapshot("admin", 7)
	if created {
		t.Fatal("同一天不应重复建自动快照")
	}
	// 隔离：其他用户看不到
	if snaps, _ := s.ListSnapshots("mama"); len(snaps) != 0 {
		t.Fatal("快照应按用户隔离")
	}
}

func TestChangesSinceIncremental(t *testing.T) {
	s, _ := New(t.TempDir())
	putCard(t, s, "admin", "c1", "张三")
	putCard(t, s, "admin", "c2", "李四")
	seq := s.CurrentSeq("admin")
	if seq != 2 {
		t.Fatalf("seq 应为 2，得到 %d", seq)
	}
	putCard(t, s, "admin", "c1", "张三丰") // 修改
	_ = s.Delete("admin", "c2")         // 删除 -> 墓碑
	putCard(t, s, "admin", "c3", "王五")  // 新增
	changed, deleted, current, err := s.ChangesSince("admin", seq)
	if err != nil {
		t.Fatal(err)
	}
	if current != 5 {
		t.Fatalf("current 应为 5，得到 %d", current)
	}
	if len(changed) != 2 || len(deleted) != 1 || deleted[0] != "c2" {
		t.Fatalf("增量应为变更 c1/c3、删除 c2，得到 changed=%v deleted=%v", changed, deleted)
	}
	// 无变更时为空
	changed, deleted, _, _ = s.ChangesSince("admin", current)
	if len(changed) != 0 || len(deleted) != 0 {
		t.Fatal("最新 seq 之后不应有变更")
	}
	// 删后恢复：墓碑被 put 覆盖
	items, _ := s.ListTrash("admin")
	_ = s.RestoreTrash("admin", items[0].ID)
	changed, deleted, _, _ = s.ChangesSince("admin", seq)
	if len(deleted) != 0 {
		t.Fatalf("恢复后不应再报删除墓碑，deleted=%v changed=%v", deleted, changed)
	}
}

func TestAlertSetGetClear(t *testing.T) {
	s, _ := New(t.TempDir())
	if _, ok := s.GetAlert("admin"); ok {
		t.Fatal("初始不应有告警")
	}
	s.SetAlert("admin", "批量删除被拦截")
	a, ok := s.GetAlert("admin")
	if !ok || a.Message != "批量删除被拦截" {
		t.Fatalf("告警应可读回：%+v %v", a, ok)
	}
	s.ClearAlert("admin")
	if _, ok := s.GetAlert("admin"); ok {
		t.Fatal("清除后不应有告警")
	}
}
