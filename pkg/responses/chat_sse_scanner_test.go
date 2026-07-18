package responses

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChatSSEScannerFrames(t *testing.T) {
	stream := "data: {\"a\":1}\n" +
		"\n" +
		"data: {\"b\":2}\n" +
		"\n" +
		"data: [DONE]\n" +
		"\n"
	scanner := NewChatSSEScanner(strings.NewReader(stream))

	var frames []string
	for scanner.Next() {
		frames = append(frames, scanner.Data())
	}
	require.NoError(t, scanner.Err())
	assert.Equal(t, []string{`{"a":1}`, `{"b":2}`, DoneSentinel}, frames)
}

func TestChatSSEScannerIgnoresCommentsAndEventLines(t *testing.T) {
	stream := ": heartbeat comment\n" +
		"event: message\n" +
		"data: {\"a\":1}\n" +
		"\n" +
		"data: [DONE]\n\n"
	scanner := NewChatSSEScanner(strings.NewReader(stream))

	var frames []string
	for scanner.Next() {
		frames = append(frames, scanner.Data())
	}
	require.NoError(t, scanner.Err())
	assert.Equal(t, []string{`{"a":1}`, DoneSentinel}, frames)
}

func TestChatSSEScannerMultilineData(t *testing.T) {
	stream := "data: {\"a\":\n" +
		"data: 1}\n" +
		"\n"
	scanner := NewChatSSEScanner(strings.NewReader(stream))

	require.True(t, scanner.Next())
	assert.Equal(t, "{\"a\":\n1}", scanner.Data())
	require.NoError(t, scanner.Err())
	assert.False(t, scanner.Next())
}

func TestChatSSEScannerCRLF(t *testing.T) {
	stream := "data: {\"a\":1}\r\n" +
		"\r\n"
	scanner := NewChatSSEScanner(strings.NewReader(stream))

	require.True(t, scanner.Next())
	assert.Equal(t, `{"a":1}`, scanner.Data())
	require.NoError(t, scanner.Err())
}

func TestChatSSEScannerBigFrame(t *testing.T) {
	// A frame well above the 64KB default token size must still scan.
	big := strings.Repeat("x", 300*1024)
	scanner := NewChatSSEScanner(strings.NewReader("data: " + big + "\n\n"))

	require.True(t, scanner.Next())
	assert.Equal(t, big, scanner.Data())
	require.NoError(t, scanner.Err())
}
