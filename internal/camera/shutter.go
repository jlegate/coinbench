package camera

import (
	"fmt"
	"strconv"
	"strings"
)

// SlowestShutter is the slowest shutter, in seconds, that a photo of a coin
// should need. A slower one means too little light.
const SlowestShutter = 1

// ShutterSeconds reads a shutter name such as 30, 10.3 or 1/4000 as seconds.
// A name is a number, or two with a slash between them, and a number is
// digits with at most one dot inside them.
func ShutterSeconds(name string) (float64, error) {
	first, second, fraction := strings.Cut(name, "/")
	seconds, ok := shutterNumber(first)
	if ok && fraction {
		divisor, good := shutterNumber(second)
		ok = good && divisor != 0
		seconds /= divisor
	}
	if !ok || seconds == 0 {
		return 0, fmt.Errorf("shutter %q is not a time", name)
	}
	return seconds, nil
}

// shutterNumber checks s itself, as strconv.ParseFloat() also takes such
// numbers as 1e3, +1, 0x1p-2 and Inf.
func shutterNumber(s string) (float64, bool) {
	whole, fraction, dot := strings.Cut(s, ".")
	if !digits(whole) || dot && !digits(fraction) {
		return 0, false
	}
	n, err := strconv.ParseFloat(s, 64)
	return n, err == nil
}

func digits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
