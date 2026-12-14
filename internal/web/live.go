package web

import (
	"fmt"
	"net/http"
)

const boundary = "frame"

// live streams frames as MJPEG until the client leaves, the camera goes away
// or the server shuts down.
func (s *Server) live(w http.ResponseWriter, r *http.Request) {
	viewer, err := s.session.Watch()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err)
		return
	}
	defer viewer.Close()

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
			fmt.Fprintf(w, "Content-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(frame))
			w.Write(frame)
			fmt.Fprintf(w, "\r\n--%s\r\n", boundary)
		}
	}
}
