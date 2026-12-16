package web

import (
	"fmt"
	"net/http"
	"time"
)

const (
	boundary = "frame"

	// A browser that takes longer than this to read a frame has stopped
	// watching.
	frameWriteTimeout = 2 * time.Second
)

// live streams frames as MJPEG until the client leaves or stops reading, the
// camera goes away or the server shuts down. A browser doesn't tell its page
// that a stream has ended, so the page names its stream with id and asks the
// status about it.
func (s *Server) live(w http.ResponseWriter, r *http.Request) {
	viewer, err := s.session.Watch()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err)
		return
	}
	defer viewer.Close()
	id := r.URL.Query().Get("id")
	if id != "" {
		// Then the stream's newest frame, for sharpness().
		s.streams.Store(id, nil)
		defer s.streams.Delete(id)
	}
	count := 0

	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary="+boundary)
	w.Header().Set("Cache-Control", "no-store")
	rc := http.NewResponseController(w)
	// Browsers show a frame once they see the boundary after it. So it goes
	// out with the frame, not before the next one.
	fmt.Fprintf(w, "--%s\r\n", boundary)
	for {
		// A failed write shows up here too.
		if err := rc.Flush(); err != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case frame, ok := <-viewer.Frames():
			if !ok {
				return
			}
			// Before the write, which can block for frameWriteTimeout.
			count++
			if id != "" {
				s.streams.Store(id, newestFrame{
					frame: frame,
					count: count,
				})
			}
			rc.SetWriteDeadline(time.Now().Add(frameWriteTimeout))
			fmt.Fprintf(w, "Content-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(frame))
			w.Write(frame)
			fmt.Fprintf(w, "\r\n--%s\r\n", boundary)
		}
	}
}
