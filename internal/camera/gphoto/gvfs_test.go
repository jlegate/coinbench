package gphoto

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
)

const t3iURI = "gphoto2://Canon_Inc._Canon_Digital_Camera/"

func readListing(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// A disk with a mounted volume, as udisks lists it, and a second camera.
const others = `Drive(0): USB Stick
  Type: GProxyDrive (GProxyVolumeMonitorUDisks2)
  ids:
   unix-device: '/dev/sdb'
  Volume(0): STICK
    Type: GProxyVolume (GProxyVolumeMonitorUDisks2)
    ids:
     unix-device: '/dev/sdb1'
    Mount(0): STICK -> file:///media/me/STICK
      Type: GProxyMount (GProxyVolumeMonitorUDisks2)
Volume(1): Other Camera
  Type: GProxyVolume (GProxyVolumeMonitorGPhoto2)
  ids:
   unix-device: '/dev/bus/usb/001/012'
  activation_root=gphoto2://Other_Camera/
  Mount(0): Other Camera -> gphoto2://Other_Camera/
    Type: GProxyShadowMount (GProxyVolumeMonitorGPhoto2)
Mount(2): Other Camera -> gphoto2://Other_Camera/
  Type: GDaemonMount
`

// A phone that gvfs has mounted to copy files. libgphoto2 lists it as a camera.
const phone = `Volume(0): Pixel 8
  Type: GProxyVolume (GProxyVolumeMonitorMTP)
  ids:
   unix-device: '/dev/bus/usb/001/011'
  activation_root=mtp://Google_Pixel_8_123/
  Mount(0): Pixel 8 -> mtp://Google_Pixel_8_123/
    Type: GProxyShadowMount (GProxyVolumeMonitorMTP)
Mount(1): Pixel 8 -> mtp://Google_Pixel_8_123/
  Type: GDaemonMount
`

func TestMountURI(t *testing.T) {
	mounted := readListing(t, "mounted.txt")
	notMounted := readListing(t, "not-mounted.txt")
	const otherMount = "Mount(0): Other Camera -> gphoto2://Other_Camera/\n"
	for _, tt := range []struct {
		name    string
		listing string
		port    string
		want    string
	}{
		{"mounted", mounted, "usb:001,011", t3iURI},
		{"not mounted", notMounted, "usb:001,011", ""},
		{"another device", mounted, "usb:001,012", ""},
		{"another bus", mounted, "usb:002,011", ""},
		{"behind others", others + mounted, "usb:001,011", t3iURI},
		{"before others", mounted + others, "usb:001,011", t3iURI},
		{"not mounted, another camera is", notMounted + others, "usb:001,011", ""},
		{"another camera is, not mounted", others + notMounted, "usb:001,011", ""},
		{"not mounted, then another camera's mount", notMounted + otherMount, "usb:001,011", ""},
		{"the other camera", mounted + others, "usb:001,012", "gphoto2://Other_Camera/"},
		{"a phone", phone, "usb:001,011", ""},
		{"arrow in the name", strings.ReplaceAll(mounted, "Canon Digital Camera", "a -> gphoto2://b"), "usb:001,011", t3iURI},
		{"nothing listed", "", "usb:001,011", ""},
		{"a memory card", mounted, "disk:/media/card", ""},
		{"no device number", mounted, "usb:", ""},
		{"no port", mounted, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := mountURI(tt.listing, tt.port); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// writeGio makes script the only command on the PATH, as gio. It returns the
// folder.
func writeGio(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gio"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	return dir
}

// fakeGio makes a gio that answers "mount -l -i" with listing and fails the
// unmount with refuse, if that is set. It returns the file that gets one line
// for each call.
func fakeGio(t *testing.T, listing, refuse string) string {
	t.Helper()
	script := `#!/bin/sh
echo "$*" >> "$GIO_LOG"
case "$*" in
"mount -l -i") if [ -n "$GIO_NO_LISTING" ]; then echo "gio: no listing" >&2; exit 1; fi; /bin/cat "$GIO_LISTING" ;;
"mount -u "*) if [ -n "$GIO_REFUSE" ]; then echo "$GIO_REFUSE" >&2; exit 2; fi ;;
*) exit 64 ;;
esac
`
	dir := writeGio(t, script)
	log := filepath.Join(dir, "calls")
	if err := os.WriteFile(filepath.Join(dir, "listing"), []byte(listing), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIO_LOG", log)
	t.Setenv("GIO_LISTING", filepath.Join(dir, "listing"))
	t.Setenv("GIO_REFUSE", refuse)
	return log
}

func calls(t *testing.T, log string) []string {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func TestUnmount(t *testing.T) {
	const list = "mount -l -i"

	t.Run("mounted", func(t *testing.T) {
		log := fakeGio(t, readListing(t, "mounted.txt")+others, "")
		if err := unmount(t.Context(), "usb:001,011"); err != nil {
			t.Fatal(err)
		}
		want := []string{list, "mount -u " + t3iURI}
		if got := calls(t, log); !slices.Equal(got, want) {
			t.Errorf("gio calls %q, want %q", got, want)
		}
	})
	t.Run("not mounted", func(t *testing.T) {
		log := fakeGio(t, readListing(t, "not-mounted.txt")+others, "")
		err := unmount(t.Context(), "usb:001,011")
		if err == nil || err.Error() != "gvfs has not mounted it" {
			t.Errorf("got %v", err)
		}
		if got := calls(t, log); !slices.Equal(got, []string{list}) {
			t.Errorf("gio calls %q, want only the listing", got)
		}
	})
	t.Run("refused", func(t *testing.T) {
		const refuse = "gio: " + t3iURI + ": File system is busy"
		log := fakeGio(t, readListing(t, "mounted.txt"), refuse)
		err := unmount(t.Context(), "usb:001,011")
		if err == nil || err.Error() != "unmount it from gvfs: "+refuse {
			t.Errorf("got %v", err)
		}
		want := []string{list, "mount -u " + t3iURI}
		if got := calls(t, log); !slices.Equal(got, want) {
			t.Errorf("gio calls %q, want %q", got, want)
		}
	})
	t.Run("listing fails", func(t *testing.T) {
		fakeGio(t, "", "")
		t.Setenv("GIO_NO_LISTING", "yes")
		err := unmount(t.Context(), "usb:001,011")
		if err == nil || err.Error() != "look for a gvfs mount: gio: no listing" {
			t.Errorf("got %v", err)
		}
	})
	t.Run("gio fails silently", func(t *testing.T) {
		writeGio(t, "#!/bin/sh\nexit 3\n")
		err := unmount(t.Context(), "usb:001,011")
		if err == nil || err.Error() != "look for a gvfs mount: gio: exit status 3" {
			t.Errorf("got %v", err)
		}
	})
	t.Run("no gio", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		err := unmount(t.Context(), "usb:001,011")
		if err == nil || !strings.HasPrefix(err.Error(), `look for a gvfs mount: gio: exec: "gio": executable file not found`) {
			t.Errorf("got %v", err)
		}
	})
	t.Run("gio hangs", func(t *testing.T) {
		writeGio(t, "#!/bin/sh\nexec /bin/sleep 60\n")
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		err := unmount(ctx, "usb:001,011")
		if err == nil || err.Error() != "look for a gvfs mount: gio did not answer in time" {
			t.Errorf("got %v", err)
		}
		if took := time.Since(start); took > 3*time.Second {
			t.Errorf("took %v", took)
		}
	})
}

func TestOpenFreed(t *testing.T) {
	busy := gpError("open the camera", -53)
	fake := camera.NewFake()
	type result struct {
		cam camera.Camera
		err error
	}
	for _, tt := range []struct {
		name      string
		opens     []result
		freeErr   error
		wantOpens int
		wantFrees int
		wantErr   error  // nil with wantText "" means success
		wantText  string // the whole message
	}{
		{"free", []result{{fake, nil}}, nil, 1, 0, nil, ""},
		{"no camera", []result{{nil, camera.ErrNoCamera}}, nil, 1, 0, camera.ErrNoCamera, "no camera found"},
		{"mounted", []result{{nil, busy}, {fake, nil}}, nil, 2, 1, nil, ""},
		{"not freed", []result{{nil, busy}, {fake, nil}}, errors.New("gvfs has not mounted it"), 1, 1, camera.ErrBusy,
			"camera is in use by another program: gvfs has not mounted it"},
		{"still busy", []result{{nil, busy}, {nil, busy}, {fake, nil}}, nil, 2, 1, camera.ErrBusy,
			"after unmounting it from gvfs: " + busy.Error()},
		{"gone meanwhile", []result{{nil, busy}, {nil, camera.ErrNoCamera}}, nil, 2, 1, camera.ErrNoCamera,
			"after unmounting it from gvfs: no camera found"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var opens, frees int
			open := func() (camera.Camera, string, error) {
				r := tt.opens[opens]
				opens++
				return r.cam, "usb:001,011", r.err
			}
			free := func(port string) error {
				frees++
				if port != "usb:001,011" {
					t.Errorf("free got port %q", port)
				}
				return tt.freeErr
			}
			cam, err := openFreed(open, free)
			if opens != tt.wantOpens || frees != tt.wantFrees {
				t.Errorf("%d opens and %d frees, want %d and %d", opens, frees, tt.wantOpens, tt.wantFrees)
			}
			if tt.wantText == "" {
				if cam != fake || err != nil {
					t.Fatalf("got %v, %v, want the camera", cam, err)
				}
				return
			}
			if cam != nil {
				t.Error("got a camera and an error")
			}
			onlyError(t, err, tt.wantErr)
			if err.Error() != tt.wantText {
				t.Errorf("got %q, want %q", err, tt.wantText)
			}
		})
	}
}
