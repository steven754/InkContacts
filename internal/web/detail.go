package web

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"strings"

	"github.com/steven754/InkContacts/internal/vcard"
)

// detailPage 联系人详情页：全部字段 + 修改历史 + 编辑/删除/收藏操作。
func (h *Handler) detailPage(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	base := basePath(r)
	uid := sanitizeUID(r.URL.Query().Get("uid"))
	c, err := h.Store.Get(user, uid)
	if err != nil {
		http.Error(w, "联系人不存在", http.StatusNotFound)
		return
	}
	cards := vcard.Parse(string(c.Data))
	if len(cards) == 0 {
		http.Error(w, "联系人数据无法解析", http.StatusInternalServerError)
		return
	}
	card := cards[0]
	rows, _, _ := h.loadRows(user)
	var rw row
	for _, item := range rows {
		if item.UID == uid {
			rw = item
		}
	}
	history, _ := h.Store.ListHistory(user, uid)
	type historyRow struct{ At, Op, Source, Name string }
	var histRows []historyRow
	for _, e := range history {
		histRows = append(histRows, historyRow{
			At:     e.At.Local().Format("2006-01-02 15:04"),
			Op:     opLabel(e.Op),
			Source: sourceLabel(e.Source),
			Name:   e.Name,
		})
	}
	data := map[string]any{
		"User": user, "Base": base, "Count": len(rows),
		"Active": "contacts", "IsAdmin": h.Auth.IsPrimary(user),
		"ShowShared": h.showShared(user),
		"UID":        uid, "Card": card, "Row": rw, "History": histRows,
		"HasPhoto": card.Photo != "",
	}
	if r.URL.Query().Get("ok") == "saved" {
		data["Notice"] = "联系人已保存，手机端会自动同步。"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = h.detailTmpl.Execute(w, data)
}

func opLabel(op string) string {
	switch op {
	case "create":
		return "新建"
	case "update":
		return "修改"
	case "delete":
		return "删除"
	case "restore":
		return "从回收站恢复"
	case "import":
		return "导入"
	default:
		return op
	}
}

func sourceLabel(source string) string {
	switch source {
	case "web":
		return "网页"
	case "carddav":
		return "手机同步"
	case "import":
		return "文件导入"
	default:
		return "系统"
	}
}

// contactPhoto 输出联系人头像图片（列表/详情 <img> 用，避免把 base64 塞进页面）。
func (h *Handler) contactPhoto(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	uid := sanitizeUID(r.URL.Query().Get("uid"))
	c, err := h.Store.Get(user, uid)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	cards := vcard.Parse(string(c.Data))
	if len(cards) == 0 || cards[0].Photo == "" {
		http.NotFound(w, r)
		return
	}
	mime, b64, ok := strings.Cut(cards[0].Photo, ";base64,")
	if !ok {
		http.NotFound(w, r)
		return
	}
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", strings.TrimPrefix(mime, "data:"))
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(data)
}

// processAvatar 把上传图片裁成方形、缩到 256×256、压成 JPEG，返回 data URI。
func processAvatar(r io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(r, 10<<20))
	if err != nil {
		return "", err
	}
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		// image.Decode 需要注册解码器，显式尝试三种格式
		img, err = decodeImage(data)
		if err != nil {
			return "", fmt.Errorf("无法识别图片（支持 JPG/PNG/GIF）")
		}
		_ = format
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	side := w
	if h < side {
		side = h
	}
	x0 := bounds.Min.X + (w-side)/2
	y0 := bounds.Min.Y + (h-side)/2
	const size = 256
	out := image.NewRGBA(image.Rect(0, 0, size, size))
	// 双线性采样缩放（够用且无第三方依赖）
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			sx := float64(x0) + (float64(x)+0.5)*float64(side)/size - 0.5
			sy := float64(y0) + (float64(y)+0.5)*float64(side)/size - 0.5
			out.Set(x, y, bilinear(img, sx, sy))
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 82}); err != nil {
		return "", err
	}
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

func decodeImage(data []byte) (image.Image, error) {
	if img, err := jpeg.Decode(bytes.NewReader(data)); err == nil {
		return img, nil
	}
	if img, err := png.Decode(bytes.NewReader(data)); err == nil {
		return img, nil
	}
	return gif.Decode(bytes.NewReader(data))
}

func bilinear(img image.Image, fx, fy float64) color.Color {
	b := img.Bounds()
	x0, y0 := int(fx), int(fy)
	dx, dy := fx-float64(x0), fy-float64(y0)
	clamp := func(x, y int) (int, int) {
		if x < b.Min.X {
			x = b.Min.X
		}
		if y < b.Min.Y {
			y = b.Min.Y
		}
		if x >= b.Max.X {
			x = b.Max.X - 1
		}
		if y >= b.Max.Y {
			y = b.Max.Y - 1
		}
		return x, y
	}
	sample := func(x, y int) (r, g, bl, a float64) {
		x, y = clamp(x, y)
		rr, gg, bb, aa := img.At(x, y).RGBA()
		return float64(rr), float64(gg), float64(bb), float64(aa)
	}
	r00, g00, b00, a00 := sample(x0, y0)
	r10, g10, b10, a10 := sample(x0+1, y0)
	r01, g01, b01, a01 := sample(x0, y0+1)
	r11, g11, b11, a11 := sample(x0+1, y0+1)
	lerp := func(v00, v10, v01, v11 float64) uint16 {
		top := v00*(1-dx) + v10*dx
		bottom := v01*(1-dx) + v11*dx
		return uint16(top*(1-dy) + bottom*dy)
	}
	return color.RGBA64{
		R: lerp(r00, r10, r01, r11), G: lerp(g00, g10, g01, g11),
		B: lerp(b00, b10, b01, b11), A: lerp(a00, a10, a01, a11),
	}
}
