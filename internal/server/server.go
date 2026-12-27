// Package server는 대시보드와 상태 API를 제공한다.
package server

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
	"github.com/songyu0608/gh-ci-monitor/internal/secret"
	"github.com/songyu0608/gh-ci-monitor/internal/web"
)

type Backend interface {
	Snapshot() model.Snapshot
	Refresh() bool
}

type Options struct {
	LoopbackOnly bool         // Host 헤더가 이 컴퓨터를 가리킬 때만 응답한다
	Password     secret.Value // 비어 있지 않으면 Basic 인증을 요구한다. 사용자 이름은 보지 않는다
}

func New(b Backend, opt Options) http.Handler {
	// 첫 조회 전에 서버가 바뀌어도 탭의 모드와 실행 ID는 처음 받은 HTML로 고정한다.
	mode := "private"
	if b.Snapshot().Demo {
		mode = "demo"
	}
	session := rand.Text()
	index, err := fs.ReadFile(web.Files(), "index.html")
	if err != nil {
		panic(err) // 내장 파일 누락
	}
	attrs := fmt.Sprintf(`data-mode="%s" data-session="%s"`, mode, session)
	index = bytes.Replace(index, []byte(`data-mode="static"`), []byte(attrs), 1)
	app := http.NewServeMux()
	app.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(index)
	})
	app.Handle("GET /", http.FileServerFS(web.Files()))
	// 구버전 탭과 정적 데모가 쓰는 /api/snapshot.json에는 개인용 데이터를 보내지 않는다.
	checkSession := func(w http.ResponseWriter, r *http.Request) bool {
		if r.PathValue("mode") != mode || r.Header.Get("X-GHCM-Session") != session {
			w.WriteHeader(http.StatusConflict)
			return false
		}
		w.Header().Set("X-GHCM-Session", session)
		return true
	}
	app.HandleFunc("GET /api/{mode}/snapshot.json", func(w http.ResponseWriter, r *http.Request) {
		if !checkSession(w, r) {
			return
		}
		snap := b.Snapshot()
		if snap.Demo != (mode == "demo") || snap.Static {
			w.WriteHeader(http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(snap)
	})
	app.HandleFunc("POST /api/{mode}/refresh", func(w http.ResponseWriter, r *http.Request) {
		// 사용자 지정 헤더는 다른 출처에서 CORS 허가 없이 보낼 수 없다.
		if r.Header.Get("X-GHCM-Request") == "" {
			http.Error(w, "허용하지 않는 요청", http.StatusForbidden)
			return
		}
		if !checkSession(w, r) {
			return
		}
		if !b.Refresh() {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})

	root := http.NewServeMux()
	root.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	root.Handle("/", auth(opt.Password, app))
	return headers(hostCheck(opt.LoopbackOnly, root))
}

func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// 막대 높이를 element.style로 지정하는데, 이는 CSP의 인라인 스타일 제한을 받지 않는다.
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func hostCheck(loopbackOnly bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if loopbackOnly && !loopbackHost(r.Host) {
			http.Error(w, "허용하지 않는 Host", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func loopbackHost(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	if len(host) > 1 && host[0] == '[' {
		host = host[1 : len(host)-1]
	}
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

func auth(password secret.Value, next http.Handler) http.Handler {
	if password.Empty() {
		return next
	}
	want := sha256.Sum256([]byte(password.Reveal()))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, p, _ := r.BasicAuth()
		got := sha256.Sum256([]byte(p))
		if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="gh-ci-monitor", charset="UTF-8"`)
			http.Error(w, "인증이 필요합니다", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
