package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	s, err := NewStore(filepath.Join(dir, "links.json"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestReplaceAll_Valid(t *testing.T) {
	s := newTestStore(t)
	in := Data{
		Categories: []Category{
			{ID: "c1", Name: "工具", ParentID: ""},
			{ID: "c2", Name: "子", ParentID: "c1"},
		},
		Links: []Link{
			{ID: "l1", Href: "https://a.com", Title: "A", CategoryID: "c1"},
		},
	}
	if err := s.ReplaceAll(in); err != nil {
		t.Fatalf("合法数据应通过: %v", err)
	}
	cs, ls := s.List()
	if len(cs) != 2 || len(ls) != 1 {
		t.Fatalf("数据未写入: 分类=%d 链接=%d", len(cs), len(ls))
	}
}

func TestReplaceAll_BadRef(t *testing.T) {
	s := newTestStore(t)
	in := Data{
		Categories: []Category{{ID: "c1", Name: "工具"}},
		Links:      []Link{{ID: "l1", Href: "https://a.com", CategoryID: "nope"}},
	}
	if err := s.ReplaceAll(in); err == nil {
		t.Fatal("坏分类引用应被拒绝")
	}
}

func TestReplaceAll_Cycle(t *testing.T) {
	s := newTestStore(t)
	in := Data{Categories: []Category{
		{ID: "c1", Name: "A", ParentID: "c2"},
		{ID: "c2", Name: "B", ParentID: "c1"},
	}}
	if err := s.ReplaceAll(in); err == nil {
		t.Fatal("循环引用应被拒绝")
	}
}

func TestReplaceAll_TooDeep(t *testing.T) {
	s := newTestStore(t)
	// 6 层允许
	deep := []Category{}
	prev := ""
	for i := 1; i <= 6; i++ {
		c := Category{ID: "c" + string(rune('0'+i)), Name: string(rune('0' + i)), ParentID: prev}
		deep = append(deep, c)
		prev = c.ID
	}
	if err := s.ReplaceAll(Data{Categories: deep}); err != nil {
		t.Fatalf("6 层应允许: %v", err)
	}
	// 7 层拒绝
	deep7 := []Category{}
	prev = ""
	for i := 1; i <= 7; i++ {
		c := Category{ID: "d" + string(rune('0'+i)), Name: string(rune('0' + i)), ParentID: prev}
		deep7 = append(deep7, c)
		prev = c.ID
	}
	if err := s.ReplaceAll(Data{Categories: deep7}); err == nil {
		t.Fatal("7 层应被拒绝")
	}
}

func TestReplaceAll_DupID(t *testing.T) {
	s := newTestStore(t)
	in := Data{Categories: []Category{
		{ID: "c1", Name: "A"},
		{ID: "c1", Name: "B"},
	}}
	if err := s.ReplaceAll(in); err == nil {
		t.Fatal("重复分类 ID 应被拒绝")
	}
}

func TestSyncHandler(t *testing.T) {
	os.Setenv("LINKS_ADMIN_PASSWORD", "testpw")
	defer os.Unsetenv("LINKS_ADMIN_PASSWORD")
	s := newTestStore(t)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/links/sync", func(w http.ResponseWriter, r *http.Request) {
		if !adminOK(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<20)
		var data Data
		if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
			return
		}
		if err := s.ReplaceAll(data); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	send := func(pw, body string) int {
		req := httptest.NewRequest("POST", "/api/links/sync", bytes.NewReader([]byte(body)))
		req.Header.Set("Content-Type", "application/json")
		if pw != "" {
			req.Header.Set("X-Admin-Password", pw)
		}
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		return rr.Code
	}

	if code := send("", `{"categories":[],"links":[]}`); code != http.StatusUnauthorized {
		t.Fatalf("无密码应 401, got %d", code)
	}
	if code := send("testpw", `{"categories":[{"id":"c1","name":"ok","parentId":""}],"links":[{"id":"l1","href":"https://x.com","title":"x","categoryId":"c1"}]}`); code != http.StatusOK {
		t.Fatalf("合法同步应 200, got %d", code)
	}
	if s.realLen() != 1 {
		t.Fatalf("同步后应有 1 个分类, got %d", s.realLen())
	}
	if code := send("testpw", `{"categories":[],"links":[{"id":"l9","href":"","title":"x","categoryId":""}]}`); code != http.StatusBadRequest {
		t.Fatalf("空地址应 400, got %d", code)
	}
}

func (s *Store) realLen() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.data.Categories)
}