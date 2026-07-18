package responses

// ChatCompletionChunk is one upstream chat.completion.chunk frame. In
// stream mode the usage object arrives NESTED IN THE FINAL CHOICE (not
// top-level), and an upstream mid-stream failure arrives as an "error"
// frame instead of a chunk.
type ChatCompletionChunk struct {
	ID      string            `json:"id"`
	Choices []ChatChunkChoice `json:"choices"`
	Error   *ChatStreamError  `json:"error"`
}

// ChatStreamError is an upstream error frame payload.
type ChatStreamError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ChatChunkChoice is one choice of a chunk; stream responses carry
// exactly one.
type ChatChunkChoice struct {
	Index        int            `json:"index"`
	Delta        ChatChunkDelta `json:"delta"`
	FinishReason string         `json:"finish_reason"`
	Usage        *ChatUsage     `json:"usage"`
}

// ChatChunkDelta carries the incremental content of a chunk.
type ChatChunkDelta struct {
	Role             string              `json:"role"`
	Content          string              `json:"content"`
	ReasoningContent string              `json:"reasoning_content"`
	ToolCalls        []ChatChunkToolCall `json:"tool_calls"`
}

// ChatChunkToolCall is one tool-call fragment: the first fragment for
// an index carries id/type/name, later ones only argument text.
type ChatChunkToolCall struct {
	Index    int                  `json:"index"`
	ID       string               `json:"id"`
	Type     string               `json:"type"`
	Function ChatToolCallFunction `json:"function"`
}

// ChatUsage is the token accounting of the final chunk.
type ChatUsage struct {
	PromptTokens            int                              `json:"prompt_tokens"`
	CompletionTokens        int                              `json:"completion_tokens"`
	TotalTokens             int                              `json:"total_tokens"`
	CompletionTokensDetails ChatUsageCompletionTokensDetails `json:"completion_tokens_details"`
	PromptTokensDetails     ChatUsagePromptTokensDetails     `json:"prompt_tokens_details"`
}

// ChatUsageCompletionTokensDetails breaks down completion tokens.
type ChatUsageCompletionTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens"`
}

// ChatUsagePromptTokensDetails breaks down prompt tokens.
type ChatUsagePromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens"`
}
