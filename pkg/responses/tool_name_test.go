package responses

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFlattenToolName(t *testing.T) {
	for _, tc := range []struct {
		name          string
		namespace     string
		toolName      string
		wantFlattened string
		wantWarnings  int
	}{
		{name: "plain function", namespace: "", toolName: "exec_command", wantFlattened: "exec_command", wantWarnings: 0},
		{name: "namespace flattened with dash", namespace: "mcp__context7", toolName: "query_docs", wantFlattened: "mcp__context7-query_docs", wantWarnings: 0},
		{name: "dash in namespace is harmless for declared tools", namespace: "my-ns", toolName: "tool", wantFlattened: "my-ns-tool", wantWarnings: 0},
		{name: "over 64 chars warns", namespace: "mcp__codex_apps__sites", toolName: "_a_very_long_tool_name_that_pushes_the_flattened_form_beyond_the_limit", wantFlattened: "mcp__codex_apps__sites-_a_very_long_tool_name_that_pushes_the_flattened_form_beyond_the_limit", wantWarnings: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flattened, warnings := flattenToolName(tc.namespace, tc.toolName)
			assert.Equal(t, tc.wantFlattened, flattened)
			assert.Len(t, warnings, tc.wantWarnings)
		})
	}
}

func TestUnflattenToolName(t *testing.T) {
	for _, tc := range []struct {
		name          string
		flattened     string
		wantNamespace string
		wantName      string
	}{
		{name: "no dash stays plain", flattened: "exec_command", wantNamespace: "", wantName: "exec_command"},
		{name: "first dash splits", flattened: "mcp__context7-query_docs", wantNamespace: "mcp__context7", wantName: "query_docs"},
		{name: "name may contain dashes", flattened: "ns-my-tool", wantNamespace: "ns", wantName: "my-tool"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			namespace, name := unflattenToolName(tc.flattened)
			assert.Equal(t, tc.wantNamespace, namespace)
			assert.Equal(t, tc.wantName, name)
		})
	}
}

// Flatten and unflatten must round-trip whenever the namespace has no
// dash (a dash in the namespace is warn-logged at flatten time).
func TestToolNameRoundTrip(t *testing.T) {
	for _, tc := range []struct{ namespace, name string }{
		{namespace: "", name: "exec_command"},
		{namespace: "mcp__context7", name: "query_docs"},
		{namespace: "multi_agent_v1", name: "spawn_agent"},
		{namespace: "mcp__codex_apps__sites", name: "_get_site"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flattened, warnings := flattenToolName(tc.namespace, tc.name)
			assert.Empty(t, warnings)
			namespace, name := unflattenToolName(flattened)
			assert.Equal(t, tc.namespace, namespace)
			assert.Equal(t, tc.name, name)
		})
	}
}

// A bare (namespace-less) name over the upstream limit also warns:
// the length check must not hide behind the namespaced early return.
func TestFlattenToolNameBareNameOverLimitWarns(t *testing.T) {
	longName := strings.Repeat("a", maxToolNameLength+1)
	flattened, warnings := flattenToolName("", longName)
	assert.Equal(t, longName, flattened)
	assert.Len(t, warnings, 1)
}
