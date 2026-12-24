package vcard

import (
	"strings"
	"time"
)

// Fields 是网页新建/编辑联系人时可修改的字段。
type Fields struct {
	FN         string
	Tels       []string
	Emails     []string
	Org        string
	Bday       string // YYYY-MM-DD，可空
	Note       string
	Categories []string // 标签
	Favorite   bool     // 收藏星标
}

// knownProps 是编辑时由 Fields 覆盖的属性；其余属性（PHOTO、X-* 等）原样保留。
var knownProps = map[string]bool{
	"FN": true, "N": true, "TEL": true, "EMAIL": true,
	"ORG": true, "BDAY": true, "NOTE": true, "REV": true,
	"CATEGORIES": true, "X-FAVORITE": true,
}

func escapeValue(v string) string {
	r := strings.NewReplacer(`\`, `\\`, "\n", `\n`, ",", `\,`, ";", `\;`)
	return r.Replace(strings.TrimSpace(v))
}

func unescapeValue(v string) string {
	r := strings.NewReplacer(`\n`, "\n", `\,`, ",", `\;`, ";", `\\`, `\`)
	return r.Replace(v)
}

// fieldLines 把 Fields 渲染成 vCard 属性行（不含 BEGIN/END/UID/VERSION）。
func fieldLines(f Fields) []string {
	lines := []string{"FN:" + escapeValue(f.FN), "N:" + escapeValue(f.FN) + ";;;;"}
	for _, tel := range f.Tels {
		if tel = strings.TrimSpace(tel); tel != "" {
			lines = append(lines, "TEL;TYPE=CELL:"+escapeValue(tel))
		}
	}
	for _, email := range f.Emails {
		if email = strings.TrimSpace(email); email != "" {
			lines = append(lines, "EMAIL;TYPE=INTERNET:"+escapeValue(email))
		}
	}
	if f.Org = strings.TrimSpace(f.Org); f.Org != "" {
		lines = append(lines, "ORG:"+escapeValue(f.Org))
	}
	if f.Bday = strings.TrimSpace(f.Bday); f.Bday != "" {
		lines = append(lines, "BDAY:"+strings.ReplaceAll(f.Bday, "-", ""))
	}
	if f.Note = strings.TrimSpace(f.Note); f.Note != "" {
		lines = append(lines, "NOTE:"+escapeValue(f.Note))
	}
	var tags []string
	for _, tag := range f.Categories {
		if tag = strings.TrimSpace(tag); tag != "" {
			tags = append(tags, escapeValue(tag))
		}
	}
	if len(tags) > 0 {
		lines = append(lines, "CATEGORIES:"+strings.Join(tags, ","))
	}
	if f.Favorite {
		lines = append(lines, "X-FAVORITE:1")
	}
	lines = append(lines, "REV:"+time.Now().UTC().Format("20060102T150405Z"))
	return lines
}

// New 生成一张新的 vCard 3.0（iPhone 兼容性最好）。
func New(uid string, f Fields) string {
	lines := []string{"BEGIN:VCARD", "VERSION:3.0", "PRODID:-//InkContacts//墨联//CN", "UID:" + uid}
	lines = append(lines, fieldLines(f)...)
	lines = append(lines, "END:VCARD")
	return strings.Join(lines, "\r\n") + "\r\n"
}

// Update 基于原 vCard 修改已知字段，保留 UID、VERSION、PHOTO 与未知字段。
// 原卡缺少 UID 时补上传入的 uid。
func Update(raw, uid string, f Fields) string {
	var kept []string
	hasUID, hasVersion := false, false
	for _, line := range unfold(raw) {
		name, _, ok := splitProp(line)
		if !ok {
			continue
		}
		switch {
		case name == "BEGIN" || name == "END":
			continue
		case knownProps[name]:
			continue // 由 Fields 重新生成
		case name == "UID":
			hasUID = true
			kept = append(kept, line)
		case name == "VERSION":
			hasVersion = true
			kept = append(kept, line)
		default:
			kept = append(kept, line)
		}
	}
	lines := []string{"BEGIN:VCARD"}
	if !hasVersion {
		lines = append(lines, "VERSION:3.0")
	}
	lines = append(lines, kept...)
	if !hasUID && uid != "" {
		lines = append(lines, "UID:"+uid)
	}
	lines = append(lines, fieldLines(f)...)
	lines = append(lines, "END:VCARD")
	return strings.Join(lines, "\r\n") + "\r\n"
}
