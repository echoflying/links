package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestIsPrivateHost(t *testing.T) {
	cases := map[string]bool{
		"localhost":          true,
		"127.0.0.1":          true,
		"192.168.3.103":      true,
		"10.0.0.5":           true,
		"172.16.0.1":         true,
		"example.com":        false,
		"www.google.com":     false,
		"8.8.8.8":            false,
	}
	for host, want := range cases {
		if got := isPrivateHost(host); got != want {
			t.Errorf("isPrivateHost(%s) = %v, want %v", host, got, want)
		}
	}
}

func TestCheckURL(t *testing.T) {
	// 内网地址：跳过
	ok, st, err, skipped := checkURL("https://192.168.3.103:5244/")
	if !skipped {
		t.Fatalf("内网应跳过, got ok=%v st=%d err=%s", ok, st, err)
	}
	// 不可达域名
	ok, _, _, skipped = checkURL("https://nonexistent-domain-xyz-abc123.invalid/")
	if skipped || ok {
		t.Fatalf("不存在域名应不可达且不跳过, ok=%v", ok)
	}
	// 可达站点（example.com 稳定）
	ok, st, _, skipped = checkURL("https://example.com/")
	if skipped || !ok {
		t.Fatalf("example.com 应可达, ok=%v st=%d", ok, st)
	}
}

func TestCheckHandler(t *testing.T) {
	os.Setenv("LINKS_ADMIN_PASSWORD", "tpw")
	defer os.Unsetenv("LINKS_ADMIN_PASSWORD")
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/links/check", func(w http.ResponseWriter, r *http.Request) {
		if !adminOK(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
		var req struct {
			URLs []string `json:"urls"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "bad json")
			return
		}
		if len(req.URLs) == 0 {
			writeErr(w, http.StatusBadRequest, "empty")
			return
		}
		type result struct {
			URL     string `json:"url"`
			OK      bool   `json:"ok"`
			Skipped bool   `json:"skipped"`
		}
		var results []result
		for _, u := range req.URLs {
			ok, _, _, sk := checkURL(u)
			results = append(results, result{URL: u, OK: ok, Skipped: sk})
		}
		writeJSON(w, http.StatusOK, map[string]any{"results": results})
	})
	body := `{"urls":["https://192.168.1.1/","https://example.com/"]}`
	req := httptest.NewRequest("POST", "/api/links/check", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Admin-Password", "tpw")
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	var out struct {
		Results []struct {
			URL     string `json:"url"`
			OK      bool   `json:"ok"`
			Skipped bool   `json:"skipped"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Results) != 2 {
		t.Fatalf("results = %d", len(out.Results))
	}
	if !out.Results[0].Skipped {
		t.Error("内网应 skipped")
	}
	if !out.Results[1].OK {
		t.Error("example.com 应可达")
	}
}
