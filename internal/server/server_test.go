package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
	"github.com/songyu0608/gh-ci-monitor/internal/secret"
)

type backend struct{ refreshed, accept, demo bool }

func (b *backend) Snapshot() model.Snapshot {
	return model.Snapshot{Demo: b.demo, Repos: []model.RepoStatus{{Name: "private-app"}}}
}
func (b *backend) Refresh() bool { b.refreshed = true; return b.accept }

func do(h http.Handler, method, path, host string, edit func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://"+host+path, nil)
	if edit != nil {
		edit(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// 페이지를 받은 탭처럼 HTML에 지정된 모드와 실행 ID를 읽는다.
func pageSession(t *testing.T, h http.Handler, mode string) string {
	t.Helper()
	w := do(h, "GET", "/", "localhost", nil)
	_, rest, found := strings.Cut(w.Body.String(), `data-mode="`+mode+`" data-session="`)
	id, _, closed := strings.Cut(rest, `"`)
	if w.Code != 200 || !found || !closed || id == "" || !strings.Contains(w.Body.String(), "gh-ci-monitor") {
		t.Fatalf("page: %d, mode=%s", w.Code, mode)
	}
	return id
}

func TestRejectsOtherDashboardSessions(t *testing.T) {
	b := &backend{accept: true}
	h := New(b, Options{})
	current := pageSession(t, h, "private")
	demo := New(&backend{demo: true}, Options{})
	previous := New(&backend{}, Options{})
	for _, tc := range []struct{ mode, id string }{
		{"private", ""},
		{"private", pageSession(t, previous, "private")},
		{"demo", pageSession(t, demo, "demo")},
		{"demo", current},
	} {
		hdr := func(r *http.Request) {
			r.Header.Set("X-GHCM-Request", "1")
			r.Header.Set("X-GHCM-Session", tc.id)
		}
		for method, path := range map[string]string{"GET": "/snapshot.json", "POST": "/refresh"} {
			w := do(h, method, "/api/"+tc.mode+path, "localhost", hdr)
			if w.Code != 409 || w.Body.Len() != 0 || b.refreshed {
				t.Errorf("다른 탭의 %s %s: %d", method, tc.mode, w.Code)
			}
		}
	}
	if w := do(h, "GET", "/api/snapshot.json", "localhost", nil); w.Code != 404 || strings.Contains(w.Body.String(), "private-app") {
		t.Errorf("구버전 데모 탭에 응답: %d", w.Code)
	}
	b.demo = true
	w := do(h, "GET", "/api/private/snapshot.json", "localhost", func(r *http.Request) { r.Header.Set("X-GHCM-Session", current) })
	if w.Code != 409 || w.Body.Len() != 0 {
		t.Errorf("실행 중 모드가 바뀐 응답: %d", w.Code)
	}
}

func TestServesPageAndSnapshot(t *testing.T) {
	h := New(&backend{}, Options{LoopbackOnly: true})
	id := pageSession(t, h, "private")
	w := do(h, "GET", "/api/private/snapshot.json", "localhost:8080", func(r *http.Request) { r.Header.Set("X-GHCM-Session", id) })
	if w.Code != 200 || w.Header().Get("X-GHCM-Session") != id {
		t.Fatalf("상태 응답의 실행 ID가 다르거나 없음: %d", w.Code)
	}
	var s model.Snapshot
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil || len(s.Repos) != 1 {
		t.Errorf("snapshot: %v %s", err, w.Body)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("상태 응답이 캐시에 남으면 안 된다")
	}
}

func TestSecurityHeaders(t *testing.T) {
	w := do(New(&backend{}, Options{}), "GET", "/", "x", nil)
	csp := w.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "script-src 'unsafe") {
		t.Errorf("csp=%q", csp)
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Error("nosniff 없음")
	}
}

// DNS 리바인딩: 외부 사이트가 자기 도메인을 127.0.0.1로 돌려 로컬 모니터를 읽는 공격
func TestLoopbackRejectsForeignHost(t *testing.T) {
	h := New(&backend{}, Options{LoopbackOnly: true})
	id := pageSession(t, h, "private")
	for host, want := range map[string]int{"evil.example": 403, "evil.example:8080": 403, "127.0.0.1.evil.example": 403, "[::1]:8080": 200, "localhost": 200} {
		if w := do(h, "GET", "/api/private/snapshot.json", host, func(r *http.Request) { r.Header.Set("X-GHCM-Session", id) }); w.Code != want {
			t.Errorf("%s: %d, want %d", host, w.Code, want)
		}
	}
}

func TestPasswordProtectsEverythingButHealthz(t *testing.T) {
	h := New(&backend{}, Options{Password: secret.New("correct horse")})
	for _, p := range []string{"/", "/api/private/snapshot.json", "/app.js"} {
		if w := do(h, "GET", p, "x", nil); w.Code != 401 || strings.Contains(w.Body.String(), "private-app") {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	if w := do(h, "GET", "/", "x", func(r *http.Request) { r.SetBasicAuth("any", "wrong") }); w.Code != 401 {
		t.Errorf("틀린 비밀번호: %d", w.Code)
	}
	if w := do(h, "GET", "/", "x", func(r *http.Request) { r.SetBasicAuth("any", "correct horse") }); w.Code != 200 {
		t.Errorf("맞는 비밀번호: %d", w.Code)
	}
	if w := do(h, "GET", "/healthz", "x", nil); w.Code != 200 || strings.TrimSpace(w.Body.String()) != "ok" {
		t.Errorf("healthz: %d %q", w.Code, w.Body)
	}
}

func TestRefreshNeedsCustomHeader(t *testing.T) {
	b := &backend{accept: true}
	h := New(b, Options{})
	id := pageSession(t, h, "private")
	session := func(r *http.Request) { r.Header.Set("X-GHCM-Session", id) }
	if w := do(h, "POST", "/api/private/refresh", "x", session); w.Code != 403 || b.refreshed {
		t.Errorf("다른 사이트의 요청(CSRF)을 막아야 한다: %d", w.Code)
	}
	hdr := func(r *http.Request) { session(r); r.Header.Set("X-GHCM-Request", "1") }
	if w := do(h, "POST", "/api/private/refresh", "x", hdr); w.Code != 202 {
		t.Errorf("code=%d", w.Code)
	}
	b.accept = false
	if w := do(h, "POST", "/api/private/refresh", "x", hdr); w.Code != 429 {
		t.Errorf("code=%d", w.Code)
	}
	if w := do(h, "GET", "/api/private/refresh", "x", hdr); w.Code == 202 {
		t.Error("GET으로 조회를 시작하면 안 된다")
	}
}
