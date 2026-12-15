package camera

import (
	"strings"
	"testing"
)

func TestShutterSeconds(t *testing.T) {
	for _, tt := range []struct {
		name string
		want float64
	}{
		{"30", 30},
		{"10.3", 10.3},
		{"0.3", 0.3},
		{"1/4", 0.25},
		{"1/4000", 0.00025},
	} {
		got, err := ShutterSeconds(tt.name)
		if err != nil || got != tt.want {
			t.Errorf("ShutterSeconds(%q) = %v, %v, want %v", tt.name, got, err, tt.want)
		}
	}

	for _, name := range []string{
		"", "bulb", "1/0", "0", "0/5", "-1", "+1", "1/", "/2", "1/2/3", "1.", ".5", "1.2.3",
		"1e3", "0x1p-2", "NaN", "Inf", "infinity", " 1", "1 ", "1/ 4",
		// Too big for a float64.
		strings.Repeat("9", 400), "1/" + strings.Repeat("9", 400),
	} {
		if got, err := ShutterSeconds(name); err == nil {
			t.Errorf("ShutterSeconds(%q) = %v, want an error", name, got)
		}
	}
}

func TestFakeShuttersRead(t *testing.T) {
	last := 0.0
	for i, name := range fakeChoices[Shutter] {
		seconds, err := ShutterSeconds(name)
		if err != nil {
			t.Errorf("the fake's %q: %v", name, err)
			continue
		}
		if i > 0 && seconds >= last {
			t.Errorf("the fake's %q reads as %v, not faster than the one before at %v", name, seconds, last)
		}
		last = seconds
	}
}

func TestSlowestShutter(t *testing.T) {
	if SlowestShutter != 1 {
		t.Errorf("SlowestShutter is %v, want 1", SlowestShutter)
	}
	one, err := ShutterSeconds("1")
	if err != nil || one > SlowestShutter {
		t.Errorf("1 reads as %v, %v, want not slower than SlowestShutter", one, err)
	}
	slow, err := ShutterSeconds("1.3")
	if err != nil || slow <= SlowestShutter {
		t.Errorf("1.3 reads as %v, %v, want slower than SlowestShutter", slow, err)
	}
}
