package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
	"github.com/jlegate/coinbench/internal/profile"
)

// A test runs the command as a child process: this test binary, started again
// with openEnv set to one of opens. No test calls main(), so none can reach
// the real camera.
const openEnv = "COINBENCH_TEST_OPEN"

const patience = 10 * time.Second

var opens = map[string]func() (camera.Camera, error){
	"none": func() (camera.Camera, error) {
		// Only the first time, as the session keeps trying.
		if tries++; tries == 1 {
			fmt.Fprintln(os.Stderr, "test: no camera")
		}
		return nil, camera.ErrNoCamera
	},
	// A camera that is switched on after the first try.
	"later": func() (camera.Camera, error) {
		if tries++; tries == 1 {
			fmt.Fprintln(os.Stderr, "test: no camera")
			return nil, camera.ErrNoCamera
		}
		fmt.Fprintln(os.Stderr, "test: camera opened")
		return loud{camera.NewFake()}, nil
	},
	"loud": func() (camera.Camera, error) {
		fmt.Fprintln(os.Stderr, "test: camera opened")
		return loud{camera.NewFake()}, nil
	},
	"slow": func() (camera.Camera, error) {
		return slow{loud{camera.NewFake()}}, nil
	},
	"unsure": func() (camera.Camera, error) {
		return unsure{slow{loud{camera.NewFake()}}}, nil
	},
	// A camera whose photo never ends.
	"stuckphoto": func() (camera.Camera, error) {
		return stuckPhoto{loud{camera.NewFake()}}, nil
	},
	// Like a camera that has stopped answering.
	"stuck": func() (camera.Camera, error) {
		time.Sleep(time.Minute)
		return nil, camera.ErrNoCamera
	},
}

// Only the session's goroutine calls an open.
var tries int

// loud is a fake camera that says when it is closed.
type loud struct {
	*camera.Fake
}

func (c loud) Close() error {
	fmt.Fprintln(os.Stderr, "test: camera closed")
	return c.Fake.Close()
}

// slow takes a second to close, like a T3i in the middle of a call.
type slow struct {
	loud
}

func (c slow) Close() error {
	fmt.Fprintln(os.Stderr, "test: camera closing")
	time.Sleep(time.Second)
	return c.loud.Close()
}

// unsure can't tell whether live view is off.
type unsure struct {
	slow
}

func (c unsure) Close() error {
	c.slow.Close()
	return errors.New("live view may still be on")
}

type stuckPhoto struct {
	loud
}

func (c stuckPhoto) TakePhoto() (camera.Photo, error) {
	fmt.Fprintln(os.Stderr, "test: photo started")
	select {}
}

func TestMain(m *testing.M) {
	name, child := os.LookupEnv(openEnv)
	if !child {
		os.Exit(m.Run())
	}
	open, ok := opens[name]
	if !ok {
		fmt.Fprintf(os.Stderr, "test: there is no open %q\n", name)
		os.Exit(3)
	}
	if name == "stuckphoto" {
		jobGrace = 2 * time.Second
	}
	os.Exit(run(os.Args[1:], open))
}

type child struct {
	cmd    *exec.Cmd
	stderr io.Closer
	lines  chan string // what it prints
	ended  chan string // how it ended, such as "exit status 2"
}

func start(t *testing.T, open string, args ...string) *child {
	t.Helper()
	return startIn(t, "", open, args...)
}

// startIn starts the command in the folder dir, or in the test's for "".
func startIn(t *testing.T, dir, open string, args ...string) *child {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), openEnv+"="+open)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c := &child{
		cmd:    cmd,
		stderr: stderr,
		lines:  make(chan string, 100),
		ended:  make(chan string, 1),
	}
	go func() {
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			c.lines <- scanner.Text()
		}
		close(c.lines)
		cmd.Wait()
		c.ended <- cmd.ProcessState.String()
	}()
	// Does nothing if it has ended already.
	t.Cleanup(func() { cmd.Process.Kill() })
	return c
}

// line returns the next line that the command prints.
func (c *child) line(t *testing.T) string {
	t.Helper()
	return c.lineWithin(t, patience)
}

func (c *child) lineWithin(t *testing.T, patience time.Duration) string {
	t.Helper()
	select {
	case line, ok := <-c.lines:
		if !ok {
			t.Fatal("the command ended, want another line")
		}
		return line
	case <-time.After(patience):
		t.Fatal("the command printed nothing")
	}
	panic("not reached")
}

// url returns the page's address from the line that announces it.
func (c *child) url(t *testing.T) string {
	t.Helper()
	url, ok := strings.CutPrefix(c.line(t), "coinbench is at ")
	if !ok || !strings.HasPrefix(url, "http://127.0.0.1:") {
		t.Fatalf("the first line gives no address: %q", url)
	}
	return url
}

// end waits for the command to end. It returns the lines it printed since the
// last line(), and how it ended.
func (c *child) end(t *testing.T) ([]string, string) {
	t.Helper()
	var lines []string
	printed := c.lines
	var ended chan string // only once there are no more lines
	timeout := time.After(patience)
	for {
		select {
		case line, ok := <-printed:
			if !ok {
				printed, ended = nil, c.ended
				continue
			}
			lines = append(lines, line)
		case end := <-ended:
			return lines, end
		case <-timeout:
			t.Fatalf("the command is still running. It printed %q", lines)
		}
	}
}

func (c *child) signal(t *testing.T, sig syscall.Signal) {
	t.Helper()
	if err := c.cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
}

var client = &http.Client{Timeout: patience}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, strings.TrimSpace(string(body))
}

// waitStatus waits until the status is want. Opening the camera takes a moment.
func waitStatus(t *testing.T, url, want string) {
	t.Helper()
	var got string
	for deadline := time.Now().Add(patience); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, got = get(t, url+"api/status"); got == want {
			return
		}
	}
	t.Fatalf("the status is %s, want %s", got, want)
}

// watch opens the stream and checks its first frame. Live view stays on until
// the test ends.
func watch(t *testing.T, url string) {
	t.Helper()
	resp, err := client.Get(url + "live.mjpg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the stream answered %d", resp.StatusCode)
	}
	_, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	part, err := multipart.NewReader(resp.Body, params["boundary"]).NextPart()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jpeg.Decode(part); err != nil {
		t.Fatalf("the first frame: %v", err)
	}
}

func TestBadFlags(t *testing.T) {
	tests := []struct {
		args []string
		say  string
		end  string
	}{
		{[]string{"-nope"}, "flag provided but not defined: -nope", "exit status 2"},
		{[]string{"-port", "abc"}, `invalid value "abc" for flag -port: parse error`, "exit status 2"},
		{[]string{"-port"}, "flag needs an argument: -port", "exit status 2"},
		{[]string{"-fake=maybe"}, `invalid boolean value "maybe" for -fake: parse error`, "exit status 2"},
		{[]string{"-port", "0", "fake"}, `coinbench: unexpected argument "fake"`, "exit status 2"},
		{[]string{"-port", "0", "-fake", "8081"}, `coinbench: unexpected argument "8081"`, "exit status 2"},
		{[]string{"-port", "0", "-out", ""}, "coinbench: -out is empty", "exit status 2"},
		{[]string{"-port", "65536"}, "coinbench: listen tcp: address 65536: invalid port", "exit status 1"},
		{[]string{"-port", "-1"}, "coinbench: listen tcp: address -1: invalid port", "exit status 1"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			lines, end := start(t, "loud", tt.args...).end(t)
			if end != tt.end {
				t.Errorf("ended with %q, want %q", end, tt.end)
			}
			if len(lines) == 0 || lines[0] != tt.say {
				t.Errorf("printed %q, want %q first", lines, tt.say)
			}
			usage := strings.Contains(strings.Join(lines, "\n"), "Usage of coinbench:\n  -fake\n")
			if want := tt.end == "exit status 2"; usage != want {
				t.Errorf("printed the usage: %v, want %v", usage, want)
			}
			for _, line := range lines {
				if strings.HasPrefix(line, "coinbench is at ") || line == "test: camera opened" {
					t.Errorf("it started anyway: %q", line)
				}
			}
		})
	}
}

func TestPortInUse(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	lines, end := start(t, "loud", "-port", fmt.Sprint(port)).end(t)
	if end != "exit status 1" {
		t.Errorf("ended with %q, want exit status 1", end)
	}
	want := fmt.Sprintf("coinbench: port %d is already in use: listen tcp 127.0.0.1:%d: bind: address already in use", port, port)
	if len(lines) != 1 || lines[0] != want {
		t.Errorf("printed %q, want only %q", lines, want)
	}
}

func TestFake(t *testing.T) {
	// A real camera that is not there, so only -fake can give a picture.
	c := start(t, "none", "-fake", "-port", "0")
	url := c.url(t)
	waitStatus(t, url, `{"camera":{"connected":true,"model":"Fake camera"}}`)
	watch(t, url)
	if code, page := get(t, url); code != http.StatusOK || !strings.Contains(page, "<title>coinbench</title>") {
		t.Errorf("the page answered %d: %s", code, page)
	}
	c.signal(t, syscall.SIGINT)
	if lines, _ := c.end(t); len(lines) != 1 || lines[0] != "coinbench: closing the camera" {
		t.Errorf("printed %q, want no try to open the real camera", lines)
	}
}

func TestWithoutFake(t *testing.T) {
	url := start(t, "none", "-port", "0").url(t)
	waitStatus(t, url, `{"camera":{"connected":false,"error":"no camera found"}}`)
	if code, body := get(t, url+"live.mjpg"); code != http.StatusServiceUnavailable {
		t.Errorf("the stream answered %d: %s", code, body)
	}
}

func TestStop(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT} {
		t.Run(sig.String(), func(t *testing.T) {
			c := start(t, "loud", "-port", "0")
			url := c.url(t)
			if line := c.line(t); line != "test: camera opened" {
				t.Fatalf("printed %q, want the camera opened", line)
			}
			waitStatus(t, url, `{"camera":{"connected":true,"model":"Fake camera"}}`)
			watch(t, url)

			c.signal(t, sig)
			lines, end := c.end(t)
			if end != "exit status 0" {
				t.Errorf("ended with %q, want exit status 0", end)
			}
			want := []string{"coinbench: closing the camera", "test: camera closed"}
			if fmt.Sprint(lines) != fmt.Sprint(want) {
				t.Errorf("printed %q, want %q", lines, want)
			}
			if _, err := client.Get(url); err == nil {
				t.Error("the page still answers")
			}
		})
	}
}

// A second Ctrl-C must not cut off a camera call that is about to finish.
func TestSecondInterruptWaits(t *testing.T) {
	c := start(t, "slow", "-port", "0")
	waitStatus(t, c.url(t), `{"camera":{"connected":true,"model":"Fake camera"}}`)

	c.signal(t, syscall.SIGINT)
	for _, want := range []string{"coinbench: closing the camera", "test: camera closing"} {
		if line := c.line(t); line != want {
			t.Fatalf("printed %q, want %q", line, want)
		}
	}
	c.signal(t, syscall.SIGINT)
	c.signal(t, syscall.SIGTERM)
	lines, end := c.end(t)
	if end != "exit status 0" {
		t.Errorf("ended with %q, want exit status 0", end)
	}
	if want := []string{"test: camera closed"}; fmt.Sprint(lines) != fmt.Sprint(want) {
		t.Errorf("printed %q, want %q", lines, want)
	}
}

// Also while the camera is asked whether live view is off.
func TestLiveViewMayStillBeOn(t *testing.T) {
	c := start(t, "unsure", "-port", "0")
	waitStatus(t, c.url(t), `{"camera":{"connected":true,"model":"Fake camera"}}`)

	c.signal(t, syscall.SIGINT)
	for _, want := range []string{"coinbench: closing the camera", "test: camera closing"} {
		if line := c.line(t); line != want {
			t.Fatalf("printed %q, want %q", line, want)
		}
	}
	c.signal(t, syscall.SIGINT)
	lines, end := c.end(t)
	if end != "exit status 1" {
		t.Errorf("ended with %q, want exit status 1", end)
	}
	if want := []string{"test: camera closed", "coinbench: live view may still be on"}; !slices.Equal(lines, want) {
		t.Errorf("printed %q, want %q", lines, want)
	}
}

func TestSecondInterruptQuits(t *testing.T) {
	c := start(t, "stuck", "-port", "0")
	url := c.url(t)
	// The page works while the camera doesn't answer.
	if _, got := get(t, url+"api/status"); got != `{"camera":{"connected":false}}` {
		t.Errorf("the status is %s", got)
	}

	first := time.Now()
	c.signal(t, syscall.SIGINT)
	if line := c.line(t); line != "coinbench: closing the camera" {
		t.Fatalf("printed %q, want closing the camera", line)
	}
	c.signal(t, syscall.SIGINT)
	want := "coinbench: the camera does not answer, press Ctrl-C again to quit without closing it"
	if line := c.line(t); line != want {
		t.Fatalf("printed %q, want %q", line, want)
	}
	if waited := time.Since(first); waited < 8*time.Second {
		t.Errorf("it gave the camera %v, want 8 s", waited)
	}
	c.signal(t, syscall.SIGINT)
	if lines, end := c.end(t); end != "signal: interrupt" || len(lines) != 0 {
		t.Errorf("ended with %q after printing %q, want signal: interrupt and nothing", end, lines)
	}
}

// The server waits for a browser that has connected and asks for nothing.
func TestStopSaysSoAtOnce(t *testing.T) {
	c := start(t, "none", "-port", "0")
	url := c.url(t)
	if line := c.line(t); line != "test: no camera" {
		t.Fatalf("printed %q", line)
	}
	conn, err := net.Dial("tcp", strings.TrimSuffix(strings.TrimPrefix(url, "http://"), "/"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// Answered after the server has accepted conn.
	get(t, url)

	start := time.Now()
	c.signal(t, syscall.SIGINT)
	if line := c.line(t); line != "coinbench: closing the camera" {
		t.Errorf("printed %q", line)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("it took %v to say so", took)
	}
	if lines, end := c.end(t); end != "exit status 0" || len(lines) != 0 {
		t.Errorf("ended with %q after printing %q", end, lines)
	}
}

func TestCameraComesLater(t *testing.T) {
	c := start(t, "later", "-port", "0")
	url := c.url(t)
	if line := c.line(t); line != "test: no camera" {
		t.Fatalf("printed %q, want no camera", line)
	}
	if line := c.line(t); line != "test: camera opened" {
		t.Fatalf("printed %q, want the camera opened", line)
	}
	waitStatus(t, url, `{"camera":{"connected":true,"model":"Fake camera"}}`)
	watch(t, url)

	c.signal(t, syscall.SIGINT)
	lines, end := c.end(t)
	if end != "exit status 0" {
		t.Errorf("ended with %q, want exit status 0", end)
	}
	want := []string{"coinbench: closing the camera", "test: camera closed"}
	if fmt.Sprint(lines) != fmt.Sprint(want) {
		t.Errorf("printed %q, want %q", lines, want)
	}
}

// As in "coinbench 2>&1 | head -1".
func TestClosedOutput(t *testing.T) {
	c := start(t, "loud", "-port", "0")
	url := c.url(t)
	waitStatus(t, url, `{"camera":{"connected":true,"model":"Fake camera"}}`)
	watch(t, url)

	c.stderr.Close()
	c.signal(t, syscall.SIGINT)
	if _, end := c.end(t); end != "exit status 0" {
		t.Errorf("ended with %q, want exit status 0", end)
	}
}

const connected = `{"camera":{"connected":true,"model":"Fake camera"}}`

// post sends body to path and returns the status and the answer. Without a
// timeout, as a photo can take long.
func post(url, path, method, body string) (int, string, error) {
	req, err := http.NewRequest(method, url+path, strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(answer)), err
}

func capture(t *testing.T, url, id string) {
	t.Helper()
	code, answer, err := post(url, "api/captures", "POST", fmt.Sprintf(`{"id":%q,"side":"obverse"}`, id))
	if err != nil || code != http.StatusCreated {
		t.Fatalf("the capture answered %d %s, %v", code, answer, err)
	}
}

// fakePhoto returns the bytes of the fake's photo at shutter. The fake waits
// as long as the shutter, which takes no time in a bubble.
func fakePhoto(t *testing.T, shutter string) []byte {
	t.Helper()
	var data []byte
	synctest.Test(t, func(t *testing.T) {
		f := camera.NewFake()
		if err := f.SetSetting(camera.Shutter, shutter); err != nil {
			t.Fatal(err)
		}
		photo, err := f.TakePhoto()
		if err != nil {
			t.Fatal(err)
		}
		data = photo.Data
	})
	return data
}

func wantPhoto(t *testing.T, path, shutter string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
		return
	}
	if !bytes.Equal(got, fakePhoto(t, shutter)) {
		t.Errorf("%s has %d bytes, not the photo's", path, len(got))
	}
}

func TestOut(t *testing.T) {
	out := filepath.Join(t.TempDir(), "coins")
	c := start(t, "loud", "-port", "0", "-out", out)
	url := c.url(t)
	waitStatus(t, url, connected)
	capture(t, url, "1")
	wantPhoto(t, filepath.Join(out, "1-obverse.dng"), "1/13")

	t.Run("by default", func(t *testing.T) {
		dir := t.TempDir()
		c := startIn(t, dir, "loud", "-port", "0")
		url := c.url(t)
		waitStatus(t, url, connected)
		capture(t, url, "1")
		wantPhoto(t, filepath.Join(dir, "photos", "1-obverse.dng"), "1/13")
	})
}

func wantAnswer(t *testing.T, url, body string, wantCode int, want string) {
	t.Helper()
	code, answer, err := post(url, "api/captures", "POST", body)
	if err != nil || code != wantCode || answer != want {
		t.Errorf("%s: got %d %s, %v, want %d %s", body, code, answer, err, wantCode, want)
	}
}

func TestProfile(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	store := profile.Store{Dir: filepath.Join(config, "coinbench", "profiles")}
	err := store.Save(profile.Profile{
		Name: "macro",
		SamplingRegion: profile.Region{
			X: 0.03,
			Y: 0.30,
			W: 0.10,
			H: 0.40,
		},
		Target:    0.4,
		JPEGLevel: 0.8,
		Tolerance: 0.2,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	url := start(t, "none", "-fake", "-port", "0", "-out", out).url(t)
	waitStatus(t, url, connected)
	if code, got := get(t, url+"api/profiles"); code != http.StatusOK || got != `{"profiles":[{"name":"macro","samplingRegion":{"x":0.03,"y":0.3,"w":0.1,"h":0.4},"target":0.4,"jpegLevel":0.8}]}` {
		t.Errorf("the profiles: got %d %s", code, got)
	}
	wantAnswer(t, url, `{"id":"1","side":"obverse","profile":"nope"}`, http.StatusBadRequest, `{"error":"unknown profile \"nope\""}`)

	code, answer, err := post(url, "api/captures", "POST", `{"id":"1","side":"obverse","profile":"macro"}`)
	want := fmt.Sprintf(`{"file":"1-obverse.dng","folder":%q,"profile":"macro","jpeg":"1-obverse.jpg","exposureError":`, out)
	if err != nil || code != http.StatusCreated || !strings.HasPrefix(answer, want) {
		t.Errorf("got %d %s, %v, want 201 %s...", code, answer, err, want)
	}
	if _, err := os.Stat(filepath.Join(out, "1-obverse.jpg")); err != nil {
		t.Error(err)
	}
}

func TestNoProfileFolder(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	out := filepath.Join(t.TempDir(), "coins")
	c := start(t, "none", "-fake", "-port", "0", "-out", out)
	url := c.url(t)
	const reason = "profiles can't be used: neither $XDG_CONFIG_HOME nor $HOME are defined"
	if line := c.line(t); line != "coinbench: "+reason {
		t.Errorf("printed %q, want why profiles can't be used", line)
	}
	waitStatus(t, url, connected)
	if code, got := get(t, url+"api/profiles"); code != http.StatusInternalServerError || got != `{"error":"`+reason+`"}` {
		t.Errorf("the profiles: got %d %s, want 500 with the reason", code, got)
	}
	wantAnswer(t, url, `{"id":"1","side":"obverse","profile":"macro"}`, http.StatusInternalServerError, `{"error":"`+reason+`"}`)
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("the capture with a profile made the folder: %v", err)
	}

	want := fmt.Sprintf(`{"file":"1-obverse.dng","folder":%q,"jpeg":"1-obverse.jpg","whiteBalance":"camera"}`, out)
	wantAnswer(t, url, `{"id":"1","side":"obverse"}`, http.StatusCreated, want)
	if _, err := os.Stat(filepath.Join(out, "1-obverse.jpg")); err != nil {
		t.Error(err)
	}
}

func TestInterruptDuringAPhoto(t *testing.T) {
	out := t.TempDir()
	c := start(t, "loud", "-port", "0", "-out", out)
	url := c.url(t)
	if line := c.line(t); line != "test: camera opened" {
		t.Fatalf("printed %q, want the camera opened", line)
	}
	waitStatus(t, url, connected)
	if code, answer, err := post(url, "api/settings", "PUT", `{"setting":"shutter","value":"15"}`); err != nil || code != http.StatusNoContent {
		t.Fatalf("setting the shutter answered %d %s, %v", code, answer, err)
	}
	sent := time.Now()
	answered := make(chan string, 1)
	go func() {
		code, answer, err := post(url, "api/captures", "POST", `{"id":"1","side":"obverse"}`)
		answered <- fmt.Sprint(code, " ", answer, " ", err)
	}()
	waitStatus(t, url, `{"camera":{"connected":true,"model":"Fake camera"},"running":"capture"}`)

	time.Sleep(time.Until(sent.Add(time.Second)))
	interrupted := time.Now()
	c.signal(t, syscall.SIGINT)
	if line := c.line(t); line != "coinbench: finishing what is running, then closing the camera" {
		t.Fatalf("printed %q, want it to wait for the photo", line)
	}
	if took := time.Since(interrupted); took > 2*time.Second {
		t.Errorf("it took %v to say so", took)
	}
	// Not taken, whether the port is closed already or not.
	code, answer, err := post(url, "api/captures", "POST", `{"id":"2","side":"obverse"}`)
	if err == nil && code == http.StatusCreated {
		t.Errorf("a capture after Ctrl-C answered %d %s", code, answer)
	}
	// After the prompt would come without the wait.
	time.Sleep(time.Until(sent.Add(13 * time.Second)))
	c.signal(t, syscall.SIGINT)

	lines, end := c.end(t)
	if end != "exit status 0" {
		t.Errorf("ended with %q, want exit status 0", end)
	}
	if want := []string{"test: camera closed"}; fmt.Sprint(lines) != fmt.Sprint(want) {
		t.Errorf("printed %q, want %q", lines, want)
	}
	wantPhoto(t, filepath.Join(out, "1-obverse.dng"), "15")
	want := fmt.Sprintf(`201 {"file":"1-obverse.dng","folder":%q,"jpeg":"1-obverse.jpg","whiteBalance":"camera"} <nil>`, out)
	if got := <-answered; got != want {
		t.Errorf("the capture answered %s, want %s", got, want)
	}
	if _, err := os.Stat(filepath.Join(out, "2-obverse.dng")); !os.IsNotExist(err) {
		t.Errorf("the capture after Ctrl-C was taken: %v", err)
	}
}

func TestInterruptDuringAStuckPhoto(t *testing.T) {
	c := start(t, "stuckphoto", "-port", "0", "-out", t.TempDir())
	url := c.url(t)
	waitStatus(t, url, connected)
	go post(url, "api/captures", "POST", `{"id":"1","side":"obverse"}`)
	// Not the status, which says running before the photo has started.
	if line := c.line(t); line != "test: photo started" {
		t.Fatalf("printed %q, want the photo started", line)
	}

	first := time.Now()
	c.signal(t, syscall.SIGINT)
	if line := c.line(t); line != "coinbench: finishing what is running, then closing the camera" {
		t.Fatalf("printed %q, want it to wait for the photo", line)
	}
	c.signal(t, syscall.SIGINT)
	want := "coinbench: the camera does not answer, press Ctrl-C again to quit without closing it"
	if line := c.lineWithin(t, 2*patience); line != want {
		t.Fatalf("printed %q, want %q", line, want)
	}
	// 2 s for the photo, 8 s for the camera.
	if waited := time.Since(first); waited < 10*time.Second || waited > 12*time.Second {
		t.Errorf("the prompt came after %v, want 10 s", waited)
	}
	c.signal(t, syscall.SIGINT)
	if lines, end := c.end(t); end != "signal: interrupt" || len(lines) != 0 {
		t.Errorf("ended with %q after printing %q, want signal: interrupt and nothing", end, lines)
	}
}
