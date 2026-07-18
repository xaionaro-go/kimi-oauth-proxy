package responses

import (
	"bufio"
	"bytes"
	"io"
)

// DoneSentinel is the SSE data payload terminating an upstream chat
// completions stream.
const DoneSentinel = "[DONE]"

// maxSSEFrameSize bounds one upstream SSE frame (1MB).
const maxSSEFrameSize = 1024 * 1024

// ChatSSEScanner splits an upstream SSE body into data payloads: frames
// are separated by blank lines, only "data:" lines carry payload
// (comments and event:/id:/retry: lines are ignored), and multi-line
// data is joined with newlines per the SSE spec.
type ChatSSEScanner struct {
	scanner *bufio.Scanner
	data    string
	err     error
}

func NewChatSSEScanner(r io.Reader) *ChatSSEScanner {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), maxSSEFrameSize)
	scanner.Split(splitSSEFrames)
	return &ChatSSEScanner{scanner: scanner}
}

// Next advances to the next frame that carries data.
func (s *ChatSSEScanner) Next() bool {
	for s.scanner.Scan() {
		if data := extractData(s.scanner.Bytes()); data != "" {
			s.data = data
			return true
		}
	}
	s.err = s.scanner.Err()
	return false
}

// Data returns the current frame's payload (without the "data:"
// prefix); the literal "[DONE]" is the stream terminator.
func (s *ChatSSEScanner) Data() string {
	return s.data
}

func (s *ChatSSEScanner) Err() error {
	return s.err
}

// splitSSEFrames is a bufio SplitFunc producing blank-line-separated
// frames (tolerating CRLF).
func splitSSEFrames(data []byte, atEOF bool) (int, []byte, error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	if i := bytes.Index(data, []byte("\n\n")); i >= 0 {
		return i + 2, bytes.TrimRight(data[:i], "\r\n"), nil
	}
	if i := bytes.Index(data, []byte("\r\n\r\n")); i >= 0 {
		return i + 4, bytes.TrimRight(data[:i], "\r\n"), nil
	}
	if atEOF {
		return len(data), bytes.TrimRight(data, "\r\n"), nil
	}
	return 0, nil, nil
}

// extractData joins the frame's data: lines per the SSE spec (one
// optional leading space is stripped).
func extractData(frame []byte) string {
	var data [][]byte
	for _, line := range bytes.Split(frame, []byte("\n")) {
		line = bytes.TrimSuffix(line, []byte("\r"))
		payload, found := bytes.CutPrefix(line, []byte("data:"))
		if !found {
			continue
		}
		data = append(data, bytes.TrimPrefix(payload, []byte(" ")))
	}
	return string(bytes.Join(data, []byte("\n")))
}
