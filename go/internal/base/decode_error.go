package base

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"strconv"
)

const (
	RecordDecodeKey   = "runtime.decode.record"
	ResponseDecodeKey = "runtime.decode.response"
)

type recordDecodeError struct {
	language, path string
	cause          error
}

func (e *recordDecodeError) Error() string {
	return T(e.language, RecordDecodeKey, "source", e.path, "reason", DecodeReason(e.language, e.cause))
}

func RecordDecodeError(language, path string, err error) error {
	if prior, ok := errors.AsType[*recordDecodeError](err); ok && prior.path == path {
		if prior.language == language {
			return err
		}
		err = prior.cause
	}
	return &recordDecodeError{language: language, path: path, cause: err}
}

type lineDecodeError struct {
	line  int
	cause error
}

func (e *lineDecodeError) Error() string { return e.DecodeReason("") }

func (e *lineDecodeError) DecodeReason(language string) string {
	return T(language, "runtime.decode.record_line", "line", strconv.Itoa(e.line), "reason", DecodeReason(language, e.cause))
}

// LineDecodeError attaches a record's line while keeping the reason localizable.
func LineDecodeError(line int, err error) error {
	return &lineDecodeError{line: line, cause: err}
}

func ResponseDecodeError(language, source string, err error) error {
	return errors.New(T(language, ResponseDecodeKey, "source", source, "reason", DecodeReason(language, err)))
}

// DecodeReason reports the cause without quoting the offending JSON value,
// text fragment, or input-supplied member name.
func DecodeReason(language string, err error) string {
	const key = "runtime.decode."
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return T(language, key+"unexpected_end")
	case errors.Is(err, jsontext.ErrDuplicateName):
		return T(language, key+"duplicate_name")
	case errors.Is(err, strconv.ErrRange):
		return T(language, key+"number_range")
	case errors.Is(err, jsonv2.ErrUnknownName):
		return T(language, key+"unknown_name")
	}
	if syntax, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		return T(language, key+"syntax", "offset", strconv.FormatInt(syntax.ByteOffset, 10))
	}
	if syntax, ok := errors.AsType[*json.SyntaxError](err); ok {
		return T(language, key+"syntax", "offset", strconv.FormatInt(syntax.Offset, 10))
	}
	if semantic, ok := errors.AsType[*jsonv2.SemanticError](err); ok {
		safe := *semantic
		safe.JSONValue, safe.JSONPointer, safe.Err = nil, "", nil
		return safe.Error()
	}
	if semantic, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		return T(language, key+"wrong_type", "type", semantic.Type.String(), "offset", strconv.FormatInt(semantic.Offset, 10))
	}
	if reason, ok := errors.AsType[interface {
		error
		DecodeReason(string) string
	}](err); ok {
		return reason.DecodeReason(language)
	}
	return err.Error()
}
