package responses

import "encoding/json"

const (
	// Content-part type tags shared by the request translator and the
	// item lifecycle; the two sides must agree on the wire values.
	contentPartTypeReasoningText = "reasoning_text"
	contentPartTypeOutputText    = "output_text"
	contentPartTypeInputText     = "input_text"
)

// ResponseItem is a polymorphic input item of a Responses request:
// message, function_call, function_call_output or reasoning (skipped).
// The flat shape mirrors the wire; Type discriminates.
type ResponseItem struct {
	Type string `json:"type"`
	// Message fields.
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
	// function_call fields.
	ID        string `json:"id"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Arguments string `json:"arguments"`
	CallID    string `json:"call_id"`
	// function_call_output field: a plain string or an array of content
	// items.
	Output json.RawMessage `json:"output"`
}

// ContentPart is one part of a message item's content array.
type ContentPart struct {
	Type string `json:"type"` // input_text, output_text, input_image, ...
	Text string `json:"text"`
}

// ReasoningOutputItem is the response.output_item.* payload for a
// reasoning item. Summary must serialize as [] even when empty: codex's
// ResponseItem parser requires the field.
type ReasoningOutputItem struct {
	ID      string                 `json:"id,omitempty"`
	Type    string                 `json:"type"`
	Summary []ReasoningSummaryPart `json:"summary"`
	Content []ReasoningContentPart `json:"content,omitempty"`
}

// ReasoningSummaryPart is a summary part of a reasoning item; the shim
// never emits summaries, only the empty array.
type ReasoningSummaryPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// ReasoningContentPart carries assembled reasoning text.
type ReasoningContentPart struct {
	Type string `json:"type"` // "reasoning_text"
	Text string `json:"text"`
}

// MessageOutputItem is the response.output_item.* payload for an
// assistant message item.
type MessageOutputItem struct {
	ID      string               `json:"id,omitempty"`
	Type    string               `json:"type"` // "message"
	Role    string               `json:"role"`
	Content []MessageContentPart `json:"content"`
}

// MessageContentPart carries output text.
type MessageContentPart struct {
	Type string `json:"type"` // "output_text"
	Text string `json:"text"`
}

// FunctionCallOutputItem is the response.output_item.done payload for
// an assembled function call. Namespace comes from map-first resolution
// of the flattened upstream name (exact for every declared pair); the
// first-dash split is only a fallback for undeclared names, so the
// field is emitted only when a namespace resolved.
type FunctionCallOutputItem struct {
	ID        string `json:"id,omitempty"`
	Type      string `json:"type"` // "function_call"
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
	Arguments string `json:"arguments"`
	CallID    string `json:"call_id"`
}
