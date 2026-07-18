package responses

import "encoding/json"

// ChatRequest is the outbound chat completions request body sent to the
// upstream. stream_options is never sent (the upstream stream carries
// usage inside the final choice without it).
type ChatRequest struct {
	Model             string        `json:"model"`
	Messages          []ChatMessage `json:"messages"`
	Tools             []ChatTool    `json:"tools,omitempty"`
	ToolChoice        any           `json:"tool_choice,omitempty"`
	ParallelToolCalls *bool         `json:"parallel_tool_calls,omitempty"`
	ReasoningEffort   string        `json:"reasoning_effort,omitempty"`
	Stream            bool          `json:"stream"`
}

// ChatMessage is one chat completions message. Content is a plain
// string for system-from-instructions, assistant and tool messages, and
// a []ChatContentPart for system-from-developer and user messages.
type ChatMessage struct {
	Role       string         `json:"role"`
	Content    any            `json:"content"`
	ToolCalls  []ChatToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
}

// ChatContentPart is one text part of a structured message content.
type ChatContentPart struct {
	Type string `json:"type"` // "text"
	Text string `json:"text"`
}

// ChatTool is a function tool in chat completions shape.
type ChatTool struct {
	Type     string           `json:"type"` // "function"
	Function ChatToolFunction `json:"function"`
}

// ChatToolFunction describes one callable function.
type ChatToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	Strict      *bool           `json:"strict,omitempty"`
}

// ChatToolCall is one function call requested by the assistant.
type ChatToolCall struct {
	ID       string               `json:"id"`
	Type     string               `json:"type"` // "function"
	Function ChatToolCallFunction `json:"function"`
}

// ChatToolCallFunction carries the call target and the JSON-encoded
// arguments string.
type ChatToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}
