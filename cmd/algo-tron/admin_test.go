package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestAdminLoginRateLimit(t *testing.T) {
	s := testServer(t)
	s.secret = []byte("test signing secret")
	s.adminPassword = strings.Repeat("a", adminPasswordLength)
	for i := 0; i < adminLoginMaxFails; i++ {
		req := httptest.NewRequest("POST", "/api/admin/login", strings.NewReader(`{"password":"bad"}`))
		req.RemoteAddr = "192.0.2.20:1234"
		rr := httptest.NewRecorder()
		s.adminLoginHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d status = %d, want 401", i+1, rr.Code)
		}
	}
	req := httptest.NewRequest("POST", "/api/admin/login", strings.NewReader(`{"password":"bad"}`))
	req.RemoteAddr = "192.0.2.20:5678"
	rr := httptest.NewRecorder()
	s.adminLoginHTTP(rr, req)
	if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") == "" {
		t.Fatalf("rate-limited status = %d, retry-after = %q", rr.Code, rr.Header().Get("Retry-After"))
	}
}

func TestLoadOrCreateAdminPassword(t *testing.T) {
	dir := t.TempDir()
	first, err := loadOrCreateAdminPassword(dir)
	if err != nil {
		t.Fatalf("loadOrCreateAdminPassword: %v", err)
	}
	if len(first) != adminPasswordLength {
		t.Fatalf("password length = %d, want %d", len(first), adminPasswordLength)
	}
	second, err := loadOrCreateAdminPassword(dir)
	if err != nil {
		t.Fatalf("load existing password: %v", err)
	}
	if second != first {
		t.Fatal("admin password changed between loads")
	}
	info, err := os.Stat(dir + "/admin-password")
	if err != nil {
		t.Fatalf("stat admin password: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0600 {
		t.Errorf("admin password mode = %o, want 600", mode)
	}
}

func TestAdminLoginRotatesCookie(t *testing.T) {
	password := strings.Repeat("a", adminPasswordLength)
	s := testServer(t)
	s.secret = []byte("test signing secret")
	s.adminPassword = password

	login := func() string {
		req := httptest.NewRequest("POST", "/api/admin/login", strings.NewReader(`{"password":"`+password+`"}`))
		rr := httptest.NewRecorder()
		s.adminLoginHTTP(rr, req)
		if rr.Code != 200 {
			t.Fatalf("login status = %d, want 200", rr.Code)
		}
		cookies := rr.Result().Cookies()
		if len(cookies) != 1 || cookies[0].Name != adminCookieName {
			t.Fatalf("login cookies = %#v, want one admin cookie", cookies)
		}
		return cookies[0].Value
	}

	first := login()
	second := login()
	if first == second {
		t.Fatal("admin cookie did not rotate on a second login")
	}

	req := httptest.NewRequest("GET", "/api/admin/status", nil)
	req.AddCookie(&http.Cookie{Name: adminCookieName, Value: first})
	rr := httptest.NewRecorder()
	s.adminStatusHTTP(rr, req)
	if rr.Code != 200 {
		t.Fatalf("status request = %d, want 200", rr.Code)
	}
	var response struct {
		Admin bool `json:"admin"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&response); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !response.Admin {
		t.Fatal("valid admin cookie was not accepted")
	}

	bad := httptest.NewRequest("POST", "/api/admin/login", strings.NewReader(`{"password":"`+strings.Repeat("b", adminPasswordLength)+`"}`))
	badRR := httptest.NewRecorder()
	s.adminLoginHTTP(badRR, bad)
	if badRR.Code != 401 {
		t.Fatalf("invalid login status = %d, want 401", badRR.Code)
	}
}

func TestHTTPClientKeyTrustedProxy(t *testing.T) {
	// Loopback proxy honors X-Real-IP and X-Forwarded-For.
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:45678"
	req.Header.Set("X-Real-IP", "203.0.113.10")
	if got := httpClientKey(req); got != "203.0.113.10" {
		t.Fatalf("loopback X-Real-IP = %q, want 203.0.113.10", got)
	}

	req2 := httptest.NewRequest("GET", "/", nil)
	req2.RemoteAddr = "[::1]:45678"
	req2.Header.Set("X-Forwarded-For", "198.51.100.1, 203.0.113.20")
	if got := httpClientKey(req2); got != "203.0.113.20" {
		t.Fatalf("loopback X-Forwarded-For = %q, want 203.0.113.20", got)
	}

	// Non-loopback peer must NOT be able to spoof rate-limit keys.
	req3 := httptest.NewRequest("GET", "/", nil)
	req3.RemoteAddr = "198.51.100.50:45678"
	req3.Header.Set("X-Real-IP", "203.0.113.99")
	req3.Header.Set("X-Forwarded-For", "203.0.113.99")
	if got := httpClientKey(req3); got != "198.51.100.50" {
		t.Fatalf("non-loopback spoofed header = %q, want 198.51.100.50", got)
	}
}

func TestRedactGeoURL(t *testing.T) {
	raw := "https://download.maxmind.com/app/geoip_download?edition_id=GeoLite2-City&license_key=SUPERSECRET&suffix=tar.gz"
	got := redactGeoURL(raw)
	if strings.Contains(got, "SUPERSECRET") {
		t.Fatalf("redactGeoURL leaked secret: %q", got)
	}
	if !strings.HasPrefix(got, "https://download.maxmind.com/app/geoip_download") {
		t.Fatalf("unexpected redacted URL: %q", got)
	}
}
