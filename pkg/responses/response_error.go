package responses

// ResponseError is the error payload of a response.failed event.
type ResponseError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
