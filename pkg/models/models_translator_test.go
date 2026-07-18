package models

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The real upstream /v1/models body, fetched 2026-07-18.
const upstreamFixture = `{
  "data": [
    {"id": "kimi-for-coding", "created": 1761264000, "created_at": "2025-10-24T00:00:00Z", "object": "model", "display_name": "K2.7 Coding", "type": "model", "context_length": 262144, "supports_reasoning": true, "supports_image_in": true, "supports_video_in": true, "supports_thinking_type": "only"},
    {"id": "kimi-for-coding-highspeed", "created": 1761264000, "created_at": "2025-10-24T00:00:00Z", "object": "model", "display_name": "K2.7 Coding Highspeed", "type": "model", "context_length": 262144, "supports_reasoning": true, "supports_image_in": true, "supports_video_in": true, "supports_thinking_type": "only"},
    {"id": "k3", "created": 1761264000, "created_at": "2025-10-24T00:00:00Z", "object": "model", "display_name": "K3", "type": "model", "context_length": 1048576, "supports_reasoning": true, "supports_image_in": true, "supports_video_in": true, "supports_thinking_type": "only", "think_efforts": {"support": true, "valid_efforts": ["low", "high", "max"], "default_effort": "max"}}
  ]
}`

func mustTranslateFixture(t *testing.T) CodexModelsResponse {
	t.Helper()
	var upstream UpstreamModelsResponse
	require.NoError(t, json.Unmarshal([]byte(upstreamFixture), &upstream))
	translated, err := TranslateModels(upstream)
	require.NoError(t, err)
	return translated
}

func TestTranslateModelsGolden(t *testing.T) {
	translated := mustTranslateFixture(t)
	require.Len(t, translated.Models, 3)

	// Priority is the upstream order index.
	assert.Equal(t, "kimi-for-coding", translated.Models[0].Slug)
	assert.Equal(t, 0, translated.Models[0].Priority)
	assert.Equal(t, "kimi-for-coding-highspeed", translated.Models[1].Slug)
	assert.Equal(t, 1, translated.Models[1].Priority)
	assert.Equal(t, "k3", translated.Models[2].Slug)
	assert.Equal(t, 2, translated.Models[2].Priority)

	k3 := translated.Models[2]
	assert.Equal(t, "K3", k3.DisplayName)
	assert.Equal(t, int64(1048576), k3.ContextWindow)
	assert.Equal(t, int64(1048576), k3.MaxContextWindow)
	require.Len(t, k3.SupportedReasoningLevels, 3)
	assert.Equal(t, "low", k3.SupportedReasoningLevels[0].Effort)
	assert.NotEmpty(t, k3.SupportedReasoningLevels[0].Description)
	assert.Equal(t, "high", k3.SupportedReasoningLevels[1].Effort)
	assert.Equal(t, "max", k3.SupportedReasoningLevels[2].Effort)
	assert.Equal(t, "max", k3.DefaultReasoningLevel)

	for _, model := range translated.Models[:2] {
		assert.Equal(t, int64(262144), model.ContextWindow)
		assert.Equal(t, int64(262144), model.MaxContextWindow)
		assert.Empty(t, model.SupportedReasoningLevels)
		assert.Empty(t, model.DefaultReasoningLevel)
	}

	// Fallback constants verbatim, per codex's own fallback metadata.
	for _, model := range translated.Models {
		assert.Equal(t, "default", model.ShellType)
		assert.Equal(t, "none", model.Visibility)
		assert.True(t, model.SupportedInAPI)
		assert.Equal(t, CodexTruncationPolicy{Mode: "bytes", Limit: 10000}, model.TruncationPolicy)
		assert.False(t, model.SupportsParallelToolCalls)
		// Kept false deliberately: reasoning stays off the wire and the
		// upstream applies its own default (today's behavior).
		assert.False(t, model.SupportsReasoningSummaries)
		assert.False(t, model.SupportVerbosity)
		assert.Equal(t, int64(95), model.EffectiveContextWindowPercent)
		assert.Empty(t, model.ExperimentalSupportedTools)
		assert.Len(t, model.BaseInstructions, 20903)
	}
}

// The 13 required ModelInfo fields (codex deserializes without defaults
// for these) must always be present on the wire.
func TestTranslateModelsRequiredFieldsPresent(t *testing.T) {
	translated := mustTranslateFixture(t)
	required := []string{
		"slug", "display_name", "supported_reasoning_levels", "shell_type",
		"visibility", "supported_in_api", "priority", "base_instructions",
		"supports_reasoning_summaries", "support_verbosity",
		"truncation_policy", "supports_parallel_tool_calls",
		"experimental_supported_tools",
	}
	for _, model := range translated.Models {
		raw, err := json.Marshal(model)
		require.NoError(t, err)
		var wire map[string]any
		require.NoError(t, json.Unmarshal(raw, &wire))
		for _, field := range required {
			assert.Contains(t, wire, field, "model %s missing %s", model.Slug, field)
		}
		// Empty-but-present collections must not serialize as null.
		assert.NotNil(t, wire["supported_reasoning_levels"])
		assert.NotNil(t, wire["experimental_supported_tools"])
	}
}

func TestTranslateModelsRejectsInvalidEntries(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "empty id", body: `{"data":[{"id":"","context_length":262144}]}`},
		{name: "zero context_length", body: `{"data":[{"id":"k3","context_length":0}]}`},
		{name: "missing context_length", body: `{"data":[{"id":"k3"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var upstream UpstreamModelsResponse
			require.NoError(t, json.Unmarshal([]byte(tc.body), &upstream))
			_, err := TranslateModels(upstream)
			require.Error(t, err)
		})
	}
}

// An empty display_name falls back to the id.
func TestTranslateModelsDisplayNameFallsBackToID(t *testing.T) {
	var upstream UpstreamModelsResponse
	require.NoError(t, json.Unmarshal([]byte(
		`{"data":[{"id":"k3","context_length":1048576}]}`), &upstream))
	translated, err := TranslateModels(upstream)
	require.NoError(t, err)
	require.Len(t, translated.Models, 1)
	assert.Equal(t, "k3", translated.Models[0].DisplayName)
}

// The embedded base instructions must be byte-identical to codex
// 0.144.5's compiled-in prompt (recorded: 20903 bytes, sha256 below).
func TestBaseInstructionsByteEquality(t *testing.T) {
	assert.Len(t, baseInstructions, 20903)
	sum := sha256.Sum256([]byte(baseInstructions))
	assert.Equal(t, "ac8ae107a0d72fe3476b430afb161ea4e67da2e446d778aefc44828160559807",
		hex.EncodeToString(sum[:]))
}

// think_efforts.support:false means no effort control: empty levels and
// no default, even when efforts are listed.
func TestTranslateModelsSupportFalseHasNoLevels(t *testing.T) {
	var upstream UpstreamModelsResponse
	require.NoError(t, json.Unmarshal([]byte(
		`{"data":[{"id":"k3","context_length":1048576,"think_efforts":{"support":false,"valid_efforts":["low"],"default_effort":"low"}}]}`), &upstream))
	translated, err := TranslateModels(upstream)
	require.NoError(t, err)
	assert.Empty(t, translated.Models[0].SupportedReasoningLevels)
	assert.Empty(t, translated.Models[0].DefaultReasoningLevel)
}

// A default_effort that is empty or not a member of valid_efforts is
// omitted, never fabricated.
func TestTranslateModelsInvalidDefaultEffortOmitted(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "empty default", body: `{"data":[{"id":"k3","context_length":1048576,"think_efforts":{"support":true,"valid_efforts":["low"],"default_effort":""}}]}`},
		{name: "default not in valid list", body: `{"data":[{"id":"k3","context_length":1048576,"think_efforts":{"support":true,"valid_efforts":["low"],"default_effort":"max"}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var upstream UpstreamModelsResponse
			require.NoError(t, json.Unmarshal([]byte(tc.body), &upstream))
			translated, err := TranslateModels(upstream)
			require.NoError(t, err)
			require.Len(t, translated.Models[0].SupportedReasoningLevels, 1)
			assert.Empty(t, translated.Models[0].DefaultReasoningLevel)
		})
	}
}

// An empty effort string in valid_efforts is invalid: the whole entry
// fails (the handler relays verbatim, never a partial catalog).
func TestTranslateModelsRejectsEmptyEffortString(t *testing.T) {
	var upstream UpstreamModelsResponse
	require.NoError(t, json.Unmarshal([]byte(
		`{"data":[{"id":"k3","context_length":1048576,"think_efforts":{"support":true,"valid_efforts":["low",""],"default_effort":"low"}}]}`), &upstream))
	_, err := TranslateModels(upstream)
	require.Error(t, err)
}
