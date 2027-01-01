// Package store 提供文件存储：每个用户一个目录，联系人以 .vcf 文件保存，
// 删除时移入回收站目录而非真删。
//
// 目录结构：
//
//	<root>/<user>/contacts/<uid>.vcf
//	<root>/<user>/trash/<uid>.<timestamp>.vcf
package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var ErrNotFound = errors.New("contact not found")
var ErrPrecondition = errors.New("precondition failed")

// Condition 在写锁内检查当前 ETag，空串表示联系人不存在。检查不得调用 Store。
type Condition func(etag string) bool

var safeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Contact 是一个联系人文件。
type Contact struct {
	UID     string
	ETag    string // 带引号的内容哈希，如 "abc123..."
	ModTime time.Time
	Data    []byte
}

// Store 是文件存储根。
type Store struct {
	root string
	mu   sync.Mutex
}

func New(root string) (*Store, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	return &Store{root: root}, nil
}

// ETagOf 计算内容的 ETag。
func ETagOf(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// SharedUser 是家庭共享通讯录的存储伪用户（目录 __shared__），普通账号名
// 不允许下划线开头，因此不会与真实用户冲突。
const SharedUser = "__shared__"

func validate(user, uid string) error {
	if user != SharedUser && (!safeName.MatchString(user) || strings.Contains(user, "..")) {
		return fmt.Errorf("invalid user %q", user)
	}
	if uid != "" && (!safeName.MatchString(uid) || strings.Contains(uid, "..")) {
		return fmt.Errorf("invalid uid %q", uid)
	}
	return nil
}

func (s *Store) contactsDir(user string) string {
	return filepath.Join(s.root, user, "contacts")
}

func (s *Store) trashDir(user string) string {
	return filepath.Join(s.root, user, "trash")
}

func (s *Store) path(user, uid string) string {
	return filepath.Join(s.contactsDir(user), uid+".vcf")
}

// List 列出用户全部联系人（按 UID 排序）。
func (s *Store) List(user string) ([]Contact, error) {
	if err := validate(user, ""); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listLocked(user)
}

// ListWithSeq 返回同一时刻的全量联系人和同步序号。
func (s *Store) ListWithSeq(user string) ([]Contact, int64, error) {
	if err := validate(user, ""); err != nil {
		return nil, 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	contacts, err := s.listLocked(user)
	if err != nil {
		return nil, 0, err
	}
	return contacts, s.currentSeqLocked(user), nil
}

func (s *Store) listLocked(user string) ([]Contact, error) {
	entries, err := os.ReadDir(s.contactsDir(user))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Contact
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".vcf") {
			continue
		}
		uid := strings.TrimSuffix(e.Name(), ".vcf")
		c, err := s.readLocked(user, uid)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UID < out[j].UID })
	return out, nil
}

// Get 读取一个联系人。
func (s *Store) Get(user, uid string) (Contact, error) {
	if err := validate(user, uid); err != nil {
		return Contact{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readLocked(user, uid)
}

func (s *Store) readLocked(user, uid string) (Contact, error) {
	p := s.path(user, uid)
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return Contact{}, ErrNotFound
	}
	if err != nil {
		return Contact{}, err
	}
	info, err := os.Stat(p)
	if err != nil {
		return Contact{}, err
	}
	return Contact{UID: uid, ETag: ETagOf(data), ModTime: info.ModTime(), Data: data}, nil
}

// Put 写入（新建或覆盖）一个联系人，返回写入后的 Contact。
func (s *Store) Put(user, uid string, data []byte) (Contact, error) {
	if err := validate(user, uid); err != nil {
		return Contact{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.putLocked(user, uid, data)
}

func (s *Store) putLocked(user, uid string, data []byte) (Contact, error) {
	if err := os.MkdirAll(s.contactsDir(user), 0o755); err != nil {
		return Contact{}, err
	}
	// 先写临时文件再改名，避免写一半被读到。
	tmp := s.path(user, uid) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return Contact{}, err
	}
	if err := os.Rename(tmp, s.path(user, uid)); err != nil {
		return Contact{}, err
	}
	c, err := s.readLocked(user, uid)
	if err == nil {
		s.journalLocked(user, uid, "put", c.ETag)
	}
	return c, err
}

// Delete 把联系人移入回收站（带时间戳），不真删。
func (s *Store) Delete(user, uid string) error {
	if err := validate(user, uid); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deleteLocked(user, uid)
}

func (s *Store) deleteLocked(user, uid string) error {
	src := s.path(user, uid)
	if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if err := os.MkdirAll(s.trashDir(user), 0o755); err != nil {
		return err
	}
	stamp := time.Now().UTC().Format("20060102T150405.000000000Z")
	dst := filepath.Join(s.trashDir(user), uid+"."+stamp+".vcf")
	if err := os.Rename(src, dst); err != nil {
		return err
	}
	s.journalLocked(user, uid, "delete", "")
	return nil
}

// CTag 返回集合的变更标记：全部联系人 UID+ETag 的哈希，内容变则变。
func (s *Store) CTag(user string) (string, error) {
	contacts, err := s.List(user)
	if err != nil {
		return "", err
	}
	return CTagOf(contacts), nil
}

func CTagOf(contacts []Contact) string {
	h := sha256.New()
	for _, c := range contacts {
		fmt.Fprintf(h, "%s %s\n", c.UID, c.ETag)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// EnsureUserDir 建好用户数据目录（管理员新建账号后立即可用）。
func (s *Store) EnsureUserDir(user string) error {
	if err := validate(user, ""); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.contactsDir(user), 0o755); err != nil {
		return err
	}
	return os.MkdirAll(s.trashDir(user), 0o755)
}

// DeleteUser 删除用户全部数据目录（联系人、回收站一并清净，不可恢复）。
// validate 保证 user 是单一安全目录名，不会删到存储根或上级。
func (s *Store) DeleteUser(user string) error {
	if err := validate(user, ""); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return os.RemoveAll(filepath.Join(s.root, user))
}

// RenameUser 把用户数据目录改名（改用户名时迁移 contacts/trash 等全部数据）。
// 旧目录不存在时视为无数据，直接建新目录；新目录已存在则报错，避免覆盖。
func (s *Store) RenameUser(oldUser, newUser string) error {
	if err := validate(oldUser, ""); err != nil {
		return err
	}
	if err := validate(newUser, ""); err != nil {
		return err
	}
	if oldUser == newUser {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	src := filepath.Join(s.root, oldUser)
	dst := filepath.Join(s.root, newUser)
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("目标用户目录已存在: %s", newUser)
	}
	if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
		return os.MkdirAll(filepath.Join(dst, "contacts"), 0o755)
	} else if err != nil {
		return err
	}
	return os.Rename(src, dst)
}
