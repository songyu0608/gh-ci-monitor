// Package server는 대시보드와 상태 API를 제공한다.
package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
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
	app := http.NewServeMux()
	app.Handle("GET /", http.FileServerFS(web.Files()))
	app.HandleFunc("GET /api/snapshot.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(b.Snapshot())
	})
	app.HandleFunc("POST /api/refresh", func(w http.ResponseWriter, r *http.Request) {
		// 사용자 지정 헤더는 다른 출처에서 CORS 허가 없이 보낼 수 없다.
		if r.Header.Get("X-GHCM-Request") == "" {
			http.Error(w, "허용하지 않는 요청", http.StatusForbidden)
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
