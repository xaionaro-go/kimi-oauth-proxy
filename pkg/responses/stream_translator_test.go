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

// recordingSink collects emitted events for assertions.
type recordingSink struct {
	events []ResponsesStreamEvent
}

func (s *recordingSink) Emit(event ResponsesStreamEvent) error {
	s.events = append(s.events, event)
	return nil
}

// normalizedEvents marshals events to comparable maps with volatile ids
// (response.id, item.id) pinned to a constant.
func normalizedEvents(t *testing.T, events []ResponsesStreamEvent) []map[string]any {
	t.Helper()
	var result []map[string]any
	for _, event := range events {
		raw, err := json.Marshal(event)
		require.NoError(t, err)
		var normalized map[string]any
		require.NoError(t, json.Unmarshal(raw, &normalized))
		if response, ok := normalized["response"].(map[string]any); ok {
			if _, ok := response["id"]; ok {
				response["id"] = "ID"
			}
		}
		if item, ok := normalized["item"].(map[string]any); ok {
			if _, ok := item["id"]; ok {
				item["id"] = "ID"
			}
		}
		result = append(result, normalized)
	}
	return result
}

func runChunks(t *testing.T, chunks ...string) []map[string]any {
	t.Helper()
	ctx := context.Background()
	sink := &recordingSink{}
	translator := NewStreamTranslator(sink, NewToolNameUnflattener())
	require.NoError(t, translator.Start(ctx))
	for _, raw := range chunks {
		var chunk ChatCompletionChunk
		require.NoError(t, json.Unmarshal([]byte(raw), &chunk))
		require.NoError(t, translator.OnChunk(ctx, chunk))
	}
	require.NoError(t, translator.OnStreamEnd(ctx))
	return normalizedEvents(t, sink.events)
}

func chunk(delta string, finish string) string {
	if finish == "" {
		finish = "null"
	} else {
		finish = fmt.Sprintf("%q", finish)
	}
	return fmt.Sprintf(`{"id":"chatcmpl-FAKE","choices":[{"index":0,"delta":%s,"finish_reason":%s}]}`, delta, finish)
}

func TestStreamTranslatorTextOnly(t *testing.T) {
	events := runChunks(t,
		chunk(`{"role":"assistant","content":""}`, ""),
		chunk(`{"content":"Hello"}`, ""),
		chunk(`{"content":" world"}`, ""),
		`{"id":"chatcmpl-FAKE","choices":[{"index":0,"delta":{},"finish_reason":"stop","usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"completion_tokens_details":{"reasoning_tokens":3},"prompt_tokens_details":{"cached_tokens":7}}}]}`,
	)

	assert.Equal(t, []map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "ID"}},
		{"type": "response.output_item.added", "output_index": float64(0),
			"item": map[string]any{"id": "ID", "type": "message", "role": "assistant", "content": []any{}}},
		{"type": "response.output_text.delta", "delta": "Hello", "output_index": float64(0), "content_index": float64(0)},
		{"type": "response.output_text.delta", "delta": " world", "output_index": float64(0), "content_index": float64(0)},
		{"type": "response.output_item.done", "output_index": float64(0),
			"item": map[string]any{"id": "ID", "type": "message", "role": "assistant",
				"content": []any{map[string]any{"type": "output_text", "text": "Hello world"}}}},
		{"type": "response.completed", "response": map[string]any{
			"id": "ID",
			"usage": map[string]any{
				"input_tokens":          float64(10),
				"input_tokens_details":  map[string]any{"cached_tokens": float64(7)},
				"output_tokens":         float64(5),
				"output_tokens_details": map[string]any{"reasoning_tokens": float64(3)},
				"total_tokens":          float64(15),
			},
		}},
	}, events)
}

// Golden transcript mirroring a recorded live upstream tool-call
// stream (captured 2026-07-18). Regenerate through the running proxy
// with:
//
//	curl -N -X POST http://127.0.0.1:8463/v1/chat/completions \
//	  -H 'Content-Type: application/json' \
//	  -d '{"model":"k3","stream":true,"tools":[{"type":"function","function":{"name":"calculator","description":"arithmetic","parameters":{"type":"object"}}}],"messages":[{"role":"user","content":"use the calculator tool to compute 17+25"}]}'
//
// Shape: reasoning deltas, then tool_calls fragments (id/type/name in
// the first, argument fragments after), then finish_reason=tool_calls
// with usage nested in the choice.
func TestStreamTranslatorToolCallNamespaceUnflattening(t *testing.T) {
	events := runChunks(t,
		chunk(`{"reasoning_content":"Let"}`, ""),
		chunk(`{"reasoning_content":" me"}`, ""),
		chunk(`{"reasoning_content":""}`, ""),
		chunk(`{"tool_calls":[{"index":0,"id":"tool_FAKE1","type":"function","function":{"name":"mcp__context7-query_docs","arguments":""}}]}`, ""),
		chunk(`{"tool_calls":[{"index":0,"function":{"arguments":"{\"q\":"}}]}`, ""),
		chunk(`{"tool_calls":[{"index":0,"function":{"arguments":"\"go\"}"}}]}`, ""),
		`{"id":"chatcmpl-FAKE","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls","usage":{"prompt_tokens":220,"completion_tokens":87,"total_tokens":307}}]}`,
	)

	assert.Equal(t, []map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "ID"}},
		{"type": "response.output_item.added", "output_index": float64(0),
			"item": map[string]any{"id": "ID", "type": "reasoning", "summary": []any{}}},
		{"type": "response.reasoning_text.delta", "delta": "Let", "output_index": float64(0), "content_index": float64(0)},
		{"type": "response.reasoning_text.delta", "delta": " me", "output_index": float64(0), "content_index": float64(0)},
		{"type": "response.output_item.done", "output_index": float64(0),
			"item": map[string]any{"id": "ID", "type": "reasoning", "summary": []any{},
				"content": []any{map[string]any{"type": "reasoning_text", "text": "Let me"}}}},
		{"type": "response.output_item.done", "output_index": float64(1),
			"item": map[string]any{"id": "ID", "type": "function_call",
				"name": "query_docs", "namespace": "mcp__context7",
				"arguments": "{\"q\":\"go\"}", "call_id": "tool_FAKE1"}},
		{"type": "response.completed", "response": map[string]any{
			"id": "ID",
			"usage": map[string]any{
				"input_tokens":          float64(220),
				"input_tokens_details":  map[string]any{"cached_tokens": float64(0)},
				"output_tokens":         float64(87),
				"output_tokens_details": map[string]any{"reasoning_tokens": float64(0)},
				"total_tokens":          float64(307),
			},
		}},
	}, events)
}

// A plain (dashless) tool name must not gain a namespace field.
func TestStreamTranslatorPlainToolCallHasNoNamespace(t *testing.T) {
	events := runChunks(t,
		chunk(`{"tool_calls":[{"index":0,"id":"tool_FAKE2","type":"function","function":{"name":"exec_command","arguments":"{}"}}]}`, ""),
		`{"id":"chatcmpl-FAKE","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
	)

	for _, event := range events {
		if event["type"] == "response.output_item.done" {
			item := event["item"].(map[string]any)
			if item["type"] == "function_call" {
				assert.Equal(t, "exec_command", item["name"])
				assert.NotContains(t, item, "namespace")
			}
		}
	}
	// No usage in the terminal chunk: completed carries no usage key.
	last := events[len(events)-1]
	assert.Equal(t, "response.completed", last["type"])
	assert.NotContains(t, last["response"].(map[string]any), "usage")
}

// Every handled delta must be preceded by its output_item.added;
// reasoning must be closed before the first text delta (codex drops and
// error-logs a delta without an active item).
func TestStreamTranslatorReasoningThenTextOrdering(t *testing.T) {
	ctx := context.Background()
	sink := &recordingSink{}
	translator := NewStreamTranslator(sink, NewToolNameUnflattener())
	require.NoError(t, translator.Start(ctx))
	for _, raw := range []string{
		chunk(`{"reasoning_content":"think"}`, ""),
		chunk(`{"content":"answer"}`, ""),
		`{"id":"chatcmpl-FAKE","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
	} {
		var chunkObj ChatCompletionChunk
		require.NoError(t, json.Unmarshal([]byte(raw), &chunkObj))
		require.NoError(t, translator.OnChunk(ctx, chunkObj))
	}
	require.NoError(t, translator.OnStreamEnd(ctx))

	var types []string
	for _, event := range sink.events {
		types = append(types, event.Type)
	}
	assert.Equal(t, []string{
		"response.created",
		"response.output_item.added", // reasoning added
		"response.reasoning_text.delta",
		"response.output_item.done",  // reasoning closed
		"response.output_item.added", // message added
		"response.output_text.delta",
		"response.output_item.done", // message closed
		"response.completed",
	}, types)
}

func TestStreamTranslatorLengthBecomesIncomplete(t *testing.T) {
	events := runChunks(t,
		chunk(`{"content":"cut of"}`, ""),
		`{"id":"chatcmpl-FAKE","choices":[{"index":0,"delta":{},"finish_reason":"length","usage":{"prompt_tokens":10,"completion_tokens":8,"total_tokens":18}}]}`,
	)

	last := events[len(events)-1]
	assert.Equal(t, "response.incomplete", last["type"])
	assert.Equal(t, map[string]any{
		"id":                 "ID",
		"incomplete_details": map[string]any{"reason": "max_output_tokens"},
	}, last["response"])
}

func TestStreamTranslatorErrorFrameBecomesFailed(t *testing.T) {
	events := runChunks(t,
		chunk(`{"content":"partial"}`, ""),
		`{"error":{"code":"server_error","message":"upstream boom"}}`,
	)

	last := events[len(events)-1]
	assert.Equal(t, "response.failed", last["type"])
	assert.Equal(t, map[string]any{
		"id":    "ID",
		"error": map[string]any{"code": "server_error", "message": "upstream boom"},
	}, last["response"])
}

// The upstream closing without a terminal chunk (no finish_reason)
// must surface as response.failed, not silence.
func TestStreamTranslatorEarlyEOFBecomesFailed(t *testing.T) {
	events := runChunks(t,
		chunk(`{"content":"partial"}`, ""),
	)

	last := events[len(events)-1]
	assert.Equal(t, "response.failed", last["type"])
	assert.Contains(t, last["response"].(map[string]any)["error"], "message")
}

// End-to-end through the scanner: recorded SSE text -> frames -> chunks
// -> events, mirroring the handler loop.
func TestStreamTranslatorPipelineThroughScanner(t *testing.T) {
	ctx := context.Background()
	stream := "data: " + chunk(`{"reasoning_content":"hi"}`, "") + "\n\n" +
		"data: " + chunk(`{"content":"there"}`, "") + "\n\n" +
		"data: " + `{"id":"chatcmpl-FAKE","choices":[{"index":0,"delta":{},"finish_reason":"stop","usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}]}` + "\n\n" +
		"data: [DONE]\n\n"

	sink := &recordingSink{}
	translator := NewStreamTranslator(sink, NewToolNameUnflattener())
	require.NoError(t, translator.Start(ctx))
	scanner := NewChatSSEScanner(strings.NewReader(stream))
	for scanner.Next() {
		if scanner.Data() == DoneSentinel {
			break
		}
		var chunkObj ChatCompletionChunk
		require.NoError(t, json.Unmarshal([]byte(scanner.Data()), &chunkObj))
		require.NoError(t, translator.OnChunk(ctx, chunkObj))
	}
	require.NoError(t, scanner.Err())
	require.NoError(t, translator.OnStreamEnd(ctx))

	var types []string
	for _, event := range sink.events {
		types = append(types, event.Type)
	}
	assert.Equal(t, "response.completed", types[len(types)-1])
	assert.Contains(t, types, "response.reasoning_text.delta")
	assert.Contains(t, types, "response.output_text.delta")
}

// reasoning -> tool_call -> reasoning: the second reasoning item must
// carry only its own text, not the first block's too (the builder is
// reset when an item closes, not when it opens).
func TestStreamTranslatorReasoningToolCallReasoningDisjointText(t *testing.T) {
	events := runChunks(t,
		chunk(`{"reasoning_content":"first"}`, ""),
		chunk(`{"tool_calls":[{"index":0,"id":"tool_FAKE1","type":"function","function":{"name":"exec_command","arguments":"{}"}}]}`, ""),
		chunk(`{"reasoning_content":"second"}`, ""),
		`{"id":"chatcmpl-FAKE","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
	)

	assert.Equal(t, []map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "ID"}},
		{"type": "response.output_item.added", "output_index": float64(0),
			"item": map[string]any{"id": "ID", "type": "reasoning", "summary": []any{}}},
		{"type": "response.reasoning_text.delta", "delta": "first", "output_index": float64(0), "content_index": float64(0)},
		{"type": "response.output_item.done", "output_index": float64(0),
			"item": map[string]any{"id": "ID", "type": "reasoning", "summary": []any{},
				"content": []any{map[string]any{"type": "reasoning_text", "text": "first"}}}},
		{"type": "response.output_item.added", "output_index": float64(1),
			"item": map[string]any{"id": "ID", "type": "reasoning", "summary": []any{}}},
		{"type": "response.reasoning_text.delta", "delta": "second", "output_index": float64(1), "content_index": float64(0)},
		{"type": "response.output_item.done", "output_index": float64(1),
			"item": map[string]any{"id": "ID", "type": "reasoning", "summary": []any{},
				"content": []any{map[string]any{"type": "reasoning_text", "text": "second"}}}},
		{"type": "response.output_item.done", "output_index": float64(2),
			"item": map[string]any{"id": "ID", "type": "function_call",
				"name": "exec_command", "arguments": "{}", "call_id": "tool_FAKE1"}},
		{"type": "response.completed", "response": map[string]any{"id": "ID"}},
	}, events)
}

// content -> tool_call -> content: the tool-call branch closes the open
// message item too, so the second message done carries only its own
// text.
func TestStreamTranslatorContentToolCallContentDisjointText(t *testing.T) {
	events := runChunks(t,
		chunk(`{"content":"alpha"}`, ""),
		chunk(`{"tool_calls":[{"index":0,"id":"tool_FAKE1","type":"function","function":{"name":"exec_command","arguments":"{}"}}]}`, ""),
		chunk(`{"content":"beta"}`, ""),
		`{"id":"chatcmpl-FAKE","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
	)

	assert.Equal(t, []map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "ID"}},
		{"type": "response.output_item.added", "output_index": float64(0),
			"item": map[string]any{"id": "ID", "type": "message", "role": "assistant", "content": []any{}}},
		{"type": "response.output_text.delta", "delta": "alpha", "output_index": float64(0), "content_index": float64(0)},
		{"type": "response.output_item.done", "output_index": float64(0),
			"item": map[string]any{"id": "ID", "type": "message", "role": "assistant",
				"content": []any{map[string]any{"type": "output_text", "text": "alpha"}}}},
		{"type": "response.output_item.added", "output_index": float64(1),
			"item": map[string]any{"id": "ID", "type": "message", "role": "assistant", "content": []any{}}},
		{"type": "response.output_text.delta", "delta": "beta", "output_index": float64(1), "content_index": float64(0)},
		{"type": "response.output_item.done", "output_index": float64(1),
			"item": map[string]any{"id": "ID", "type": "message", "role": "assistant",
				"content": []any{map[string]any{"type": "output_text", "text": "beta"}}}},
		{"type": "response.output_item.done", "output_index": float64(2),
			"item": map[string]any{"id": "ID", "type": "function_call",
				"name": "exec_command", "arguments": "{}", "call_id": "tool_FAKE1"}},
		{"type": "response.completed", "response": map[string]any{"id": "ID"}},
	}, events)
}

// A call whose arguments never accumulate a single byte still emits a
// parseable JSON string: codex requires arguments as a JSON string and
// "" fails that parse model-visibly.
func TestStreamTranslatorEmptyArgumentsBecomeEmptyObject(t *testing.T) {
	events := runChunks(t,
		chunk(`{"tool_calls":[{"index":0,"id":"tool_FAKE1","type":"function","function":{"name":"exec_command","arguments":""}}]}`, ""),
		`{"id":"chatcmpl-FAKE","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
	)

	var functionCallItem map[string]any
	for _, event := range events {
		if event["type"] != "response.output_item.done" {
			continue
		}
		item := event["item"].(map[string]any)
		if item["type"] == "function_call" {
			functionCallItem = item
		}
	}
	require.NotNil(t, functionCallItem)
	assert.Equal(t, "{}", functionCallItem["arguments"])
}

// A second finish chunk after the terminal event must not re-emit
// anything: exactly one terminal event and one function_call done-item.
func TestStreamTranslatorSecondFinishIsIgnored(t *testing.T) {
	events := runChunks(t,
		chunk(`{"tool_calls":[{"index":0,"id":"tool_FAKE1","type":"function","function":{"name":"exec_command","arguments":"{}"}}]}`, ""),
		`{"id":"chatcmpl-FAKE","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"id":"chatcmpl-FAKE","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
	)

	terminalCount := 0
	functionCallDoneCount := 0
	for _, event := range events {
		switch event["type"] {
		case "response.completed", "response.incomplete", "response.failed":
			terminalCount++
		case "response.output_item.done":
			if event["item"].(map[string]any)["type"] == "function_call" {
				functionCallDoneCount++
			}
		}
	}
	assert.Equal(t, 1, terminalCount)
	assert.Equal(t, 1, functionCallDoneCount)
}

// The upstream error code passes through to response.failed so codex
// can map its specific cases (rate_limit_exceeded,
// context_length_exceeded, insufficient_quota, ...).
func TestStreamTranslatorFailPassesUpstreamCode(t *testing.T) {
	events := runChunks(t,
		`{"error":{"code":"rate_limit_exceeded","message":"slow down"}}`,
	)

	last := events[len(events)-1]
	assert.Equal(t, "response.failed", last["type"])
	assert.Equal(t, map[string]any{
		"id":    "ID",
		"error": map[string]any{"code": "rate_limit_exceeded", "message": "slow down"},
	}, last["response"])
}

// An error frame without a code defaults to server_error.
func TestStreamTranslatorFailDefaultsEmptyCode(t *testing.T) {
	events := runChunks(t,
		`{"error":{"code":"","message":"mystery"}}`,
	)

	last := events[len(events)-1]
	assert.Equal(t, "response.failed", last["type"])
	assert.Equal(t, map[string]any{
		"id":    "ID",
		"error": map[string]any{"code": "server_error", "message": "mystery"},
	}, last["response"])
}
