package calibrate

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jlegate/coinbench/internal/profile"
)

// A shutter list as a camera names it, with the true time of each name. The
// times are exact thirds, halves or whole stops, never ShutterSeconds()'s, so
// a mistake in reading the names moves the loop and not the camera.
type shutters struct {
	names []string
	times map[string]float64
}

// stepped makes a list where each name is 1/perStop stop faster than the one
// before and the name "1" is 1 s.
func stepped(perStop int, names string) shutters {
	s := shutters{names: strings.Fields(names), times: map[string]float64{}}
	one := slices.Index(s.names, "1")
	for i, name := range s.names {
		s.times[name] = math.Exp2(float64(one-i) / float64(perStop))
	}
	return s
}

// listed makes a list from names and their times.
func listed(pairs ...any) shutters {
	s := shutters{times: map[string]float64{}}
	for i := 0; i < len(pairs); i += 2 {
		name := pairs[i].(string)
		s.names = append(s.names, name)
		s.times[name] = pairs[i+1].(float64)
	}
	return s
}

var (
	thirds = stepped(3, "30 25 20 15 13 10.3 8 6.3 5 4 3.2 2.5 2 1.6 1.3 1 0.8 0.6 0.5 0.4 0.3 "+
		"1/4 1/5 1/6 1/8 1/10 1/13 1/15 1/20 1/25 1/30 1/40 1/50 1/60 1/80 1/100 1/125 1/160 1/200 "+
		"1/250 1/320 1/400 1/500 1/640 1/800 1/1000 1/1250 1/1600 1/2000 1/2500 1/3200 1/4000")
	halves = stepped(2, "30 20 15 10 8 6 4 3 2 1.5 1 0.7 0.5 0.3 1/4 1/6 1/8 1/10 1/15 1/20 1/30 "+
		"1/45 1/60 1/90 1/125 1/180 1/250 1/350 1/500 1/750 1/1000 1/1500 1/2000 1/3000 1/4000")
	wholes = stepped(1, "30 15 8 4 2 1 1/2 1/4 1/8 1/15 1/30 1/60 1/125 1/250 1/500 1/1000 1/2000 1/4000")
)

type call struct {
	method string
	arg    string
	alive  bool // whether its context was alive
}

// scripted is a camera for Run(). Like session.Do() it returns the context's
// error without acting once the context has ended. It fails the test on a
// photo slower than 1 s, and on a move to such a shutter other than the put
// back.
type scripted struct {
	t       *testing.T
	list    shutters
	shutter string
	start   string
	// photo returns the measurement of photo n, from 1, at seconds.
	photo func(n int, seconds float64) Measurement
	// hook, when set, can fail a call, or block it, before it acts.
	hook   func(ctx context.Context, c call) error
	photos int
	calls  []call
}

func newScripted(t *testing.T, list shutters, start string, photo func(int, float64) Measurement) *scripted {
	return &scripted{
		t:       t,
		list:    list,
		shutter: start,
		start:   start,
		photo:   photo,
	}
}

func (s *scripted) enter(ctx context.Context, method, arg string) error {
	c := call{
		method: method,
		arg:    arg,
		alive:  ctx.Err() == nil,
	}
	s.calls = append(s.calls, c)
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.hook != nil {
		return s.hook(ctx, c)
	}
	return nil
}

func (s *scripted) Shutter(ctx context.Context) (string, []string, error) {
	if err := s.enter(ctx, "Shutter", ""); err != nil {
		return "", nil, err
	}
	return s.shutter, slices.Clone(s.list.names), nil
}

func (s *scripted) SetShutter(ctx context.Context, value string) error {
	if err := s.enter(ctx, "SetShutter", value); err != nil {
		return err
	}
	if s.list.times[value] > 1 && value != s.start {
		s.t.Errorf("SetShutter(%s), which is slower than 1 s", value)
	}
	if !slices.Contains(s.list.names, value) {
		return fmt.Errorf("%s is not offered", value)
	}
	s.shutter = value
	return nil
}

func (s *scripted) Measure(ctx context.Context, r profile.Region) (Measurement, error) {
	if err := s.enter(ctx, "Measure", s.shutter); err != nil {
		return Measurement{}, err
	}
	seconds := s.list.times[s.shutter]
	if seconds > 1 {
		s.t.Errorf("a photo at %s, which is slower than 1 s", s.shutter)
	}
	s.photos++
	return s.photo(s.photos, seconds), nil
}

// set returns the names given to SetShutter(), in order.
func (s *scripted) set() []string {
	var names []string
	for _, c := range s.calls {
		if c.method == "SetShutter" {
			names = append(names, c.arg)
		}
	}
	return names
}

// lit returns grey photos as bright as light times the shutter's time.
func lit(light float64) func(int, float64) Measurement {
	return wobbly(light, 0)
}

// wobbly is lit() with photos that differ by the wobbles in stops, in turn.
func wobbly(light float64, wobbles ...float64) func(int, float64) Measurement {
	return func(n int, seconds float64) Measurement {
		l := light * seconds * math.Exp2(wobbles[(n-1)%len(wobbles)])
		if l >= 1 {
			return Measurement{R: 1, G: 1, B: 1, Clipped: 100}
		}
		return Measurement{R: l, G: l, B: l}
	}
}

// fixed returns the measurements in turn, whatever the shutter.
func fixed(ms ...Measurement) func(int, float64) Measurement {
	return func(n int, _ float64) Measurement {
		return ms[(n-1)%len(ms)]
	}
}

func grey(l float64) Measurement {
	return Measurement{R: l, G: l, B: l}
}

// rightAt returns the light for which the background is on target at seconds.
func rightAt(seconds float64) float64 {
	return calibrated.Target / seconds
}

var calibrated = profile.Profile{
	Name:           "test",
	SamplingRegion: profile.Region{X: 0, Y: 0, W: 0.1, H: 0.5},
	Target:         0.4,
	JPEGLevel:      0.8,
	Tolerance:      0.2,
}

type result struct {
	shutter string
	steps   []Step
	err     error
}

func run(s *scripted, p profile.Profile) result {
	var r result
	r.shutter, r.err = Run(context.Background(), p, s, func(step Step) {
		r.steps = append(r.steps, step)
	})
	return r
}

// settled checks that r settled on want within photos, with the camera left there.
func (r result) settled(t *testing.T, s *scripted, name, want string, photos int) {
	t.Helper()
	if r.err != nil || r.shutter != want {
		t.Errorf("%s: got %q, %v, want %s", name, r.shutter, r.err, want)
		return
	}
	if len(r.steps) == 0 || len(r.steps) > photos || s.photos != len(r.steps) {
		t.Errorf("%s: %d steps of %d photos, want 1 to %d", name, len(r.steps), s.photos, photos)
		return
	}
	last := r.steps[len(r.steps)-1]
	if last.Shutter != want || last.Clipped || math.Abs(last.Error) > calibrated.Tolerance {
		t.Errorf("%s: the last step is %+v", name, last)
	}
	if s.shutter != want {
		t.Errorf("%s: the camera was left at %s", name, s.shutter)
	}
}

// failed checks that r failed with want and put the shutter back.
func (r result) failed(t *testing.T, s *scripted, name string, want error, photos int) {
	t.Helper()
	if !errors.Is(r.err, want) || r.shutter != "" {
		t.Errorf("%s: got %q, %v, want %v", name, r.shutter, r.err, want)
	}
	if s.photos != photos {
		t.Errorf("%s: took %d photos, want %d", name, s.photos, photos)
	}
	set := s.set()
	if len(set) == 0 || set[len(set)-1] != s.start || s.shutter != s.start {
		t.Errorf("%s: the shutter is at %s after %v, want it back at %s", name, s.shutter, set, s.start)
	}
}

func TestRunSettles(t *testing.T) {
	right := thirds.times["1/15"]
	for _, tt := range []struct {
		name   string
		start  string
		photos int
	}{
		{"1 stop too bright", "1/8", 2},
		{"2.3 stops too dark", "1/80", 2},
		{"on target", "1/15", 1},
	} {
		s := newScripted(t, thirds, tt.start, lit(rightAt(right)))
		r := run(s, calibrated)
		r.settled(t, s, tt.name, "1/15", tt.photos)
		if tt.start == "1/15" && len(s.set()) > 0 {
			t.Errorf("%s: set the shutter to %v", tt.name, s.set())
		}
	}
}

func TestRunOtherLists(t *testing.T) {
	uneven := listed("1", 1.0, "1/2", 0.5, "1/3", 1.0/3, "1/10", 0.1, "1/100", 0.01)
	for _, tt := range []struct {
		name  string
		list  shutters
		start string
		right string
	}{
		{"halves, 1.5 stops too dark", halves, "1/60", "1/20"},
		{"halves, 1 stop too bright", halves, "1/10", "1/20"},
		{"wholes, 2 stops too dark", wholes, "1/60", "1/15"},
		{"wholes, 1 stop too bright", wholes, "1/8", "1/15"},
		{"uneven", uneven, "1/100", "1/10"},
	} {
		s := newScripted(t, tt.list, tt.start, lit(rightAt(tt.list.times[tt.right])))
		run(s, calibrated).settled(t, s, tt.name, tt.right, 2)
	}

	// 0.36 s is nearer to 1/4 in seconds and to 1/2 in stops.
	s := newScripted(t, wholes, "1/8", lit(rightAt(0.36)))
	run(s, calibrated)
	if set := s.set(); len(set) == 0 || set[0] != "1/2" {
		t.Errorf("wanting 0.36 s: set the shutter to %v, want 1/2 first", set)
	}

	// The nearest shutters are 0.3 and 0.7 stop off.
	s = newScripted(t, wholes, "1/60", lit(rightAt(wholes.times["1/60"]*math.Exp2(2.3))))
	r := run(s, calibrated)
	r.failed(t, s, "wholes, 2.3 stops too dark", ErrGaveUp, MaxPhotos)
}

func TestRunClipped(t *testing.T) {
	for _, tt := range []struct {
		name  string
		list  shutters
		start string
		first Measurement
		want  string
	}{
		{"clipped pixels", thirds, "1/13", Measurement{R: 0.1, G: 0.1, B: 0.1, Clipped: 3}, "1/25"},
		{"a level of 1", thirds, "1/13", Measurement{R: 1, G: 0.1, B: 0.1}, "1/25"},
		{"halves", halves, "1/15", Measurement{R: 0.1, G: 0.1, B: 0.1, Clipped: 3}, "1/30"},
	} {
		s := newScripted(t, tt.list, tt.start, fixed(tt.first, grey(0.4)))
		r := run(s, calibrated)
		r.settled(t, s, tt.name, tt.want, 2)
		if len(r.steps) > 0 && r.steps[0] != (Step{Shutter: tt.start, Clipped: true}) {
			t.Errorf("%s: the first step is %+v, want a clipped one", tt.name, r.steps[0])
		}
	}
}

func TestRunGivesUp(t *testing.T) {
	bright, dark := grey(0.8), grey(0.2)
	s := newScripted(t, thirds, "1/15", fixed(bright, dark, bright, dark, bright, dark, grey(0.3), dark, bright, dark))
	r := run(s, calibrated)
	r.failed(t, s, "back and forth", ErrGaveUp, MaxPhotos)
	if len(r.steps) != MaxPhotos || r.steps[6].Shutter != "1/15" {
		t.Fatalf("the steps are %+v", r.steps)
	}
	if want := "gave up after 10 photos, the closest was 1/15 at 0.42 stop too dark"; r.err == nil || r.err.Error() != want {
		t.Errorf("got %v, want %q", r.err, want)
	}
	// No move after the last photo.
	if set := s.set(); len(set) != MaxPhotos || set[MaxPhotos-2] != "1/10" {
		t.Errorf("set the shutter to %v, want 9 moves, the last to 1/10, and the put back", set)
	}

	// Photo 10 at an end of the list gives the end's error, not ErrGaveUp.
	for _, tt := range []struct {
		name  string
		start string
		photo func(int, float64) Measurement
		want  error
	}{
		{"too dark at 1", "0.5", fixed(dark, bright, dark, bright, dark, bright, dark, bright, dark, dark), ErrTooDim},
		{"too bright at 1/4000", "1/2000", fixed(bright, dark, bright, dark, bright, dark, bright, dark, bright, bright), ErrOutOfRange},
	} {
		s := newScripted(t, thirds, tt.start, tt.photo)
		r := run(s, calibrated)
		r.failed(t, s, tt.name, tt.want, MaxPhotos)
	}

	s = newScripted(t, thirds, "1", lit(1000))
	r = run(s, calibrated)
	r.failed(t, s, "all clipped", ErrGaveUp, MaxPhotos)
	if r.err == nil || !strings.HasSuffix(r.err.Error(), "every one was clipped") {
		t.Errorf("got %v, want every one clipped", r.err)
	}
	if len(r.steps) != MaxPhotos || r.steps[MaxPhotos-1].Shutter != "1/500" {
		t.Errorf("the steps are %+v, want the last at 1/500", r.steps)
	}
}

func TestRunOutOfRange(t *testing.T) {
	for _, tt := range []struct {
		name   string
		start  string
		photo  func(int, float64) Measurement
		photos int
	}{
		{"too bright", "1/4000", fixed(grey(0.8)), 1},
		{"clipped", "1/4000", fixed(grey(1)), 1},
		{"3 stops too bright, two places away", "1/2500", lit(rightAt(thirds.times["1/2500"] / 8)), 2},
	} {
		s := newScripted(t, thirds, tt.start, tt.photo)
		r := run(s, calibrated)
		r.failed(t, s, tt.name, ErrOutOfRange, tt.photos)
		want := []string{tt.start}
		if tt.photos == 2 {
			want = []string{"1/4000", tt.start}
		}
		if !slices.Equal(s.set(), want) {
			t.Errorf("%s: set the shutter to %v, want %v", tt.name, s.set(), want)
		}
		if r.err == nil || !strings.Contains(r.err.Error(), "at 1/4000, the camera's fastest shutter") {
			t.Errorf("%s: got %v", tt.name, r.err)
		}
	}
}

// slowSet fails the test if the run set the shutter to 1.3 or slower.
func slowSet(t *testing.T, name string, s *scripted) {
	t.Helper()
	for _, set := range s.set() {
		if s.list.times[set] > 1 && set != s.start {
			t.Errorf("%s: set the shutter to %s", name, set)
		}
	}
}

func TestRunStopsAtOneSecond(t *testing.T) {
	for _, right := range []float64{1, 1.1} {
		s := newScripted(t, thirds, "1/4", lit(rightAt(right)))
		name := fmt.Sprintf("right at %v s", right)
		run(s, calibrated).settled(t, s, name, "1", 2)
		slowSet(t, name, s)
	}

	s := newScripted(t, thirds, "1/4", lit(rightAt(4)))
	r := run(s, calibrated)
	r.failed(t, s, "right at 4 s", ErrTooDim, 2)
	slowSet(t, "right at 4 s", s)
	if len(r.steps) != 2 || r.steps[1].Shutter != "1" {
		t.Errorf("the steps are %+v, want the second at 1", r.steps)
	}
	want := "the light is too dim: at 1 the sampling region is still 2.00 stops too dark, and calibration never uses a shutter slower than 1 s"
	if r.err == nil || r.err.Error() != want {
		t.Errorf("got %v, want %q", r.err, want)
	}
}

func TestRunStartsSlowerThanOneSecond(t *testing.T) {
	for _, start := range []string{"30", "1.3"} {
		s := newScripted(t, thirds, start, lit(rightAt(thirds.times["1/15"])))
		r := run(s, calibrated)
		r.settled(t, s, "bright from "+start, "1/15", 5)
		if len(s.calls) < 3 || s.calls[1] != (call{"SetShutter", "1", true}) || s.calls[2] != (call{"Measure", "1", true}) {
			t.Errorf("bright from %s: the calls are %v, want the move to 1 before the first photo", start, s.calls)
		}

		s = newScripted(t, thirds, start, lit(rightAt(4)))
		r = run(s, calibrated)
		r.failed(t, s, "dim from "+start, ErrTooDim, 1)
		if !slices.Equal(s.set(), []string{"1", start}) {
			t.Errorf("dim from %s: set the shutter to %v", start, s.set())
		}
	}

	s := newScripted(t, thirds, "1", lit(rightAt(1)))
	run(s, calibrated).settled(t, s, "from 1", "1", 1)
	if len(s.set()) > 0 {
		t.Errorf("from 1: set the shutter to %v", s.set())
	}
}

func TestRunSlowEndOfOtherLists(t *testing.T) {
	noOne := listed("2", 2.0, "1.3", math.Exp2(1.0/3), "0.8", math.Exp2(-1.0/3), "0.5", 0.5, "1/4", 0.25)
	fast := listed("1/4", 0.25, "1/8", 0.125, "1/15", 1.0/16)
	for _, tt := range []struct {
		name  string
		list  shutters
		start string
		want  string
	}{
		{"halves", halves, "1/4", "at 1 the sampling region is still 2.00 stops too dark, and calibration never uses a shutter slower than 1 s"},
		{"no 1", noOne, "1/4", "at 0.8 the sampling region is still 2.33 stops too dark, and calibration never uses a shutter slower than 1 s"},
		{"slowest 1/4", fast, "1/15", "at 1/4 the sampling region is still 4.00 stops too dark, and that is the camera's slowest shutter"},
	} {
		s := newScripted(t, tt.list, tt.start, lit(rightAt(4)))
		r := run(s, calibrated)
		r.failed(t, s, tt.name, ErrTooDim, 2)
		slowSet(t, tt.name, s)
		if r.err == nil || !strings.HasSuffix(r.err.Error(), tt.want) {
			t.Errorf("%s: got %v, want %q", tt.name, r.err, tt.want)
		}
	}
}

func TestRunCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := newScripted(t, thirds, "1/13", lit(rightAt(1.0/15)))
	_, err := Run(ctx, calibrated, s, func(Step) {})
	if !errors.Is(err, context.Canceled) || len(s.calls) != 1 {
		t.Errorf("cancelled before Run(): got %v after %v, want Canceled and only the read", err, s.calls)
	}

	// Photos a stop too bright, at 1/100, then 1/200 and so on.
	for _, tt := range []struct {
		name   string
		photos int
		hook   func(ctx context.Context, cancel func(), c call) error
		report func(cancel func(), n int)
	}{
		{
			name:   "while reading the shutter",
			photos: 0,
			hook: func(_ context.Context, cancel func(), c call) error {
				if c.method == "Shutter" {
					cancel()
				}
				return nil
			},
		},
		{
			name:   "while moving after photo 1",
			photos: 1,
			hook: func(ctx context.Context, cancel func(), c call) error {
				if c.method == "SetShutter" && c.arg == "1/200" {
					cancel()
					<-ctx.Done() // the move has to see the run's context
					return ctx.Err()
				}
				return nil
			},
		},
		{
			name:   "during photo 2",
			photos: 1,
			hook: func(_ context.Context, cancel func(), c call) error {
				if c.method == "Measure" && c.arg == "1/200" {
					cancel()
					return context.Canceled
				}
				return nil
			},
		},
		{
			name:   "from the report of photo 2",
			photos: 2,
			report: func(cancel func(), n int) {
				if n == 2 {
					cancel()
				}
			},
		},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		s := newScripted(t, thirds, "1/100", fixed(grey(0.8)))
		if tt.hook != nil {
			s.hook = func(ctx context.Context, c call) error {
				return tt.hook(ctx, cancel, c)
			}
		}
		n := 0
		done := make(chan error, 1)
		go func() {
			_, err := Run(ctx, calibrated, s, func(Step) {
				n++
				if tt.report != nil {
					tt.report(cancel, n)
				}
			})
			done <- err
		}()
		var err error
		select {
		case err = <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: Run() is still running", tt.name)
		}
		cancel()
		if !errors.Is(err, context.Canceled) || s.photos != tt.photos {
			t.Errorf("%s: got %v after %d photos, want Canceled after %d", tt.name, err, s.photos, tt.photos)
		}
		var backs []call
		for _, c := range s.calls {
			if c.method == "Measure" && !c.alive {
				t.Errorf("%s: a photo was asked for after the cancel: %v", tt.name, s.calls)
			}
			if c.method == "SetShutter" && c.arg == "1/100" {
				backs = append(backs, c)
			}
		}
		if len(backs) != 1 || !backs[0].alive || s.shutter != "1/100" {
			t.Errorf("%s: the put backs are %v, and the shutter is at %s", tt.name, backs, s.shutter)
		}
	}

	// A deadline that passes during photo 1. The put back still gets its time.
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		s := newScripted(t, thirds, "1/100", fixed(grey(0.8)))
		s.hook = func(ctx context.Context, c call) error {
			switch {
			case c.method == "Measure":
				time.Sleep(2 * time.Second)
			case c.method == "SetShutter" && c.arg == "1/100":
				time.Sleep(4 * time.Second)
				return ctx.Err()
			}
			return nil
		}
		_, err := Run(ctx, calibrated, s, func(Step) {})
		if !errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "put back") || s.shutter != "1/100" {
			t.Errorf("past the deadline: got %v, and the shutter is at %s", err, s.shutter)
		}
	})
}

// A cancel wins over the photo that was being taken, whatever it measured.
func TestRunCancelWins(t *testing.T) {
	right := lit(rightAt(thirds.times["1/15"]))
	for _, tt := range []struct {
		name   string
		start  string
		photo  func(int, float64) Measurement
		during int // the photo during which the cancel comes, or 0
		report int // the report from which it comes, or 0
		photos int
		moves  int
		fail   error // the Shooter's own error for that photo
	}{
		{"during photo 10", "1/15", fixed(grey(0.8), grey(0.2)), MaxPhotos, 0, MaxPhotos, MaxPhotos - 1, nil},
		{"before the next move", "1/100", right, 0, 1, 1, 0, nil},
		{"during the photo that settles", "1/8", right, 2, 0, 2, 1, nil},
		{"during a photo that is too dark", "1/100", fixed(grey(0)), 1, 0, 1, 0, nil},
		{"during a photo with a correction error", "1/100", fixed(grey(math.NaN())), 1, 0, 1, 0, nil},
		{"during a photo that fails", "1/8", right, 2, 0, 1, 1, errors.New("boom")},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		s := newScripted(t, thirds, tt.start, tt.photo)
		n := 0
		s.hook = func(_ context.Context, c call) error {
			if c.method == "Measure" {
				n++
				if n == tt.during {
					cancel() // and the photo is taken all the same
					return tt.fail
				}
			}
			return nil
		}
		reports := 0
		got, err := Run(ctx, calibrated, s, func(Step) {
			reports++
			if reports == tt.report {
				cancel()
			}
		})
		cancel()
		if err != context.Canceled || got != "" || s.photos != tt.photos {
			t.Errorf("%s: got %q, %v after %d photos, want the bare Canceled after %d", tt.name, got, err, s.photos, tt.photos)
		}
		set := s.set()
		if len(set) != tt.moves+1 || set[len(set)-1] != tt.start || s.shutter != tt.start {
			t.Errorf("%s: set the shutter to %v, want %d moves and the put back to %s", tt.name, set, tt.moves, tt.start)
		}
		for _, c := range s.calls {
			if c.method == "SetShutter" && !c.alive {
				t.Errorf("%s: a move after the cancel: %v", tt.name, s.calls)
			}
		}
	}
}

func TestRunPutBackIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		boom := errors.New("boom")
		s := newScripted(t, thirds, "1/100", lit(rightAt(1.0/15)))
		s.hook = func(ctx context.Context, c call) error {
			switch {
			case c.method == "Measure" && c.arg != "1/100":
				return boom
			case c.method == "SetShutter" && c.arg == "1/100":
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}
		start := time.Now()
		_, err := Run(context.Background(), calibrated, s, func(Step) {})
		if took := time.Since(start); took != 5*time.Second {
			t.Errorf("Run() took %v, want the put back's 5 s", took)
		}
		want := "photo at 1/15: boom, and the shutter could not be put back to 1/100: context deadline exceeded"
		if !errors.Is(err, boom) || errors.Is(err, context.DeadlineExceeded) || err.Error() != want {
			t.Errorf("got %v, want %q", err, want)
		}
	})
}

func TestRunRefusesBeforeAPhoto(t *testing.T) {
	with := func(change func(p *profile.Profile)) profile.Profile {
		p := calibrated
		change(&p)
		return p
	}
	boom := errors.New("boom")
	for _, tt := range []struct {
		name  string
		p     profile.Profile
		list  shutters
		start string
		err   error // from Shutter()
		want  string
	}{
		{"no target", with(func(p *profile.Profile) { p.Target = 0 }), thirds, "1/15", nil, "no target"},
		{"no JPEG level", with(func(p *profile.Profile) { p.JPEGLevel = 0 }), thirds, "1/15", nil, "no target"},
		{"no region", with(func(p *profile.Profile) { p.SamplingRegion = profile.Region{} }), thirds, "1/15", nil, "no sampling region"},
		{"tolerance 0.1", with(func(p *profile.Profile) { p.Tolerance = 0.1 }), thirds, "1/15", nil, "tolerance"},
		{"bulb", calibrated, thirds, "bulb", nil, `"bulb"`},
		{"not a time", calibrated, listed("1", 1.0, "1/2", 0.5, "fast", 0.25), "1/2", nil, `"fast" is not a time`},
		{"out of order", calibrated, listed("1", 1.0, "1/4", 0.25, "1/2", 0.5), "1/4", nil, "1/2 is not faster than 1/4"},
		{"fast to slow", calibrated, listed("1/4000", 1.0/4096, "1/2000", 1.0/2048, "30", 32.0), "1/4000", nil, "1/2000 is not faster than 1/4000"},
		{"2 after 1", calibrated, listed("1", 1.0, "2", 2.0, "1/2", 0.5), "1/2", nil, "2 is not faster than 1"},
		{"the same time twice", calibrated, listed("1", 1.0, "0.5", 0.5, "1/2", 0.5), "1", nil, "1/2 is not faster than 0.5"},
		{"nothing of 1 s", calibrated, listed("30", 32.0, "1.3", 1.26), "1.3", nil, "no shutter of 1 s or faster"},
		{"no choices", calibrated, listed(), "1", nil, "offers no shutter to choose from"},
		{"Shutter() fails", calibrated, thirds, "1/15", boom, "boom"},
	} {
		s := newScripted(t, tt.list, tt.start, lit(rightAt(1.0/15)))
		s.hook = func(_ context.Context, c call) error {
			return tt.err
		}
		r := run(s, tt.p)
		if r.err == nil || !strings.Contains(r.err.Error(), tt.want) {
			t.Errorf("%s: got %v, want %q", tt.name, r.err, tt.want)
		}
		if tt.err != nil && !errors.Is(r.err, tt.err) {
			t.Errorf("%s: got %v, want it to wrap boom", tt.name, r.err)
		}
		for _, c := range s.calls {
			if c.method != "Shutter" {
				t.Errorf("%s: called %v", tt.name, s.calls)
				break
			}
		}
	}

	// Never used, so never checked.
	slow := listed("odd", 64.0, "30", 32.0, "60", 64.0, "1", 1.0, "1/2", 0.5, "1/4", 0.25)
	for _, start := range []string{"1/4", "odd", "60"} {
		s := newScripted(t, slow, start, lit(rightAt(0.5)))
		run(s, calibrated).settled(t, s, "slow names from "+start, "1/2", 3)
		for _, set := range s.set() {
			if set != "1" && set != "1/2" {
				t.Errorf("slow names from %s: set the shutter to %s", start, set)
			}
		}
	}
}

func TestReady(t *testing.T) {
	if err := Ready(calibrated); err != nil {
		t.Errorf("a full profile: %v", err)
	}
	for _, tt := range []struct {
		name   string
		change func(p *profile.Profile)
		want   string
	}{
		{"no target", func(p *profile.Profile) { p.Target = 0 }, "the profile has no target yet"},
		{"no JPEG level", func(p *profile.Profile) { p.JPEGLevel = 0 }, "the profile has no target yet"},
		{"no region", func(p *profile.Profile) { p.SamplingRegion = profile.Region{} }, "the profile has no sampling region yet"},
		{"tolerance 0.1", func(p *profile.Profile) { p.Tolerance = 0.1 }, "the tolerance must be from 0.2 to 1 stop"},
	} {
		p := calibrated
		tt.change(&p)
		if err := Ready(p); err == nil || err.Error() != tt.want {
			t.Errorf("%s: got %v, want %q", tt.name, err, tt.want)
		}
	}
}

func TestRunPassesErrorsOn(t *testing.T) {
	boom, again := errors.New("boom"), errors.New("again")
	for _, tt := range []struct {
		name    string
		fails   func(c call) bool
		putBack error
		photos  int
	}{
		{"photo 2 fails", func(c call) bool { return c.method == "Measure" && c.arg != "1/100" }, nil, 1},
		{"the move fails", func(c call) bool { return c.method == "SetShutter" && c.arg != "1/100" }, nil, 1},
		{"the put back fails too", func(c call) bool { return c.method == "Measure" && c.arg != "1/100" }, again, 1},
	} {
		s := newScripted(t, thirds, "1/100", lit(rightAt(1.0/15)))
		s.hook = func(_ context.Context, c call) error {
			if tt.fails(c) {
				return boom
			}
			if c.method == "SetShutter" && c.arg == "1/100" {
				return tt.putBack
			}
			return nil
		}
		r := run(s, calibrated)
		if !errors.Is(r.err, boom) || s.photos != tt.photos {
			t.Errorf("%s: got %v after %d photos, want boom after %d", tt.name, r.err, s.photos, tt.photos)
		}
		if set := s.set(); len(set) == 0 || set[len(set)-1] != "1/100" {
			t.Errorf("%s: set the shutter to %v, want it put back last", tt.name, set)
		}
		putBack := strings.Contains(r.err.Error(), "could not be put back to 1/100: again")
		if putBack != (tt.putBack != nil) || errors.Is(r.err, again) {
			t.Errorf("%s: got %v", tt.name, r.err)
		}
	}

	// The move to 1 before the first photo fails.
	s := newScripted(t, thirds, "30", lit(rightAt(1.0/15)))
	s.hook = func(_ context.Context, c call) error {
		if c.method == "SetShutter" && c.arg == "1" {
			return boom
		}
		return nil
	}
	r := run(s, calibrated)
	if !errors.Is(r.err, boom) || s.photos != 0 || !slices.Equal(s.set(), []string{"1", "30"}) {
		t.Errorf("the first move fails: got %v after %d photos, set %v", r.err, s.photos, s.set())
	}
}

func TestRunTooDark(t *testing.T) {
	const more = "more light, a wider aperture or a higher ISO"
	for _, tt := range []struct {
		name  string
		start string
		m     Measurement
		color string
	}{
		{"green", "1/100", Measurement{R: 0.4, G: 0.0005, B: 0.4}, "green"},
		{"blue", "1/100", Measurement{R: 0.4, G: 0.4, B: 0.0005}, "blue"},
		{"all at 0", "1/100", Measurement{}, "red"},
		{"at 1", "1", Measurement{R: 0.0005, G: 0.0004, B: 0.0005}, "green"},
		{"from 30", "30", Measurement{R: 0.0005, G: 0.0005, B: 0.0004}, "blue"},
	} {
		s := newScripted(t, thirds, tt.start, fixed(tt.m))
		r := run(s, calibrated)
		r.failed(t, s, tt.name, ErrTooDark, 1)
		if errors.Is(r.err, ErrTooDim) {
			t.Errorf("%s: got %v, which is ErrTooDim", tt.name, r.err)
		}
		shutter := tt.start
		if shutter == "30" {
			shutter = "1"
		}
		want := fmt.Sprintf("too dark to measure at %s: %s is more than 10 stops below clipping", shutter, tt.color)
		if r.err == nil || !strings.Contains(r.err.Error(), want) || strings.Contains(r.err.Error(), "Inf") {
			t.Errorf("%s: got %v, want %q", tt.name, r.err, want)
		}
		if advice := r.err != nil && strings.Contains(r.err.Error(), more); advice != (shutter == "1") {
			t.Errorf("%s: got %v, advice of more light %v", tt.name, r.err, advice)
		}
	}

	fast := listed("1/4", 0.25, "1/8", 0.125)
	s := newScripted(t, fast, "1/4", fixed(Measurement{}))
	r := run(s, calibrated)
	r.failed(t, s, "slowest 1/4", ErrTooDark, 1)
	if want := "1/4 is the slowest shutter of the camera, so it needs " + more; r.err == nil || !strings.HasSuffix(r.err.Error(), want) {
		t.Errorf("slowest 1/4: got %v, want %q", r.err, want)
	}
}

func TestOff(t *testing.T) {
	for _, tt := range []struct {
		stops float64
		want  string
	}{
		{0.994, "0.99 stop too dark"},
		{0.996, "1.00 stops too dark"},
		{-0.2, "0.20 stop too bright"},
		{-2, "2.00 stops too bright"},
	} {
		if got := off(tt.stops); got != tt.want {
			t.Errorf("off(%v) is %q, want %q", tt.stops, got, tt.want)
		}
	}
}

func TestRunAtTheLimit(t *testing.T) {
	for _, l := range []float64{0.4 / math.Exp2(0.25), 0.4 * math.Exp2(0.25)} {
		stops := math.Log2(calibrated.Target * math.Exp2(0) / l) // as Correct() has it
		for _, tt := range []struct {
			tolerance float64
			photos    int
		}{
			{math.Abs(stops), 1},
			{math.Nextafter(math.Abs(stops), 0), 2},
		} {
			p := calibrated
			p.Tolerance = tt.tolerance
			s := newScripted(t, thirds, "1/15", fixed(grey(l), grey(0.4)))
			r := run(s, p)
			if r.err != nil || s.photos != tt.photos {
				t.Errorf("level %v, tolerance %v: got %v after %d photos, want %d", l, tt.tolerance, r.err, s.photos, tt.photos)
			}
		}
	}

	// By the names 0.4 is nearer to the wanted time than 0.3.
	s := newScripted(t, thirds, "0.4", lit(rightAt(thirds.times["0.4"]/math.Exp2(0.205))))
	run(s, calibrated).settled(t, s, "0.205 stop too bright at 0.4", "0.3", 2)

	s = newScripted(t, thirds, "1/15", fixed(Measurement{R: 0.4, G: math.NaN(), B: 0.4}))
	if r := run(s, calibrated); r.err == nil || !strings.HasPrefix(r.err.Error(), "photo at 1/15: ") {
		t.Errorf("a NaN measurement: got %q, %v", r.shutter, r.err)
	}
}

func TestRunWithWobble(t *testing.T) {
	// 1/30 is 0.04 stop too dark without the wobble.
	light := rightAt(thirds.times["1/30"] * math.Exp2(0.04))
	wobbles := []float64{0.045, -0.045, 0.03, -0.01, 0, -0.03, 0.02, 0.045, -0.04, 0.01}
	// Clipped photos a stop apart, then at most two that are measured.
	photos := map[string]int{"1": 6, "0.5": 5, "1/4": 4, "1/8": 3, "1/15": 2, "1/30": 1}
	one := slices.Index(thirds.names, "1")
	for i := one; i < len(thirds.names); i += 3 {
		start := thirds.names[i]
		s := newScripted(t, thirds, start, wobbly(light, wobbles...))
		r := run(s, calibrated)
		want, ok := photos[start]
		if !ok {
			want = 2
		}
		r.settled(t, s, "from "+start, "1/30", want)
		if len(r.steps) != want {
			t.Errorf("from %s: %d photos, want %d", start, len(r.steps), want)
		}
		measured := 0
		for _, step := range r.steps {
			if !step.Clipped {
				measured++
			}
		}
		if measured > 2 {
			t.Errorf("from %s: %d photos that were not clipped, want at most 2: %+v", start, measured, r.steps)
		}
	}
}

// A light midway between 1/30 and 1/25, 0.167 stop from each, with a wobble
// that pushes a photo past the tolerance.
func TestRunMidway(t *testing.T) {
	light := rightAt(math.Exp2(-29.0 / 6))
	s := newScripted(t, thirds, "1/30", wobbly(light, -0.045, 0))
	r := run(s, calibrated)
	r.settled(t, s, "unlucky once", "1/25", 2)

	// Every photo unlucky: back and forth between the two, never a third.
	s = newScripted(t, thirds, "1/30", wobbly(light, -0.045, 0.045))
	r = run(s, calibrated)
	r.failed(t, s, "unlucky always", ErrGaveUp, MaxPhotos)
	for _, step := range r.steps {
		if step.Shutter != "1/30" && step.Shutter != "1/25" {
			t.Errorf("unlucky always: a photo at %s", step.Shutter)
		}
	}
	if r.err == nil || !strings.HasSuffix(r.err.Error(), "the closest was 1/25 at 0.21 stop too bright") {
		t.Errorf("unlucky always: got %v", r.err)
	}
}

func TestRunReports(t *testing.T) {
	s := newScripted(t, thirds, "30", lit(rightAt(thirds.times["1/4"])))
	var order []string
	s.hook = func(_ context.Context, c call) error {
		order = append(order, c.method+" "+c.arg)
		return nil
	}
	var steps []Step
	got, err := Run(context.Background(), calibrated, s, func(step Step) {
		order = append(order, "report "+step.Shutter)
		steps = append(steps, step)
	})
	if err != nil || got != "1/4" {
		t.Fatalf("got %q, %v", got, err)
	}
	wantOrder := []string{
		"Shutter ",
		"SetShutter 1",
		"Measure 1",
		"report 1",
		"SetShutter 0.5",
		"Measure 0.5",
		"report 0.5",
		"SetShutter 1/4",
		"Measure 1/4",
		"report 1/4",
	}
	if !slices.Equal(order, wantOrder) {
		t.Errorf("the calls are\n%q\nwant\n%q", order, wantOrder)
	}
	// 1 is clipped, 0.5 is 0.4*2 = 0.8, a stop too bright.
	want := []Step{
		{Shutter: "1", Clipped: true},
		{Shutter: "0.5", Level: 0.8, Error: -1},
		{Shutter: "1/4", Level: 0.4, Error: 0},
	}
	if len(steps) != len(want) {
		t.Fatalf("got the steps %+v, want %+v", steps, want)
	}
	for i := range want {
		if steps[i].Shutter != want[i].Shutter || steps[i].Clipped != want[i].Clipped || !near(steps[i].Level, want[i].Level) || !near(steps[i].Error, want[i].Error) {
			t.Errorf("step %d is %+v, want %+v", i+1, steps[i], want[i])
		}
	}
}
