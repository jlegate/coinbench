// Package web serves the coinbench page and its API on this computer only.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/jlegate/coinbench/internal/session"
)

const shutdownTimeout = 5 * time.Second

//go:embed static
var static embed.FS

type Server struct {
	session *session.Session
	streams sync.Map // the ids of the open live view streams
}

func New(s *session.Session) *Server {
	return &Server{session: s}
}

// Listen opens the port on 127.0.0.1. Port 0 picks a free one.
func Listen(port int) (net.Listener, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if errors.Is(err, syscall.EADDRINUSE) {
		return nil, fmt.Errorf("port %d is already in use: %w", port, err)
	}
	return ln, err
}

// Serve answers requests on ln until ctx is cancelled, then shuts down and
// returns nil. It closes ln.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	port := ln.Addr().(*net.TCPAddr).Port
	srv := &http.Server{
		Handler: localOnly(port, s.routes()),
		// A browser opens connections that it never sends a request on, and
		// Shutdown() would wait 5 s for one.
		ReadHeaderTimeout: time.Second,
		// Ends live view streams on shutdown. They never end by themselves.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	served := make(chan error, 1)
	go func() {
		served <- srv.Serve(ln)
	}()

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	timeout, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(timeout); err != nil {
		srv.Close()
	}
	<-served
	return nil
}

func (s *Server) routes() http.Handler {
	files, err := fs.Sub(static, "static")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(files))
	mux.HandleFunc("GET /api/status", s.status)
	mux.HandleFunc("GET /api/settings", s.settings)
	mux.HandleFunc("PUT /api/settings", s.changeSetting)
	mux.HandleFunc("GET /api/magnification", s.magnification)
	mux.HandleFunc("PUT /api/magnification", s.magnify)
	mux.HandleFunc("GET /live.mjpg", s.live)
	return mux
}

// localOnly refuses requests that other websites make through the user's
// browser. They could operate the camera otherwise.
func localOnly(port int, next http.Handler) http.Handler {
	hosts := []string{
		fmt.Sprintf("127.0.0.1:%d", port),
		fmt.Sprintf("localhost:%d", port),
	}
	origins := []string{
		"", // not sent
		"http://" + hosts[0],
		"http://" + hosts[1],
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !slices.Contains(hosts, r.Host) ||
			!slices.Contains(origins, r.Header.Get("Origin")) ||
			!allowedSite(r) {
			http.Error(w, "coinbench only answers its own page", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// allowedSite covers what Origin doesn't. Browsers leave Origin out when
// another site loads an image from here.
func allowedSite(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
		return true
	}
	// A link to the page.
	return r.URL.Path == "/" && r.Header.Get("Sec-Fetch-Dest") == "document"
}

type statusResponse struct {
	Camera session.Status `json:"camera"`
	// Streaming is whether the live view stream that the request names is open.
	Streaming bool `json:"streaming,omitempty"`
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	_, streaming := s.streams.Load(r.URL.Query().Get("stream"))
	writeJSON(w, http.StatusOK, statusResponse{
		Camera:    s.session.Status(),
		Streaming: streaming,
	})
}

func writeError(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	// An error here means that the browser is gone.
	_ = json.NewEncoder(w).Encode(v)
}
