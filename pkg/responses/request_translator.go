package responses

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/facebookincubator/go-belt/tool/logger"
)

// TranslateRequest maps a Responses API request to a chat completions
// request field-by-field; anything without an upstream equivalent is
// dropped (with a log line when it carried meaning). The returned
// ToolNameUnflattener registered every flattened name, so the stream
// translator can resolve them back exactly.
func TranslateRequest(
	ctx context.Context,
	req ResponsesRequest,
) (*TranslatedRequest, error) {
	toolNames := NewToolNameUnflattener()
	messages, err := translateInputItems(ctx, req, toolNames)
	if err != nil {
		return nil, err
	}
	return &TranslatedRequest{
		Request: ChatRequest{
			Model:             req.Model,
			Messages:          messages,
			Tools:             translateTools(ctx, req.Tools, toolNames),
			ToolChoice:        translateToolChoice(ctx, req.ToolChoice),
			ParallelToolCalls: req.ParallelToolCalls,
			ReasoningEffort:   translateReasoningEffort(req.Reasoning),
			Stream:            req.Stream,
		},
		ToolNames: toolNames,
	}, nil
}

// translateInputItems converts instructions + input items into chat
// messages: instructions becomes the leading system message, developer
// messages become system, user stays user, assistant text becomes one
// concatenated string, a run of function_call items folds into ONE
// assistant message carrying all their tool_calls, function_call_output
// becomes a tool message, reasoning items are skipped.
func translateInputItems(
	ctx context.Context,
	req ResponsesRequest,
	toolNames *ToolNameUnflattener,
) ([]ChatMessage, error) {
	var messages []ChatMessage
	if req.Instructions != "" {
		messages = append(messages, ChatMessage{Role: roleSystem, Content: req.Instructions})
	}

	var group functionCallGroup
	for _, item := range req.Input {
		switch item.Type {
		case itemTypeFunctionCall:
			flattened, warnings := toolNames.Add(item.Namespace, item.Name)
			for _, warning := range warnings {
				logger.Warnf(ctx, "%s", warning)
			}
			group.add(ChatToolCall{
				ID:   item.CallID,
				Type: "function",
				Function: ChatToolCallFunction{
					Name:      flattened,
					Arguments: item.Arguments,
				},
			})
		case "", itemTypeMessage:
			messages = flushFoldedGroup(messages, &group)
			message, err := translateMessageItem(ctx, item)
			if err != nil {
				return nil, err
			}
			messages = append(messages, message)
		case itemTypeFunctionCallOutput:
			messages = flushFoldedGroup(messages, &group)
			messages = append(messages, ChatMessage{
				Role:       roleTool,
				ToolCallID: item.CallID,
				Content:    extractOutputText(ctx, item.Output),
			})
		case itemTypeReasoning:
			// Reasoning items are model-internal state and are not
			// replayed upstream. Zero-emission items are NOT message
			// boundaries: they must not flush the pending run, or a
			// parallel run split around them would re-create the 400
			// shape the fold fixes.
		default:
			// Unknown types drop without emitting: transparent to the
			// pending run, same as reasoning.
			logger.Warnf(ctx, "dropping input item of unknown type %q", item.Type)
		}
	}
	messages = flushFoldedGroup(messages, &group)
	return messages, nil
}

// flushFoldedGroup appends the group's pending run as ONE assistant
// message and returns the extended slice.
func flushFoldedGroup(
	messages []ChatMessage,
	group *functionCallGroup,
) []ChatMessage {
	flushed := group.flush()
	if len(flushed) == 0 {
		return messages
	}
	return append(messages, ChatMessage{
		Role:      roleAssistant,
		Content:   "",
		ToolCalls: flushed,
	})
}

// translateMessageItem converts a message item: developer -> system and
// user -> user with a structured text-part content array; assistant ->
// one concatenated plain string (empty when the item carries only tool
// calls).
func translateMessageItem(
	ctx context.Context,
	item ResponseItem,
) (ChatMessage, error) {
	var parts []ContentPart
	if len(item.Content) > 0 {
		if err := json.Unmarshal(item.Content, &parts); err != nil {
			return ChatMessage{}, fmt.Errorf("cannot parse message content: %w", err)
		}
	}

	if item.Role == roleAssistant {
		var text strings.Builder
		for _, part := range parts {
			switch part.Type {
			case contentPartTypeOutputText:
				text.WriteString(part.Text)
			default:
				logger.Warnf(ctx, "dropping assistant content part of type %q", part.Type)
			}
		}
		return ChatMessage{Role: roleAssistant, Content: text.String()}, nil
	}

	var role string
	switch item.Role {
	case "developer", roleSystem:
		role = roleSystem
	case roleUser:
		role = roleUser
	default:
		return ChatMessage{}, fmt.Errorf("unsupported message role %q", item.Role)
	}
	content := []ChatContentPart{}
	for _, part := range parts {
		switch part.Type {
		case contentPartTypeInputText, contentPartTypeOutputText:
			content = append(content, ChatContentPart{Type: "text", Text: part.Text})
		default:
			// e.g. input_image: no upstream text equivalent.
			logger.Warnf(ctx, "dropping %s content part of type %q", item.Role, part.Type)
		}
	}
	return ChatMessage{Role: role, Content: content}, nil
}

// extractOutputText normalizes a function_call_output payload to plain
// text: a plain string passes through; an array of content items keeps
// only the input_text texts (non-text parts are dropped with a
// warning).
func extractOutputText(
	ctx context.Context,
	output json.RawMessage,
) string {
	if len(output) == 0 {
		return ""
	}
	var text string
	if err := json.Unmarshal(output, &text); err == nil {
		return text
	}
	var parts []ContentPart
	if err := json.Unmarshal(output, &parts); err != nil {
		logger.Warnf(ctx, "dropping unparseable function_call_output payload: %v", err)
		return ""
	}
	var texts []string
	for _, part := range parts {
		switch part.Type {
		case contentPartTypeInputText:
			texts = append(texts, part.Text)
		default:
			logger.Warnf(ctx, "dropping function_call_output content part of type %q", part.Type)
		}
	}
	return strings.Join(texts, "\n")
}

// translateTools converts the tool list: top-level functions pass
// verbatim (strict included — probe-proven accepted), namespace
// children are flattened to "<namespace>-<name>", web_search is
// dropped.
func translateTools(
	ctx context.Context,
	tools []Tool,
	toolNames *ToolNameUnflattener,
) []ChatTool {
	var result []ChatTool
	for _, tool := range tools {
		switch tool.Type {
		case "function":
			flattened, warnings := toolNames.Add("", tool.Name)
			for _, warning := range warnings {
				logger.Warnf(ctx, "%s", warning)
			}
			result = append(result, chatFunctionTool(tool, flattened))
		case "namespace":
			for _, nested := range tool.Tools {
				if nested.Type != "function" {
					logger.Warnf(ctx, "dropping %q entry nested in namespace %q", nested.Type, tool.Name)
					continue
				}
				flattened, warnings := toolNames.Add(tool.Name, nested.Name)
				for _, warning := range warnings {
					logger.Warnf(ctx, "%s", warning)
				}
				result = append(result, chatFunctionTool(nested, flattened))
			}
		case "web_search":
			// The upstream chat endpoint has no web_search equivalent.
			logger.Debugf(ctx, "dropping web_search tool")
		default:
			logger.Warnf(ctx, "dropping tool of unknown type %q", tool.Type)
		}
	}
	return result
}

func chatFunctionTool(tool Tool, name string) ChatTool {
	return ChatTool{
		Type: "function",
		Function: ChatToolFunction{
			Name:        name,
			Description: tool.Description,
			Parameters:  tool.Parameters,
			Strict:      tool.Strict,
		},
	}
}

// translateToolChoice passes the string form ("auto") through; anything
// else is dropped with a warning (codex always sends a string).
func translateToolChoice(
	ctx context.Context,
	toolChoice json.RawMessage,
) any {
	if len(toolChoice) == 0 {
		return nil
	}
	var choice string
	if err := json.Unmarshal(toolChoice, &choice); err != nil {
		logger.Warnf(ctx, "dropping non-string tool_choice: %v", err)
		return nil
	}
	return choice
}

// translateReasoningEffort maps reasoning {effort} to the upstream
// reasoning_effort; a null reasoning means "omit".
func translateReasoningEffort(reasoning *Reasoning) string {
	if reasoning == nil {
		return ""
	}
	return reasoning.Effort
}
