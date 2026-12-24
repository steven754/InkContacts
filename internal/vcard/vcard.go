// Package vcard 提供最小 vCard 解析工具：拆分多张卡片，提取常用字段。
package vcard

import "strings"

// Card 是一张解析后的 vCard（只提取一期需要的字段，Raw 保留原文）。
type Card struct {
	UID      string
	FN       string
	Tels     []string
	Emails   []string
	Org      string
	Title    string // 职位（TITLE）
	Nickname string // 昵称（NICKNAME）
	Address  string // 地址（ADR 各分量拼成一行）
	Bday     string // 归一化为 YYYY-MM-DD（可解析时）
	Note     string
	Photo    string // 头像 data URI（data:image/jpeg;base64,...），无头像为空
	// Categories 是标签（CATEGORIES，逗号分隔）；Favorite 是收藏星标（X-FAVORITE:1）。
	Categories []string
	Favorite   bool
	Group      bool // 分组卡（KIND:group / X-ADDRESSBOOKSERVER-KIND:group），不是联系人
	Raw        string
}

// Split 把包含多张 vCard 的文本拆成单张卡片原文。
func Split(data string) []string {
	var cards []string
	var cur []string
	inside := false
	for _, line := range strings.Split(strings.ReplaceAll(data, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.EqualFold(trimmed, "BEGIN:VCARD"):
			inside = true
			cur = []string{"BEGIN:VCARD"}
		case strings.EqualFold(trimmed, "END:VCARD"):
			if inside {
				cur = append(cur, "END:VCARD")
				cards = append(cards, strings.Join(cur, "\r\n")+"\r\n")
			}
			inside = false
			cur = nil
		default:
			if inside {
				cur = append(cur, line)
			}
		}
	}
	return cards
}

// Parse 解析一张或多张 vCard。
func Parse(data string) []Card {
	var out []Card
	for _, raw := range Split(data) {
		c := Card{Raw: raw}
		for _, line := range unfold(raw) {
			name, value, ok := splitProp(line)
			if !ok {
				continue
			}
			switch name {
			case "UID":
				c.UID = value
			case "FN":
				c.FN = unescapeValue(value)
			case "TEL":
				c.Tels = append(c.Tels, unescapeValue(value))
			case "EMAIL":
				c.Emails = append(c.Emails, unescapeValue(value))
			case "TITLE":
				c.Title = unescapeValue(value)
			case "NICKNAME":
				// NICKNAME 可逗号分隔多个，展示取第一个
				c.Nickname = strings.TrimSpace(strings.Split(unescapeValue(value), ",")[0])
			case "ADR":
				c.Address = parseADR(value)
			case "PHOTO":
				c.Photo = parsePhoto(line, value)
			case "CATEGORIES":
				for _, tag := range strings.Split(value, ",") {
					if tag = strings.TrimSpace(unescapeValue(tag)); tag != "" {
						c.Categories = append(c.Categories, tag)
					}
				}
			case "X-FAVORITE":
				c.Favorite = value == "1" || strings.EqualFold(value, "true")
			case "ORG":
				// ORG 可能是「公司;部门」，展示时拼成一行
				c.Org = strings.ReplaceAll(unescapeValue(value), ";", " · ")
			case "BDAY":
				c.Bday = normalizeBday(value)
			case "NOTE":
				c.Note = unescapeValue(value)
			case "KIND", "X-ADDRESSBOOKSERVER-KIND":
				if strings.EqualFold(strings.TrimSpace(value), "group") {
					c.Group = true
				}
			}
		}
		out = append(out, c)
	}
	return out
}

// unfold 处理 vCard 折行（以空格/制表符开头的行是上一行的续行）。
func unfold(raw string) []string {
	var lines []string
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		if (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) && len(lines) > 0 {
			lines[len(lines)-1] += strings.TrimSpace(line)
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

func splitProp(line string) (name, value string, ok bool) {
	idx := strings.Index(line, ":")
	if idx < 0 {
		return "", "", false
	}
	name = line[:idx]
	if semi := strings.Index(name, ";"); semi >= 0 {
		name = name[:semi]
	}
	// 去掉分组前缀，如 item1.EMAIL
	if dot := strings.LastIndex(name, "."); dot >= 0 {
		name = name[dot+1:]
	}
	return strings.ToUpper(strings.TrimSpace(name)), strings.TrimSpace(line[idx+1:]), true
}

// normalizeBday 把 19900102 / 1990-01-02 等写法归一化为 YYYY-MM-DD，无法识别时原样返回。
func normalizeBday(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 10 && v[4] == '-' && v[7] == '-' {
		return v[:10]
	}
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, v)
	if len(digits) >= 8 {
		return digits[:4] + "-" + digits[4:6] + "-" + digits[6:8]
	}
	return v
}

// parseADR 把 ADR 的分量（邮政信箱;扩展;街道;城市;省;邮编;国家）拼成一行地址。
func parseADR(value string) string {
	var parts []string
	for _, part := range strings.Split(value, ";") {
		if part = strings.TrimSpace(unescapeValue(part)); part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, " ")
}

// parsePhoto 把 PHOTO 属性归一化为 data URI：
// vCard 4.0 的 data:image/jpeg;base64,... 原样保留；
// 3.0 的 PHOTO;ENCODING=b;TYPE=JPEG:<base64> 转成 data URI；
// 外部 URL（http）不抓取，返回空（避免网页加载外部资源）。
func parsePhoto(line, value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "data:image/") {
		return value
	}
	if strings.HasPrefix(value, "http://") || strings.HasPrefix(value, "https://") {
		return ""
	}
	// 裸 base64：从参数里取 TYPE，默认 jpeg
	mime := "image/jpeg"
	head := line
	if idx := strings.Index(line, ":"); idx >= 0 {
		head = line[:idx]
	}
	for _, param := range strings.Split(head, ";") {
		if k, v, ok := strings.Cut(param, "="); ok && strings.EqualFold(k, "TYPE") {
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "png":
				mime = "image/png"
			case "gif":
				mime = "image/gif"
			}
		}
	}
	// base64 里可能混有空白，剔除
	value = strings.Join(strings.Fields(value), "")
	if value == "" {
		return ""
	}
	return "data:" + mime + ";base64," + value
}
