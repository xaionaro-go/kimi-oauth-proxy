// Package models translates the upstream /v1/models catalog into the
// ModelInfo metadata codex fetches ({"models": [...]}), so codex stops
// running on fallback metadata (context_window None).
package models

// CodexModelsResponse is the codex /models wire shape
// ({"models": [ModelInfo]}).
type CodexModelsResponse struct {
	Models []CodexModelInfo `json:"models"`
}

// CodexModelInfo mirrors codex's ModelInfo with its 13 required fields
// plus the optional fields the shim sets. Fields codex defaults
// (input_modalities, auto_compact_token_limit, ...) are omitted so the
// codex defaults apply.
type CodexModelInfo struct {
	Slug                          string                 `json:"slug"`
	DisplayName                   string                 `json:"display_name"`
	DefaultReasoningLevel         string                 `json:"default_reasoning_level,omitempty"`
	SupportedReasoningLevels      []CodexReasoningPreset `json:"supported_reasoning_levels"`
	ShellType                     string                 `json:"shell_type"`
	Visibility                    string                 `json:"visibility"`
	SupportedInAPI                bool                   `json:"supported_in_api"`
	Priority                      int                    `json:"priority"`
	BaseInstructions              string                 `json:"base_instructions"`
	SupportsReasoningSummaries    bool                   `json:"supports_reasoning_summaries"`
	SupportVerbosity              bool                   `json:"support_verbosity"`
	TruncationPolicy              CodexTruncationPolicy  `json:"truncation_policy"`
	SupportsParallelToolCalls     bool                   `json:"supports_parallel_tool_calls"`
	ContextWindow                 int64                  `json:"context_window"`
	MaxContextWindow              int64                  `json:"max_context_window"`
	EffectiveContextWindowPercent int64                  `json:"effective_context_window_percent"`
	ExperimentalSupportedTools    []string               `json:"experimental_supported_tools"`
}

// CodexReasoningPreset is one supported reasoning effort level.
type CodexReasoningPreset struct {
	Effort      string `json:"effort"`
	Description string `json:"description"`
}

// CodexTruncationPolicy is codex's TruncationPolicyConfig.
type CodexTruncationPolicy struct {
	Mode  string `json:"mode"`
	Limit int64  `json:"limit"`
}
