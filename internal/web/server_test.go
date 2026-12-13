package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Without a timeout, a server that hangs would hang the test too.
const clientTimeout = 2 * time.Second

type testServer struct {
	port   int
	client *http.Client
	stop   context.CancelFunc
	done   chan error
}

func startServer(t *testing.T) *testServer {
	t.Helper()
	ln, err := Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ts := &testServer{
		port:   ln.Addr().(*net.TCPAddr).Port,
		client: &http.Client{Transport: &http.Transport{}, Timeout: clientTimeout},
		stop:   cancel,
		done:   make(chan error, 1),
	}
	go func() {
		ts.done <- New().Serve(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		ts.client.CloseIdleConnections()
	})
	return ts
}

// do sends a request. The Host header is taken from headers too.
func (ts *testServer) do(t *testing.T, method, path string, headers map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", ts.port, path), nil)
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
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body)
}

func TestLocalOnly(t *testing.T) {
	ts := startServer(t)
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
		for _, path := range []string{"/", "/api/status", "/nope"} {
			if resp, _ := ts.do(t, "GET", path, headers); resp.StatusCode != http.StatusForbidden {
				t.Errorf("%s with %v: got %d, want 403", path, headers, resp.StatusCode)
			}
		}
	}
}

func TestLinkFromAnotherSite(t *testing.T) {
	ts := startServer(t)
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
	ts := startServer(t)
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
	ts := startServer(t)
	resp, body := ts.do(t, "GET", "/api/status", nil)
	if want := `{"camera":{"connected":false}}`; strings.TrimSpace(body) != want {
		t.Errorf("got %s, want %s", body, want)
	}
	if got := resp.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type is %q", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control is %q", got)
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
	ts := startServer(t)
	// Leaves a kept-alive connection open.
	ts.do(t, "GET", "/api/status", nil)

	ts.stop()
	select {
	case err := <-ts.done:
		if err != nil {
			t.Errorf("Serve: %v", err)
		}
	case <-time.After(clientTimeout):
		t.Fatal("Serve didn't return")
	}
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", ts.port))
	if err == nil {
		conn.Close()
		t.Error("the port still answers after shutdown")
	}
}

func TestStopBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// Returning too early only leaves the port open some of the time.
	for range 50 {
		ln, err := Listen(0)
		if err != nil {
			t.Fatal(err)
		}
		if err := New().Serve(ctx, ln); err != nil {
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
	ctx, cancel := context.WithTimeout(t.Context(), clientTimeout)
	defer cancel()
	if err := New().Serve(ctx, ln); err == nil {
		t.Error("Serve on a closed listener returned no error")
	}
}
