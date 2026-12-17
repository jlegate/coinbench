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

	"github.com/jlegate/coinbench/internal/profile"
	"github.com/jlegate/coinbench/internal/session"
)

const shutdownTimeout = 5 * time.Second

//go:embed static
var static embed.FS

type Server struct {
	session *session.Session
	out     string   // the folder that photos are saved in
	streams sync.Map // the open live view streams by id, with their newest frames

	profiles    profile.Store
	profilesErr error // why profiles can't be used, or nil

	// The long job that runs, a capture (also for a measurement) or a JPEG, one
	// at a time. jobDone is closed when it ends.
	jobMu   sync.Mutex
	job     string
	jobDone chan struct{}

	// The newest measurement of a sampling region that passed, or nil.
	keptMu sync.Mutex
	kept   *keptMeasurement
}

// New returns a server that saves photos in out. If there is no folder for
// profiles, profilesErr says why, and everything that needs none still works.
func New(s *session.Session, out string, profiles profile.Store, profilesErr error) *Server {
	return &Server{
		session:     s,
		out:         out,
		profiles:    profiles,
		profilesErr: profilesErr,
	}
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
// returns nil. It closes ln. A long job that runs then, such as a photo, gets
// up to jobGrace to end, its answer included.
func (s *Server) Serve(ctx context.Context, ln net.Listener, jobGrace time.Duration) error {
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
	// A capture that starts now is refused, as its request's ctx has ended.
	wait := shutdownTimeout
	if s.Running() != "" {
		wait = jobGrace
	}
	timeout, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if err := srv.Shutdown(timeout); err != nil {
		srv.Close()
	}
	<-served
	// A job that is not a request, such as a calibration, gets what is left of
	// the same limit.
	s.Wait(timeout)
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
	mux.HandleFunc("POST /api/captures", s.capture)
	mux.HandleFunc("GET /api/profiles", s.listProfiles)
	mux.HandleFunc("POST /api/profiles", s.createProfile)
	mux.HandleFunc("DELETE /api/profiles/{name}", s.deleteProfile)
	mux.HandleFunc("POST /api/profiles/{name}/measurements", s.measure)
	mux.HandleFunc("PUT /api/profiles/{name}/region", s.saveRegion)
	mux.HandleFunc("GET /api/photos", s.listPhotos)
	mux.HandleFunc("POST /api/jpegs", s.createJPEG)
	mux.HandleFunc("GET /live.mjpg", s.live)
	mux.HandleFunc("GET /api/sharpness", s.sharpness)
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
	// Running is the long job that runs, such as "capture".
	Running string `json:"running,omitempty"`
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	_, streaming := s.streams.Load(r.URL.Query().Get("stream"))
	writeJSON(w, http.StatusOK, statusResponse{
		Camera:    s.session.Status(),
		Streaming: streaming,
		Running:   s.Running(),
	})
}

// begin takes the job slot for the job name. If another job has it, begin
// returns that job's name and false.
func (s *Server) begin(name string) (string, bool) {
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	if s.job != "" {
		return s.job, false
	}
	s.job = name
	s.jobDone = make(chan struct{})
	return name, true
}

// end frees the job slot that begin() took.
func (s *Server) end() {
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	s.job = ""
	close(s.jobDone)
}

// Running returns the name of the long job that runs, or "".
func (s *Server) Running() string {
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	return s.job
}

// Wait returns once no long job runs, or when ctx ends.
func (s *Server) Wait(ctx context.Context) {
	for {
		s.jobMu.Lock()
		job, done := s.job, s.jobDone
		s.jobMu.Unlock()
		if job == "" {
			return
		}
		select {
		case <-done:
		case <-ctx.Done():
			return
		}
	}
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
