package web

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/steven754/InkContacts/internal/organize"
	"github.com/steven754/InkContacts/internal/store"
	"github.com/steven754/InkContacts/internal/vcard"
)

// --- 回收站与快照 ---

type trashRow struct {
	ID        string
	UID       string
	FN        string
	Meta      string
	DeletedAt string
	DaysLeft  int
}

type snapshotRow struct {
	ID      string
	Label   string
	Count   int
	Created string
	Auto    bool
}

func (h *Handler) trashPage(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	rows, _, _ := h.loadRows(user)
	items, err := h.Store.ListTrash(user)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	trash := make([]trashRow, 0, len(items))
	for _, it := range items {
		tr := trashRow{ID: it.ID, UID: it.UID, FN: "（未命名联系人）",
			DeletedAt: it.DeletedAt.Local().Format("2006-01-02 15:04")}
		if cards := vcard.Parse(string(it.Data)); len(cards) > 0 {
			if cards[0].FN != "" {
				tr.FN = cards[0].FN
			}
			tr.Meta = strings.Join(append(cards[0].Tels, cards[0].Emails...), " · ")
		}
		left := 30 - int(time.Since(it.DeletedAt).Hours()/24)
		if left < 0 {
			left = 0
		}
		tr.DaysLeft = left
		trash = append(trash, tr)
	}
	snaps, _ := h.Store.ListSnapshots(user)
	snapRows := make([]snapshotRow, 0, len(snaps))
	for _, sn := range snaps {
		snapRows = append(snapRows, snapshotRow{
			ID: sn.ID, Label: sn.Label, Count: sn.Count, Auto: sn.Auto,
			Created: sn.Created.Local().Format("2006-01-02 15:04"),
		})
	}
	data := map[string]any{
		"User": user, "Base": basePath(r), "Count": len(rows),
		"Active": "trash", "IsAdmin": h.Auth.IsPrimary(user),
		"Trash": trash, "Snapshots": snapRows, "ShowShared": h.showShared(user),
	}
	switch r.URL.Query().Get("ok") {
	case "restored":
		data["Notice"] = "联系人已恢复，手机端会自动同步回来。"
	case "purged":
		data["Notice"] = "已彻底删除。"
	case "emptied":
		data["Notice"] = "回收站已清空。"
	case "snapshot":
		data["Notice"] = "快照已创建。"
	case "snap-restored":
		data["Notice"] = "已恢复到快照状态（恢复前的状态已自动备份为新快照）。"
	case "snap-deleted":
		data["Notice"] = "快照已删除。"
	}
	if r.URL.Query().Get("err") != "" {
		data["Error"] = "操作失败，请刷新后重试。"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = h.trashTmpl.Execute(w, data)
}

func (h *Handler) trashAction(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	base := basePath(r)
	action := strings.TrimPrefix(r.URL.Path, base+"/trash/")
	id := r.FormValue("id")
	var err error
	ok := ""
	switch action {
	case "restore":
		err, ok = h.Store.RestoreTrash(user, id), "restored"
	case "purge":
		err, ok = h.Store.PurgeTrash(user, id), "purged"
	case "empty":
		_, err = h.Store.EmptyTrash(user)
		ok = "emptied"
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Redirect(w, r, base+"/trash?err=1", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, base+"/trash?ok="+ok, http.StatusSeeOther)
}

func (h *Handler) snapshotAction(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	base := basePath(r)
	action := strings.TrimPrefix(r.URL.Path, base+"/snapshot/")
	id := r.FormValue("id")
	var err error
	ok := ""
	switch action {
	case "create":
		label := strings.TrimSpace(r.FormValue("label"))
		if label == "" {
			label = "手动快照"
		}
		_, err = h.Store.CreateSnapshot(user, label, false)
		ok = "snapshot"
	case "restore":
		err, ok = h.Store.RestoreSnapshot(user, id), "snap-restored"
	case "delete":
		err, ok = h.Store.DeleteSnapshot(user, id), "snap-deleted"
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Redirect(w, r, base+"/trash?err=1", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, base+"/trash?ok="+ok, http.StatusSeeOther)
}

// --- 智能整理 ---

type dupGroupView struct {
	Reasons string
	Items   []row
}

func (h *Handler) organizeItems(user string) ([]organize.Item, error) {
	contacts, err := h.Store.List(user)
	if err != nil {
		return nil, err
	}
	var items []organize.Item
	for _, c := range contacts {
		cards := vcard.Parse(string(c.Data))
		if len(cards) == 0 || cards[0].Group {
			continue
		}
		items = append(items, organize.Item{UID: c.UID, Card: cards[0]})
	}
	return items, nil
}

func (h *Handler) organizePage(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	rows, _, _ := h.loadRows(user)
	rowByUID := map[string]row{}
	for _, rw := range rows {
		rowByUID[rw.UID] = rw
	}
	items, err := h.organizeItems(user)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var groups []dupGroupView
	for _, g := range organize.FindDuplicates(items) {
		view := dupGroupView{Reasons: strings.Join(g.Reasons, "、")}
		for _, it := range g.Items {
			view.Items = append(view.Items, rowByUID[it.UID])
		}
		groups = append(groups, view)
	}
	normalizeCount := 0
	var invalid []row
	for _, it := range items {
		if len(organize.NeedsNormalize(it.Card)) > 0 {
			normalizeCount++
		}
		if organize.IsInvalid(it.Card) {
			invalid = append(invalid, rowByUID[it.UID])
		}
	}
	data := map[string]any{
		"User": user, "Base": basePath(r), "Count": len(rows),
		"Active": "organize", "IsAdmin": h.Auth.IsPrimary(user),
		"Groups": groups, "NormalizeCount": normalizeCount, "Invalid": invalid, "ShowShared": h.showShared(user),
	}
	switch r.URL.Query().Get("ok") {
	case "merged":
		data["Notice"] = "合并完成。被合并的联系人已进回收站，合并前状态已自动快照，可随时找回。"
	case "normalized":
		data["Notice"] = "号码规范化完成。"
	case "cleaned":
		data["Notice"] = "无效联系人已移入回收站。"
	}
	if r.URL.Query().Get("err") != "" {
		data["Error"] = "操作失败，请刷新后重试。"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = h.organizeTmpl.Execute(w, data)
}

// organizeMerge 合并一组重复联系人：先快照，保留 keep，其余进回收站。
func (h *Handler) organizeMerge(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	base := basePath(r)
	keepUID := sanitizeUID(r.FormValue("keep"))
	var group []organize.Item
	for _, uid := range r.Form["uid"] {
		uid = sanitizeUID(uid)
		c, err := h.Store.Get(user, uid)
		if err != nil {
			continue
		}
		if cards := vcard.Parse(string(c.Data)); len(cards) > 0 {
			group = append(group, organize.Item{UID: uid, Card: cards[0]})
		}
	}
	if len(group) < 2 || keepUID == "" {
		http.Redirect(w, r, base+"/organize?err=1", http.StatusSeeOther)
		return
	}
	if _, err := h.Store.CreateSnapshot(user, "合并前自动快照", false); err != nil {
		http.Redirect(w, r, base+"/organize?err=1", http.StatusSeeOther)
		return
	}
	fields, mergedUIDs := organize.MergeFields(group, keepUID)
	keep, err := h.Store.Get(user, keepUID)
	if err != nil {
		http.Redirect(w, r, base+"/organize?err=1", http.StatusSeeOther)
		return
	}
	if _, err := h.Store.PutWithSource(user, keepUID, []byte(vcard.Update(string(keep.Data), keepUID, fields)), "web"); err != nil {
		http.Redirect(w, r, base+"/organize?err=1", http.StatusSeeOther)
		return
	}
	for _, uid := range mergedUIDs {
		_ = h.Store.DeleteWithSource(user, uid, "web") // 进回收站，可恢复
	}
	http.Redirect(w, r, base+"/organize?ok=merged", http.StatusSeeOther)
}

func (h *Handler) organizeNormalize(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	base := basePath(r)
	items, err := h.organizeItems(user)
	if err != nil {
		http.Redirect(w, r, base+"/organize?err=1", http.StatusSeeOther)
		return
	}
	if _, err := h.Store.CreateSnapshot(user, "号码规范化前自动快照", false); err != nil {
		http.Redirect(w, r, base+"/organize?err=1", http.StatusSeeOther)
		return
	}
	for _, it := range items {
		changes := organize.NeedsNormalize(it.Card)
		if len(changes) == 0 {
			continue
		}
		fields := cardToFields(it.Card)
		for i, tel := range fields.Tels {
			if n, ok := changes[tel]; ok {
				fields.Tels[i] = n
			}
		}
		c, err := h.Store.Get(user, it.UID)
		if err != nil {
			continue
		}
		_, _ = h.Store.PutWithSource(user, it.UID, []byte(vcard.Update(string(c.Data), it.UID, fields)), "web")
	}
	http.Redirect(w, r, base+"/organize?ok=normalized", http.StatusSeeOther)
}

func (h *Handler) organizeCleanInvalid(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	base := basePath(r)
	items, err := h.organizeItems(user)
	if err != nil {
		http.Redirect(w, r, base+"/organize?err=1", http.StatusSeeOther)
		return
	}
	for _, it := range items {
		if organize.IsInvalid(it.Card) {
			_ = h.Store.DeleteWithSource(user, it.UID, "web")
		}
	}
	http.Redirect(w, r, base+"/organize?ok=cleaned", http.StatusSeeOther)
}

func cardToFields(c vcard.Card) vcard.Fields {
	return vcard.Fields{
		FN: c.FN, Nickname: c.Nickname, Tels: c.Tels, Emails: c.Emails, Org: c.Org,
		Title: c.Title, Address: c.Address,
		Bday: c.Bday, Note: c.Note, Categories: c.Categories, Favorite: c.Favorite,
	}
}

// --- 批量操作与收藏 ---

func (h *Handler) bulkAction(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	base := basePath(r)
	action := r.FormValue("action")
	var uids []string
	for _, uid := range r.Form["uid"] {
		if uid = sanitizeUID(uid); uid != "" {
			uids = append(uids, uid)
		}
	}
	if len(uids) == 0 {
		http.Redirect(w, r, base+"/?err=bulk", http.StatusSeeOther)
		return
	}
	switch action {
	case "delete":
		for _, uid := range uids {
			_ = h.Store.DeleteWithSource(user, uid, "web")
		}
		http.Redirect(w, r, base+"/?ok=bulk-deleted&n="+strconv.Itoa(len(uids)), http.StatusSeeOther)
	case "tag":
		tag := strings.TrimSpace(r.FormValue("tag"))
		if tag == "" {
			http.Redirect(w, r, base+"/?err=bulk", http.StatusSeeOther)
			return
		}
		for _, uid := range uids {
			c, err := h.Store.Get(user, uid)
			if err != nil {
				continue
			}
			cards := vcard.Parse(string(c.Data))
			if len(cards) == 0 {
				continue
			}
			fields := cardToFields(cards[0])
			found := false
			for _, t := range fields.Categories {
				if t == tag {
					found = true
				}
			}
			if !found {
				fields.Categories = append(fields.Categories, tag)
				_, _ = h.Store.PutWithSource(user, uid, []byte(vcard.Update(string(c.Data), uid, fields)), "web")
			}
		}
		http.Redirect(w, r, base+"/?ok=bulk-tagged&n="+strconv.Itoa(len(uids)), http.StatusSeeOther)
	case "move-shared":
		// 批量移动（复制）到家庭共享通讯录：需共享可编辑权限
		if h.Auth.SharedPerm(user) != "edit" {
			http.Redirect(w, r, base+"/?err=bulk", http.StatusSeeOther)
			return
		}
		_ = h.Store.EnsureUserDir(store.SharedUser)
		n := 0
		for _, uid := range uids {
			if c, err := h.Store.Get(user, uid); err == nil {
				if _, err := h.Store.PutWithSource(store.SharedUser, uid, c.Data, "web"); err == nil {
					n++
				}
			}
		}
		http.Redirect(w, r, base+"/?ok=bulk-shared&n="+strconv.Itoa(n), http.StatusSeeOther)
	case "export":
		w.Header().Set("Content-Type", "text/vcard; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="inkcontacts-selected.vcf"`)
		for _, uid := range uids {
			if c, err := h.Store.Get(user, uid); err == nil {
				_, _ = w.Write(c.Data)
				if !strings.HasSuffix(string(c.Data), "\n") {
					fmt.Fprintln(w)
				}
			}
		}
	default:
		http.Redirect(w, r, base+"/?err=bulk", http.StatusSeeOther)
	}
}

func (h *Handler) toggleFavorite(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	uid := sanitizeUID(r.FormValue("uid"))
	c, err := h.Store.Get(user, uid)
	if err != nil {
		http.Redirect(w, r, basePath(r)+"/?err=bulk", http.StatusSeeOther)
		return
	}
	cards := vcard.Parse(string(c.Data))
	if len(cards) == 0 {
		http.Redirect(w, r, basePath(r)+"/?err=bulk", http.StatusSeeOther)
		return
	}
	fields := cardToFields(cards[0])
	fields.Favorite = !fields.Favorite
	_, _ = h.Store.PutWithSource(user, uid, []byte(vcard.Update(string(c.Data), uid, fields)), "web")
	if r.FormValue("return") == "detail" {
		http.Redirect(w, r, basePath(r)+"/contact?uid="+uid, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, basePath(r)+"/", http.StatusSeeOther)
}

// --- 生日提醒 ---

type birthdayRow struct {
	FN   string
	Date string // MM-DD
	Days int    // 距今天数，0 为今天
}

// upcomingBirthdays 返回未来 days 天内过生日的联系人（按日期排序）。
func upcomingBirthdays(rows []row, now time.Time, days int) []birthdayRow {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	var out []birthdayRow
	for _, rw := range rows {
		if len(rw.Bday) != 10 {
			continue
		}
		month, err1 := strconv.Atoi(rw.Bday[5:7])
		day, err2 := strconv.Atoi(rw.Bday[8:10])
		if err1 != nil || err2 != nil {
			continue
		}
		next := time.Date(now.Year(), time.Month(month), day, 0, 0, 0, 0, now.Location())
		if next.Before(today) {
			next = next.AddDate(1, 0, 0)
		}
		diff := int(next.Sub(today).Hours() / 24)
		if diff <= days {
			out = append(out, birthdayRow{
				FN: rw.FN, Days: diff,
				Date: fmt.Sprintf("%d月%d日", month, day),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Days < out[j].Days })
	return out
}

// --- 设备专用密码（同步设置页） ---

func (h *Handler) deviceCreate(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	name := strings.TrimSpace(r.FormValue("device_name"))
	password, err := h.Auth.AddDevice(user, name)
	if err != nil {
		h.renderSync(w, r, map[string]any{"Error": "生成设备密码失败：" + err.Error()})
		return
	}
	h.renderSync(w, r, map[string]any{
		"GeneratedDevice": name, "GeneratedPassword": password,
		"Notice": "设备专用密码已生成，只显示这一次，请立即填到该设备的 CardDAV 账户里。",
	})
}

func (h *Handler) deviceRevoke(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	if err := h.Auth.RevokeDevice(user, r.FormValue("device_name")); err != nil {
		h.renderSync(w, r, map[string]any{"Error": "吊销失败：" + err.Error()})
		return
	}
	h.renderSync(w, r, map[string]any{"Notice": "设备密码已吊销，该设备将无法再同步。"})
}

// --- 家庭共享通讯录 ---

func (h *Handler) sharedPage(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	isAdmin := h.Auth.IsPrimary(user)
	perm := h.Auth.SharedPerm(user)
	enabled, perms := h.Auth.SharedConfig()
	myRows, _, _ := h.loadRows(user)
	sharedRows, _, _ := h.loadRows(store.SharedUser)
	data := map[string]any{
		"User": user, "Base": basePath(r), "Count": len(myRows),
		"Active": "shared", "IsAdmin": isAdmin,
		"Enabled": enabled, "Perm": perm, "CanEdit": perm == "edit",
		"Contacts": sharedRows, "SharedCount": len(sharedRows), "ShowShared": true,
	}
	if isAdmin {
		type memberRow struct{ ID, Perm string }
		var members []memberRow
		for _, info := range h.Auth.ListUsers() {
			if info.Primary {
				continue
			}
			members = append(members, memberRow{ID: info.ID, Perm: perms[info.ID]})
		}
		data["Members"] = members
	}
	switch r.URL.Query().Get("ok") {
	case "saved":
		data["Notice"] = "共享联系人已保存，成员手机端会自动同步。"
	case "deleted":
		data["Notice"] = "共享联系人已删除（进共享回收站）。"
	case "config":
		data["Notice"] = "共享设置已保存。"
	}
	if r.URL.Query().Get("err") != "" {
		data["Error"] = "操作失败：权限不足或输入有误。"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = h.sharedTmpl.Execute(w, data)
}

func (h *Handler) sharedSave(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	base := basePath(r)
	if h.Auth.SharedPerm(user) != "edit" {
		http.Redirect(w, r, base+"/shared?err=1", http.StatusSeeOther)
		return
	}
	fields := vcard.Fields{
		FN:       strings.TrimSpace(r.FormValue("fn")),
		Nickname: r.FormValue("nickname"),
		Tels:     r.Form["tel"],
		Emails:   r.Form["email"],
		Org:      r.FormValue("org"),
		Title:    r.FormValue("title"),
		Address:  r.FormValue("address"),
		Bday:     r.FormValue("bday"),
		Note:     r.FormValue("note"),
	}
	if fields.FN == "" {
		http.Redirect(w, r, base+"/shared?err=1", http.StatusSeeOther)
		return
	}
	uid := sanitizeUID(r.FormValue("uid"))
	var data string
	if uid == "" {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		uid = "shared-" + hex.EncodeToString(b[:])
		data = vcard.New(uid, fields)
	} else {
		existing, err := h.Store.Get(store.SharedUser, uid)
		if err != nil {
			http.Redirect(w, r, base+"/shared?err=1", http.StatusSeeOther)
			return
		}
		data = vcard.Update(string(existing.Data), uid, fields)
	}
	if _, err := h.Store.PutWithSource(store.SharedUser, uid, []byte(data), "web"); err != nil {
		http.Redirect(w, r, base+"/shared?err=1", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, base+"/shared?ok=saved", http.StatusSeeOther)
}

func (h *Handler) sharedDelete(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	base := basePath(r)
	if h.Auth.SharedPerm(user) != "edit" {
		http.Redirect(w, r, base+"/shared?err=1", http.StatusSeeOther)
		return
	}
	_ = h.Store.DeleteWithSource(store.SharedUser, sanitizeUID(r.FormValue("uid")), "web")
	http.Redirect(w, r, base+"/shared?ok=deleted", http.StatusSeeOther)
}

// sharedConfig 管理员保存共享开关与成员权限。
func (h *Handler) sharedConfig(w http.ResponseWriter, r *http.Request) {
	base := basePath(r)
	enabled := r.FormValue("enabled") == "on"
	perms := map[string]string{}
	for key, values := range r.Form {
		if strings.HasPrefix(key, "perm_") && len(values) > 0 {
			perms[strings.TrimPrefix(key, "perm_")] = values[0]
		}
	}
	if err := h.Auth.SetSharedConfig(enabled, perms); err != nil {
		http.Redirect(w, r, base+"/shared?err=1", http.StatusSeeOther)
		return
	}
	_ = h.Store.EnsureUserDir(store.SharedUser)
	http.Redirect(w, r, base+"/shared?ok=config", http.StatusSeeOther)
}

// dismissAlert 关闭首页批量删除告警。
func (h *Handler) dismissAlert(w http.ResponseWriter, r *http.Request) {
	h.Store.ClearAlert(h.currentUser(r))
	http.Redirect(w, r, basePath(r)+"/", http.StatusSeeOther)
}

// showShared 决定侧边栏是否显示共享入口：已开启或管理员（需入口去开启）。
func (h *Handler) showShared(user string) bool {
	enabled, _ := h.Auth.SharedConfig()
	return enabled || h.Auth.IsPrimary(user)
}
