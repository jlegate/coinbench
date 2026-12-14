package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/jlegate/coinbench/internal/camera"
)

// openStream returns once the headers are there.
func openStream(t *testing.T, ctx context.Context, ts *testServer) *http.Response {
	t.Helper()
	url := fmt.Sprintf("http://127.0.0.1:%d/live.mjpg", ts.port)
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ts.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("got %d, want 200", resp.StatusCode)
	}
	return resp
}

func partReader(t *testing.T, resp *http.Response) *multipart.Reader {
	t.Helper()
	kind, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	if kind != "multipart/x-mixed-replace" {
		t.Errorf("the stream is %q", kind)
	}
	return multipart.NewReader(resp.Body, params["boundary"])
}

// readFrame checks the part's headers and returns its body.
func readFrame(t *testing.T, parts *multipart.Reader) []byte {
	t.Helper()
	part, err := parts.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	frame, err := io.ReadAll(part)
	if err != nil {
		t.Fatal(err)
	}
	if got := part.Header.Get("Content-Type"); got != "image/jpeg" {
		t.Errorf("the part's Content-Type is %q", got)
	}
	if got, want := part.Header.Get("Content-Length"), fmt.Sprint(len(frame)); got != want {
		t.Errorf("the part's Content-Length is %q, want %s", got, want)
	}
	return frame
}

func TestLiveStream(t *testing.T) {
	fake := camera.NewFake()
	ts := startConnected(t, fake)
	resp := openStream(t, t.Context(), ts)
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control is %q", got)
	}
	parts := partReader(t, resp)
	var last []byte
	for i := range 5 {
		frame := readFrame(t, parts)
		if _, err := jpeg.Decode(bytes.NewReader(frame)); err != nil {
			t.Errorf("frame %d: %v", i+1, err)
		}
		if bytes.Equal(frame, last) {
			t.Errorf("frame %d came twice", i+1)
		}
		last = frame
	}
	if !fake.LiveView() {
		t.Error("live view is off during the stream")
	}
}

func TestLiveStopsWhenTheBrowserLeaves(t *testing.T) {
	fake := camera.NewFake()
	ts := startConnected(t, fake)
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	readFrame(t, partReader(t, openStream(t, ctx, ts)))
	if !fake.LiveView() {
		t.Fatal("live view is off during the stream")
	}
	leave()
	waitFor(t, "live view to stop", func() bool {
		return !fake.LiveView()
	})
}

// slowCamera hands out only the frames it's given.
type slowCamera struct {
	*camera.Fake
	frames chan []byte
}

func (c slowCamera) LiveViewFrame() ([]byte, error) {
	frame, ok := <-c.frames
	if !ok {
		return nil, errors.New("no more frames")
	}
	return frame, nil
}

func TestLiveFrameArrivesAtOnce(t *testing.T) {
	cam := slowCamera{
		Fake:   camera.NewFake(),
		frames: make(chan []byte, 1),
	}
	ts := startConnected(t, cam)
	t.Cleanup(func() { close(cam.frames) })

	parts := partReader(t, openStream(t, t.Context(), ts))
	cam.frames <- []byte("one frame")
	if got := readFrame(t, parts); string(got) != "one frame" {
		t.Errorf("got %q", got)
	}
}

func TestLiveWithoutCamera(t *testing.T) {
	ts := startServer(t, openFails)
	waitFor(t, "the failed open", func() bool {
		return ts.session.Status().Error != ""
	})
	resp, body := ts.do(t, "GET", "/live.mjpg", nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("got %d, want 503", resp.StatusCode)
	}
	if want := `{"error":"camera is not connected"}`; strings.TrimSpace(body) != want {
		t.Errorf("got %s, want %s", body, want)
	}
	_, body = ts.do(t, "GET", "/api/status", nil)
	if want := `{"camera":{"connected":false,"error":"no camera found"}}`; strings.TrimSpace(body) != want {
		t.Errorf("got %s, want %s", body, want)
	}
}

func TestLiveEndsWhenTheCameraGoesAway(t *testing.T) {
	fake := camera.NewFake()
	ts := startConnected(t, fake)
	resp := openStream(t, t.Context(), ts)
	readFrame(t, partReader(t, resp))
	fake.Disconnect()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Errorf("the stream didn't end cleanly: %v", err)
	}
	_, body := ts.do(t, "GET", "/api/status", nil)
	if want := `{"camera":{"connected":false,"error":"camera disconnected"}}`; strings.TrimSpace(body) != want {
		t.Errorf("got %s, want %s", body, want)
	}
}

func TestShutdownDuringLive(t *testing.T) {
	ts := startConnected(t, camera.NewFake())
	readFrame(t, partReader(t, openStream(t, t.Context(), ts)))
	ts.shutDown(t)
}
