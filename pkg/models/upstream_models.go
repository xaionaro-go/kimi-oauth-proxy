package models

// UpstreamModelsResponse is the Kimi Code /v1/models wire shape
// ({"data": [...]}).
type UpstreamModelsResponse struct {
	Data []UpstreamModel `json:"data"`
}

// UpstreamModel is one catalog entry upstream. Only the fields the
// translation consumes are modeled.
type UpstreamModel struct {
	ID            string                `json:"id"`
	DisplayName   string                `json:"display_name"`
	ContextLength int64                 `json:"context_length"`
	ThinkEfforts  *UpstreamThinkEfforts `json:"think_efforts"`
}

// UpstreamThinkEfforts describes the reasoning-effort support of a
// model; absent entirely on models without effort control. A missing
// "support" key decodes false and yields the same codex-safe output
// (empty levels, no default) as an explicit false — deliberate, and
// distinct from the fail-loud empty-effort-string rule, which rejects
// malformed declared support.
type UpstreamThinkEfforts struct {
	Support       bool     `json:"support"`
	ValidEfforts  []string `json:"valid_efforts"`
	DefaultEffort string   `json:"default_effort"`
}
