package responses

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestToolNameUnflattenerResolveHitReturnsDeclaredPair(t *testing.T) {
	unflattener := NewToolNameUnflattener()
	flattened, warnings := unflattener.Add("mcp__context7", "query_docs")
	assert.Empty(t, warnings)
	assert.Equal(t, "mcp__context7-query_docs", flattened)

	assert.Equal(t,
		NamespacedName{Namespace: "mcp__context7", Name: "query_docs"},
		unflattener.Resolve("mcp__context7-query_docs"))
}

// A registered name resolves to the DECLARED pair even when the
// namespace contains a dash (the map hit beats the first-dash
// mis-parse), so a dash is no longer warning-worthy.
func TestToolNameUnflattenerDashInNamespaceResolvesExactly(t *testing.T) {
	unflattener := NewToolNameUnflattener()
	flattened, warnings := unflattener.Add("my-ns", "tool")
	assert.Empty(t, warnings)

	assert.Equal(t,
		NamespacedName{Namespace: "my-ns", Name: "tool"},
		unflattener.Resolve(flattened))
}

// An undeclared (e.g. hallucinated) name falls back to the first-dash
// split; codex may then report an unknown tool (the exact dispatch
// branch for that is not source-verified).
func TestToolNameUnflattenerResolveMissFallsBackToFirstDash(t *testing.T) {
	unflattener := NewToolNameUnflattener()

	assert.Equal(t,
		NamespacedName{Namespace: "ghost", Name: "tool-x"},
		unflattener.Resolve("ghost-tool-x"))
	assert.Equal(t,
		NamespacedName{Namespace: "", Name: "exec_command"},
		unflattener.Resolve("exec_command"))
}

// Both call sites register through the same map: a namespace declared
// in tools[] and a history function_call item produce identical wire
// names, and both resolve back exactly.
func TestToolNameUnflattenerSharedByToolsAndHistory(t *testing.T) {
	unflattener := NewToolNameUnflattener()
	fromTools, _ := unflattener.Add("mcp__context7", "query_docs")
	fromHistory, _ := unflattener.Add("mcp__context7", "query_docs")
	assert.Equal(t, fromTools, fromHistory)
	assert.Equal(t,
		NamespacedName{Namespace: "mcp__context7", Name: "query_docs"},
		unflattener.Resolve(fromTools))
}

// A flattening collision (same flattened name claimed by two DIFFERENT
// pairs, e.g. "a-b"+"c" vs "a"+"b-c") warns exactly once per flattened
// name, then last-wins: declarations register after history, so the
// declared pair resolves.
func TestToolNameUnflattenerCollisionWarnsOnceAndLastWins(t *testing.T) {
	unflattener := NewToolNameUnflattener()

	_, warnings := unflattener.Add("a-b", "c")
	assert.Empty(t, warnings)

	// Identical re-Add: never warns.
	_, warnings = unflattener.Add("a-b", "c")
	assert.Empty(t, warnings)

	// A different pair claiming the same flattened name: one warning.
	_, warnings = unflattener.Add("a", "b-c")
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "a-b-c")

	// Re-colliding the same flattened name does not warn again.
	_, warnings = unflattener.Add("a-b", "c")
	assert.Empty(t, warnings)

	// Last registration wins.
	assert.Equal(t,
		NamespacedName{Namespace: "a-b", Name: "c"},
		unflattener.Resolve("a-b-c"))
}
