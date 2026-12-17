// Command coinbench drives the camera and serves the page that shows it.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
	"github.com/jlegate/coinbench/internal/camera/gphoto"
	"github.com/jlegate/coinbench/internal/profile"
	"github.com/jlegate/coinbench/internal/session"
	"github.com/jlegate/coinbench/internal/web"
)

// A T3i that loses coinbench during live view can stop answering until its
// battery is taken out. So the camera gets this long to close before a second
// Ctrl-C can end the program. A live view frame that has started can take 3 s,
// and making sure that live view is off a little over 2 s.
const closeGrace = 8 * time.Second

// How long Ctrl-C waits for a photo, or another long job, before the camera
// is closed. A variable, so the tests can shorten it.
var jobGrace = 2 * time.Minute

func main() {
	os.Exit(run(os.Args[1:], gphoto.Open))
}

// run is the whole command and returns its exit code. open() opens the real
// camera. The tests pass their own.
func run(args []string, open func() (camera.Camera, error)) int {
	// A write to a closed pipe, as in "coinbench 2>&1 | head -1", would end
	// the program otherwise.
	signal.Ignore(syscall.SIGPIPE)

	flags := flag.NewFlagSet("coinbench", flag.ExitOnError)
	port := flags.Int("port", 8080, "port on 127.0.0.1 to serve the page on")
	fake := flags.Bool("fake", false, "run without a camera, on generated pictures")
	out := flags.String("out", "photos", "folder to save photos in")
	flags.Parse(args)
	if flags.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "coinbench: unexpected argument %q\n", flags.Arg(0))
		flags.Usage()
		return 2
	}
	if *out == "" {
		fmt.Fprintln(os.Stderr, "coinbench: -out is empty")
		flags.Usage()
		return 2
	}
	if *fake {
		open = func() (camera.Camera, error) {
			return camera.NewFake(), nil
		}
	}

	folder, err := filepath.Abs(*out)
	if err != nil {
		fmt.Fprintln(os.Stderr, "coinbench:", err)
		return 1
	}

	// Before the camera, so a busy port doesn't touch it.
	ln, err := web.Listen(*port)
	if err != nil {
		fmt.Fprintln(os.Stderr, "coinbench:", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	fmt.Fprintf(os.Stderr, "coinbench is at http://%s/\n", ln.Addr())
	profiles, err := profile.DefaultDir()
	if err != nil {
		err = fmt.Errorf("profiles can't be used: %w", err)
		fmt.Fprintln(os.Stderr, "coinbench:", err)
	}
	sess := session.New(open)
	server := web.New(sess, folder, profile.Store{Dir: profiles}, err)

	// Serve() can take a few seconds to return after Ctrl-C, or up to
	// jobGrace during a photo or a JPEG.
	closing := sync.OnceFunc(func() {
		if server.Running() != "" {
			fmt.Fprintln(os.Stderr, "coinbench: finishing what is running, then closing the camera")
			return
		}
		fmt.Fprintln(os.Stderr, "coinbench: closing the camera")
	})
	context.AfterFunc(ctx, closing)
	// A long job that runs, such as a photo, ends before Serve() returns, or
	// jobGrace after Ctrl-C.
	err = server.Serve(ctx, ln, jobGrace)
	closing()

	// Close() waits for the camera. Until stop(), more signals do nothing.
	giveUp := time.AfterFunc(closeGrace, func() {
		stop()
		fmt.Fprintln(os.Stderr, "coinbench: the camera does not answer, press Ctrl-C again to quit without closing it")
	})
	closeErr := sess.Close()
	giveUp.Stop()
	if closeErr != nil {
		fmt.Fprintln(os.Stderr, "coinbench:", closeErr)
	}
	// A job that outlasted jobGrace is done now. A photo's save gets no limit,
	// but after stop() a Ctrl-C ends the program.
	stop()
	server.Wait(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, "coinbench:", err)
	}
	if err != nil || closeErr != nil {
		return 1
	}
	return 0
}
