package responses

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/facebookincubator/go-belt/tool/logger"
)

const (
	eventResponseCreated            = "response.created"
	eventResponseOutputItemAdded    = "response.output_item.added"
	eventResponseOutputItemDone     = "response.output_item.done"
	eventResponseOutputTextDelta    = "response.output_text.delta"
	eventResponseReasoningTextDelta = "response.reasoning_text.delta"
	eventResponseCompleted          = "response.completed"
	eventResponseIncomplete         = "response.incomplete"
	eventResponseFailed             = "response.failed"

	roleAssistant = "assistant"
	roleSystem    = "system"
	roleUser      = "user"
	roleTool      = "tool"

	finishReasonStop      = "stop"
	finishReasonToolCalls = "tool_calls"
	finishReasonLength    = "length"

	// Item type tags are shared by the added-item and done-item shapes:
	// the two must always match for a given kind.
	itemTypeReasoning          = "reasoning"
	itemTypeMessage            = "message"
	itemTypeFunctionCall       = "function_call"
	itemTypeFunctionCallOutput = "function_call_output"

	itemIDPrefixReasoning    = "rs_"
	itemIDPrefixMessage      = "msg_"
	itemIDPrefixFunctionCall = "fc_"

	errorCodeServerError            = "server_error"
	incompleteReasonMaxOutputTokens = "max_output_tokens"
)

// ResponsesStreamEvent is the SSE frame payload vocabulary the
// translator emits; codex reads only the "data:" JSON and dispatches on
// "type".
type ResponsesStreamEvent struct {
	Type         string `json:"type"`
	Response     any    `json:"response,omitempty"`
	Item         any    `json:"item,omitempty"`
	OutputIndex  *int   `json:"output_index,omitempty"`
	ContentIndex *int   `json:"content_index,omitempty"`
	Delta        string `json:"delta,omitempty"`
}

// EventSink receives translated Responses API events in wire order.
type EventSink interface {
	Emit(event ResponsesStreamEvent) error
}

// StreamTranslator is the chunk->SSE state machine: it assembles
// upstream chat completion chunks into Responses API events. Every
// handled delta is preceded by its output_item.added (codex drops and
// error-logs a delta without an active item), and response.completed /
// response.incomplete is always the LAST event.
type StreamTranslator struct {
	sink       EventSink
	responseID string
	toolNames  *ToolNameUnflattener

	items itemLifecycle

	toolCalls     map[int]*assembledToolCall
	toolCallOrder []int

	terminalSent bool
	terminalType string
}

type assembledToolCall struct {
	id        string
	name      string
	arguments strings.Builder
}

func NewStreamTranslator(
	sink EventSink,
	toolNames *ToolNameUnflattener,
) *StreamTranslator {
	return &StreamTranslator{
		sink:       sink,
		responseID: "resp_" + newRandomHex(),
		toolNames:  toolNames,
		items:      itemLifecycle{sink: sink},
		toolCalls:  map[int]*assembledToolCall{},
	}
}

// TerminalType reports which terminal event was sent (response.completed
// / response.incomplete / response.failed), or "" before any.
func (t *StreamTranslator) TerminalType() string {
	return t.terminalType
}

// Start emits response.created as the first event.
func (t *StreamTranslator) Start(ctx context.Context) error {
	logger.Tracef(ctx, "StreamTranslator.Start")
	return t.sink.Emit(ResponsesStreamEvent{
		Type:     eventResponseCreated,
		Response: ResponseObject{ID: t.responseID},
	})
}

// OnChunk folds one upstream chunk into the event stream. Anything
// after the terminal event is ignored: a second finish chunk must not
// re-emit function_call done-items or a second response.completed.
func (t *StreamTranslator) OnChunk(
	ctx context.Context,
	chunk ChatCompletionChunk,
) error {
	if t.terminalSent {
		return nil
	}
	if chunk.Error != nil {
		return t.fail(ctx, chunk.Error.Code, chunk.Error.Message)
	}
	for _, choice := range chunk.Choices {
		delta := choice.Delta

		if delta.ReasoningContent != "" {
			index, err := t.items.ensureItem(ctx, outputItemReasoning)
			if err != nil {
				return err
			}
			t.items.appendText(delta.ReasoningContent)
			if err := t.emitDelta(ctx, eventResponseReasoningTextDelta, delta.ReasoningContent, index); err != nil {
				return err
			}
		}

		if delta.Content != "" {
			index, err := t.items.ensureItem(ctx, outputItemMessage)
			if err != nil {
				return err
			}
			t.items.appendText(delta.Content)
			if err := t.emitDelta(ctx, eventResponseOutputTextDelta, delta.Content, index); err != nil {
				return err
			}
		}

		for _, toolCall := range delta.ToolCalls {
			// A tool call ends any open text item (reasoning or
			// message), keeping "exactly one text item open" true at
			// every delta.
			if err := t.items.closeItem(ctx); err != nil {
				return err
			}
			t.assembleToolCall(toolCall)
		}

		if choice.FinishReason != "" {
			return t.finish(ctx, choice.FinishReason, choice.Usage)
		}
	}
	return nil
}

// OnStreamEnd handles the [DONE] sentinel: a stream that ends without a
// terminal chunk is surfaced as response.failed, never as silence.
func (t *StreamTranslator) OnStreamEnd(ctx context.Context) error {
	if t.terminalSent {
		return nil
	}
	return t.fail(ctx, "", "upstream stream ended before a terminal chunk")
}

// OnStreamError handles a transport-level stream failure.
func (t *StreamTranslator) OnStreamError(ctx context.Context, err error) error {
	if t.terminalSent {
		return nil
	}
	return t.fail(ctx, "", err.Error())
}

// finish closes the open item and emits the terminal event:
// response.completed (stop/tool_calls, LAST event) or
// response.incomplete (length).
func (t *StreamTranslator) finish(
	ctx context.Context,
	finishReason string,
	usage *ChatUsage,
) error {
	if err := t.items.closeItem(ctx); err != nil {
		return err
	}
	if err := t.emitToolCalls(ctx); err != nil {
		return err
	}

	switch finishReason {
	case finishReasonStop, finishReasonToolCalls:
		t.terminalSent = true
		t.terminalType = eventResponseCompleted
		return t.sink.Emit(ResponsesStreamEvent{
			Type:     eventResponseCompleted,
			Response: ResponseObject{ID: t.responseID, Usage: translateUsage(usage)},
		})
	case finishReasonLength:
		t.terminalSent = true
		t.terminalType = eventResponseIncomplete
		return t.sink.Emit(ResponsesStreamEvent{
			Type: eventResponseIncomplete,
			Response: ResponseObject{
				ID:                t.responseID,
				IncompleteDetails: &IncompleteDetails{Reason: incompleteReasonMaxOutputTokens},
			},
		})
	default:
		return t.fail(ctx, "", fmt.Sprintf("unknown finish_reason %q", finishReason))
	}
}

// fail emits response.failed. The upstream error code passes through
// when present (codex maps rate_limit_exceeded,
// context_length_exceeded, insufficient_quota, ...), defaulting to
// server_error.
func (t *StreamTranslator) fail(
	ctx context.Context,
	code string,
	message string,
) error {
	if code == "" {
		code = errorCodeServerError
	}
	t.terminalSent = true
	t.terminalType = eventResponseFailed
	err := t.sink.Emit(ResponsesStreamEvent{
		Type: eventResponseFailed,
		Response: ResponseObject{
			ID:    t.responseID,
			Error: &ResponseError{Code: code, Message: message},
		},
	})
	if err != nil {
		// A failed Emit is logged by the handler's emit-failure site:
		// one Warn total per event, not two.
		return err
	}
	logger.Warnf(ctx, "response.failed: %s: %s", code, message)
	return nil
}

// assembleToolCall folds one tool-call fragment into the per-index
// accumulator.
func (t *StreamTranslator) assembleToolCall(toolCall ChatChunkToolCall) {
	call, ok := t.toolCalls[toolCall.Index]
	if !ok {
		call = &assembledToolCall{}
		t.toolCalls[toolCall.Index] = call
		t.toolCallOrder = append(t.toolCallOrder, toolCall.Index)
	}
	if toolCall.ID != "" {
		call.id = toolCall.ID
	}
	if toolCall.Function.Name != "" {
		call.name = toolCall.Function.Name
	}
	call.arguments.WriteString(toolCall.Function.Arguments)
}

// emitToolCalls emits one output_item.done per assembled call, with the
// name resolved back to its declared namespace+name pair.
func (t *StreamTranslator) emitToolCalls(ctx context.Context) error {
	for _, index := range t.toolCallOrder {
		call := t.toolCalls[index]
		pair := t.toolNames.Resolve(call.name)
		arguments := call.arguments.String()
		if arguments == "" {
			// codex requires arguments as a JSON string: "" fails the
			// parse model-visibly, and omitting the field drops the
			// whole done-item.
			arguments = "{}"
		}
		if err := t.sink.Emit(ResponsesStreamEvent{
			Type: eventResponseOutputItemDone,
			Item: FunctionCallOutputItem{
				ID:        itemIDPrefixFunctionCall + newRandomHex(),
				Type:      itemTypeFunctionCall,
				Name:      pair.Name,
				Namespace: pair.Namespace,
				Arguments: arguments,
				CallID:    call.id,
			},
			OutputIndex: intPtr(t.items.allocateOutputIndex()),
		}); err != nil {
			return err
		}
	}
	return nil
}

func (t *StreamTranslator) emitDelta(
	ctx context.Context,
	eventType string,
	delta string,
	outputIndex int,
) error {
	return t.sink.Emit(ResponsesStreamEvent{
		Type:         eventType,
		Delta:        delta,
		OutputIndex:  intPtr(outputIndex),
		ContentIndex: intPtr(0),
	})
}

// translateUsage maps the choice-nested chat usage to the Responses
// shape; usage is emitted only when the upstream sent it (its three
// counts are schema-required in the chunk).
func translateUsage(usage *ChatUsage) *ResponseUsage {
	if usage == nil {
		return nil
	}
	return &ResponseUsage{
		InputTokens:         usage.PromptTokens,
		InputTokensDetails:  ResponseInputTokensDetails{CachedTokens: usage.PromptTokensDetails.CachedTokens},
		OutputTokens:        usage.CompletionTokens,
		OutputTokensDetails: ResponseOutputTokensDetails{ReasoningTokens: usage.CompletionTokensDetails.ReasoningTokens},
		TotalTokens:         usage.TotalTokens,
	}
}

func intPtr(v int) *int {
	return &v
}

func newRandomHex() string {
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		// crypto/rand never fails on supported platforms; if it somehow
		// does, a zero id is still a valid unique-per-process value for
		// this debugging shim.
		return "000000000000000000000000"
	}
	return hex.EncodeToString(random[:])
}
