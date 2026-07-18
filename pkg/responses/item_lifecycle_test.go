package responses

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Ensuring an item of an unknown kind is a real error, not a fabricated
// success.
func TestItemLifecycleEnsureItemRejectsUnknownKind(t *testing.T) {
	sink := &recordingSink{}
	lifecycle := itemLifecycle{sink: sink}

	_, err := lifecycle.ensureItem(context.Background(), outputItemNone)
	require.Error(t, err)
	assert.Empty(t, sink.events)
}

// Deltas appended between ensure and close land in the done-item; a
// re-open starts from an empty builder.
func TestItemLifecycleAppendTextRoundTrip(t *testing.T) {
	ctx := context.Background()
	sink := &recordingSink{}
	lifecycle := itemLifecycle{sink: sink}

	index, err := lifecycle.ensureItem(ctx, outputItemReasoning)
	require.NoError(t, err)
	assert.Equal(t, 0, index)
	lifecycle.appendText("one")
	require.NoError(t, lifecycle.closeItem(ctx))

	index, err = lifecycle.ensureItem(ctx, outputItemReasoning)
	require.NoError(t, err)
	assert.Equal(t, 1, index)
	lifecycle.appendText("two")
	require.NoError(t, lifecycle.closeItem(ctx))

	require.Len(t, sink.events, 4)
	firstDone := sink.events[1].Item.(ReasoningOutputItem)
	assert.Equal(t, "one", firstDone.Content[0].Text)
	secondDone := sink.events[3].Item.(ReasoningOutputItem)
	assert.Equal(t, "two", secondDone.Content[0].Text)
}
