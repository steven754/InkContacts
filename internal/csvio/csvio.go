// Package csvio 提供联系人 CSV 导入/导出：中英文表头都认，
// 导出带 UTF-8 BOM 防止 Excel 打开中文乱码。
package csvio

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"strings"

	"github.com/steven754/InkContacts/internal/vcard"
)

// headerMap 把常见表头（中英文、带序号变体在 normalizeHeader 里处理）映射到字段名。
var headerMap = map[string]string{
	"姓名": "fn", "名字": "fn", "联系人": "fn", "name": "fn", "fullname": "fn", "full name": "fn", "fn": "fn",
	"昵称": "nickname", "nickname": "nickname",
	"电话": "tel", "手机": "tel", "手机号": "tel", "移动电话": "tel", "座机": "tel",
	"phone": "tel", "mobile": "tel", "tel": "tel", "telephone": "tel", "cell": "tel",
	"邮箱": "email", "电子邮箱": "email", "邮件": "email", "email": "email", "e-mail": "email", "mail": "email",
	"公司": "org", "单位": "org", "组织": "org", "company": "org", "org": "org", "organization": "org",
	"职位": "title", "职务": "title", "title": "title", "job title": "title",
	"地址": "address", "住址": "address", "address": "address",
	"生日": "bday", "出生日期": "bday", "birthday": "bday", "bday": "bday", "birthdate": "bday",
	"标签": "categories", "分组": "categories", "categories": "categories", "tags": "categories", "group": "categories",
	"备注": "note", "说明": "note", "note": "note", "notes": "note", "remark": "note",
}

// normalizeHeader 归一化表头：去 BOM/空白/序号后缀（电话1、Phone 2、邮箱（2）等）。
func normalizeHeader(h string) string {
	h = strings.TrimSpace(strings.TrimPrefix(h, "\ufeff"))
	h = strings.ToLower(h)
	h = strings.TrimRight(h, "0123456789 ")
	h = strings.TrimSuffix(h, "（")
	h = strings.TrimRight(h, "0123456789）) ")
	return strings.TrimSpace(h)
}

// Parse 解析 CSV（首行为表头），返回联系人字段列表。
// 无法识别姓名列时报错；无姓名的行跳过。多个电话/邮箱列都会收集，
// 单元格内以 ; ； 、 分隔的多个值也会拆开。
func Parse(data []byte) ([]vcard.Fields, error) {
	// 去掉 UTF-8 BOM
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true
	records, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("CSV 解析失败: %w", err)
	}
	if len(records) < 1 {
		return nil, fmt.Errorf("CSV 为空")
	}
	cols := make([]string, len(records[0]))
	hasName := false
	for i, h := range records[0] {
		cols[i] = headerMap[normalizeHeader(h)]
		if cols[i] == "fn" {
			hasName = true
		}
	}
	if !hasName {
		return nil, fmt.Errorf("CSV 表头里找不到姓名列（支持：姓名/名字/Name 等）")
	}
	var out []vcard.Fields
	for _, rec := range records[1:] {
		var f vcard.Fields
		for i, cell := range rec {
			if i >= len(cols) || cols[i] == "" {
				continue
			}
			cell = strings.TrimSpace(cell)
			if cell == "" {
				continue
			}
			switch cols[i] {
			case "fn":
				f.FN = cell
			case "nickname":
				f.Nickname = cell
			case "tel":
				f.Tels = append(f.Tels, splitMulti(cell)...)
			case "email":
				f.Emails = append(f.Emails, splitMulti(cell)...)
			case "org":
				f.Org = cell
			case "title":
				f.Title = cell
			case "address":
				f.Address = cell
			case "bday":
				f.Bday = normalizeBday(cell)
			case "categories":
				f.Categories = append(f.Categories, splitMulti(cell)...)
			case "note":
				f.Note = cell
			}
		}
		if strings.TrimSpace(f.FN) == "" {
			continue
		}
		out = append(out, f)
	}
	return out, nil
}

func splitMulti(cell string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(cell, func(r rune) bool {
		return r == ';' || r == '；' || r == '、' || r == '|' || r == '/'
	}) {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// normalizeBday 把 1990/1/2、1990.1.2、19900102 等归一化为 YYYY-MM-DD。
func normalizeBday(v string) string {
	v = strings.TrimSpace(v)
	digits := strings.FieldsFunc(v, func(r rune) bool {
		return r == '-' || r == '/' || r == '.' || r == '年' || r == '月' || r == '日' || r == ' '
	})
	var nums []string
	for _, d := range digits {
		if d != "" {
			nums = append(nums, d)
		}
	}
	if len(nums) == 3 {
		return fmt.Sprintf("%04s-%02s-%02s", pad(nums[0], 4), pad(nums[1], 2), pad(nums[2], 2))
	}
	only := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, v)
	if len(only) == 8 {
		return only[:4] + "-" + only[4:6] + "-" + only[6:8]
	}
	return v
}

func pad(s string, n int) string {
	for len(s) < n {
		s = "0" + s
	}
	return s
}

// Write 把联系人写成 CSV（带 BOM），多电话/邮箱以 "; " 连接。
func Write(w io.Writer, cards []vcard.Card) error {
	if _, err := w.Write([]byte("\xef\xbb\xbf")); err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	header := []string{"姓名", "昵称", "电话", "邮箱", "公司", "职位", "地址", "生日", "标签", "备注"}
	if err := cw.Write(header); err != nil {
		return err
	}
	for _, c := range cards {
		if c.Group {
			continue
		}
		rec := []string{
			c.FN, c.Nickname,
			strings.Join(c.Tels, "; "), strings.Join(c.Emails, "; "),
			c.Org, c.Title, c.Address, c.Bday,
			strings.Join(c.Categories, "; "), c.Note,
		}
		if err := cw.Write(rec); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}
