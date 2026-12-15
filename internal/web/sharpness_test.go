package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
	"github.com/jlegate/coinbench/internal/sharpness"
)

// sharpAnswer is what GET /api/sharpness answers.
type sharpAnswer struct {
	Sharpness float64 `json:"sharpness"`
	Frame     int     `json:"frame"`
	Error     string  `json:"error"`
}

// sharpnessOf asks for the sharpness with query, such as "?stream=one".
func (ts *testServer) sharpnessOf(t *testing.T, query string) (*http.Response, sharpAnswer) {
	t.Helper()
	resp, body := ts.do(t, "GET", "/api/sharpness"+query, nil)
	var a sharpAnswer
	if err := json.Unmarshal([]byte(body), &a); err != nil {
		t.Fatalf("GET /api/sharpness%s: %d %q: %v", query, resp.StatusCode, body, err)
	}
	return resp, a
}

// wantScore asks for the sharpness and fails unless the answer is 200.
func (ts *testServer) wantScore(t *testing.T, query string) sharpAnswer {
	t.Helper()
	resp, a := ts.sharpnessOf(t, query)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/sharpness%s: got %d %q, want 200", query, resp.StatusCode, a.Error)
	}
	return a
}

// wantNoScore asks for the sharpness and fails unless the answer is code
// with an error that starts with want.
func (ts *testServer) wantNoScore(t *testing.T, query string, code int, want string) {
	t.Helper()
	resp, a := ts.sharpnessOf(t, query)
	if resp.StatusCode != code || !strings.HasPrefix(a.Error, want) {
		t.Errorf("GET /api/sharpness%s: got %d %q, want %d %q", query, resp.StatusCode, a.Error, code, want)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET /api/sharpness%s: Cache-Control is %q", query, got)
	}
}

const noFrame = "no live view frame for this stream"

// startSlow starts a server on a camera that hands out only the frames it's
// given.
func startSlow(t *testing.T) (slowCamera, *testServer) {
	t.Helper()
	cam := slowCamera{
		Fake:   camera.NewFake(),
		frames: make(chan []byte, 1),
	}
	ts := startConnected(t, cam)
	// Before the session's end, which waits for LiveViewFrame().
	t.Cleanup(func() { close(cam.frames) })
	return cam, ts
}

// halfFlat returns a 64x64 JPEG, flat on its left half and with fine detail
// on its right. The halves are whole JPEG blocks, so the left stays flat.
func halfFlat(t *testing.T) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			shade := uint8(128)
			if x >= 32 {
				shade = uint8((x*37 + y*91 + x*y*13) % 256)
			}
			img.SetGray(x, y, color.Gray{Y: shade})
		}
	}
	return encodeJPEG(t, img)
}

func encodeJPEG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// give hands the slow camera a frame and reads it from the stream. live()
// keeps a frame before it writes it.
func give(t *testing.T, cam slowCamera, parts *multipart.Reader, frame []byte) {
	t.Helper()
	cam.frames <- frame
	if got := readFrame(t, parts); !bytes.Equal(got, frame) {
		t.Fatalf("the stream sent %d bytes, want the %d given", len(got), len(frame))
	}
}

// openWithID opens a stream with this id.
func openWithID(t *testing.T, ctx context.Context, ts *testServer, id string) *multipart.Reader {
	t.Helper()
	return partReader(t, openStreamAt(t, ctx, ts, "/live.mjpg?id="+id))
}

func TestSharpness(t *testing.T) {
	ts := startConnected(t, camera.NewFake())
	parts := openWithID(t, t.Context(), ts, "one")
	readFrame(t, parts)
	resp, a := ts.sharpnessOf(t, "?stream=one")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("got %d %q, want 200", resp.StatusCode, a.Error)
	}
	if a.Sharpness <= 0 || a.Frame < 1 {
		t.Errorf("got %+v, want a score above 0 and a frame of 1 or more", a)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control is %q", got)
	}
	if got := resp.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type is %q", got)
	}
}

func TestSharpnessCountsTheFrames(t *testing.T) {
	cam, ts := startSlow(t)
	one := openWithID(t, t.Context(), ts, "one")
	first, second := halfFlat(t), encodeJPEG(t, image.NewGray(image.Rect(0, 0, 8, 8)))
	give(t, cam, one, first)
	want := ts.wantScore(t, "?stream=one")
	if want.Frame != 1 {
		t.Errorf("after the first frame: frame %d, want 1", want.Frame)
	}
	// No new frame: the same answer every time.
	for range 3 {
		if got := ts.wantScore(t, "?stream=one"); got != want {
			t.Errorf("with no new frame: got %+v, want %+v", got, want)
		}
	}
	give(t, cam, one, second)
	if got := ts.wantScore(t, "?stream=one"); got.Frame != 2 || got.Sharpness != 0 {
		t.Errorf("after the second frame: got %+v, want frame 2 and the blank frame's 0", got)
	}

	// Each stream counts its own.
	two := openWithID(t, t.Context(), ts, "two")
	ts.waitStatus(t, "?stream=two", streaming)
	cam.frames <- first
	readFrame(t, one)
	readFrame(t, two)
	if got := ts.wantScore(t, "?stream=two"); got.Frame != 1 {
		t.Errorf("the second stream's first frame is frame %d, want 1", got.Frame)
	}
	if got := ts.wantScore(t, "?stream=one"); got.Frame != 3 {
		t.Errorf("the first stream's third frame is frame %d, want 3", got.Frame)
	}
}

// readAll reads the stream until it ends, so the camera never waits for it.
func readAll(t *testing.T, ctx context.Context, ts *testServer, id string) {
	t.Helper()
	resp := openStreamAt(t, ctx, ts, "/live.mjpg?id="+id)
	go io.Copy(io.Discard, resp.Body)
}

// scoresUntil collects the stream's scores until its frame has risen by n
// from the first answer.
func (ts *testServer) scoresUntil(t *testing.T, id string, n int) (low, high float64) {
	t.Helper()
	low, high = math.Inf(1), math.Inf(-1)
	from := ts.wantScore(t, "?stream="+id).Frame
	waitFor(t, fmt.Sprintf("%d frames", n), func() bool {
		a := ts.wantScore(t, "?stream="+id)
		low, high = min(low, a.Sharpness), max(high, a.Sharpness)
		return a.Frame >= from+n
	})
	return low, high
}

func TestSharpnessFollowsTheFocus(t *testing.T) {
	fake := camera.NewFake()
	ts := startConnected(t, fake)
	// Its timeout would end the stream.
	ts.client.Timeout = 0
	readAll(t, t.Context(), ts, "one")
	waitFor(t, "a frame", func() bool {
		resp, _ := ts.sharpnessOf(t, "?stream=one")
		return resp.StatusCode == http.StatusOK
	})
	sharpLow, sharpHigh := ts.scoresUntil(t, "one", 16)

	// Up to two sharp frames are on their way when Defocus() returns.
	fake.Defocus(3)
	ts.scoresUntil(t, "one", 2)
	blurLow, blurHigh := ts.scoresUntil(t, "one", 16)
	if blurHigh >= sharpLow {
		t.Errorf("out of focus the scores are %v to %v, want all below the sharp %v to %v", blurLow, blurHigh, sharpLow, sharpHigh)
	}

	fake.Defocus(0)
	ts.scoresUntil(t, "one", 2)
	if low, high := ts.scoresUntil(t, "one", 16); low <= blurHigh {
		t.Errorf("in focus again the scores are %v to %v, want all above the blurred %v to %v", low, high, blurLow, blurHigh)
	}
}

func TestSharpnessOfAPart(t *testing.T) {
	cam, ts := startSlow(t)
	give(t, cam, openWithID(t, t.Context(), ts, "one"), halfFlat(t))
	whole := ts.wantScore(t, "?stream=one")
	right := ts.wantScore(t, "?stream=one&x=0.5&y=0&w=0.5&h=1")
	left := ts.wantScore(t, "?stream=one&x=0&y=0&w=0.5&h=1")
	all := ts.wantScore(t, "?stream=one&x=0&y=0&w=1&h=1")
	if right.Sharpness <= whole.Sharpness {
		t.Errorf("the detailed right half scores %v, want more than the whole frame's %v", right.Sharpness, whole.Sharpness)
	}
	if left.Sharpness >= right.Sharpness/100 {
		t.Errorf("the flat left half scores %v, want under a hundredth of the right half's %v", left.Sharpness, right.Sharpness)
	}
	if all != whole {
		t.Errorf("the whole frame as a part: got %+v, want %+v as without a part", all, whole)
	}
	for _, a := range []sharpAnswer{right, left, all} {
		if a.Frame != whole.Frame {
			t.Errorf("a part has frame %d, want %d", a.Frame, whole.Frame)
		}
	}
}

func TestBadSharpnessPart(t *testing.T) {
	cam, ts := startSlow(t)
	give(t, cam, openWithID(t, t.Context(), ts, "one"), halfFlat(t))
	want := ts.wantScore(t, "?stream=one")
	for _, part := range []string{
		"&x=0",
		"&x=0&y=0&w=1",
		"&y=0&w=1&h=1",
		"&x=abc&y=0&w=1&h=1",
		"&x=&y=0&w=1&h=1",
		"&x=NaN&y=0&w=1&h=1",
		"&x=0&y=0&w=Inf&h=1",
		"&x=-0.1&y=0&w=0.5&h=1",
		"&x=0&y=0&w=0&h=1",
		"&x=0&y=0&w=1&h=-0.5",
		"&x=0.6&y=0&w=0.5&h=1",
		"&x=0&y=0.6&w=1&h=0.5",
		// One pixel each way.
		"&x=0&y=0&w=0.01&h=0.01",
	} {
		ts.wantNoScore(t, "?stream=one"+part, http.StatusBadRequest, "bad part: ")
		if got := ts.wantScore(t, "?stream=one"); got != want {
			t.Errorf("after %s: got %+v, want %+v", part, got, want)
		}
		ts.wantNoScore(t, "?stream=nope"+part, http.StatusNotFound, noFrame)
	}
	// The first of two counts.
	if got := ts.wantScore(t, "?stream=one&x=0.5&x=-1&y=0&w=0.5&h=1"); got.Sharpness <= want.Sharpness {
		t.Errorf("with x twice: got %+v, want the right half's score", got)
	}
}

func TestSharpnessWithoutTheStream(t *testing.T) {
	fake := camera.NewFake()
	ts := startConnected(t, fake)
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	readFrame(t, openWithID(t, ctx, ts, "gone"))
	readFrame(t, openWithID(t, t.Context(), ts, "mine"))
	readFrame(t, partReader(t, openStream(t, t.Context(), ts)))
	ts.wantScore(t, "?stream=gone")
	leave()
	ts.waitStatus(t, "?stream=gone", connected)
	for _, query := range []string{"", "?stream=", "?stream=other", "?stream=min", "?stream=gone", "?id=mine", "?stream=nil"} {
		ts.wantNoScore(t, query, http.StatusNotFound, noFrame)
	}
	ts.wantScore(t, "?stream=mine")

	// The camera goes away.
	fake.Disconnect()
	ts.waitStatus(t, "?stream=mine", `{"camera":{"connected":false,"error":"no camera found"}}`)
	ts.wantNoScore(t, "?stream=mine", http.StatusNotFound, noFrame)
}

func TestSharpnessWithoutACamera(t *testing.T) {
	ts := startServer(t, openFails)
	waitFor(t, "the failed open", func() bool {
		return ts.session.Status().Error != ""
	})
	ts.wantNoScore(t, "?stream=one", http.StatusNotFound, noFrame)
}

func TestSharpnessBeforeTheFirstFrame(t *testing.T) {
	cam, ts := startSlow(t)
	parts := openWithID(t, t.Context(), ts, "one")
	ts.waitStatus(t, "?stream=one", streaming)
	ts.wantNoScore(t, "?stream=one", http.StatusNotFound, noFrame)
	ts.wantNoScore(t, "?stream=one&x=0&y=0&w=1&h=1", http.StatusNotFound, noFrame)
	give(t, cam, parts, halfFlat(t))
	ts.wantScore(t, "?stream=one")
}

func TestSharpnessOfBrokenFrames(t *testing.T) {
	cam, ts := startSlow(t)
	parts := openWithID(t, t.Context(), ts, "one")
	good := halfFlat(t)
	for _, tt := range []struct {
		name  string
		frame []byte
	}{
		{"junk", []byte("not a picture")},
		{"a cut JPEG", good[:len(good)/2]},
		{"a JPEG of 2x2", encodeJPEG(t, image.NewGray(image.Rect(0, 0, 2, 2)))},
	} {
		give(t, cam, parts, tt.frame)
		ts.wantNoScore(t, "?stream=one", http.StatusInternalServerError, "can't read the frame: ")
		give(t, cam, parts, good)
		if got := ts.wantScore(t, "?stream=one"); got.Sharpness <= 0 {
			t.Errorf("a good frame after %s scores %v", tt.name, got.Sharpness)
		}
	}
	blank := image.NewGray(image.Rect(0, 0, 64, 64))
	for i := range blank.Pix {
		blank.Pix[i] = 200
	}
	give(t, cam, parts, encodeJPEG(t, blank))
	if got := ts.wantScore(t, "?stream=one"); got.Sharpness != 0 {
		t.Errorf("a blank frame scores %v, want 0", got.Sharpness)
	}
}

// While the session waits inside LiveViewFrame() nothing can go through it.
func TestSharpnessLeavesTheCameraAlone(t *testing.T) {
	cam, ts := startSlow(t)
	give(t, cam, openWithID(t, t.Context(), ts, "one"), halfFlat(t))
	start := time.Now()
	for range 5 {
		ts.wantScore(t, "?stream=one")
		ts.wantScore(t, "?stream=one&x=0.5&y=0&w=0.5&h=1")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("10 answers took %v while the camera was busy", took)
	}

	// Without a stream, live view stays off.
	fake := camera.NewFake()
	plain := startConnected(t, fake)
	plain.wantNoScore(t, "?stream=one", http.StatusNotFound, noFrame)
	plain.wantNoScore(t, "", http.StatusNotFound, noFrame)
	if fake.LiveView() {
		t.Error("asking for the sharpness turned live view on")
	}
}

func TestSharpnessFromAnotherSite(t *testing.T) {
	ts := startConnected(t, camera.NewFake())
	readFrame(t, openWithID(t, t.Context(), ts, "one"))
	resp, _ := ts.do(t, "GET", "/api/sharpness?stream=one", map[string]string{"Origin": "http://evil.example"})
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("with another site's Origin: got %d, want 403", resp.StatusCode)
	}
}

// The page's side.

// sharpRules are the page's own constants for the sharpness.
type sharpRules struct {
	pace    time.Duration // between two rounds
	settle  time.Duration
	gap     time.Duration // between two readings aloud
	repeats int           // answers for the same frame until "not read"
}

func (p *page) sharpRules() sharpRules {
	p.t.Helper()
	var r struct {
		Pace, Settle, Gap, Repeats int
	}
	p.jsInto(&r, `({ pace: sharpnessPace, settle: sharpnessSettle, gap: readAloudGap, repeats: sharpnessRepeats })`)
	return sharpRules{
		pace:    time.Duration(r.Pace) * time.Millisecond,
		settle:  time.Duration(r.Settle) * time.Millisecond,
		gap:     time.Duration(r.Gap) * time.Millisecond,
		repeats: r.Repeats,
	}
}

// settleRounds is how many rounds from the one that sees a change are still
// in the settle time.
func (r sharpRules) settleRounds() int {
	n := 0
	for time.Duration(n)*r.pace < r.settle {
		n++
	}
	return n
}

// line returns the text of the sharpness line, or "hidden".
func (p *page) line() string {
	p.t.Helper()
	got, err := strconv.Unquote(p.js(`document.getElementById("sharpness").checkVisibility() ?
		document.getElementById("sharpness-text").textContent : "hidden"`))
	if err != nil {
		p.t.Fatal(err)
	}
	return got
}

func (p *page) wantLine(when, want string) {
	p.t.Helper()
	if got := p.line(); got != want {
		p.t.Errorf("%s the line says %q, want %q", when, got, want)
	}
}

// recordLine keeps from now on each state of the line in lineSeen.
func (p *page) recordLine() {
	p.t.Helper()
	p.js(`{
		const line = document.getElementById("sharpness");
		const text = document.getElementById("sharpness-text");
		window.lineSeen = [];
		const note = () => lineSeen.push(line.hidden ? "hidden" : text.textContent);
		note();
		new MutationObserver(note).observe(line, { subtree: true, childList: true, characterData: true, attributes: true });
	}`)
}

// lineSeen returns what recordLine() kept. The observer has had its turn
// once the page has drawn.
func (p *page) lineSeen() []string {
	p.t.Helper()
	p.js("new Promise((seen) => requestAnimationFrame(() => requestAnimationFrame(seen)))")
	var seen []string
	p.jsInto(&seen, "lineSeen")
	return seen
}

// wantNeverSaid fails if the line has said something with text in it.
func (p *page) wantNeverSaid(when, text string) {
	p.t.Helper()
	for _, seen := range p.lineSeen() {
		if strings.Contains(seen, text) {
			p.t.Errorf("%s the line said %q", when, seen)
		}
	}
}

// watchErrors keeps the page's uncaught errors and unhandled rejections.
func (p *page) watchErrors() {
	p.t.Helper()
	p.js(`{
		window.pageErrors = [];
		addEventListener("error", (event) => pageErrors.push(String(event.message)));
		addEventListener("unhandledrejection", (event) => pageErrors.push(String(event.reason)));
	}`)
}

func (p *page) wantNoErrors(when string) {
	p.t.Helper()
	if got := p.js("pageErrors.join()"); got != `""` {
		p.t.Errorf("%s the page had the errors %s", when, got)
	}
}

// sharpStub answers the page's requests for the sharpness in place of the
// server, in turn, with the answers the test gives. Without one it answers
// 404. It keeps the address of each request in sharpAsked. The names on the
// page start with "sharp", as a "let" of the page's script would hide a
// shorter one.
type sharpStub struct {
	p     *page
	rules sharpRules
	frame int // the last frame number given
}

func stubSharpness(p *page) *sharpStub {
	p.t.Helper()
	p.js(`{
		const send = window.fetch;
		window.sharpAsked = [];
		window.sharpAnswers = [];
		window.fetch = async (...request) => {
			if (!String(request[0]).startsWith("/api/sharpness")) {
				return send(...request);
			}
			sharpAsked.push(request[0]);
			const answer = sharpAnswers.shift() ?? { status: 404, body: '{"error":"no live view frame for this stream"}' };
			if (answer.hold) {
				await new Promise((go) => { window.sharpGo = go; });
			}
			if (answer.fail) {
				throw new TypeError("Failed to fetch");
			}
			return new Response(answer.body, { status: answer.status });
		};
	}`)
	return &sharpStub{
		p:     p,
		rules: p.sharpRules(),
	}
}

// answer gives the next answer, as a JavaScript object.
func (s *sharpStub) answer(answer string) {
	s.p.t.Helper()
	s.p.js(fmt.Sprintf("sharpAnswers.push(%s); undefined", answer))
}

func scoreAnswer(score float64, frame int) string {
	return fmt.Sprintf(`{ status: 200, body: '{"sharpness": %v, "frame": %d}' }`, score, frame)
}

// round lets one pace pass and returns the line.
func (s *sharpStub) round() string {
	s.p.t.Helper()
	s.p.passTime(s.rules.pace)
	return s.p.line()
}

// score answers the next round with a score on a new frame.
func (s *sharpStub) score(score float64) string {
	s.p.t.Helper()
	s.frame++
	s.answer(scoreAnswer(score, s.frame))
	return s.round()
}

// again answers the next round with a score on the last frame.
func (s *sharpStub) again(score float64) string {
	s.p.t.Helper()
	s.answer(scoreAnswer(score, s.frame))
	return s.round()
}

// wantScores answers a round with each score on a new frame and checks the
// line after each.
func (s *sharpStub) wantScores(when string, steps ...any) {
	s.p.t.Helper()
	for i := 0; i < len(steps); i += 2 {
		score, want := steps[i].(float64), steps[i+1].(string)
		if got := s.score(score); got != want {
			s.p.t.Errorf("%s after a score of %v the line says %q, want %q", when, score, got, want)
		}
	}
}

// best gets a best of 60 from three new frames.
func (s *sharpStub) best(when string) {
	s.p.t.Helper()
	s.score(60)
	s.score(60)
	if got := s.score(60); got != "Sharpness 60, best 60" {
		s.p.t.Fatalf("%s after three scores of 60 the line says %q", when, got)
	}
}

// settles checks that the line says "not read" through the settle time and
// that new frames in it are ignored. The round that sees the change is the
// first. Then three new frames make a new best.
func (s *sharpStub) settles(when string) {
	s.p.t.Helper()
	for i := range s.rules.settleRounds() {
		if got := s.score(20); got != "Sharpness not read" {
			s.p.t.Fatalf("%s %d rounds after the change the line says %q, want \"Sharpness not read\"", when, i, got)
		}
	}
	s.wantScores(when+", after the settle time", 20.0, "Sharpness 20", 20.0, "Sharpness 20", 20.0, "Sharpness 20, best 20")
}

// lastAsked returns the address of the last request for the sharpness.
func (p *page) lastAsked() string {
	p.t.Helper()
	got, err := strconv.Unquote(p.js("sharpAsked.at(-1)"))
	if err != nil {
		p.t.Fatal(err)
	}
	return got
}

// wantPart fails unless the last request asked for this part, such as
// "&x=0.25&y=0.25&w=0.5&h=0.5", or "" for none. A click lands on a whole
// pixel, so the numbers can be a little off.
func (p *page) wantPart(when, want string) {
	p.t.Helper()
	got := p.lastAsked()
	_, part, _ := strings.Cut(got, "&")
	if want == "" || part == "" {
		if part != want {
			p.t.Errorf("%s the page asked for %s, want the part %q", when, got, want)
		}
		return
	}
	gotValues, err := url.ParseQuery(part)
	if err != nil {
		p.t.Fatal(err)
	}
	wantValues, err := url.ParseQuery(strings.TrimPrefix(want, "&"))
	if err != nil {
		p.t.Fatal(err)
	}
	for _, name := range []string{"x", "y", "w", "h"} {
		g, err := strconv.ParseFloat(gotValues.Get(name), 64)
		w, _ := strconv.ParseFloat(wantValues.Get(name), 64)
		if err != nil || math.Abs(g-w) > 0.005 || len(gotValues[name]) != 1 {
			p.t.Errorf("%s the page asked for %s, want the part %q", when, got, want)
			return
		}
	}
	if len(gotValues) != 4 {
		p.t.Errorf("%s the page asked for %s, want the part %q", when, got, want)
	}
}

// sharpPage opens a page that shows live view on a fake, with the stub.
func sharpPage(t *testing.T) (*page, *sharpStub, *camera.Fake) {
	t.Helper()
	p, fake := watchingPage(t)
	return p, stubSharpness(p), fake
}

func TestSharpnessWindowAndBest(t *testing.T) {
	t.Parallel()
	p, s, _ := sharpPage(t)
	p.wantLine("before a round", "hidden")
	s.wantScores("from the start",
		10.0, "Sharpness 10",
		20.0, "Sharpness 15",
		30.0, "Sharpness 20, best 20",
		60.0, "Sharpness 37, best 37",
		3.0, "Sharpness 31, best 37",
		3.0, "Sharpness 22, best 37",
		3.0, "Sharpness 3.0, best 37",
		9.94, "Sharpness 5.3, best 37",
		16.97, "Sharpness 10, best 37", // 9.97
		2.82, "Sharpness 9.9, best 37", // 9.91
	)
}

func TestSharpnessThreeTimesASecond(t *testing.T) {
	t.Parallel()
	p, s, _ := sharpPage(t)
	p.js(`{
		window.sharpDelays = [];
		const set = window.setTimeout;
		window.setTimeout = (run, ms) => {
			sharpDelays.push(ms);
			return set(run, ms);
		};
	}`)
	for range 5 {
		s.score(10)
	}
	var delays []int
	p.jsInto(&delays, "sharpDelays")
	pace := int(s.rules.pace.Milliseconds())
	if pace != 333 {
		t.Errorf("the pace is %d ms, want 333", pace)
	}
	// A stalled stream says "not read" after about a second.
	if s.rules.repeats != 3 {
		t.Errorf("the line says \"not read\" at the repeat %d, want 3", s.rules.repeats)
	}
	if !slices.Contains(delays, pace) {
		t.Errorf("the timers were set for %v, want %d among them", delays, pace)
	}
	for _, d := range delays {
		if d != pace && d != 1000 {
			t.Errorf("the timers were set for %v, want only %d and update()'s 1000", delays, pace)
			break
		}
	}

	// The next round's timer only after the answer.
	s.frame++
	s.answer(fmt.Sprintf(`{ ...%s, hold: true }`, scoreAnswer(10, s.frame)))
	p.js(fmt.Sprintf("sharpDelays = []; window.sharpHeld = passTime(%d); undefined", pace))
	waitFor(t, "the held request", func() bool {
		return p.js("typeof sharpGo === 'function' && sharpAsked.length") == "6"
	})
	p.js("new Promise((seen) => requestAnimationFrame(() => requestAnimationFrame(seen)))")
	p.jsInto(&delays, "sharpDelays")
	if slices.Contains(delays, pace) {
		t.Errorf("with an answer held the timers were set for %v, want no %d", delays, pace)
	}
	p.js("sharpGo(); sharpHeld")
	p.jsInto(&delays, "sharpDelays")
	if !slices.Contains(delays, pace) {
		t.Errorf("after the answer the timers were set for %v, want %d among them", delays, pace)
	}
}

func TestSharpnessOfOneFrame(t *testing.T) {
	t.Parallel()
	p, s, _ := sharpPage(t)
	p.wantLine("at the start", "hidden")
	if got := s.score(10); got != "Sharpness 10" {
		t.Fatalf("after a score the line says %q", got)
	}
	for i := 1; i < s.rules.repeats; i++ {
		if got := s.again(10); got != "Sharpness 10" {
			t.Errorf("after %d answers for the same frame the line says %q, want \"Sharpness 10\"", i, got)
		}
	}
	if got := s.again(10); got != "Sharpness not read" {
		t.Errorf("after %d answers for the same frame the line says %q, want \"Sharpness not read\"", s.rules.repeats, got)
	}
	s.wantScores("after a stall", 20.0, "Sharpness 20", 20.0, "Sharpness 20", 20.0, "Sharpness 20, best 20")
	// The count starts over with a new frame.
	for i := 1; i <= s.rules.repeats; i++ {
		want := "Sharpness 20, best 20"
		if i == s.rules.repeats {
			want = "Sharpness not read, best 20"
		}
		if got := s.again(20); got != want {
			t.Errorf("after the stall and %d answers for the same frame the line says %q, want %q", i, got, want)
		}
	}
}

// A frame from the settle time can be of the old view, also when it is still
// the newest one after it.
func TestSharpnessOfAnOldFrame(t *testing.T) {
	t.Parallel()
	p, s, fake := sharpPage(t)
	s.best("at 1x")
	p.pressLevel("5x")
	p.waitMagnified(fake, 5, 0.4, 0.4, "5x")
	s.frame++
	for i := range s.rules.settleRounds() + s.rules.repeats + 1 {
		if got := s.again(53); got != "Sharpness not read" {
			t.Errorf("%d rounds after the change the old frame's line says %q, want \"Sharpness not read\"", i, got)
		}
	}
	s.wantScores("after the old frame", 14.0, "Sharpness 14", 14.0, "Sharpness 14", 14.0, "Sharpness 14, best 14")
}

// endStream has the page find its stream ended, as when the server has
// ended it, and open a new one.
func (p *page) endStream() {
	p.t.Helper()
	p.js(`stream = "ended"`)
	p.passTime(time.Second)
	if got := p.js("stream"); got == `"ended"` {
		p.t.Fatal("the page has not opened a new stream")
	}
}

func TestSharpnessOnANewStream(t *testing.T) {
	t.Parallel()
	p, s, fake := sharpPage(t)
	s.best("on the first stream")
	for range s.rules.repeats - 1 {
		s.again(60)
	}
	p.wantLine("before the stream ends", "Sharpness 60, best 60")
	p.endStream()
	s.round()
	p.wantLine("on a new stream", "hidden")

	// A failed request is no answer.
	s.answer("{ fail: true }")
	if got := s.round(); got != "hidden" {
		t.Errorf("after a failed request on a new stream the line says %q, want it hidden", got)
	}
	// The frame has the number of the old stream's last one.
	if got := s.again(30); got != "Sharpness 30" {
		t.Errorf("after the new stream's first frame the line says %q, want \"Sharpness 30\"", got)
	}

	// The view changes before a stream's first answer: the old stream's
	// repeats don't count.
	for range s.rules.repeats - 1 {
		s.again(30)
	}
	p.endStream()
	s.round()
	p.pressLevel("5x")
	p.waitMagnified(fake, 5, 0.4, 0.4, "5x")
	for range s.rules.settleRounds() {
		s.again(30)
	}
	for i := 1; i <= s.rules.repeats; i++ {
		want := "hidden"
		if i == s.rules.repeats {
			want = "Sharpness not read"
		}
		if got := s.again(30); got != want {
			t.Errorf("after %d repeats on the new stream the line says %q, want %q", i, got, want)
		}
	}

	// A frame that can't be read is an answer.
	p.endStream()
	s.round()
	p.wantLine("on another stream", "hidden")
	s.answer(`{ status: 500, body: '{"error":"can\'t read the frame"}' }`)
	if got := s.round(); got != "Sharpness not read" {
		t.Errorf("after a broken first frame the line says %q, want \"Sharpness not read\"", got)
	}
}

// This is all that the page does for a photo: its frames stop for a while,
// and the same view comes back. TestSharpnessAfterAPhoto() takes a real one.
func TestSharpnessAfterAGapInTheFrames(t *testing.T) {
	t.Parallel()
	p, s, _ := sharpPage(t)
	s.wantScores("from the start", 10.0, "Sharpness 10", 20.0, "Sharpness 15", 30.0, "Sharpness 20, best 20",
		60.0, "Sharpness 37, best 37", 0.0, "Sharpness 30, best 37", 0.0, "Sharpness 20, best 37")
	for i := 1; i <= 10; i++ {
		want := "Sharpness 20, best 37"
		if i >= s.rules.repeats {
			want = "Sharpness not read, best 37"
		}
		if got := s.again(0); got != want {
			t.Errorf("after %d answers for the same frame the line says %q, want %q", i, got, want)
		}
	}
	s.wantScores("after the gap", 30.0, "Sharpness 30, best 37", 30.0, "Sharpness 30, best 37", 30.0, "Sharpness 30, best 37")
	p.wantLine("at the end", "Sharpness 30, best 37")
}

func TestSharpnessAfterAPhoto(t *testing.T) {
	t.Parallel()
	p, ts, cam := photoPage(t)
	p.pressLevel("5x")
	p.waitMagnified(cam.Fake, 5, 0.4, 0.4, "5x")
	for range p.sharpRules().settleRounds() + 3 {
		p.realRound(ts)
	}
	pace := p.sharpRules().pace

	letGo := hold(t, cam)
	p.typeID("1")
	p.click("take-photo")
	cam.waitPhotos(t, 1)
	waitFor(t, "the frames to stop", func() bool {
		p.passTime(pace)
		return strings.HasPrefix(p.line(), "Sharpness not read, best ")
	})
	best := strings.TrimPrefix(p.line(), "Sharpness not read")

	letGo()
	p.waitPhotoNote("after the photo", ts.savedNote("1-obverse.dng"))
	p.recordLine()
	p.passTime(time.Second)
	p.waitMagnified(cam.Fake, 5, 0.4, 0.4, "5x")
	// One or two frames can't set a best, so this is the one from before.
	line := p.realRound(ts)
	numbers(t, line)
	if !strings.HasSuffix(line, best) {
		t.Errorf("after the photo the line says %q, want it to end in %q", line, best)
	}
	for _, seen := range p.lineSeen() {
		if !strings.Contains(seen, ", best ") {
			t.Errorf("after the photo the line said %q, without a best", seen)
		}
	}
}

// The camera can send one frame of the whole view after a photo, before it is
// magnified again. The fake never does, so the stub gives it a score.
func TestSharpnessOfTheFrameAfterAPhoto(t *testing.T) {
	t.Parallel()
	const notRead = "Sharpness not read, best 60"
	for _, other := range []bool{false, true} {
		t.Run(fmt.Sprint("another page's ", other), func(t *testing.T) {
			t.Parallel()
			p, ts, cam := photoPage(t)
			s := stubSharpness(p)
			s.best("before the photo")
			letGo := hold(t, cam)
			var answer <-chan int
			if other {
				answer = ts.captureLater(captureOf("1", "obverse", false))
				cam.waitPhotos(t, 1)
				p.passTime(time.Second)
			} else {
				p.typeID("1")
				p.click("take-photo")
				cam.waitPhotos(t, 1)
			}
			p.wantDisabled("during the photo", allDisabled)
			for range s.rules.repeats {
				s.again(60)
			}
			p.wantLine("during the photo", notRead)
			// The page still waits for the file or the next status.
			if got := s.score(999); got != notRead {
				t.Errorf("after a new frame during the photo the line says %q, want %q", got, notRead)
			}

			letGo()
			if other {
				wantCode(t, answer, http.StatusCreated)
				// The round in which the page learns of the end.
				if got := s.score(999); got != notRead {
					t.Errorf("as the photo ends the line says %q, want %q", got, notRead)
				}
			}
			waitFor(t, "the controls", func() bool {
				return p.disabled() == ""
			})
			for i := range s.rules.settleRounds() - 1 {
				if got := s.score(999); got != notRead {
					t.Errorf("%d rounds after the photo the line says %q, want %q", i+1, got, notRead)
				}
			}
			if got := s.again(999); got != notRead {
				t.Errorf("with the old frame still the newest the line says %q, want %q", got, notRead)
			}
			s.wantScores("after the photo", 60.0, "Sharpness 60, best 60", 60.0, "Sharpness 60, best 60", 60.0, "Sharpness 60, best 60")
		})
	}
}

func TestSharpnessOnAPageOpenedDuringAPhoto(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	ts := startConnected(t, cam)
	letGo := hold(t, cam)
	answer := ts.captureLater(captureOf("1", "obverse", false))
	cam.waitPhotos(t, 1)
	p := openPage(t, ts)
	s := stubSharpness(p)
	letGo()
	wantCode(t, answer, http.StatusCreated)
	p.passTime(time.Second)
	p.waitShows(watching)
	for i := range s.rules.settleRounds() - 1 {
		if got := s.score(999); got != "hidden" {
			t.Errorf("%d rounds after the photo the line says %q, want it hidden", i+1, got)
		}
	}
	s.wantScores("after the photo", 60.0, "Sharpness 60", 60.0, "Sharpness 60", 60.0, "Sharpness 60, best 60")
}

func TestSharpnessControlsDuringAPhoto(t *testing.T) {
	t.Parallel()
	p, _, cam := photoPage(t)
	s := stubSharpness(p)
	s.best("before the photo")
	p.js(`document.getElementById("reset-best").focus()`)
	letGo := hold(t, cam)
	p.typeID("1")
	p.js(`document.getElementById("reset-best").focus()`)
	p.click("take-photo")
	cam.waitPhotos(t, 1)
	p.wantDisabled("during the photo", allDisabled)
	p.wantFocus("during the photo", "reset-best")

	p.press("Tab", 9)
	p.wantFocus("after Tab during the photo", "read-aloud")
	for _, want := range []string{"true", "false"} {
		p.pressSpace()
		if got := p.js(`document.getElementById("read-aloud").checked`); got != want {
			t.Errorf("after Space during the photo the checkbox's checked is %s, want %s", got, want)
		}
	}
	p.js(`document.getElementById("reset-best").focus()`)
	p.pressSpace()
	p.wantLine("after Reset best during the photo", "Sharpness 60")

	letGo()
	waitFor(t, "the controls", func() bool {
		return p.disabled() == ""
	})
	p.wantFocus("after the photo", "reset-best")
}

func TestSharpnessStartsOverWithTheView(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		before func(p *page, fake *camera.Fake)
		change func(p *page, fake *camera.Fake)
	}{
		{
			"a click on another place at 5x",
			func(p *page, fake *camera.Fake) {
				p.clickAt(0.5, 0.5)
				p.waitMagnified(fake, 5, 0.4, 0.4, "5x")
			},
			func(p *page, fake *camera.Fake) {
				p.clickAt(0.75, 0.25)
				p.waitMagnified(fake, 5, 0.45, 0.35, "5x")
			},
		},
		{
			"1x to 5x",
			nil,
			func(p *page, fake *camera.Fake) {
				p.pressLevel("5x")
				p.waitMagnified(fake, 5, 0.4, 0.4, "5x")
			},
		},
		{
			"5x to 1x",
			func(p *page, fake *camera.Fake) {
				p.pressLevel("5x")
				p.waitMagnified(fake, 5, 0.4, 0.4, "5x")
			},
			func(p *page, fake *camera.Fake) {
				p.pressLevel("1x")
				p.waitMagnified(fake, 1, 0, 0, "1x")
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p, s, fake := sharpPage(t)
			s.score(5)
			if tt.before != nil {
				tt.before(p, fake)
				s.settles("before")
			}
			s.best("before the change")
			s.wantScores("before the change", 20.0, "Sharpness 47, best 60")
			tt.change(p, fake)
			// Only the next round sees the change.
			p.wantLine("right after the change", "Sharpness 47, best 60")
			s.settles("after the change")
		})
	}
}

func TestSharpnessDropsAnOldAnswer(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		before func(p *page, fake *camera.Fake)
		change func(p *page, fake *camera.Fake)
	}{
		{
			"a move",
			nil,
			func(p *page, fake *camera.Fake) {
				p.clickAt(0.5, 0.5)
				p.waitMagnified(fake, 5, 0.4, 0.4, "5x")
			},
		},
		{
			"5x to 10x",
			func(p *page, fake *camera.Fake) {
				p.pressLevel("5x")
				p.waitMagnified(fake, 5, 0.4, 0.4, "5x")
			},
			func(p *page, fake *camera.Fake) {
				p.pressLevel("10x")
				p.waitMagnified(fake, 5, 0.4, 0.4, "10x")
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p, s, fake := sharpPage(t)
			s.score(5)
			if tt.before != nil {
				tt.before(p, fake)
				s.settles("before")
			}
			p.recordLine()
			s.frame++
			s.answer(fmt.Sprintf(`{ ...%s, hold: true }`, scoreAnswer(9999, s.frame)))
			p.js(fmt.Sprintf("window.sharpHeld = passTime(%d); undefined", s.rules.pace.Milliseconds()))
			waitFor(t, "the held request", func() bool {
				return p.js("typeof sharpGo") == `"function"`
			})
			tt.change(p, fake)
			p.js("sharpGo(); sharpHeld")
			s.settles("after the change")
			// With the window's 20s the old answer would show as 3346.
			for _, seen := range p.lineSeen() {
				if regexp.MustCompile(`[0-9]{4}`).MatchString(seen) {
					t.Errorf("with an answer from before the change the line said %q", seen)
				}
			}
		})
	}
}

func TestSharpnessOfTheShownHalf(t *testing.T) {
	t.Parallel()
	p, s, fake := sharpPage(t)
	s.best("at 1x")
	p.pressLevel("5x")
	p.waitMagnified(fake, 5, 0.4, 0.4, "5x")
	s.settles("at 5x")
	if got := p.js(`sharpAsked.filter((url) => /[?&][xywh]=/.test(url)).length`); got != "0" {
		t.Errorf("at 1x and 5x %s requests asked for a part, want none", got)
	}

	const middle = "&x=0.25&y=0.25&w=0.5&h=0.5"
	p.pressLevel("10x")
	p.waitMagnified(fake, 5, 0.4, 0.4, "10x")
	from := p.js("sharpAsked.length")
	s.settles("at 10x")
	if got := p.js(fmt.Sprintf(`sharpAsked.slice(%s).filter((url) => !url.endsWith(%q)).join()`, from, middle)); got != `""` {
		t.Errorf("at 10x the page asked for %s, want each with %s", got, middle)
	}

	// In the corner, as TestEnlarged() gets there.
	p.pressLevel("1x")
	p.waitMagnified(fake, 1, 0, 0, "1x")
	p.clickAt(0.12, 0.88)
	p.waitMagnified(fake, 5, 0.02, 0.78, "5x")
	p.pressLevel("10x")
	p.waitMagnified(fake, 5, 0.02, 0.78, "10x")
	for range 2 {
		p.clickAt(0, 1)
		p.waitMagnified(fake, 5, 0, 0.8, "10x")
		p.waitInStep(fake)
	}
	p.waitWindow("in the corner at 10x", 0, 0.5, 0.5, 0.5)
	s.settles("in the corner at 10x")
	p.wantPart("in the corner at 10x", "&x=0&y=0.5&w=0.5&h=0.5")

	// Half a box back: the camera's part stays, the shown half moves.
	p.clickAt(1, 0)
	p.waitWindow("half a box from the corner at 10x", 0.25, 0.25, 0.5, 0.5)
	s.settles("half a box from the corner at 10x")
	p.wantPart("half a box from the corner at 10x", middle)

	p.pressLevel("5x")
	p.waitMagnified(fake, 5, 0, 0.8, "5x")
	s.settles("back at 5x")
	p.wantPart("back at 5x", "")

	// Paused at 10x, and back.
	p.pressLevel("10x")
	p.waitMagnified(fake, 5, 0, 0.8, "10x")
	s.settles("at 10x again")
	p.passTime(idleLimit)
	p.wantPaused(fake, "at the limit")
	p.js(`document.getElementById("start").click()`)
	p.passTime(time.Second)
	p.waitShows(watching)
	s.score(20)
	p.wantPart("after the pause", "")
}

// sharpFrames returns the lowest and the highest score of the fake's sharp
// frames at 1x.
func sharpFrames(t *testing.T) (low, high float64) {
	t.Helper()
	fake := camera.NewFake()
	low, high = math.Inf(1), math.Inf(-1)
	for range 16 {
		frame, err := fake.LiveViewFrame()
		if err != nil {
			t.Fatal(err)
		}
		score, err := sharpness.Score(frame)
		if err != nil {
			t.Fatal(err)
		}
		low, high = min(low, score), max(high, score)
	}
	return low, high
}

var lineText = regexp.MustCompile(`^Sharpness ([0-9.]+)(?:, best ([0-9.]+))?$`)

// numbers reads the number and the best from the line. The best is NaN
// without one.
func numbers(t *testing.T, line string) (number, best float64) {
	t.Helper()
	m := lineText.FindStringSubmatch(line)
	if m == nil {
		t.Fatalf("the line says %q, want a number", line)
	}
	number, _ = strconv.ParseFloat(m[1], 64)
	best = math.NaN()
	if m[2] != "" {
		best, _ = strconv.ParseFloat(m[2], 64)
	}
	return number, best
}

// within reports whether a number on the line can be a rounding of a value
// from low to high.
func within(n, low, high float64) bool {
	return n >= low-0.5 && n <= high+0.5
}

// realRound waits for a frame of the page's stream that the page has not
// counted yet, then lets one round pass.
func (p *page) realRound(ts *testServer) string {
	p.t.Helper()
	stream, err := strconv.Unquote(p.js("stream"))
	if err != nil {
		p.t.Fatal(err)
	}
	var last int
	p.jsInto(&last, "lastFrame ?? 0")
	waitFor(p.t, "a new frame", func() bool {
		resp, a := ts.sharpnessOf(p.t, "?stream="+stream)
		return resp.StatusCode == http.StatusOK && a.Frame > last
	})
	p.passTime(p.sharpRules().pace)
	return p.line()
}

// waitFrames waits until the page's stream has had n more frames.
func (p *page) waitFrames(ts *testServer, n int) {
	p.t.Helper()
	stream, err := strconv.Unquote(p.js("stream"))
	if err != nil {
		p.t.Fatal(err)
	}
	from := ts.wantScore(p.t, "?stream="+stream).Frame
	waitFor(p.t, fmt.Sprintf("%d more frames", n), func() bool {
		return ts.wantScore(p.t, "?stream="+stream).Frame >= from+n
	})
}

func TestSharpnessShows(t *testing.T) {
	t.Parallel()
	low, high := sharpFrames(t)
	fake := camera.NewFake()
	ts := startConnected(t, fake)
	p := openWatching(t, ts)
	p.recordLine()
	n, best := numbers(t, p.realRound(ts))
	if !math.IsNaN(best) {
		t.Errorf("after one round the line has a best of %v", best)
	}
	for range 2 {
		n, best = numbers(t, p.realRound(ts))
	}
	if !within(n, low, high) || !within(best, low, high) {
		t.Errorf("the number is %v and the best %v, want both from %v to %v", n, best, low, high)
	}
	seen := p.lineSeen()
	if seen[0] != "hidden" {
		t.Errorf("before the first round the line said %q, want it hidden", seen[0])
	}
	p.wantNeverSaid("at the start", "not read")
}

func TestSharpnessFollowsTheFocusOnThePage(t *testing.T) {
	t.Parallel()
	low, high := sharpFrames(t)
	fake := camera.NewFake()
	ts := startConnected(t, fake)
	p := openWatching(t, ts)
	var best float64
	for range 3 {
		_, best = numbers(t, p.realRound(ts))
	}

	// Up to two sharp frames are on their way when Defocus() returns.
	fake.Defocus(3)
	p.waitFrames(ts, 3)
	for range 3 {
		p.realRound(ts)
	}
	n, got := numbers(t, p.line())
	if n >= low-0.5 || got != best {
		t.Errorf("out of focus the line has %v, best %v, want below %v and best %v", n, got, low, best)
	}

	fake.Defocus(0)
	p.waitFrames(ts, 3)
	for range 3 {
		p.realRound(ts)
	}
	n, got = numbers(t, p.line())
	if !within(n, low, high) || got < best {
		t.Errorf("in focus again the line has %v, best %v, want %v to %v and best %v or more", n, got, low, high, best)
	}
}

func TestSharpnessOfTheHalfOnTheServer(t *testing.T) {
	t.Parallel()
	fake := camera.NewFake()
	ts := startConnected(t, fake)
	p := openWatching(t, ts)
	p.js(`{
		const send = window.fetch;
		window.sharpAsked = [];
		window.fetch = (...request) => {
			if (String(request[0]).startsWith("/api/sharpness")) {
				sharpAsked.push(request[0]);
			}
			return send(...request);
		};
	}`)
	rules := p.sharpRules()
	check := func(when string) {
		t.Helper()
		for range rules.settleRounds() {
			p.realRound(ts)
		}
		for range 3 {
			numbers(t, p.realRound(ts))
		}
		if !strings.Contains(p.lastAsked(), "&x=") {
			t.Errorf("%s the page asked for %s, without a part", when, p.lastAsked())
		}
		ts.wantScore(t, strings.TrimPrefix(p.lastAsked(), "/api/sharpness"))
	}
	p.pressLevel("10x")
	p.waitMagnified(fake, 5, 0.4, 0.4, "10x")
	check("in the middle at 10x")
	p.pressLevel("1x")
	p.waitMagnified(fake, 1, 0, 0, "1x")
	p.clickAt(0.12, 0.88)
	p.waitMagnified(fake, 5, 0.02, 0.78, "5x")
	p.pressLevel("10x")
	p.waitMagnified(fake, 5, 0.02, 0.78, "10x")
	for range 2 {
		p.clickAt(0, 1)
		p.waitMagnified(fake, 5, 0, 0.8, "10x")
		p.waitInStep(fake)
	}
	p.waitWindow("in the corner at 10x", 0, 0.5, 0.5, 0.5)
	check("in the corner at 10x")
}

func TestSharpnessStartsOverWithTheExposure(t *testing.T) {
	t.Parallel()
	p, s, fake := sharpPage(t)
	s.best("before")
	p.countRequests()
	p.js(`holdNext("PUT /api/settings")`)
	// After the last round. passTime() runs measure() before sendLater(),
	// with the dropdown already changed: that round would catch a key built
	// from the dropdowns.
	p.choose("shutter=1/15")
	p.js(fmt.Sprintf("window.sharpHeld = passTime(%d); undefined", s.rules.pace.Milliseconds()))
	waitFor(t, "the held change", func() bool {
		return strings.Contains(p.js("requests.join()"), "PUT /api/settings")
	})
	p.wantLine("with the change sent", "Sharpness 60, best 60")
	s.wantScores("with the change held", 60.0, "Sharpness 60, best 60")
	p.js("letGo(); sharpHeld")
	waitFor(t, "the change", func() bool {
		return p.js("settings.shutter.value") == `"1/15"`
	})
	s.settles("after the change")

	// Behind the page's back. The read comes after the round in a pass.
	if err := fake.SetSetting(camera.ISO, "400"); err != nil {
		t.Fatal(err)
	}
	s.score(20)
	if got := s.score(20); got != "Sharpness not read" {
		t.Errorf("after a read of another ISO the line says %q, want \"Sharpness not read\"", got)
	}
}

func TestSharpnessAfterARefusedExposure(t *testing.T) {
	t.Parallel()
	cam := newTestCamera()
	p := openWatching(t, startConnected(t, cam))
	s := stubSharpness(p)
	s.best("before")
	cam.set(func() { cam.refuse = errors.New("the camera said no") })
	p.choose("shutter=1/90")
	p.send()
	p.waitExposure("after a refused change", "100 1/60 8", "Not changed: the camera said no")
	s.wantScores("after a refused change", 60.0, "Sharpness 60, best 60")
}

// pressSpace presses the space bar on the element that has the focus.
func (p *page) pressSpace() {
	p.t.Helper()
	for _, kind := range []string{"keyDown", "keyUp"} {
		p.input("Input.dispatchKeyEvent", fmt.Sprintf(`{"type": %q, "key": " ", "code": "Space", "windowsVirtualKeyCode": 32, "text": " "}`, kind))
	}
}

func TestResetBest(t *testing.T) {
	t.Parallel()
	p, s, fake := sharpPage(t)
	s.score(5)
	p.pressLevel("5x")
	p.waitMagnified(fake, 5, 0.4, 0.4, "5x")
	s.settles("at 5x")
	s.wantScores("at 5x", 10.0, "Sharpness 17, best 20")
	p.countRequests()
	_, before := fake.Magnification()

	// From the last level button with Tab, as a keyboard does.
	p.js(`document.querySelector("#levels button:last-child").focus()`)
	p.press("Tab", 9)
	p.wantFocus("after Tab from the last level", "reset-best")
	p.pressSpace()
	p.wantLine("after Reset best", "Sharpness 17")
	s.wantScores("after Reset best", 10.0, "Sharpness 13, best 13")
	p.js(`document.getElementById("reset-best").click()`)
	p.wantLine("after a click on Reset best", "Sharpness 13")
	s.round()
	p.wantLine("after a round with no answer", "Sharpness 13")

	if got := p.requests(); strings.Contains(got, "PUT") {
		t.Errorf("with Reset best the page sent %s, want no change", got)
	}
	if _, after := fake.Magnification(); after != before {
		t.Errorf("Reset best moved the view from %v to %v", before, after)
	}
	p.wantLevels("after Reset best", "1x [5x] 10x / ")
}

func TestSharpnessOfBrokenAnswers(t *testing.T) {
	t.Parallel()
	p, s, _ := sharpPage(t)
	p.watchErrors()
	s.best("before")
	for _, answer := range []string{
		`{ status: 500, body: '{"error":"can\'t read the frame"}' }`,
		`{ status: 400, body: '{"error":"bad part"}' }`,
		`{ status: 200, body: 'not JSON' }`,
		`{ status: 200, body: '{}' }`,
		`{ status: 200, body: 'null' }`,
		`{ status: 200, body: '{"sharpness": "41", "frame": 100}' }`,
		`{ status: 200, body: '{"sharpness": -1, "frame": 101}' }`,
		`{ status: 200, body: '{"sharpness": 41}' }`,
		`{ status: 200, body: '{"sharpness": 41, "frame": 0}' }`,
		`{ status: 200, body: '{"sharpness": 41, "frame": 1.5}' }`,
		`{ fail: true }`,
	} {
		s.answer(answer)
		if got := s.round(); got != "Sharpness not read, best 60" {
			t.Errorf("after %s the line says %q, want \"Sharpness not read, best 60\"", answer, got)
		}
		if got := s.score(30); got != "Sharpness 30, best 60" {
			t.Errorf("a good answer after %s: the line says %q, want \"Sharpness 30, best 60\"", answer, got)
		}
	}
	p.wantNoErrors("after the broken answers")
	if got := s.score(30); got != "Sharpness 30, best 60" {
		t.Errorf("at the end the line says %q", got)
	}
}

func TestSharpness404IsNoFailure(t *testing.T) {
	t.Parallel()
	p, s, _ := sharpPage(t)
	p.recordLine()
	for range 6 {
		s.round()
	}
	p.wantLine("after six 404s", "hidden")
	s.wantScores("after 404s", 10.0, "Sharpness 10", 20.0, "Sharpness 15")
	for range 5 {
		s.round()
	}
	p.wantLine("after five 404s", "Sharpness 15")
	s.wantScores("after more 404s", 30.0, "Sharpness 20, best 20")
	// Answers for the same frame with 404s between them.
	for i := 1; i < s.rules.repeats; i++ {
		s.again(30)
		for range 5 {
			s.round()
		}
		p.wantLine("after a repeat and five 404s", "Sharpness 20, best 20")
	}
	if got := s.again(30); got != "Sharpness not read, best 20" {
		t.Errorf("after %d repeats the line says %q, want \"Sharpness not read, best 20\"", s.rules.repeats, got)
	}
	seen := p.lineSeen()
	if i := slices.Index(seen, "Sharpness not read, best 20"); i < len(seen)-1 || slices.Contains(seen[:i], "Sharpness not read") {
		t.Errorf("the line said %q, want \"not read\" only at the end", seen)
	}
}

func TestSharpnessWithoutAView(t *testing.T) {
	t.Parallel()
	fake := camera.NewFake()
	ts := startConnected(t, fake)
	// The reads of the view are busy from the start.
	p := openPageWith(t, ts, `{
		const send = window.fetch;
		window.sharpAsked = [];
		window.pageErrors = [];
		addEventListener("error", (event) => pageErrors.push(String(event.message)));
		addEventListener("unhandledrejection", (event) => pageErrors.push(String(event.reason)));
		window.readsWork = () => {
			window.fetch = send;
		};
		window.fetch = async (...request) => {
			if (String(request[0]).startsWith("/api/sharpness")) {
				sharpAsked.push(request[0]);
			}
			if (request[0] === "/api/magnification" && !request[1]) {
				return new Response('{"error":"the camera is busy"}', { status: 503 });
			}
			return send(...request);
		};
	}`)
	waitFor(t, "live view", func() bool {
		return p.js(`document.getElementById("live").naturalWidth > 0`) == "true"
	})
	rules := p.sharpRules()
	for range 5 {
		p.passTime(rules.pace)
	}
	if got := p.js("sharpAsked.length"); got != "0" {
		t.Errorf("without a view the page asked for the sharpness %s times", got)
	}
	p.wantLine("without a view", "hidden")
	p.wantNoErrors("without a view")

	p.js("readsWork()")
	p.passTime(rules.pace)
	numbers(t, p.realRound(ts))
}

func TestSharpnessOfABlankFrame(t *testing.T) {
	t.Parallel()
	_, s, _ := sharpPage(t)
	s.wantScores("from the start", 0.0, "Sharpness 0.0", 0.0, "Sharpness 0.0", 0.0, "Sharpness 0.0, best 0.0", 12.0, "Sharpness 4.0, best 4.0")
}

func TestSharpnessWhilePaused(t *testing.T) {
	t.Parallel()
	for _, magnified := range []bool{false, true} {
		t.Run(fmt.Sprint("magnified ", magnified), func(t *testing.T) {
			t.Parallel()
			fake := camera.NewFake()
			ts := startConnected(t, fake)
			p := openWatching(t, ts)
			p.js(`{
				const send = window.fetch;
				window.sharpAsked = [];
				window.fetch = (...request) => {
					if (String(request[0]).startsWith("/api/sharpness")) {
						sharpAsked.push(request[0]);
					}
					return send(...request);
				};
			}`)
			rules := p.sharpRules()
			if magnified {
				p.pressLevel("5x")
				p.waitMagnified(fake, 5, 0.4, 0.4, "5x")
				for range rules.settleRounds() {
					p.realRound(ts)
				}
			}
			for range 3 {
				p.realRound(ts)
			}
			if _, best := numbers(t, p.line()); math.IsNaN(best) {
				t.Fatalf("before the pause the line says %q, want a best", p.line())
			}
			p.passTime(idleLimit)
			p.wantPaused(fake, "at the limit")
			p.passTime(rules.pace)
			p.wantLine("paused", "hidden")
			asked := p.js("sharpAsked.length")
			for range 5 {
				p.passTime(rules.pace)
			}
			if got := p.js("sharpAsked.length"); got != asked {
				t.Errorf("a paused page asked for the sharpness %s times, want %s", got, asked)
			}
			p.wantLine("paused", "hidden")

			p.recordLine()
			p.js(`document.getElementById("start").click()`)
			p.passTime(time.Second)
			p.waitShows(watching)
			if _, best := numbers(t, p.realRound(ts)); !math.IsNaN(best) {
				t.Errorf("after the pause the line says %q, want no best", p.line())
			}
			p.wantNeverSaid("after the pause", "not read")
		})
	}
}

func TestSharpnessWhenTheCameraComesBack(t *testing.T) {
	t.Parallel()
	first, second := camera.NewFake(), camera.NewFake()
	plugIn := make(chan camera.Camera, 1)
	plugIn <- first
	ts := startServer(t, func() (camera.Camera, error) {
		if cam, ok := <-plugIn; ok {
			return cam, nil
		}
		return openFails()
	})
	t.Cleanup(func() { close(plugIn) })
	ts.waitStatus(t, "", connected)
	p := openWatching(t, ts)
	for range 3 {
		p.realRound(ts)
	}
	stream, _ := strconv.Unquote(p.js("stream"))
	p.recordLine()

	first.Disconnect()
	ts.waitStatus(t, "?stream="+stream, `{"camera":{"connected":false,"error":"camera disconnected"}}`)
	rules := p.sharpRules()
	for range 3 {
		p.passTime(rules.pace)
	}
	p.wantLine("without a camera", "hidden")
	if got := p.js(`document.getElementById("live").checkVisibility()`); got != "false" {
		t.Error("the picture shows without a camera")
	}

	plugIn <- second
	ts.waitStatus(t, "", connected)
	p.passTime(time.Second)
	waitFor(t, "live view on the second camera", second.LiveView)
	if _, best := numbers(t, p.realRound(ts)); !math.IsNaN(best) {
		t.Errorf("on the second camera the line says %q, want no best", p.line())
	}
	p.wantNeverSaid("while the camera was away", "not read")
}

func TestSharpnessNotReadAloud(t *testing.T) {
	t.Parallel()
	p, s, _ := sharpPage(t)
	if got := p.js(`document.getElementById("read-aloud").checked`); got != "false" {
		t.Error("the checkbox is ticked on a fresh page")
	}
	// The line is no live region.
	if got := p.js(`(() => {
		const line = document.getElementById("sharpness");
		return [line, ...line.querySelectorAll("*")].some((el) =>
			el.hasAttribute("role") || el.hasAttribute("aria-live") || el.tagName === "OUTPUT");
	})()`); got != "false" {
		t.Error("the line or something in it is a live region")
	}
	if got := p.js(`(() => {
		const button = document.getElementById("reset-best");
		return [button.textContent, button.ariaLabel].join();
	})()`); got != `"Reset best,Reset best sharpness"` {
		t.Errorf("the button's text and name are %s", got)
	}
	p.js(`{
		window.noteWrites = 0;
		new MutationObserver((records) => { noteWrites += records.length; }).observe(
			document.getElementById("sharpness-note"), { subtree: true, childList: true, characterData: true });
	}`)
	for i := range 40 {
		s.score(float64(10 + i%7))
	}
	if got := p.js(`[document.getElementById("sharpness-note").textContent, noteWrites].join()`); got != `",0"` {
		t.Errorf("with the checkbox off the note and its writes are %s, want empty and 0", got)
	}
}

func (p *page) note() string {
	p.t.Helper()
	got, err := strconv.Unquote(p.js(`document.getElementById("sharpness-note").textContent`))
	if err != nil {
		p.t.Fatal(err)
	}
	return got
}

func TestSharpnessReadAloud(t *testing.T) {
	t.Parallel()
	p, s, _ := sharpPage(t)
	s.best("before")
	if got := p.js(`document.getElementById("read-aloud").labels[0].textContent.trim()`); got != `"Read sharpness aloud"` {
		t.Errorf("the checkbox's label is %s", got)
	}
	// From Reset best with Tab, and ticked with Space.
	p.js(`document.getElementById("reset-best").focus()`)
	p.press("Tab", 9)
	p.wantFocus("after Tab from Reset best", "read-aloud")
	p.pressSpace()
	if got := p.js(`document.getElementById("read-aloud").checked`); got != "true" {
		t.Fatal("Space didn't tick the checkbox")
	}
	if got := s.score(60); p.note() != got || got != "Sharpness 60, best 60" {
		t.Fatalf("after a round with the box ticked the note says %q, want the line's %q", p.note(), got)
	}
	// Rounds of new numbers: the note waits for the gap.
	written, score := p.note(), 61.0
	for k := 1; ; k++ {
		line := s.score(score)
		score++
		if time.Duration(k)*s.rules.pace < s.rules.gap {
			if p.note() != written {
				t.Fatalf("%d rounds after the last reading the note says %q, want still %q", k, p.note(), written)
			}
			continue
		}
		if p.note() != line {
			t.Fatalf("%d rounds after the last reading the note says %q, want the line's %q", k, p.note(), line)
		}
		break
	}
	// The line keeps its button and checkbox.
	if got := p.js(`["reset-best", "read-aloud"].every((id) => document.getElementById("sharpness").contains(document.getElementById(id)))`); got != "true" {
		t.Error("the line has lost its button or checkbox")
	}

	// A failed read, then 404s that keep the line.
	s.answer("{ fail: true }")
	for k := 1; ; k++ {
		line := s.round()
		if !strings.HasPrefix(line, "Sharpness not read, best ") {
			t.Fatalf("after a failed read the line says %q", line)
		}
		if time.Duration(k)*s.rules.pace < s.rules.gap {
			if p.note() == line {
				t.Fatalf("%d rounds after the last reading the note already says %q", k, line)
			}
			continue
		}
		if p.note() != line {
			t.Fatalf("%d rounds after the last reading the note says %q, want %q", k, p.note(), line)
		}
		break
	}

	// The same text is not read again.
	for range 3 {
		s.score(50)
	}
	waitFor(t, "the note to catch up", func() bool {
		s.score(50)
		return p.note() == p.line()
	})
	p.js(`{
		window.noteWrites = 0;
		new MutationObserver((records) => { noteWrites += records.length; }).observe(
			document.getElementById("sharpness-note"), { subtree: true, childList: true, characterData: true });
	}`)
	for k := 0; time.Duration(k)*s.rules.pace < 6*time.Second; k++ {
		s.score(50)
	}
	if got := p.js("noteWrites"); got != "0" {
		t.Errorf("with the same text for 6 s the note was written %s times", got)
	}

	// Unticked for one round, right after a reading: read again at once.
	waitFor(t, "a new reading", func() bool {
		before := p.note()
		s.score(45)
		return p.note() != before
	})
	p.js(`document.getElementById("read-aloud").click()`)
	s.score(45)
	p.js(`document.getElementById("read-aloud").click()`)
	if line := s.score(45); p.note() != line {
		t.Errorf("ticked again right after a reading, the note says %q, want %q", p.note(), line)
	}

	// Unticked: empty within a round, and it stays so.
	p.js(`document.getElementById("read-aloud").click()`)
	s.score(40)
	if p.note() != "" {
		t.Errorf("a round after unticking the note says %q", p.note())
	}
	for k := 0; time.Duration(k)*s.rules.pace < 10*time.Second; k++ {
		s.score(float64(30 + k%5))
		if p.note() != "" {
			t.Fatalf("unticked, the note says %q", p.note())
		}
	}
	// Ticked again: at once.
	p.js(`document.getElementById("read-aloud").click()`)
	if line := s.score(33); p.note() != line {
		t.Errorf("a round after ticking again the note says %q, want %q", p.note(), line)
	}

	// A screen reader finds the note.
	if got := p.js(`(() => {
		const note = document.getElementById("sharpness-note");
		const style = getComputedStyle(note);
		return [note.role, note.getAttribute("aria-live"), note.hidden, style.display, style.visibility].join();
	})()`); got != `"status,,false,block,visible"` {
		t.Errorf("the note's role, aria-live, hidden, display and visibility are %s", got)
	}
}

// recordNote keeps from now on each text of the note in sharpNotes.
func (p *page) recordNote() {
	p.t.Helper()
	p.js(`{
		window.sharpNotes = [];
		const note = document.getElementById("sharpness-note");
		new MutationObserver(() => sharpNotes.push(note.textContent)).observe(note, { subtree: true, childList: true, characterData: true });
	}`)
}

func TestSharpnessReadAloudOfASteadyPicture(t *testing.T) {
	t.Parallel()
	p, s, _ := sharpPage(t)
	// tenSeconds gives the two scores in turn. The line has to change.
	tenSeconds := func(when string, one, other float64, want string) {
		t.Helper()
		p.recordNote()
		lines := map[string]bool{}
		for k := 0; time.Duration(k)*s.rules.pace < 10*time.Second; k++ {
			lines[s.score(one)] = true
			one, other = other, one
		}
		if len(lines) < 2 {
			t.Fatalf("%s the line only said %v", when, lines)
		}
		if got := unquote(t, p.js(`sharpNotes.join("|")`)); got != want {
			t.Errorf("%s the note said %q, want %q", when, got, want)
		}
	}
	s.best("before")
	for range 3 {
		s.score(50.5)
	}
	p.click("read-aloud")
	s.score(50.5)
	// The means are 50.3 and 50.7.
	tenSeconds("around 50.5", 49.9, 51.1, "")
	// A slow rise is read once it has come to a step.
	for range 10 {
		s.score(51.6)
	}
	if got, want := p.note(), "Sharpness 52, best 60"; got != want {
		t.Errorf("after a rise to 51.6 the note says %q, want %q", got, want)
	}

	// Under 10 the step is a tenth. The means are 6.23 and 6.27.
	for range 10 {
		s.score(6.25)
	}
	tenSeconds("around 6.25", 6.19, 6.31, "")
	for range 10 {
		s.score(6.4)
	}
	if got, want := p.note(), "Sharpness 6.4, best 60"; got != want {
		t.Errorf("after a rise to 6.4 the note says %q, want %q", got, want)
	}

	// The number stays, the best goes.
	p.click("reset-best")
	for range 10 {
		s.round()
	}
	if got, want := p.note(), "Sharpness 6.4"; got != want {
		t.Errorf("after Reset best the note says %q, want %q", got, want)
	}
}

func TestSharpnessReadAloudAfterAChange(t *testing.T) {
	t.Parallel()
	p, s, fake := sharpPage(t)
	s.best("before")
	p.click("read-aloud")
	// The gap since this reading has run out when the view changes.
	for range 10 {
		s.score(60)
	}
	p.recordNote()
	p.pressLevel("5x")
	p.waitMagnified(fake, 5, 0.4, 0.4, "5x")
	for range s.rules.settleRounds() {
		if got := s.score(20); got != "Sharpness not read" {
			t.Fatalf("after the change the line says %q, want \"Sharpness not read\"", got)
		}
	}
	s.score(20)
	if got := p.js("sharpNotes.join()"); got != `"Sharpness 20"` {
		t.Errorf("after the change the note said %s, want only the new number", got)
	}
}

func TestSharpnessReadAloudDuringAPhoto(t *testing.T) {
	t.Parallel()
	for _, other := range []bool{false, true} {
		t.Run(fmt.Sprint("another page's ", other), func(t *testing.T) {
			t.Parallel()
			p, ts, cam := photoPage(t)
			s := stubSharpness(p)
			s.best("before the photo")
			p.click("read-aloud")
			if line := s.score(60); p.note() != line {
				t.Fatalf("before the photo the note says %q, want %q", p.note(), line)
			}
			p.recordNote()
			letGo := hold(t, cam)
			var answer <-chan int
			if other {
				answer = ts.captureLater(captureOf("1", "obverse", false))
				cam.waitPhotos(t, 1)
				p.passTime(time.Second)
			} else {
				p.typeID("1")
				p.click("take-photo")
				cam.waitPhotos(t, 1)
			}
			for k := 0; time.Duration(k)*s.rules.pace < 2*s.rules.gap; k++ {
				s.again(60)
			}
			p.wantLine("during the photo", "Sharpness not read, best 60")
			wantNotes := func(when, want string) {
				t.Helper()
				if got := unquote(t, p.js(`sharpNotes.join("|")`)); got != want {
					t.Errorf("%s the note has said %q, want %q", when, got, want)
				}
			}
			wantNotes("during the photo", "")

			letGo()
			if other {
				wantCode(t, answer, http.StatusCreated)
				s.again(60)
			}
			waitFor(t, "the controls", func() bool {
				return p.disabled() == ""
			})
			for range s.rules.settleRounds() - 1 {
				s.score(60)
			}
			wantNotes("in the settle time", "")
			// The same number isn't read again, another one is.
			s.wantScores("after the photo", 60.0, "Sharpness 60, best 60", 60.0, "Sharpness 60, best 60", 60.0, "Sharpness 60, best 60")
			wantNotes("with the number from before the photo", "")
			s.wantScores("with another number", 30.0, "Sharpness 50, best 60")
			wantNotes("with another number", "Sharpness 50, best 60")
		})
	}
}

func TestSharpnessReadAloudWhilePaused(t *testing.T) {
	t.Parallel()
	p, s, fake := sharpPage(t)
	s.best("before")
	p.js(`document.getElementById("read-aloud").click()`)
	s.score(60)
	if p.note() != "Sharpness 60, best 60" {
		t.Fatalf("the note says %q", p.note())
	}
	p.recordNote()
	p.passTime(idleLimit)
	p.wantPaused(fake, "at the limit")
	s.round()
	if p.note() != "" {
		t.Errorf("paused, the note says %q", p.note())
	}

	p.js(`document.getElementById("start").click()`)
	p.passTime(time.Second)
	p.waitShows(watching)
	if got := p.js(`document.getElementById("read-aloud").checked`); got != "true" {
		t.Error("the checkbox is not ticked after the pause")
	}
	// The frame has the number of the old stream's last one.
	if line := s.again(25); line != "Sharpness 25" || p.note() != line {
		t.Errorf("after the pause the line says %q and the note %q, want both \"Sharpness 25\"", line, p.note())
	}
	if got := p.js("sharpNotes.join()"); got != `",Sharpness 25"` {
		t.Errorf("since the pause the note has said %s, want only \"\" and the new number", got)
	}
}
