package proxy

import "net/http"

// statusRecordingResponseWriter captures the response status code for
// the per-request debug log. Flush and Unwrap delegate to the wrapped
// writer so httputil.ReverseProxy keeps its streaming behavior
// (ResponseController finds the underlying Flusher via Unwrap).
type statusRecordingResponseWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusRecordingResponseWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusRecordingResponseWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *statusRecordingResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// Status returns the recorded status code, defaulting to 200: a
// ResponseWriter that only saw Write calls has an implicit 200.
func (w *statusRecordingResponseWriter) Status() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}
