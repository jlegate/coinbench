package gphoto

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// The session waits for Open(), so both gio calls together get this long.
const gioTimeout = 5 * time.Second

// unmount takes the camera on port, such as usb:001,011, back from gvfs. It
// never forces the unmount, as somebody may be copying files off the card.
func unmount(ctx context.Context, port string) error {
	listing, err := gio(ctx, "mount", "-l", "-i")
	if err != nil {
		return fmt.Errorf("look for a gvfs mount: %w", err)
	}
	uri := mountURI(listing, port)
	if uri == "" {
		return errors.New("gvfs has not mounted it")
	}
	if _, err := gio(ctx, "mount", "-u", uri); err != nil {
		return fmt.Errorf("unmount it from gvfs: %w", err)
	}
	return nil
}

// gio runs the gio command and returns what it printed.
func gio(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "gio", args...).Output()
	if err == nil {
		return string(out), nil
	}
	if ctx.Err() != nil {
		return "", errors.New("gio did not answer in time")
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		return "", errors.New(strings.TrimSpace(string(exit.Stderr)))
	}
	return "", fmt.Errorf("gio: %w", err)
}

// mountURI returns where gvfs has mounted the camera on port, or "" if it hasn't.
// listing is what "gio mount -l -i" prints. There a camera's volume starts
// without a space, and its device and its mount follow with one.
func mountURI(listing, port string) string {
	want := "unix-device: '" + deviceFile(port) + "'"

	ours := false
	for line := range strings.Lines(listing) {
		text := strings.TrimSpace(line)
		switch {
		case !strings.HasPrefix(line, " "):
			ours = false
		case text == want:
			ours = true
		case ours && strings.HasPrefix(text, "Mount("):
			// A phone's volume looks the same, but its mount is mtp://.
			if i := strings.LastIndex(text, " -> gphoto2://"); i >= 0 {
				return text[i+len(" -> "):]
			}
		}
	}
	return ""
}

// deviceFile returns the file of the USB device on port, such as
// /dev/bus/usb/001/011 for usb:001,011. It is there while the device is.
func deviceFile(port string) string {
	return "/dev/bus/usb/" + strings.ReplaceAll(strings.TrimPrefix(port, "usb:"), ",", "/")
}
