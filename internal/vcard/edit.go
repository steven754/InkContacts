package vcard

import (
	"strings"
	"time"
)

// Fields 是网页新建/编辑联系人时可修改的字段。
type Fields struct {
	FN         string
	Nickname   string
	Tels       []string
	Emails     []string
	Org        string
	Title      string // 职位
	Address    string
	Bday       string // YYYY-MM-DD，可空
	Note       string
	Categories []string // 标签
	Favorite   bool     // 收藏星标
	// Photo 是头像 data URI。PhotoSet 为 false 时编辑保留原头像；
	// PhotoSet 为 true 且 Photo 为空表示删除头像。
	Photo    string
	PhotoSet bool
}

// knownProps 是编辑时由 Fields 覆盖的属性；其余属性（PHOTO、X-* 等）原样保留。
var knownProps = map[string]bool{
	"FN": true, "N": true, "TEL": true, "EMAIL": true,
	"ORG": true, "TITLE": true, "NICKNAME": true, "ADR": true,
	"BDAY": true, "NOTE": true, "REV": true,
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
	if f.Nickname = strings.TrimSpace(f.Nickname); f.Nickname != "" {
		lines = append(lines, "NICKNAME:"+escapeValue(f.Nickname))
	}
	if f.PhotoSet && f.Photo != "" {
		lines = append(lines, photoLine(f.Photo))
	}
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
	if f.Title = strings.TrimSpace(f.Title); f.Title != "" {
		lines = append(lines, "TITLE:"+escapeValue(f.Title))
	}
	if f.Address = strings.TrimSpace(f.Address); f.Address != "" {
		// 单行地址放街道分量，其余分量留空
		lines = append(lines, "ADR;TYPE=HOME:;;"+escapeValue(f.Address)+";;;;")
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
		case name == "PHOTO" && f.PhotoSet:
			continue // 头像被替换或删除，由 Fields 重新生成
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

// photoLine 把头像 data URI 渲染成 vCard 3.0 兼容的 PHOTO 行
// （PHOTO;ENCODING=b;TYPE=JPEG:<base64>，iPhone 可直接识别），并按 75 字节折行。
func photoLine(dataURI string) string {
	mime, b64, ok := strings.Cut(dataURI, ";base64,")
	if !ok || b64 == "" {
		return "PHOTO:" + dataURI
	}
	typ := "JPEG"
	switch strings.TrimPrefix(mime, "data:image/") {
	case "png":
		typ = "PNG"
	case "gif":
		typ = "GIF"
	}
	line := "PHOTO;ENCODING=b;TYPE=" + typ + ":" + b64
	if len(line) <= 75 {
		return line
	}
	var b strings.Builder
	b.WriteString(line[:75])
	for rest := line[75:]; rest != ""; {
		n := 74
		if len(rest) < n {
			n = len(rest)
		}
		b.WriteString("\r\n " + rest[:n])
		rest = rest[n:]
	}
	return b.String()
}
