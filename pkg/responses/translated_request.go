package responses

// TranslatedRequest is the result of translating a Responses request:
// the upstream chat request plus the tool-name map the stream
// translator needs to resolve function names back to their declared
// namespace+name pairs.
type TranslatedRequest struct {
	Request   ChatRequest
	ToolNames *ToolNameUnflattener
}
