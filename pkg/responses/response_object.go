package responses

// ResponseObject is the "response" payload for created / completed /
// incomplete / failed events.
type ResponseObject struct {
	ID                string             `json:"id"`
	Usage             *ResponseUsage     `json:"usage,omitempty"`
	IncompleteDetails *IncompleteDetails `json:"incomplete_details,omitempty"`
	Error             *ResponseError     `json:"error,omitempty"`
}
