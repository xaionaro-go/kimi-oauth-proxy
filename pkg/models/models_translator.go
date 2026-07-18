package models

import (
	"fmt"
	"slices"
)

// effortDescriptions are the synthesized one-line descriptions for the
// reasoning-effort presets; unknown efforts get a generic line.
var effortDescriptions = map[string]string{
	"low":  "Light reasoning for faster responses",
	"high": "Deep reasoning for harder problems",
	"max":  "Maximum reasoning depth",
}

// TranslateModels maps the upstream catalog to codex ModelInfo entries.
// Fallback constants are codex's own fallback metadata verbatim;
// per-model overrides come from the upstream entry. Any invalid entry
// (empty id, non-positive context_length) fails the whole translation:
// the caller relays the upstream response verbatim instead of emitting
// a partially fabricated catalog.
func TranslateModels(upstream UpstreamModelsResponse) (CodexModelsResponse, error) {
	models := make([]CodexModelInfo, 0, len(upstream.Data))
	for index, entry := range upstream.Data {
		model, err := translateModel(entry, index)
		if err != nil {
			return CodexModelsResponse{}, err
		}
		models = append(models, model)
	}
	return CodexModelsResponse{Models: models}, nil
}

func translateModel(
	entry UpstreamModel,
	priority int,
) (CodexModelInfo, error) {
	if entry.ID == "" {
		return CodexModelInfo{}, fmt.Errorf("upstream model entry %d has an empty id", priority)
	}
	if entry.ContextLength <= 0 {
		return CodexModelInfo{}, fmt.Errorf("upstream model %q has a non-positive context_length %d", entry.ID, entry.ContextLength)
	}
	displayName := entry.DisplayName
	if displayName == "" {
		displayName = entry.ID
	}

	model := CodexModelInfo{
		Slug:             entry.ID,
		DisplayName:      displayName,
		Priority:         priority,
		ContextWindow:    entry.ContextLength,
		MaxContextWindow: entry.ContextLength,
		BaseInstructions: baseInstructions,

		// Fallback constants verbatim from codex's model_info_from_slug.
		ShellType:                     "default",
		Visibility:                    "none",
		SupportedInAPI:                true,
		TruncationPolicy:              CodexTruncationPolicy{Mode: "bytes", Limit: 10000},
		SupportsParallelToolCalls:     false,
		EffectiveContextWindowPercent: 95,
		ExperimentalSupportedTools:    []string{},
		SupportedReasoningLevels:      []CodexReasoningPreset{},

		// Kept false deliberately: reasoning summaries stay off the wire
		// and the upstream applies its own default effort (today's
		// behavior). Do not "fix" this without re-checking what codex
		// does with a true value.
		SupportsReasoningSummaries: false,
		SupportVerbosity:           false,
	}

	if entry.ThinkEfforts != nil && entry.ThinkEfforts.Support {
		for _, effort := range entry.ThinkEfforts.ValidEfforts {
			if effort == "" {
				return CodexModelInfo{}, fmt.Errorf("upstream model %q has an empty effort string in valid_efforts", entry.ID)
			}
			description, ok := effortDescriptions[effort]
			if !ok {
				description = fmt.Sprintf("Reasoning effort %s", effort)
			}
			model.SupportedReasoningLevels = append(model.SupportedReasoningLevels,
				CodexReasoningPreset{Effort: effort, Description: description})
		}
		// The default is meaningful only as a member of valid_efforts;
		// anything else is omitted, never fabricated.
		defaultEffort := entry.ThinkEfforts.DefaultEffort
		if defaultEffort != "" && slices.Contains(entry.ThinkEfforts.ValidEfforts, defaultEffort) {
			model.DefaultReasoningLevel = defaultEffort
		}
	}
	return model, nil
}
