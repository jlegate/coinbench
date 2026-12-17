package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
	"github.com/jlegate/coinbench/internal/profile"
	"github.com/jlegate/coinbench/internal/session"
)

// Without a timeout, a server that hangs would hang the test too.
const clientTimeout = 4 * time.Second

type testServer struct {
	session  *session.Session
	server   *Server
	dir      string // where photos go
	profiles profile.Store
	port     int
	client   *http.Client
	stop     context.CancelFunc
	done     chan error
}

func openFails() (camera.Camera, error) {
	return nil, errors.New("no camera found")
}

// cameras returns an open() that finds each camera once, and none after that.
func cameras(found ...camera.Camera) func() (camera.Camera, error) {
	var mu sync.Mutex
	return func() (camera.Camera, error) {
		mu.Lock()
		defer mu.Unlock()
		if len(found) == 0 {
			return openFails()
		}
		cam := found[0]
		found = found[1:]
		return cam, nil
	}
}

const (
	connected = `{"camera":{"connected":true,"model":"Fake camera"}}`
	streaming = `{"camera":{"connected":true,"model":"Fake camera"},"streaming":true}`
)

func newSession(t *testing.T, open func() (camera.Camera, error)) *session.Session {
	t.Helper()
	s := session.New(open)
	t.Cleanup(func() { s.Close() })
	return s
}

// startConnected also waits until the session has opened cam.
func startConnected(t *testing.T, cam camera.Camera) *testServer {
	t.Helper()
	ts := startServer(t, cameras(cam))
	waitFor(t, "the camera", func() bool {
		return ts.session.Status().Connected
	})
	return ts
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("gave up waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func startServer(t *testing.T, open func() (camera.Camera, error)) *testServer {
	t.Helper()
	return startServerOn(t, 0, open)
}

// startServerOn takes the port. 0 picks a free one. Photos go to a folder
// that isn't there yet.
func startServerOn(t *testing.T, port int, open func() (camera.Camera, error)) *testServer {
	t.Helper()
	return startServerIn(t, port, filepath.Join(t.TempDir(), "photos"), open)
}

// startServerIn saves photos in dir.
func startServerIn(t *testing.T, port int, dir string, open func() (camera.Camera, error)) *testServer {
	t.Helper()
	return startServerGrace(t, port, dir, open, time.Minute)
}

// startServerGrace gives a running photo jobGrace to end on shutdown.
func startServerGrace(t *testing.T, port int, dir string, open func() (camera.Camera, error), jobGrace time.Duration) *testServer {
	t.Helper()
	sess := newSession(t, open)
	ln, err := Listen(port)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	// Not there until a profile is saved.
	profiles := profile.Store{Dir: filepath.Join(t.TempDir(), "profiles")}
	ts := &testServer{
		session:  sess,
		server:   New(sess, dir, profiles, nil),
		dir:      dir,
		profiles: profiles,
		port:     ln.Addr().(*net.TCPAddr).Port,
		client:   &http.Client{Transport: &http.Transport{}, Timeout: clientTimeout},
		stop:     cancel,
		done:     make(chan error, 1),
	}
	go func() {
		ts.done <- ts.server.Serve(ctx, ln, jobGrace)
	}()
	t.Cleanup(func() {
		cancel()
		ts.client.CloseIdleConnections()
	})
	return ts
}

// do sends a request without a body.
func (ts *testServer) do(t *testing.T, method, path string, headers map[string]string) (*http.Response, string) {
	t.Helper()
	return ts.send(t, method, path, "", headers)
}

// send sends a request. The Host header is taken from headers too.
func (ts *testServer) send(t *testing.T, method, path, body string, headers map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", ts.port, path), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	if host, ok := headers["Host"]; ok {
		req.Host = host
	}
	resp, err := ts.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(got)
}

// waitStatus waits until the status, asked with query, is want.
func (ts *testServer) waitStatus(t *testing.T, query, want string) {
	t.Helper()
	waitFor(t, "the status "+want, func() bool {
		_, got := ts.do(t, "GET", "/api/status"+query, nil)
		return strings.TrimSpace(got) == want
	})
}

func (ts *testServer) shutDown(t *testing.T) {
	t.Helper()
	ts.stop()
	select {
	case err := <-ts.done:
		if err != nil {
			t.Errorf("Serve: %v", err)
		}
	// Well before the client gives up, which would end a stream too.
	case <-time.After(clientTimeout / 2):
		t.Fatal("Serve didn't return")
	}
}

func TestLocalOnly(t *testing.T) {
	ts := startServer(t, openFails)
	own := fmt.Sprintf("127.0.0.1:%d", ts.port)
	localhost := fmt.Sprintf("localhost:%d", ts.port)

	allowed := []map[string]string{
		{},
		{"Host": localhost},
		{"Origin": "http://" + own, "Sec-Fetch-Site": "same-origin"},
		{"Host": localhost, "Origin": "http://" + localhost},
		{"Sec-Fetch-Site": "none"},
	}
	for _, headers := range allowed {
		if resp, _ := ts.do(t, "GET", "/api/status", headers); resp.StatusCode != http.StatusOK {
			t.Errorf("%v: got %d, want 200", headers, resp.StatusCode)
		}
	}

	refused := []map[string]string{
		{"Host": "example.com"},
		{"Host": fmt.Sprintf("example.com:%d", ts.port)},
		{"Host": "127.0.0.1:1"},
		{"Host": "127.0.0.1"},
		{"Host": "example" + own},
		{"Origin": "http://example.com"},
		{"Origin": "null"},
		{"Origin": "https://" + own},
		{"Origin": "http://" + own + ".example.com"},
		{"Origin": "http://127.0.0.1:1"},
		{"Sec-Fetch-Site": "cross-site"},
		{"Sec-Fetch-Site": "same-site"},
		{"Sec-Fetch-Site": "other"},
	}
	for _, headers := range refused {
		for _, path := range []string{"/", "/api/status", "/live.mjpg", "/nope"} {
			if resp, _ := ts.do(t, "GET", path, headers); resp.StatusCode != http.StatusForbidden {
				t.Errorf("%s with %v: got %d, want 403", path, headers, resp.StatusCode)
			}
		}
		if resp, _ := ts.do(t, "PUT", "/api/settings", headers); resp.StatusCode != http.StatusForbidden {
			t.Errorf("a change with %v: got %d, want 403", headers, resp.StatusCode)
		}
	}
}

func TestLinkFromAnotherSite(t *testing.T) {
	ts := startServer(t, openFails)
	for _, site := range []string{"cross-site", "same-site"} {
		for _, tt := range []struct {
			path string
			dest string
			want int
		}{
			{"/", "document", http.StatusOK},
			{"/", "iframe", http.StatusForbidden},
			{"/", "image", http.StatusForbidden},
			{"/api/status", "document", http.StatusForbidden},
			{"/app.js", "document", http.StatusForbidden},
			{"/live.mjpg", "image", http.StatusForbidden},
			{"/live.mjpg", "document", http.StatusForbidden},
		} {
			headers := map[string]string{
				"Sec-Fetch-Site": site,
				"Sec-Fetch-Dest": tt.dest,
			}
			if resp, _ := ts.do(t, "GET", tt.path, headers); resp.StatusCode != tt.want {
				t.Errorf("%s as %s from %s: got %d, want %d", tt.path, tt.dest, site, resp.StatusCode, tt.want)
			}
		}
	}
}

func TestRoutes(t *testing.T) {
	ts := startServer(t, openFails)
	for _, tt := range []struct {
		method   string
		path     string
		want     int
		contains string
	}{
		{"GET", "/", http.StatusOK, "<title>coinbench</title>"},
		{"GET", "/app.js", http.StatusOK, "/api/status"},
		{"GET", "/style.css", http.StatusOK, "font-family"},
		{"GET", "/nope", http.StatusNotFound, ""},
		{"GET", "/api/nope", http.StatusNotFound, ""},
		{"GET", "/static/index.html", http.StatusNotFound, ""},
		{"POST", "/api/status", http.StatusMethodNotAllowed, ""},
		{"POST", "/api/settings", http.StatusMethodNotAllowed, ""},
		{"DELETE", "/api/settings", http.StatusMethodNotAllowed, ""},
		{"POST", "/api/magnification", http.StatusMethodNotAllowed, ""},
		{"DELETE", "/api/magnification", http.StatusMethodNotAllowed, ""},
		{"PUT", "/api/captures", http.StatusMethodNotAllowed, ""},
		{"DELETE", "/api/captures", http.StatusMethodNotAllowed, ""},
		{"POST", "/api/sharpness", http.StatusMethodNotAllowed, ""},
		{"DELETE", "/api/sharpness", http.StatusMethodNotAllowed, ""},
		{"PUT", "/api/profiles", http.StatusMethodNotAllowed, ""},
		{"DELETE", "/api/profiles", http.StatusMethodNotAllowed, ""},
		{"DELETE", "/api/profiles/", http.StatusMethodNotAllowed, ""},
		{"POST", "/api/profiles/side", http.StatusMethodNotAllowed, ""},
		{"PUT", "/api/profiles/side", http.StatusMethodNotAllowed, ""},
		{"PUT", "/api/profiles/side/measurements", http.StatusMethodNotAllowed, ""},
		{"DELETE", "/api/profiles/side/measurements", http.StatusMethodNotAllowed, ""},
		{"POST", "/api/profiles/side/region", http.StatusMethodNotAllowed, ""},
		{"DELETE", "/api/profiles/side/region", http.StatusMethodNotAllowed, ""},
		{"POST", "/api/photos", http.StatusMethodNotAllowed, ""},
		{"PUT", "/api/photos", http.StatusMethodNotAllowed, ""},
		{"DELETE", "/api/photos", http.StatusMethodNotAllowed, ""},
		{"PUT", "/api/jpegs", http.StatusMethodNotAllowed, ""},
		{"DELETE", "/api/jpegs", http.StatusMethodNotAllowed, ""},
		// "GET /" takes every GET that nothing else takes.
		{"GET", "/api/captures", http.StatusNotFound, ""},
		{"GET", "/api/profiles/side", http.StatusNotFound, ""},
		{"GET", "/api/profiles/side/measurements", http.StatusNotFound, ""},
		{"GET", "/api/profiles/side/region", http.StatusNotFound, ""},
		{"GET", "/api/jpegs", http.StatusNotFound, ""},
	} {
		resp, body := ts.do(t, tt.method, tt.path, nil)
		if resp.StatusCode != tt.want {
			t.Errorf("%s %s: got %d, want %d", tt.method, tt.path, resp.StatusCode, tt.want)
		}
		if !strings.Contains(body, tt.contains) {
			t.Errorf("%s %s doesn't contain %q", tt.method, tt.path, tt.contains)
		}
	}
}

func TestStatus(t *testing.T) {
	ts := startConnected(t, camera.NewFake())
	resp, body := ts.do(t, "GET", "/api/status", nil)
	if want := `{"camera":{"connected":true,"model":"Fake camera"}}`; strings.TrimSpace(body) != want {
		t.Errorf("got %s, want %s", body, want)
	}
	if got := resp.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type is %q", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control is %q", got)
	}
}

func TestStatusWhileOpening(t *testing.T) {
	release := make(chan struct{})
	ts := startServer(t, func() (camera.Camera, error) {
		<-release
		return openFails()
	})
	t.Cleanup(func() { close(release) })
	_, body := ts.do(t, "GET", "/api/status", nil)
	if want := `{"camera":{"connected":false}}`; strings.TrimSpace(body) != want {
		t.Errorf("got %s, want %s", body, want)
	}
}

func TestListen(t *testing.T) {
	ln, err := Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	addr := ln.Addr().(*net.TCPAddr)
	if got := addr.IP.String(); got != "127.0.0.1" {
		t.Errorf("listens on %s, want 127.0.0.1", got)
	}

	second, err := Listen(addr.Port)
	if err == nil {
		second.Close()
		t.Fatal("a second Listen on the same port worked")
	}
	if want := fmt.Sprintf("port %d is already in use", addr.Port); !strings.Contains(err.Error(), want) {
		t.Errorf("got %q, want it to contain %q", err, want)
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Errorf("%q doesn't wrap EADDRINUSE", err)
	}
}

func TestShutdown(t *testing.T) {
	ts := startServer(t, openFails)
	// Leaves a kept-alive connection open.
	ts.do(t, "GET", "/api/status", nil)

	ts.shutDown(t)
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", ts.port))
	if err == nil {
		conn.Close()
		t.Error("the port still answers after shutdown")
	}
}

func TestShutdownWithAnUnusedConnection(t *testing.T) {
	ts := startServer(t, openFails)
	// A browser opens connections like this one, to have them ready.
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", ts.port))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// The server has accepted it once it has answered a later request.
	ts.do(t, "GET", "/api/status", nil)

	ts.shutDown(t)
}

func TestStopBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	sess := newSession(t, openFails)
	// Returning too early only leaves the port open some of the time.
	for range 50 {
		ln, err := Listen(0)
		if err != nil {
			t.Fatal(err)
		}
		if err := New(sess, t.TempDir(), profile.Store{}, nil).Serve(ctx, ln, time.Minute); err != nil {
			t.Fatalf("Serve: %v", err)
		}
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err == nil {
			conn.Close()
			t.Fatal("the port still answers after Serve returned")
		}
	}
}

func TestServeFails(t *testing.T) {
	ln, err := Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	sess := newSession(t, openFails)
	ctx, cancel := context.WithTimeout(t.Context(), clientTimeout)
	defer cancel()
	if err := New(sess, t.TempDir(), profile.Store{}, nil).Serve(ctx, ln, time.Minute); err == nil {
		t.Error("Serve on a closed listener returned no error")
	}
}

// A job that is not a request, such as a calibration, ends before Serve()
// returns, but not later than jobGrace after the stop.
func TestServeWaitsForAJob(t *testing.T) {
	const jobGrace = 500 * time.Millisecond
	for _, tt := range []struct {
		name     string
		jobTime  time.Duration // 0: the job never ends
		wantWait time.Duration
	}{
		{"ends", 200 * time.Millisecond, 200 * time.Millisecond},
		{"never ends", 0, jobGrace},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := New(newSession(t, openFails), t.TempDir(), profile.Store{}, nil)
			ln, err := Listen(0)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := server.begin("calibration"); !ok {
				t.Fatal("the slot is taken")
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			began := time.Now()
			if tt.jobTime > 0 {
				time.AfterFunc(tt.jobTime, server.end)
			}
			done := make(chan error, 1)
			go func() {
				done <- server.Serve(ctx, ln, jobGrace)
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("Serve: %v", err)
				}
			case <-time.After(2 * shutdownTimeout):
				t.Fatal("Serve didn't return")
			}
			if waited := time.Since(began); waited < tt.wantWait || waited > tt.wantWait+time.Second {
				t.Errorf("Serve returned after %v, want %v", waited, tt.wantWait)
			}
		})
	}
}

// hangingCamera doesn't answer a change until the test lets it.
type hangingCamera struct {
	*camera.Fake
	changing chan struct{} // closed when SetSetting() is called
	letGo    chan struct{}
}

func (c *hangingCamera) SetSetting(s camera.Setting, value string) error {
	close(c.changing)
	<-c.letGo
	return nil
}

// A request that hangs is no job, so Serve() waits shutdownTimeout for it,
// not jobGrace.
func TestServeWaitsLessForARequest(t *testing.T) {
	cam := &hangingCamera{
		Fake:     camera.NewFake(),
		changing: make(chan struct{}),
		letGo:    make(chan struct{}),
	}
	ts := startConnected(t, cam)
	defer close(cam.letGo)
	url := fmt.Sprintf("http://127.0.0.1:%d/api/settings", ts.port)
	go func() {
		req, err := http.NewRequest("PUT", url, strings.NewReader(change(camera.ISO, "400")))
		if err != nil {
			return
		}
		resp, err := ts.client.Do(req)
		if err != nil {
			return
		}
		resp.Body.Close()
	}()
	<-cam.changing

	ts.stop()
	began := time.Now()
	select {
	case err := <-ts.done:
		if err != nil {
			t.Errorf("Serve: %v", err)
		}
	case <-time.After(2 * shutdownTimeout):
		t.Fatal("Serve didn't return")
	}
	if waited := time.Since(began); waited < shutdownTimeout || waited > shutdownTimeout+time.Second {
		t.Errorf("Serve returned after %v, want %v", waited, shutdownTimeout)
	}
}
