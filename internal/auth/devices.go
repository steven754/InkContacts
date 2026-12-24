package auth

import (
	"errors"
	"strings"
	"time"
)

// --- 每设备专用密码 ---
//
// 主密码是名为 initial 的设备密码；用户可再为每台设备生成独立密码，
// 单独吊销不影响其他设备。生成时明文只返回一次，users.json 只存哈希。

var (
	ErrDeviceExists   = errors.New("该设备名已存在")
	ErrDeviceNotFound = errors.New("设备密码不存在")
	ErrCannotRevoke   = errors.New("主密码不能吊销，请在账号设置中修改")
	ErrInvalidDevice  = errors.New("设备名须为 1-32 个字符")
)

// DeviceInfo 是同步设置页展示用的设备密码摘要（不含哈希）。
type DeviceInfo struct {
	Name      string
	IsMain    bool // 主密码（initial）
	CreatedAt string
	LastUsed  string
}

func (a *Authenticator) ListDevices(user string) []DeviceInfo {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []DeviceInfo
	for _, d := range a.users[user] {
		out = append(out, DeviceInfo{
			Name: d.Name, IsMain: d.Name == "initial",
			CreatedAt: d.CreatedAt, LastUsed: d.LastUsedAt,
		})
	}
	return out
}

// AddDevice 为用户生成一台设备的专用密码，返回明文（仅此一次）。
func (a *Authenticator) AddDevice(user, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 32 || name == "initial" {
		return "", ErrInvalidDevice
	}
	password, err := randomPassword(16)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	devices, exists := a.users[user]
	if !exists {
		return "", ErrUserNotFound
	}
	for _, d := range devices {
		if d.Name == name {
			return "", ErrDeviceExists
		}
	}
	a.users[user] = append(devices, Device{
		Name: name, PasswordSHA256: HashPassword(password),
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	})
	if err := a.saveLocked(); err != nil {
		a.users[user] = devices
		return "", err
	}
	return password, nil
}

// RevokeDevice 吊销一台设备的专用密码，立即失效。主密码不可吊销。
func (a *Authenticator) RevokeDevice(user, name string) error {
	if name == "initial" {
		return ErrCannotRevoke
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	devices, exists := a.users[user]
	if !exists {
		return ErrUserNotFound
	}
	out := devices[:0:0]
	found := false
	for _, d := range devices {
		if d.Name == name {
			found = true
			continue
		}
		out = append(out, d)
	}
	if !found {
		return ErrDeviceNotFound
	}
	a.users[user] = out
	if err := a.saveLocked(); err != nil {
		a.users[user] = devices
		return err
	}
	return nil
}

// --- 家庭共享通讯录权限 ---

// SharedConfig 返回共享通讯录开关与成员权限表（副本）。
func (a *Authenticator) SharedConfig() (bool, map[string]string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	perms := make(map[string]string, len(a.sharedPerms))
	for k, v := range a.sharedPerms {
		perms[k] = v
	}
	return a.sharedEnabled, perms
}

// SetSharedConfig 保存共享开关与权限（仅主账号调用，调用方校验）。
// perm 只接受 read/edit，其余视为无权限并丢弃。
func (a *Authenticator) SetSharedConfig(enabled bool, perms map[string]string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	clean := map[string]string{}
	for user, perm := range perms {
		if perm == "read" || perm == "edit" {
			if _, exists := a.users[user]; exists {
				clean[user] = perm
			}
		}
	}
	oldEnabled, oldPerms := a.sharedEnabled, a.sharedPerms
	a.sharedEnabled, a.sharedPerms = enabled, clean
	if err := a.saveLocked(); err != nil {
		a.sharedEnabled, a.sharedPerms = oldEnabled, oldPerms
		return err
	}
	return nil
}

// SharedPerm 返回用户对共享通讯录的权限："edit" / "read" / ""（无权限或未开启）。
// 主账号在开启后始终可编辑。
func (a *Authenticator) SharedPerm(user string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.sharedEnabled {
		return ""
	}
	if user == a.primary {
		return "edit"
	}
	return a.sharedPerms[user]
}
