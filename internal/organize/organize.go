// Package organize 提供智能整理逻辑：号码规范化、重复联系人检测、
// 合并字段计算、无效联系人筛选。纯逻辑不碰存储，网页层负责落盘与快照。
package organize

import (
	"sort"
	"strings"

	"github.com/steven754/InkContacts/internal/vcard"
)

// Item 是一位待整理的联系人（UID + 解析后字段）。
type Item struct {
	UID  string
	Card vcard.Card
}

// NormalizeTel 规范化电话号码：去掉空格、连字符、括号，
// 0086 / 86 前缀的国内号码统一为 +86，11 位手机号补 +86。
// 无法识别的原样返回去分隔符后的形式。
func NormalizeTel(tel string) string {
	t := strings.TrimSpace(tel)
	var b strings.Builder
	for i, r := range t {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '+' && i == 0:
			b.WriteRune(r)
		}
	}
	digits := b.String()
	switch {
	case strings.HasPrefix(digits, "+86"):
		return digits
	case strings.HasPrefix(digits, "0086"):
		return "+86" + digits[4:]
	case strings.HasPrefix(digits, "86") && len(digits) == 13:
		return "+" + digits
	case len(digits) == 11 && digits[0] == '1':
		return "+86" + digits
	default:
		return digits
	}
}

// telKey 是去重比较用的号码键：只比后 11 位数字，忽略国家码与格式差异。
func telKey(tel string) string {
	var digits []byte
	for _, r := range tel {
		if r >= '0' && r <= '9' {
			digits = append(digits, byte(r))
		}
	}
	if len(digits) > 11 {
		digits = digits[len(digits)-11:]
	}
	return string(digits)
}

// DuplicateGroup 是一组疑似重复联系人及判定原因。
type DuplicateGroup struct {
	Items   []Item
	Reasons []string // 如「相同电话」「相同邮箱」「同名且电话相似」
}

// FindDuplicates 用并查集按相同电话/相同邮箱/同名+电话相似聚类，
// 返回成员数 ≥2 的组。电话相似指同名且号码后 7 位相同（换号段/漏一位的常见情形）。
func FindDuplicates(items []Item) []DuplicateGroup {
	parent := make([]int, len(items))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(x int) int {
		if parent[x] != x {
			parent[x] = find(parent[x])
		}
		return parent[x]
	}
	reasons := map[[2]int]map[string]bool{}
	union := func(a, b int, reason string) {
		ra, rb := find(a), find(b)
		if ra != rb {
			parent[ra] = rb
		}
		key := [2]int{a, b}
		if reasons[key] == nil {
			reasons[key] = map[string]bool{}
		}
		reasons[key][reason] = true
	}
	byTel := map[string]int{}
	byEmail := map[string]int{}
	for i, it := range items {
		for _, tel := range it.Card.Tels {
			key := telKey(tel)
			if len(key) < 7 {
				continue
			}
			if j, ok := byTel[key]; ok {
				union(i, j, "相同电话")
			} else {
				byTel[key] = i
			}
		}
		for _, email := range it.Card.Emails {
			key := strings.ToLower(strings.TrimSpace(email))
			if key == "" {
				continue
			}
			if j, ok := byEmail[key]; ok {
				union(i, j, "相同邮箱")
			} else {
				byEmail[key] = i
			}
		}
	}
	// 同名且电话后 7 位相同
	for i := 0; i < len(items); i++ {
		for j := i + 1; j < len(items); j++ {
			a, b := items[i].Card, items[j].Card
			if a.FN == "" || a.FN != b.FN || find(i) == find(j) {
				continue
			}
			if similarTel(a.Tels, b.Tels) {
				union(i, j, "同名且电话相似")
			}
		}
	}
	groups := map[int][]int{}
	for i := range items {
		groups[find(i)] = append(groups[find(i)], i)
	}
	var out []DuplicateGroup
	for _, idxs := range groups {
		if len(idxs) < 2 {
			continue
		}
		g := DuplicateGroup{}
		reasonSet := map[string]bool{}
		for _, i := range idxs {
			g.Items = append(g.Items, items[i])
		}
		for pair, rs := range reasons {
			if contains(idxs, pair[0]) && contains(idxs, pair[1]) {
				for r := range rs {
					reasonSet[r] = true
				}
			}
		}
		for r := range reasonSet {
			g.Reasons = append(g.Reasons, r)
		}
		sort.Strings(g.Reasons)
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Items[0].Card.FN < out[j].Items[0].Card.FN
	})
	return out
}

func contains(idxs []int, x int) bool {
	for _, i := range idxs {
		if i == x {
			return true
		}
	}
	return false
}

func similarTel(a, b []string) bool {
	for _, ta := range a {
		ka := telKey(ta)
		if len(ka) < 7 {
			continue
		}
		for _, tb := range b {
			kb := telKey(tb)
			if len(kb) >= 7 && ka[len(ka)-7:] == kb[len(kb)-7:] {
				return true
			}
		}
	}
	return false
}

// MergeFields 把一组重复联系人合并为一份字段：以 keep 为主，
// 电话/邮箱/标签取并集（按规范化键去重），公司/生日取第一个非空，
// 备注拼接去重，收藏取或。返回合并结果与被合并掉的 UID 列表。
func MergeFields(group []Item, keepUID string) (vcard.Fields, []string) {
	var keep Item
	var others []Item
	for _, it := range group {
		if it.UID == keepUID {
			keep = it
		} else {
			others = append(others, it)
		}
	}
	if keep.UID == "" && len(group) > 0 {
		keep = group[0]
		others = group[1:]
	}
	f := vcard.Fields{
		FN: keep.Card.FN, Nickname: keep.Card.Nickname, Org: keep.Card.Org,
		Title: keep.Card.Title, Address: keep.Card.Address, Bday: keep.Card.Bday,
		Note: keep.Card.Note, Favorite: keep.Card.Favorite,
	}
	if keep.Card.Photo == "" {
		// 保留份没头像时，从被合并联系人里补一张
		for _, it := range others {
			if it.Card.Photo != "" {
				f.Photo, f.PhotoSet = it.Card.Photo, true
				break
			}
		}
	}
	telSeen := map[string]bool{}
	addTel := func(tel string) {
		key := telKey(tel)
		if key == "" || telSeen[key] {
			return
		}
		telSeen[key] = true
		f.Tels = append(f.Tels, tel)
	}
	emailSeen := map[string]bool{}
	addEmail := func(email string) {
		key := strings.ToLower(strings.TrimSpace(email))
		if key == "" || emailSeen[key] {
			return
		}
		emailSeen[key] = true
		f.Emails = append(f.Emails, email)
	}
	tagSeen := map[string]bool{}
	addTags := func(tags []string) {
		for _, tag := range tags {
			if !tagSeen[tag] {
				tagSeen[tag] = true
				f.Categories = append(f.Categories, tag)
			}
		}
	}
	for _, tel := range keep.Card.Tels {
		addTel(tel)
	}
	for _, email := range keep.Card.Emails {
		addEmail(email)
	}
	addTags(keep.Card.Categories)
	notes := []string{}
	if f.Note != "" {
		notes = append(notes, f.Note)
	}
	var mergedUIDs []string
	for _, it := range others {
		mergedUIDs = append(mergedUIDs, it.UID)
		if f.FN == "" {
			f.FN = it.Card.FN
		}
		if f.Org == "" {
			f.Org = it.Card.Org
		}
		if f.Bday == "" {
			f.Bday = it.Card.Bday
		}
		if f.Nickname == "" {
			f.Nickname = it.Card.Nickname
		}
		if f.Title == "" {
			f.Title = it.Card.Title
		}
		if f.Address == "" {
			f.Address = it.Card.Address
		}
		if it.Card.Favorite {
			f.Favorite = true
		}
		for _, tel := range it.Card.Tels {
			addTel(tel)
		}
		for _, email := range it.Card.Emails {
			addEmail(email)
		}
		addTags(it.Card.Categories)
		if it.Card.Note != "" && !containsStr(notes, it.Card.Note) {
			notes = append(notes, it.Card.Note)
		}
	}
	f.Note = strings.Join(notes, "；")
	return f, mergedUIDs
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// IsInvalid 判断无效联系人：无姓名、无电话、无邮箱。
func IsInvalid(c vcard.Card) bool {
	return strings.TrimSpace(c.FN) == "" && len(c.Tels) == 0 && len(c.Emails) == 0
}

// NeedsNormalize 返回联系人中规范化后会变化的号码映射（原号码 -> 新号码）。
func NeedsNormalize(c vcard.Card) map[string]string {
	out := map[string]string{}
	for _, tel := range c.Tels {
		if n := NormalizeTel(tel); n != tel {
			out[tel] = n
		}
	}
	return out
}
