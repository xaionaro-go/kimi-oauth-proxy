package responses

import "encoding/json"

// ResponsesRequest is the inbound OpenAI Responses API request body as
// sent by codex-cli. Fields codex sends but the upstream chat
// completions endpoint must not see (store, include, prompt_cache_key,
// client_metadata, text) are deliberately absent: unknown fields are
// dropped by policy.
type ResponsesRequest struct {
	Model             string          `json:"model"`
	Instructions      string          `json:"instructions"`
	Input             []ResponseItem  `json:"input"`
	Tools             []Tool          `json:"tools"`
	ToolChoice        json.RawMessage `json:"tool_choice"`
	ParallelToolCalls *bool           `json:"parallel_tool_calls"`
	Reasoning         *Reasoning      `json:"reasoning"`
	Stream            bool            `json:"stream"`
}

// Reasoning is the codex reasoning preference object; only the effort
// level is translatable (to reasoning_effort).
type Reasoning struct {
	Effort string `json:"effort"`
}

// Tool is a polymorphic tool entry: a top-level function, a namespace
// containing functions, or web_search (dropped: the upstream chat
// endpoint has no equivalent).
type Tool struct {
	Type string `json:"type"`
	// Function fields (also the namespace name).
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	Strict      *bool           `json:"strict"`
	// Namespace children.
	Tools []Tool `json:"tools"`
}
