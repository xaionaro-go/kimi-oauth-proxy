package responses

import (
	"context"
	"fmt"
	"strings"
)

// outputItemKind identifies the text-bearing lifecycle item kinds. It
// covers reasoning and message items only: function_call items are
// assembled from fragments outside the item lifecycle.
type outputItemKind int

const (
	outputItemNone outputItemKind = iota
	outputItemReasoning
	outputItemMessage
)

// itemLifecycle owns the one-at-a-time text-bearing output item (a
// reasoning or message item): its kind, output index, item id and the
// assembled text builder. At most one item is open at any delta; a kind
// switch closes the previous item first. It also owns the output-index
// counter, so tool-call done-items allocate through it too.
//
// The builder is reset ONLY on close: an item that re-opens after a
// tool call starts from an empty builder, so its done-item carries only
// its own text.
type itemLifecycle struct {
	sink EventSink

	nextOutputIndex int

	kind   outputItemKind
	index  int
	itemID string
	text   strings.Builder
}

// ensureItem returns the output index of the open item of the given
// kind, opening it first if necessary (closing any other open item
// before). An unknown kind is a caller bug and returns a real error,
// never a fabricated success.
func (l *itemLifecycle) ensureItem(
	ctx context.Context,
	kind outputItemKind,
) (int, error) {
	if kind != outputItemNone && l.kind == kind {
		return l.index, nil
	}

	// Validate and build in locals first: an unknown kind errors out
	// before any state (or the open item) is touched.
	var item any
	var itemID string
	switch kind {
	case outputItemReasoning:
		itemID = itemIDPrefixReasoning + newRandomHex()
		item = ReasoningOutputItem{ID: itemID, Type: itemTypeReasoning, Summary: []ReasoningSummaryPart{}}
	case outputItemMessage:
		itemID = itemIDPrefixMessage + newRandomHex()
		item = MessageOutputItem{ID: itemID, Type: itemTypeMessage, Role: roleAssistant, Content: []MessageContentPart{}}
	default:
		return 0, fmt.Errorf("cannot ensure output item of unknown kind %d", kind)
	}

	if err := l.closeItem(ctx); err != nil {
		return 0, err
	}

	l.kind = kind
	l.index = l.allocateOutputIndex()
	l.itemID = itemID
	return l.index, l.sink.Emit(ResponsesStreamEvent{
		Type:        eventResponseOutputItemAdded,
		Item:        item,
		OutputIndex: intPtr(l.index),
	})
}

// appendText adds delta text to the open item's builder. All builder
// access lives inside the type, so the reset-only-on-close invariant is
// self-enforcing.
func (l *itemLifecycle) appendText(s string) {
	l.text.WriteString(s)
}

// closeItem seals the open item with its assembled text and resets the
// builder; a no-op when nothing is open.
func (l *itemLifecycle) closeItem(ctx context.Context) error {
	if l.kind == outputItemNone {
		return nil
	}

	var item any
	switch l.kind {
	case outputItemReasoning:
		item = ReasoningOutputItem{
			ID:      l.itemID,
			Type:    itemTypeReasoning,
			Summary: []ReasoningSummaryPart{},
			Content: []ReasoningContentPart{{Type: contentPartTypeReasoningText, Text: l.text.String()}},
		}
	case outputItemMessage:
		item = MessageOutputItem{
			ID:      l.itemID,
			Type:    itemTypeMessage,
			Role:    roleAssistant,
			Content: []MessageContentPart{{Type: contentPartTypeOutputText, Text: l.text.String()}},
		}
	}
	err := l.sink.Emit(ResponsesStreamEvent{
		Type:        eventResponseOutputItemDone,
		Item:        item,
		OutputIndex: intPtr(l.index),
	})
	if err != nil {
		return err
	}

	l.text.Reset()
	l.kind = outputItemNone
	return nil
}

// allocateOutputIndex hands out the next output index; tool-call
// done-items allocate through the same counter as lifecycle items.
func (l *itemLifecycle) allocateOutputIndex() int {
	index := l.nextOutputIndex
	l.nextOutputIndex++
	return index
}
