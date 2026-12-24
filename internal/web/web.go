// Package web 提供简单网页管理界面（内嵌 HTML），复用 Basic Auth。
package web

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"strings"

	"github.com/steven754/InkContacts/internal/auth"
	"github.com/steven754/InkContacts/internal/store"
	"github.com/steven754/InkContacts/internal/vcard"
)

//go:embed templates/index.html
var indexHTML string

// Handler 是网页管理界面处理器。
type Handler struct {
	Store *store.Store
	Auth  *auth.Authenticator
	tmpl  *template.Template
}

func New(s *store.Store, a *auth.Authenticator) (*Handler, error) {
	tmpl, err := template.New("index").Parse(indexHTML)
	if err != nil {
		return nil, err
	}
	return &Handler{Store: s, Auth: a, tmpl: tmpl}, nil
}

// Register 把网页路由挂到 mux（/、/import、/export、/delete）。
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", h.Auth.RequireAuth(h.index))
	mux.HandleFunc("POST /import", h.Auth.RequireAuth(h.importVCF))
	mux.HandleFunc("GET /export", h.Auth.RequireAuth(h.exportVCF))
	mux.HandleFunc("POST /delete", h.Auth.RequireAuth(h.deleteContact))
}

type row struct {
	UID    string
	FN     string
	Tels   []string
	Emails []string
}

func (h *Handler) currentUser(r *http.Request) string {
	user, _ := h.Auth.Authenticate(r)
	return user
}

func (h *Handler) index(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	contacts, err := h.Store.List(user)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	rows := make([]row, 0, len(contacts))
	for _, c := range contacts {
		rw := row{UID: c.UID, FN: c.UID}
		if cards := vcard.Parse(string(c.Data)); len(cards) > 0 {
			if cards[0].FN != "" {
				rw.FN = cards[0].FN
			}
			rw.Tels = cards[0].Tels
			rw.Emails = cards[0].Emails
		}
		rows = append(rows, rw)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = h.tmpl.Execute(w, map[string]any{"User": user, "Contacts": rows})
}

// importVCF 导入 .vcf 文件（可含多张卡片）；无 UID 的卡片按内容哈希生成 UID。
func (h *Handler) importVCF(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	file, _, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "missing file", http.StatusBadRequest)
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 20<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	for _, card := range vcard.Parse(string(data)) {
		uid := sanitizeUID(card.UID)
		if uid == "" {
			sum := sha256.Sum256([]byte(card.Raw))
			uid = "imported-" + hex.EncodeToString(sum[:8])
		}
		if _, err := h.Store.Put(user, uid, []byte(card.Raw)); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (h *Handler) exportVCF(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	contacts, err := h.Store.List(user)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/vcard; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="inkcontacts.vcf"`)
	for _, c := range contacts {
		_, _ = w.Write(c.Data)
		if !strings.HasSuffix(string(c.Data), "\n") {
			fmt.Fprintln(w)
		}
	}
}

func (h *Handler) deleteContact(w http.ResponseWriter, r *http.Request) {
	user := h.currentUser(r)
	uid := r.FormValue("uid")
	if uid == "" {
		http.Error(w, "missing uid", http.StatusBadRequest)
		return
	}
	if err := h.Store.Delete(user, uid); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func sanitizeUID(uid string) string {
	var b strings.Builder
	for _, ch := range uid {
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9',
			ch == '-', ch == '_', ch == '.':
			b.WriteRune(ch)
		default:
			b.WriteRune('-')
		}
	}
	return strings.Trim(b.String(), ".-")
}
