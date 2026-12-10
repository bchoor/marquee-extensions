// Package kit is the little every extension shares: listen address, the shared
// token check, JSON answers, and logging that never carries a path or query
// (those can hold tokens and stream URLs).
package kit

import (
	"crypto/subtle"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Env reads an environment variable, with a default when it is unset or empty.
func Env(name, def string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return def
}

// BaseURL reads a URL variable without a trailing slash.
func BaseURL(name string) string { return strings.TrimRight(Env(name, ""), "/") }

// Host is the host part of a URL, for logs. A URL itself is never logged.
func Host(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

// JSON writes v as the answer.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Fail writes {"error": msg}.
func Fail(w http.ResponseWriter, status int, msg string) {
	JSON(w, status, map[string]string{"error": msg})
}

// Decode reads a JSON request body (at most 64 KB). It answers 400 and returns false when the body is not JSON.
func Decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(v); err != nil {
		Fail(w, http.StatusBadRequest, "a JSON body is required")
		return false
	}
	return true
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(c int) { s.status = c; s.ResponseWriter.WriteHeader(c) }

// Run serves mux on EXTENSION_LISTEN (default defaultAddr). The token is MARQUEE_EXTENSION_TOKEN
// (or the older MARQUEE_PLUGIN_TOKEN); a call without it in X-Marquee-Extension-Token (or the
// older X-Marquee-Plugin-Token) is refused with 401. With no token set the extension will not start,
// unless MARQUEE_EXTENSION_INSECURE=true says it runs where nothing else can reach it.
// Anything the mux has no route for answers a JSON 404.
func Run(name, defaultAddr string, log *slog.Logger, mux *http.ServeMux) {
	// PLUGIN_LISTEN is the name before the rename, read for one more release. It is checked first: the image sets
	// EXTENSION_LISTEN as a default, so a run that still passes the old name means it.
	addr := Env("PLUGIN_LISTEN", Env("EXTENSION_LISTEN", defaultAddr))
	token := Env("MARQUEE_EXTENSION_TOKEN", Env("MARQUEE_PLUGIN_TOKEN", ""))
	if token == "" && !strings.EqualFold(Env("MARQUEE_EXTENSION_INSECURE", ""), "true") {
		log.Error("no token: set MARQUEE_EXTENSION_TOKEN (the server sends the same value), or MARQUEE_EXTENSION_INSECURE=true", "extension", name)
		os.Exit(2)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { Fail(w, http.StatusNotFound, "not found") })
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: 200}
		got := r.Header.Get("X-Marquee-Extension-Token")
		if got == "" {
			got = r.Header.Get("X-Marquee-Plugin-Token") // a server from before the rename sends this one
		}
		if token != "" && subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			Fail(sw, http.StatusUnauthorized, "extension token")
		} else {
			mux.ServeHTTP(sw, r)
		}
		log.Info("call", "extension", name, "method", r.Method, "status", sw.status, "ms", time.Since(start).Milliseconds())
	})
	log.Info("listening", "extension", name, "addr", addr, "token", token != "")
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		log.Error("listen", "err", err)
		os.Exit(1)
	}
}

// NewLog is the extension's logger: text on stderr.
func NewLog() *slog.Logger { return slog.New(slog.NewTextHandler(os.Stderr, nil)) }
