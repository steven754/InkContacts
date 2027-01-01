package carddav

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/steven754/InkContacts/internal/store"
)

type delayedBody struct {
	io.Reader
	before func()
}

func (d *delayedBody) Read(p []byte) (int, error) {
	if d.before != nil {
		f := d.before
		d.before = nil
		f()
	}
	return d.Reader.Read(p)
}

func TestConcurrentWriteAndStaleDelete(t *testing.T) {
	s, _ := store.New(t.TempDir())
	h := Handler{Store: s}
	old, e := s.Put("admin", "test-1", []byte(testVCF))
	if e != nil {
		t.Fatal(e)
	}
	put := func(body io.Reader) int {
		req := httptest.NewRequest("PUT", "/", body)
		req.Header.Set("If-Match", old.ETag)
		w := httptest.NewRecorder()
		h.putContact(w, req, "admin", "test-1")
		return w.Code
	}
	newer := strings.Replace(testVCF, "张三", "新版", 1)
	slow := &delayedBody{Reader: strings.NewReader(testVCF), before: func() {
		if status := put(strings.NewReader(newer)); status != 204 {
			t.Fatal(status)
		}
	}}
	if status := put(slow); status != 412 {
		t.Fatalf("lost update, status %d", status)
	}
	req := httptest.NewRequest("DELETE", "/", nil)
	req.Header.Set("If-Match", old.ETag)
	w := httptest.NewRecorder()
	h.handleContact(w, req, "admin", "admin", "default", "test-1")
	if w.Code != 412 {
		t.Fatalf("stale delete status %d", w.Code)
	}
	c, e := s.Get("admin", "test-1")
	if e != nil || string(c.Data) != newer || s.CurrentSeq("admin") != 2 {
		t.Fatal("unexpected overwrite or deletion")
	}
	req.Header.Set("If-Match", c.ETag)
	w = httptest.NewRecorder()
	h.handleContact(w, req, "admin", "admin", "default", "test-1")
	if w.Code != 204 {
		t.Fatal(w.Code)
	}
}

func TestOversizedCardDoesNotReplaceOriginal(t *testing.T) {
	s, _ := store.New(t.TempDir())
	h := Handler{Store: s}
	old, err := s.Put("admin", "test-1", []byte(testVCF))
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("PUT", "/", strings.NewReader(strings.Repeat("x", maxCardBytes+1)))
	r.ContentLength = -1
	w := httptest.NewRecorder()
	h.putContact(w, r, "admin", "test-1")
	if w.Code != 413 {
		t.Fatal(w.Code)
	}
	c, err := s.Get("admin", "test-1")
	if err != nil || c.ETag != old.ETag || s.CurrentSeq("admin") != 1 {
		t.Fatal("oversize PUT changed original")
	}
}
