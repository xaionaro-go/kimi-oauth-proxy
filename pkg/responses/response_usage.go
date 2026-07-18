package responses

// ResponseUsage is the Responses-API-shaped token accounting.
type ResponseUsage struct {
	InputTokens         int                         `json:"input_tokens"`
	InputTokensDetails  ResponseInputTokensDetails  `json:"input_tokens_details"`
	OutputTokens        int                         `json:"output_tokens"`
	OutputTokensDetails ResponseOutputTokensDetails `json:"output_tokens_details"`
	TotalTokens         int                         `json:"total_tokens"`
}

// ResponseInputTokensDetails carries cached-token accounting.
type ResponseInputTokensDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

// ResponseOutputTokensDetails carries reasoning-token accounting.
type ResponseOutputTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens"`
}
