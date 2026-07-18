package responses

// functionCallGroup accumulates the tool_calls of a run of consecutive
// function_call input items so they fold into ONE assistant message:
// the upstream 400s an assistant message with tool_calls that is not
// directly followed by its tool messages, which is what per-item
// assistant messages produced for parallel calls ([fc,fc,fco,fco]).
// Codex pairs calls and outputs itself (codex-rs
// core/src/context_manager/normalize.rs:17-127, history.rs:141-142),
// so the fold never synthesizes tool messages: an unpaired run or an
// orphan output relays as-is, and any upstream 400 for it relays
// verbatim.
type functionCallGroup struct {
	pending []ChatToolCall
}

// add appends one tool call to the pending run.
func (g *functionCallGroup) add(toolCall ChatToolCall) {
	g.pending = append(g.pending, toolCall)
}

// flush returns the pending run and resets the group. The returned
// slice aliases the group's backing array, so the field is nilled (not
// resliced): a later append must never corrupt the already-emitted
// ChatMessage.ToolCalls.
func (g *functionCallGroup) flush() []ChatToolCall {
	pending := g.pending
	g.pending = nil
	return pending
}
