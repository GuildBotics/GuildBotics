package branvil

import (
	"fmt"
	"log/slog"
	"net/http"
)

// AppError is the one error of the service. Every failure that reaches a
// client has an HTTP status, a stable code, and a message that never carries
// secrets.
type AppError struct {
	Status  int
	Code    string
	Message string
	// closingLink is the repository and ticket URL of a closes_foreign error.
	closingLink *[2]string
}

func (e *AppError) Error() string {
	return fmt.Sprintf("%d (%s): %s", e.Status, e.Code, e.Message)
}

func newError(status int, code, message string) *AppError {
	return &AppError{Status: status, Code: code, Message: message}
}

func errInvalid(format string, args ...any) *AppError {
	return newError(http.StatusBadRequest, "invalid", fmt.Sprintf(format, args...))
}

func errInvalidCursor() *AppError {
	return newError(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this collection gave.")
}

func errUnauthorized() *AppError {
	return newError(http.StatusUnauthorized, "unauthorized", "No valid token or session.")
}

func errForbidden(format string, args ...any) *AppError {
	return newError(http.StatusForbidden, "forbidden", fmt.Sprintf(format, args...))
}

func errNotFound(format string, args ...any) *AppError {
	return newError(http.StatusNotFound, "not_found", fmt.Sprintf(format, args...))
}

func errConflict(format string, args ...any) *AppError {
	return newError(http.StatusConflict, "conflict", fmt.Sprintf(format, args...))
}

func errConflictCode(code, format string, args ...any) *AppError {
	return newError(http.StatusConflict, code, fmt.Sprintf(format, args...))
}

func errUnsupported(format string, args ...any) *AppError {
	return newError(http.StatusUnprocessableEntity, "unsupported", fmt.Sprintf(format, args...))
}

func errClosesForeign(repository, url string) *AppError {
	e := newError(http.StatusUnprocessableEntity, "closes_foreign",
		fmt.Sprintf("A merge into %s cannot close ticket %s; use a reference link instead.", repository, url))
	e.closingLink = &[2]string{repository, url}
	return e
}

func errTooLarge(format string, args ...any) *AppError {
	return newError(http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf(format, args...))
}

func errUnavailable(format string, args ...any) *AppError {
	return newError(http.StatusServiceUnavailable, "unavailable", fmt.Sprintf(format, args...))
}

// errInternal is an unexpected failure: its detail goes to the log, the
// client gets a generic message.
func errInternal(detail any) *AppError {
	slog.Error(fmt.Sprintf("internal error: %v", detail))
	return newError(http.StatusInternalServerError, "internal",
		"GuildBotics hit an internal error; see the service log.")
}

// appError is err as the service's error: itself when it is one, an
// internal error otherwise (a storage failure).
func appError(err error) *AppError {
	if err == nil {
		return nil
	}
	if e, ok := err.(*AppError); ok {
		return e
	}
	return errInternal(fmt.Sprintf("storage: %v", err))
}

// errorBody is the JSON of an error response.
type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (e *AppError) body() errorBody {
	var b errorBody
	b.Error.Code, b.Error.Message = e.Code, e.Message
	return b
}
