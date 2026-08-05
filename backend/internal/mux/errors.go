package mux

import "fmt"

type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string { return e.Message }

func apiError(status int, code, message string) error {
	return &APIError{Status: status, Code: code, Message: message}
}

func invalidField(code, format string, args ...any) error {
	return apiError(400, code, fmt.Sprintf(format, args...))
}
