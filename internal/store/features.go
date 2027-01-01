package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// --- 变更日志（增量同步 sync-collection 的数据源） ---
//
// 每用户一份 journal.log，每行：seq \t uid \t put|delete \t etag。
// seq 单调递增，作为 sync-token 的载荷；删除行即墓碑。
// 日志只追加，Put/Delete 在持锁状态下写入，保证与文件状态一致。

func (s *Store) journalPath(user string) string {
	return filepath.Join(s.root, user, "journal.log")
}

type journalEntry struct {
	Seq  int64
	UID  string
	Op   string // put / delete
	ETag string
}

func (s *Store) readJournalLocked(user string) []journalEntry {
	data, err := os.ReadFile(s.journalPath(user))
	if err != nil {
		return nil
	}
	return parseJournal(data)
}

func parseJournal(data []byte) []journalEntry {
	var out []journalEntry
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.Split(line, "\t")
		if len(parts) < 3 {
			continue
		}
		seq, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil {
			continue
		}
		e := journalEntry{Seq: seq, UID: parts[1], Op: parts[2]}
		if len(parts) > 3 {
			e.ETag = parts[3]
		}
		out = append(out, e)
	}
	return out
}

func (s *Store) journalLocked(user, uid, op, etag string) {
	entries := s.readJournalLocked(user)
	var seq int64 = 1
	if n := len(entries); n > 0 {
		seq = entries[n-1].Seq + 1
	}
	f, err := os.OpenFile(s.journalPath(user), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		log.Printf("store: 写变更日志失败 user=%s: %v", user, err)
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%d\t%s\t%s\t%s\n", seq, uid, op, etag)
}

// CurrentSeq 返回用户当前变更序号（无日志为 0）。
func (s *Store) CurrentSeq(user string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.currentSeqLocked(user)
}

func (s *Store) currentSeqLocked(user string) int64 {
	entries := s.readJournalLocked(user)
	if len(entries) == 0 {
		return 0
	}
	return entries[len(entries)-1].Seq
}

// ChangesSince 返回 seq 之后发生变更的联系人（最新状态）与被删除的 UID（墓碑）。
// 同一 UID 多次变更只取最后一次结果。
func (s *Store) ChangesSince(user string, seq int64) (changed []Contact, deleted []string, current int64, err error) {
	if err := validate(user, ""); err != nil {
		return nil, nil, 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	latest := map[string]string{} // uid -> 最后操作
	var order []string
	for _, e := range s.readJournalLocked(user) {
		if e.Seq > current {
			current = e.Seq
		}
		if e.Seq <= seq {
			continue
		}
		if _, seen := latest[e.UID]; !seen {
			order = append(order, e.UID)
		}
		latest[e.UID] = e.Op
	}
	for _, uid := range order {
		c, err := s.readLocked(user, uid)
		if err == nil {
			changed = append(changed, c)
		} else if errors.Is(err, ErrNotFound) && latest[uid] == "delete" {
			deleted = append(deleted, uid)
		} else {
			return nil, nil, 0, fmt.Errorf("读取联系人 %s 失败：%w", uid, err)
		}
	}
	return changed, deleted, current, nil
}

// --- 回收站 ---

// TrashItem 是回收站中的一条已删联系人。
type TrashItem struct {
	ID        string // 回收站文件名（不含 .vcf），恢复/彻底删除时用
	UID       string
	DeletedAt time.Time
	Data      []byte
}

func (s *Store) ListTrash(user string) ([]TrashItem, error) {
	if err := validate(user, ""); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.trashDir(user))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []TrashItem
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".vcf") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".vcf")
		uid, deletedAt := parseTrashID(id)
		data, err := os.ReadFile(filepath.Join(s.trashDir(user), e.Name()))
		if err != nil {
			continue
		}
		if deletedAt.IsZero() {
			if info, err := e.Info(); err == nil {
				deletedAt = info.ModTime()
			}
		}
		out = append(out, TrashItem{ID: id, UID: uid, DeletedAt: deletedAt, Data: data})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DeletedAt.After(out[j].DeletedAt) })
	return out, nil
}

// parseTrashID 解析 "<uid>.<20060102T150405.000000000Z>" 形式的文件名。
func parseTrashID(id string) (string, time.Time) {
	// 时间戳含一个点（纳秒分隔），UID 本身也可能含点，从右找时间戳起点
	for i := len(id) - 1; i > 0; i-- {
		if id[i] != '.' {
			continue
		}
		if t, err := time.Parse("20060102T150405.000000000Z", id[i+1:]); err == nil {
			return id[:i], t
		}
	}
	return id, time.Time{}
}

func (s *Store) trashPath(user, id string) (string, error) {
	if err := validate(user, ""); err != nil {
		return "", err
	}
	if id == "" || id == "." || strings.Contains(id, "/") || strings.Contains(id, "..") {
		return "", fmt.Errorf("invalid trash id %q", id)
	}
	return filepath.Join(s.trashDir(user), id+".vcf"), nil
}

// RestoreTrash 把回收站条目恢复为联系人。若同 UID 联系人已存在则覆盖
// （恢复的是删除时刻的版本，用户在回收站页明确操作）。
func (s *Store) RestoreTrash(user, id string) error {
	src, err := s.trashPath(user, id)
	if err != nil {
		return err
	}
	uid, _ := parseTrashID(id)
	if err := validate(user, uid); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if err := os.MkdirAll(s.contactsDir(user), 0o755); err != nil {
		return err
	}
	if err := os.Rename(src, s.path(user, uid)); err != nil {
		return err
	}
	c, err := s.readLocked(user, uid)
	if err == nil {
		s.journalLocked(user, uid, "put", c.ETag)
		s.historyLocked(user, uid, "restore", "web", c.Data)
	}
	return nil
}

// PurgeTrash 彻底删除回收站条目。
func (s *Store) PurgeTrash(user, id string) error {
	p, err := s.trashPath(user, id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(p); errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	} else {
		return err
	}
}

// EmptyTrash 清空回收站，返回删除条数。
func (s *Store) EmptyTrash(user string) (int, error) {
	items, err := s.ListTrash(user)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, it := range items {
		if err := s.PurgeTrash(user, it.ID); err == nil {
			n++
		}
	}
	return n, nil
}

// CleanupTrash 删除超过 maxAge 的回收站条目，返回删除条数。
func (s *Store) CleanupTrash(user string, maxAge time.Duration) (int, error) {
	items, err := s.ListTrash(user)
	if err != nil {
		return 0, err
	}
	cutoff := time.Now().Add(-maxAge)
	n := 0
	for _, it := range items {
		if it.DeletedAt.Before(cutoff) {
			if err := s.PurgeTrash(user, it.ID); err == nil {
				n++
			}
		}
	}
	return n, nil
}

// UserDirs 列出存储根下全部用户目录名（定时任务遍历用）。
func (s *Store) UserDirs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}

// --- 数据快照 ---
//
// <root>/<user>/snapshots/<id>/contacts/<uid>.vcf + meta.json
// id 为时间戳；自动快照 label="auto"，手动快照 label 为用户填写或 "手动快照"。

type Snapshot struct {
	ID      string    `json:"id"`
	Label   string    `json:"label"`
	Auto    bool      `json:"auto"`
	Count   int       `json:"count"`
	Created time.Time `json:"created"`
}

func (s *Store) snapshotsDir(user string) string {
	return filepath.Join(s.root, user, "snapshots")
}

// CreateSnapshot 把当前全部联系人复制为一份快照。
func (s *Store) CreateSnapshot(user, label string, auto bool) (Snapshot, error) {
	if err := validate(user, ""); err != nil {
		return Snapshot{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.createSnapshotLocked(user, label, auto)
}

// 文件清单只保存在快照内部，避免列表接口返回整本通讯录的 UID。
type snapshotManifest struct {
	Snapshot
	Files map[string]string `json:"files"`
}

// 备份和恢复使用同一个严格复制过程，任何一张卡片不可读都中止。
func copyCards(src, dst string) (map[string]string, error) {
	entries, err := os.ReadDir(src)
	if err != nil {
		return nil, err
	}
	if err := os.Mkdir(dst, 0o755); err != nil {
		return nil, err
	}
	files := make(map[string]string)
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".vcf") {
			continue
		}
		uid := strings.TrimSuffix(name, ".vcf")
		if !e.Type().IsRegular() || uid == "" || !safeName.MatchString(uid) || strings.Contains(uid, "..") {
			return nil, fmt.Errorf("无效的联系人文件 %q", name)
		}
		data, err := os.ReadFile(filepath.Join(src, name))
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dst, name), data, 0o644); err != nil {
			return nil, err
		}
		files[uid] = ETagOf(data)
	}
	return files, nil
}

func (s *Store) createSnapshotLocked(user, label string, auto bool) (Snapshot, error) {
	now := time.Now()
	id := now.UTC().Format("20060102T150405.000000000Z")
	base := s.snapshotsDir(user)
	if err := os.MkdirAll(base, 0o755); err != nil {
		return Snapshot{}, err
	}
	if err := os.MkdirAll(s.contactsDir(user), 0o755); err != nil {
		return Snapshot{}, err
	}
	tmp, err := os.MkdirTemp(base, ".snapshot-")
	if err != nil {
		return Snapshot{}, err
	}
	defer os.RemoveAll(tmp)
	files, err := copyCards(s.contactsDir(user), filepath.Join(tmp, "contacts"))
	if err != nil {
		return Snapshot{}, err
	}
	snap := Snapshot{ID: id, Label: label, Auto: auto, Count: len(files), Created: now}
	meta, err := json.MarshalIndent(snapshotManifest{snap, files}, "", "  ")
	if err != nil {
		return Snapshot{}, err
	}
	if err := os.WriteFile(filepath.Join(tmp, "meta.json"), meta, 0o644); err != nil {
		return Snapshot{}, err
	}
	if err := os.Rename(tmp, filepath.Join(base, id)); err != nil {
		return Snapshot{}, err
	}
	return snap, nil
}

func (s *Store) ListSnapshots(user string) ([]Snapshot, error) {
	if err := validate(user, ""); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.snapshotsDir(user))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Snapshot
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.snapshotsDir(user), e.Name(), "meta.json"))
		if err != nil {
			continue
		}
		var snap Snapshot
		if json.Unmarshal(data, &snap) == nil && snap.ID == e.Name() {
			out = append(out, snap)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}

func (s *Store) snapshotDir(user, id string) (string, error) {
	if err := validate(user, ""); err != nil {
		return "", err
	}
	if id == "" || id == "." || strings.Contains(id, "/") || strings.Contains(id, "..") {
		return "", fmt.Errorf("invalid snapshot id %q", id)
	}
	return filepath.Join(s.snapshotsDir(user), id), nil
}

// RestoreSnapshot 用快照内容整体替换当前联系人。恢复前自动备份当前状态，
// 误恢复也能找回。被替换掉的联系人记入变更日志（墓碑），手机端同步删除。
func (s *Store) RestoreSnapshot(user, id string) error {
	dir, err := s.snapshotDir(user, id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	meta := snapshotManifest{Snapshot: Snapshot{Count: -1}}
	if err := json.Unmarshal(data, &meta); err != nil || meta.ID != id || meta.Count < 0 {
		return errors.New("快照元数据不完整，未恢复")
	}
	stage, err := os.MkdirTemp(filepath.Dir(s.contactsDir(user)), ".restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	next := filepath.Join(stage, "contacts")
	files, err := copyCards(filepath.Join(dir, "contacts"), next)
	if err != nil {
		return err
	}
	// 旧快照只有数量，新快照还必须逐张匹配 UID 和内容。
	if len(files) != meta.Count || (meta.Files != nil && len(meta.Files) != meta.Count) {
		return fmt.Errorf("快照不完整，预期 %d 个联系人，读到 %d 个，未恢复", meta.Count, len(files))
	}
	if meta.Files != nil {
		for uid, etag := range files {
			if meta.Files[uid] != etag {
				return fmt.Errorf("快照文件 %s.vcf 校验失败，未恢复", uid)
			}
		}
	}
	before, err := s.createSnapshotLocked(user, "恢复前自动备份", false)
	if err != nil {
		return err
	}
	old, err := os.ReadDir(filepath.Join(s.snapshotsDir(user), before.ID, "contacts"))
	if err != nil {
		return err
	}
	journal, err := os.ReadFile(s.journalPath(user))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var seq int64
	if entries := parseJournal(journal); len(entries) > 0 {
		seq = entries[len(entries)-1].Seq
	}
	buf := bytes.NewBuffer(journal)
	if len(journal) > 0 && journal[len(journal)-1] != '\n' {
		buf.WriteByte('\n')
	}
	for uid, etag := range files {
		seq++
		fmt.Fprintf(buf, "%d\t%s\tput\t%s\n", seq, uid, etag)
	}
	for _, e := range old {
		uid := strings.TrimSuffix(e.Name(), ".vcf")
		if _, ok := files[uid]; !ok {
			seq++
			fmt.Fprintf(buf, "%d\t%s\tdelete\t\n", seq, uid)
		}
	}
	newLog := filepath.Join(stage, "journal.log")
	if err := os.WriteFile(newLog, buf.Bytes(), 0o644); err != nil {
		return err
	}
	return s.installRestoreLocked(user, next, newLog, before.ID)
}

// 新通讯录和日志都已写完，持锁切换。旧目录独立于暂存区，回退失败也不得清理。
func (s *Store) installRestoreLocked(user, next, newLog, backupID string) error {
	live := s.contactsDir(user)
	old := filepath.Join(filepath.Dir(live), ".before-"+backupID)
	if err := os.Rename(live, old); err != nil {
		return err
	}
	rollback := func(cause error) error {
		if err := os.Rename(old, live); err != nil {
			return fmt.Errorf("恢复失败：%v，旧目录回退失败，已保留备份 %s：%w", cause, backupID, err)
		}
		return cause
	}
	if err := os.Rename(next, live); err != nil {
		return rollback(err)
	}
	if err := os.Rename(newLog, s.journalPath(user)); err != nil {
		if moveErr := os.Rename(live, next); moveErr != nil {
			return fmt.Errorf("同步日志切换失败：%v，回退失败，已保留备份 %s：%w", err, backupID, moveErr)
		}
		return rollback(err)
	}
	if err := os.RemoveAll(old); err != nil {
		log.Printf("store: 恢复完成，清理旧目录失败: %v", err)
	}
	return nil
}

// DeleteSnapshot 删除一份快照。
func (s *Store) DeleteSnapshot(user, id string) error {
	dir, err := s.snapshotDir(user, id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	return os.RemoveAll(dir)
}

// EnsureDailySnapshot 保证今天有一份自动快照，并清理超过 keepDays 的自动快照
// （手动快照与恢复前备份不自动清理）。返回是否新建。
func (s *Store) EnsureDailySnapshot(user string, keepDays int) (bool, error) {
	snaps, err := s.ListSnapshots(user)
	if err != nil {
		return false, err
	}
	today := time.Now().Format("2006-01-02")
	hasToday := false
	cutoff := time.Now().AddDate(0, 0, -keepDays)
	for _, snap := range snaps {
		if snap.Auto && snap.Created.Format("2006-01-02") == today {
			hasToday = true
		}
		if snap.Auto && snap.Created.Before(cutoff) {
			_ = s.DeleteSnapshot(user, snap.ID)
		}
	}
	if hasToday {
		return false, nil
	}
	_, err = s.CreateSnapshot(user, "每日自动快照", true)
	return err == nil, err
}

// --- 批量删除保护告警 ---

// Alert 是一条需要用户注意的告警（如批量删除被拦截）。
type Alert struct {
	At      time.Time `json:"at"`
	Message string    `json:"message"`
}

func (s *Store) alertPath(user string) string {
	return filepath.Join(s.root, user, "alert.json")
}

func (s *Store) SetAlert(user, message string) {
	if validate(user, "") != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = os.MkdirAll(filepath.Join(s.root, user), 0o755)
	data, _ := json.Marshal(Alert{At: time.Now(), Message: message})
	_ = os.WriteFile(s.alertPath(user), data, 0o644)
}

// GetAlert 返回当前告警；超过 7 天的告警自动过期不返回。
func (s *Store) GetAlert(user string) (Alert, bool) {
	if validate(user, "") != nil {
		return Alert{}, false
	}
	data, err := os.ReadFile(s.alertPath(user))
	if err != nil {
		return Alert{}, false
	}
	var a Alert
	if json.Unmarshal(data, &a) != nil || time.Since(a.At) > 7*24*time.Hour {
		return Alert{}, false
	}
	return a, true
}

func (s *Store) ClearAlert(user string) {
	if validate(user, "") != nil {
		return
	}
	_ = os.Remove(s.alertPath(user))
}
