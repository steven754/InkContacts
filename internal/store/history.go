package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// --- 修改历史 ---
//
// 每用户一份 history.jsonl，每行一条 JSON：时间、联系人 UID、姓名快照、
// 操作类型、来源。只追加，超过 historyCap 条时截断保留最新部分。
// 与 journal.log（增量同步数据源）分开：journal 只管同步正确性，
// history 只管给人看，互不影响。

const historyCap = 1000

// HistoryEntry 是一条联系人变更记录。
type HistoryEntry struct {
	At     time.Time `json:"at"`
	UID    string    `json:"uid"`
	Name   string    `json:"name"`   // 变更时的姓名快照（删除后也能认出是谁）
	Op     string    `json:"op"`     // create/update/delete/restore/import/merge
	Source string    `json:"source"` // web/carddav/import/system
}

func (s *Store) historyPath(user string) string {
	return filepath.Join(s.root, user, "history.jsonl")
}

// historyLocked 追加一条历史记录（调用方须持锁）。写失败只记日志不阻断主流程
// ——由调用方决定，这里静默忽略错误。
func (s *Store) historyLocked(user, uid, op, source string, data []byte) {
	if source == "" {
		source = "system"
	}
	entry := HistoryEntry{
		At: time.Now(), UID: uid, Name: extractFN(data), Op: op, Source: source,
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Join(s.root, user), 0o755)
	f, err := os.OpenFile(s.historyPath(user), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()
	s.trimHistoryLocked(user)
}

// trimHistoryLocked 超过上限时只保留最新 historyCap 条。
func (s *Store) trimHistoryLocked(user string) {
	data, err := os.ReadFile(s.historyPath(user))
	if err != nil {
		return
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) <= historyCap {
		return
	}
	keep := lines[len(lines)-historyCap:]
	tmp := s.historyPath(user) + ".tmp"
	if os.WriteFile(tmp, []byte(strings.Join(keep, "\n")+"\n"), 0o644) == nil {
		_ = os.Rename(tmp, s.historyPath(user))
	}
}

// ListHistory 返回某联系人的修改历史（最新在前）。uid 为空返回全部。
func (s *Store) ListHistory(user, uid string) ([]HistoryEntry, error) {
	if err := validate(user, ""); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := os.ReadFile(s.historyPath(user))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []HistoryEntry
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e HistoryEntry
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		if uid == "" || e.UID == uid {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	return out, nil
}

// extractFN 从 vCard 原文中粗提取 FN（历史记录姓名快照用，不做完整解析）。
func extractFN(data []byte) string {
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if semi := strings.Index(name, ";"); semi >= 0 {
			name = name[:semi]
		}
		if dot := strings.LastIndex(name, "."); dot >= 0 {
			name = name[dot+1:]
		}
		if strings.EqualFold(strings.TrimSpace(name), "FN") {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// PutWithSource 同 Put，并记录修改历史（来源 web/carddav/import 等）。
// 联系人此前不存在记 create，存在记 update；source=import 时记 import。
func (s *Store) PutWithSource(user, uid string, data []byte, source string) (Contact, error) {
	c, _, err := s.PutIf(user, uid, data, source, nil)
	return c, err
}

// PutIf 保证条件校验、写入和历史记录顺序一致，第二个返回值表示替换了原联系人。
func (s *Store) PutIf(user, uid string, data []byte, source string, accept Condition) (Contact, bool, error) {
	if err := validate(user, uid); err != nil {
		return Contact{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old, err := s.readLocked(user, uid)
	existed := err == nil
	if err != nil && err != ErrNotFound {
		return Contact{}, false, err
	}
	if accept != nil && !accept(old.ETag) {
		return Contact{}, false, ErrPrecondition
	}
	c, err := s.putLocked(user, uid, data)
	if err != nil {
		return c, false, err
	}
	op := "update"
	if !existed {
		op = "create"
	}
	if source == "import" {
		op = "import"
	}
	s.historyLocked(user, uid, op, source, data)
	return c, existed, nil
}

// DeleteWithSource 同 Delete（进回收站），并记录修改历史。
func (s *Store) DeleteWithSource(user, uid, source string) error {
	return s.DeleteIf(user, uid, source, nil)
}

func (s *Store) DeleteIf(user, uid, source string, accept Condition) error {
	if err := validate(user, uid); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.readLocked(user, uid)
	if err != nil && err != ErrNotFound {
		return err
	}
	if accept != nil && !accept(c.ETag) {
		return ErrPrecondition
	}
	if err != nil {
		return err
	}
	if err := s.deleteLocked(user, uid); err != nil {
		return err
	}
	s.historyLocked(user, uid, "delete", source, c.Data)
	return nil
}
