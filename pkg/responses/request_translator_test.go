package responses

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sanitizedCapture is a sanitized copy of the codex 0.144.5 request
// shape (all instruction/env text replaced with placeholders).
const sanitizedCapture = `{
  "model": "k3",
  "instructions": "SANITIZED-INSTRUCTIONS",
  "input": [
    {"type": "message", "role": "developer", "content": [{"type": "input_text", "text": "DEV-MSG-1"}]},
    {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "USER-MSG-1"}, {"type": "input_text", "text": "USER-MSG-2"}]},
    {"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "ASSISTANT-REPLY-1"}, {"type": "output_text", "text": "-2"}]},
    {"type": "function_call", "name": "query_docs", "namespace": "mcp__context7", "arguments": "{\"a\":1}", "call_id": "call_FAKE1"},
    {"type": "function_call", "name": "exec_command", "arguments": "{\"cmd\":\"ls\"}", "call_id": "call_FAKE2"},
    {"type": "function_call_output", "call_id": "call_FAKE1", "output": "TOOL-RESULT-STRING"},
    {"type": "function_call_output", "call_id": "call_FAKE2", "output": [{"type": "input_text", "text": "TOOL-RESULT-ITEM"}, {"type": "input_image", "image_url": "fake-image-url"}]},
    {"type": "reasoning", "summary": []}
  ],
  "tools": [
    {"type": "function", "name": "exec_command", "description": "FAKE-DESC", "parameters": {"type": "object"}, "strict": false},
    {"type": "namespace", "name": "mcp__context7", "tools": [
      {"type": "function", "name": "query_docs", "description": "FAKE-DESC-2", "parameters": {"type": "object"}, "strict": false}
    ]},
    {"type": "web_search", "external_web_access": false}
  ],
  "tool_choice": "auto",
  "parallel_tool_calls": false,
  "reasoning": null,
  "store": false,
  "stream": true,
  "include": [],
  "prompt_cache_key": "FAKE-CACHE-KEY",
  "client_metadata": {"fake": true}
}`

func mustTranslateCapture(t *testing.T) *TranslatedRequest {
	t.Helper()
	var req ResponsesRequest
	require.NoError(t, json.Unmarshal([]byte(sanitizedCapture), &req))
	translated, err := TranslateRequest(context.Background(), req)
	require.NoError(t, err)
	return translated
}

func TestTranslateRequestGolden(t *testing.T) {
	raw, err := json.Marshal(mustTranslateCapture(t).Request)
	require.NoError(t, err)
	assert.JSONEq(t, `{
	  "model": "k3",
	  "messages": [
	    {"role": "system", "content": "SANITIZED-INSTRUCTIONS"},
	    {"role": "system", "content": [{"type": "text", "text": "DEV-MSG-1"}]},
	    {"role": "user", "content": [{"type": "text", "text": "USER-MSG-1"}, {"type": "text", "text": "USER-MSG-2"}]},
	    {"role": "assistant", "content": "ASSISTANT-REPLY-1-2"},
	    {"role": "assistant", "content": "", "tool_calls": [
	      {"id": "call_FAKE1", "type": "function", "function": {"name": "mcp__context7-query_docs", "arguments": "{\"a\":1}"}},
	      {"id": "call_FAKE2", "type": "function", "function": {"name": "exec_command", "arguments": "{\"cmd\":\"ls\"}"}}
	    ]},
	    {"role": "tool", "tool_call_id": "call_FAKE1", "content": "TOOL-RESULT-STRING"},
	    {"role": "tool", "tool_call_id": "call_FAKE2", "content": "TOOL-RESULT-ITEM"}
	  ],
	  "tools": [
	    {"type": "function", "function": {"name": "exec_command", "description": "FAKE-DESC", "parameters": {"type": "object"}, "strict": false}},
	    {"type": "function", "function": {"name": "mcp__context7-query_docs", "description": "FAKE-DESC-2", "parameters": {"type": "object"}, "strict": false}}
	  ],
	  "tool_choice": "auto",
	  "parallel_tool_calls": false,
	  "stream": true
	}`, string(raw))
}

func TestTranslateRequestDropsUnknownFields(t *testing.T) {
	raw, err := json.Marshal(mustTranslateCapture(t).Request)
	require.NoError(t, err)
	var wire map[string]any
	require.NoError(t, json.Unmarshal(raw, &wire))
	// Drop-list: these must never reach the upstream wire.
	for _, key := range []string{"store", "include", "prompt_cache_key", "client_metadata", "text", "stream_options", "reasoning"} {
		assert.NotContains(t, wire, key)
	}
}

func TestTranslateRequestReasoningEffort(t *testing.T) {
	var req ResponsesRequest
	require.NoError(t, json.Unmarshal([]byte(
		`{"model":"k3","input":[],"reasoning":{"effort":"high"},"stream":true}`), &req))
	translated, err := TranslateRequest(context.Background(), req)
	require.NoError(t, err)
	raw, err := json.Marshal(translated.Request)
	require.NoError(t, err)
	var wire map[string]any
	require.NoError(t, json.Unmarshal(raw, &wire))
	assert.Equal(t, "high", wire["reasoning_effort"])
}

func TestTranslateRequestAssistantWithOnlyToolCallsHasEmptyStringContent(t *testing.T) {
	var req ResponsesRequest
	require.NoError(t, json.Unmarshal([]byte(`{
	  "model": "k3",
	  "input": [
	    {"type": "message", "role": "assistant", "content": []},
	    {"type": "function_call", "name": "exec_command", "arguments": "{}", "call_id": "call_FAKE3"}
	  ],
	  "stream": true
	}`), &req))
	translated, err := TranslateRequest(context.Background(), req)
	require.NoError(t, err)
	require.Len(t, translated.Request.Messages, 2)
	assert.Equal(t, "", translated.Request.Messages[0].Content)
	assert.Equal(t, "", translated.Request.Messages[1].Content)
	require.Len(t, translated.Request.Messages[1].ToolCalls, 1)
}

// The unflattener returned with the translation resolves the flattened
// wire names from BOTH tools[] and history function_call items back to
// their declared pairs.
func TestTranslateRequestToolNamesResolveWireNames(t *testing.T) {
	translated := mustTranslateCapture(t)
	assert.Equal(t,
		NamespacedName{Namespace: "mcp__context7", Name: "query_docs"},
		translated.ToolNames.Resolve("mcp__context7-query_docs"))
	assert.Equal(t,
		NamespacedName{Namespace: "", Name: "exec_command"},
		translated.ToolNames.Resolve("exec_command"))
}

// Consecutive function_call items fold into ONE assistant message
// carrying all their tool_calls: the upstream 400s an assistant
// message with tool_calls that is not directly followed by its tool
// messages, which is exactly what per-item assistant messages produced
// for parallel calls ([fc,fc,fco,fco]). The fold preserves item order
// and NEVER synthesizes tool messages: codex pairs calls and outputs
// itself, so an unpaired fc-run or an orphan fco relays as-is (and any
// upstream 400 for it relays verbatim).
func TestTranslateInputItemsFunctionCallFolding(t *testing.T) {
	fc := func(name, callID string) string {
		return fmt.Sprintf(`{"type":"function_call","name":%q,"arguments":"{}","call_id":%q}`, name, callID)
	}
	fco := func(callID, output string) string {
		return fmt.Sprintf(`{"type":"function_call_output","call_id":%q,"output":%q}`, callID, output)
	}
	assistantMessage := func(toolCallIDs ...string) map[string]any {
		var toolCalls []any
		for _, id := range toolCallIDs {
			toolCalls = append(toolCalls, map[string]any{
				"id": id, "type": "function",
				"function": map[string]any{"name": "exec_command", "arguments": "{}"},
			})
		}
		return map[string]any{"role": "assistant", "content": "", "tool_calls": toolCalls}
	}
	toolMessage := func(callID, output string) map[string]any {
		return map[string]any{"role": "tool", "tool_call_id": callID, "content": output}
	}

	for _, tc := range []struct {
		name  string
		items []string
		want  []map[string]any
	}{
		{
			name:  "sequential calls fold trivially per run",
			items: []string{fc("exec_command", "c1"), fco("c1", "out1"), fc("exec_command", "c2"), fco("c2", "out2")},
			want: []map[string]any{
				assistantMessage("c1"), toolMessage("c1", "out1"),
				assistantMessage("c2"), toolMessage("c2", "out2"),
			},
		},
		{
			name:  "parallel calls fold into one assistant message",
			items: []string{fc("exec_command", "c1"), fc("exec_command", "c2"), fco("c1", "out1"), fco("c2", "out2")},
			want: []map[string]any{
				assistantMessage("c1", "c2"), toolMessage("c1", "out1"), toolMessage("c2", "out2"),
			},
		},
		{
			name: "a message item breaks the run",
			items: []string{
				fc("exec_command", "c1"),
				`{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}`,
				fco("c1", "out1"),
			},
			want: []map[string]any{
				assistantMessage("c1"),
				{"role": "user", "content": []any{map[string]any{"type": "text", "text": "hello"}}},
				toolMessage("c1", "out1"),
			},
		},
		{
			name:  "two parallel runs",
			items: []string{fc("exec_command", "c1"), fc("exec_command", "c2"), fco("c1", "o1"), fc("exec_command", "c3"), fc("exec_command", "c4"), fco("c3", "o3"), fco("c4", "o4")},
			want: []map[string]any{
				assistantMessage("c1", "c2"), toolMessage("c1", "o1"),
				assistantMessage("c3", "c4"), toolMessage("c3", "o3"), toolMessage("c4", "o4"),
			},
		},
		{
			name:  "unpaired run flushes at the end without synthesized tool messages",
			items: []string{fc("exec_command", "c1"), fc("exec_command", "c2")},
			want:  []map[string]any{assistantMessage("c1", "c2")},
		},
		{
			name:  "orphan output passes through as a bare tool message",
			items: []string{fco("c1", "out1")},
			want:  []map[string]any{toolMessage("c1", "out1")},
		},
		{
			// A reasoning item emits zero upstream messages, so it is not
			// a message boundary: the run must NOT flush around it.
			name:  "reasoning item does not break the run",
			items: []string{fc("exec_command", "c1"), `{"type":"reasoning","summary":[]}`, fc("exec_command", "c2"), fco("c1", "out1"), fco("c2", "out2")},
			want: []map[string]any{
				assistantMessage("c1", "c2"), toolMessage("c1", "out1"), toolMessage("c2", "out2"),
			},
		},
		{
			// An unknown-type item is dropped without emitting: also
			// transparent to the run.
			name:  "unknown-type item does not break the run",
			items: []string{fc("exec_command", "c1"), `{"type":"custom_widget","data":{}}`, fc("exec_command", "c2"), fco("c1", "out1"), fco("c2", "out2")},
			want: []map[string]any{
				assistantMessage("c1", "c2"), toolMessage("c1", "out1"), toolMessage("c2", "out2"),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var req ResponsesRequest
			require.NoError(t, json.Unmarshal([]byte(
				fmt.Sprintf(`{"model":"k3","input":[%s],"stream":true}`, strings.Join(tc.items, ","))), &req))
			translated, err := TranslateRequest(context.Background(), req)
			require.NoError(t, err)

			raw, err := json.Marshal(translated.Request.Messages)
			require.NoError(t, err)
			wantRaw, err := json.Marshal(tc.want)
			require.NoError(t, err)
			assert.JSONEq(t, string(wantRaw), string(raw))
		})
	}
}

// Sanitized parallel-call capture: codex replays
// [fc(update_plan), fc(exec_command), fco, fco] for a parallel-call
// turn (captured 2026-07-18; regenerate by replaying a two-tool-call
// turn through a traffic capture). The folded wire form must be ONE
// assistant message with both tool_calls followed by the two tool
// messages — the shape the upstream requires.
func TestTranslateRequestParallelCallsSanitizedCapture(t *testing.T) {
	const sanitizedParallelCapture = `{
	  "model": "k3",
	  "instructions": "SANITIZED-INSTRUCTIONS",
	  "input": [
	    {"type": "message", "role": "developer", "content": [{"type": "input_text", "text": "DEV-MSG"}]},
	    {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "USER-MSG"}]},
	    {"type": "reasoning", "summary": []},
	    {"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "ASSISTANT-TEXT"}]},
	    {"type": "function_call", "name": "update_plan", "arguments": "{\"plan\":[]}", "call_id": "call_FAKE_PLAN"},
	    {"type": "function_call", "name": "exec_command", "arguments": "{\"cmd\":\"echo\"}", "call_id": "call_FAKE_EXEC"},
	    {"type": "function_call_output", "call_id": "call_FAKE_PLAN", "output": "Plan updated"},
	    {"type": "function_call_output", "call_id": "call_FAKE_EXEC", "output": "echo-out"}
	  ],
	  "stream": true
	}`
	var req ResponsesRequest
	require.NoError(t, json.Unmarshal([]byte(sanitizedParallelCapture), &req))
	translated, err := TranslateRequest(context.Background(), req)
	require.NoError(t, err)

	raw, err := json.Marshal(translated.Request.Messages)
	require.NoError(t, err)
	assert.JSONEq(t, `[
	  {"role": "system", "content": "SANITIZED-INSTRUCTIONS"},
	  {"role": "system", "content": [{"type": "text", "text": "DEV-MSG"}]},
	  {"role": "user", "content": [{"type": "text", "text": "USER-MSG"}]},
	  {"role": "assistant", "content": "ASSISTANT-TEXT"},
	  {"role": "assistant", "content": "", "tool_calls": [
	    {"id": "call_FAKE_PLAN", "type": "function", "function": {"name": "update_plan", "arguments": "{\"plan\":[]}"}},
	    {"id": "call_FAKE_EXEC", "type": "function", "function": {"name": "exec_command", "arguments": "{\"cmd\":\"echo\"}"}}
	  ]},
	  {"role": "tool", "tool_call_id": "call_FAKE_PLAN", "content": "Plan updated"},
	  {"role": "tool", "tool_call_id": "call_FAKE_EXEC", "content": "echo-out"}
	]`, string(raw))
}
