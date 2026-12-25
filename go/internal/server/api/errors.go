package api

import (
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/ops/commands"
)

// languageHeader asks for the language of the sentences in an answer.
const languageHeader = "x-guildbotics-language"

// defaultBodyLimit is the most a request body may hold unless its route
// says otherwise.
const defaultBodyLimit = 2 << 20

func language(r *http.Request) string { return base.Language(r.Header.Get(languageHeader)) }

// reply answers status with value as JSON.
func reply(w http.ResponseWriter, status int, value any) {
	text, err := base.EncodeJSON(value, json.Deterministic(true))
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(text)
}

// fail answers an error: its code, the sentence app_api.errors.<code> in
// the language the request asked for, and what a screen reads beside it.
func fail(w http.ResponseWriter, r *http.Request, status int, code string, context map[string]any) {
	refuse(w, r, &commands.Refusal{Status: status, Code: code, Context: context})
}

// refuse answers an error whose message is its reason as it was said, or
// else its key's sentence in the language the request asked for.
func refuse(w http.ResponseWriter, r *http.Request, f *commands.Refusal) {
	reply(w, f.Status, refusalBody(language(r), f))
}

// pathRefusal is the refusal of a host path that is not used, telling what
// to change; nil when err is not about one.
func pathRefusal(status int, code string, err error) *commands.Refusal {
	problem, ok := errors.AsType[*base.PathProblem](err)
	if !ok {
		return nil
	}
	refused := &commands.Refusal{Status: status, Code: code, Params: []string{"path", problem.Path}}
	switch problem.Kind {
	case base.PathInvalid:
		refused.Key = "safe_paths.invalid"
	case base.PathLink:
		refused.Key = "safe_paths.link"
	case base.PathMissing:
		refused.Key = "safe_paths.missing"
	default:
		refused.Key = "safe_paths.unavailable"
		refused.Params = append(refused.Params, "reason", problem.Err.Error())
	}
	return refused
}

// refusalBody is what refuse answers, in language.
func refusalBody(language string, f *commands.Refusal) map[string]any {
	message := f.Reason
	if message == "" {
		key := f.Key
		if key == "" {
			key = "app_api.errors." + f.Code
		}
		message = base.T(language, key, f.Params...)
	}
	context := f.Context
	if context == nil {
		context = map[string]any{}
	}
	return map[string]any{"code": f.Code, "message": message, "context": context}
}

// invalid answers a request that does not match what its route reads.
func invalid(w http.ResponseWriter, r *http.Request, reason string) {
	fail(w, r, http.StatusUnprocessableEntity, "validation_error",
		map[string]any{"errors": []any{map[string]any{"msg": reason}}})
}

// deny answers a request authentication did not let through.
func deny(w http.ResponseWriter, r *http.Request, denied auth.Denied) {
	if denied == auth.CSRFMismatch {
		fail(w, r, http.StatusForbidden, "csrf_mismatch", nil)
		return
	}
	fail(w, r, http.StatusUnauthorized, "unauthorized", nil)
}

// decode reads the request's JSON body into v, an empty one as {}; false
// once it answered that the body does not match.
func decode(w http.ResponseWriter, r *http.Request, v any, opts ...json.Options) bool {
	body, err := io.ReadAll(r.Body)
	if err == nil {
		if len(body) == 0 {
			body = []byte("{}")
		}
		err = base.DecodeJSON(body, v, opts...)
	}
	if err != nil {
		invalid(w, r, err.Error())
		return false
	}
	return true
}
