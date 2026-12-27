package vm

import (
	"errors"

	"guildbotics/go/internal/base"
)

// Failure is a failure a person reads: a locale key, its parameters as name,
// value pairs, and the failure that fills its "error" parameter, if any.
// Runtime marks a failure of the microVM runtime itself, not of the command.
type Failure struct {
	Key     string
	Params  []string
	Cause   error
	Runtime bool
	// Step is the label of the build step that failed, "" for another failure.
	Step string
}

// Text is the failure in language.
func (f *Failure) Text(language string) string {
	params := f.Params
	if f.Cause != nil {
		cause := f.Cause.Error()
		if inner, ok := errors.AsType[*Failure](f.Cause); ok {
			cause = inner.Text(language)
		}
		params = append(params[:len(params):len(params)], "error", cause)
	}
	return base.T(language, f.Key, params...)
}

func (f *Failure) Error() string { return f.Text("en") }

func (f *Failure) Unwrap() error { return f.Cause }

const runtimeKeys = "intelligences.agent_environment.runtime."

func failure(name string, cause error, params ...string) *Failure {
	return &Failure{Key: runtimeKeys + name, Params: params, Cause: cause}
}

// runtimeFailure is a failure of the runtime: the server answers it as its
// own defect, not as the command's.
func runtimeFailure(name string, cause error, params ...string) *Failure {
	f := failure(name, cause, params...)
	f.Runtime = true
	return f
}
