package member

import "guildbotics/go/internal/base"

// Error represents a member capability refusal and its safe locale arguments.
type Error struct {
	Key    string
	Params []string
	Action string
}

func (e *Error) Error() string { return e.Key }
func (e *Error) Render(language string) string {
	if e.Action != "" {
		return base.T(language, e.Key, "action", base.T(language, e.Action, e.Params...))
	}
	return base.T(language, e.Key, e.Params...)
}

// Refusal creates a capability error with the given locale key and arguments.
func Refusal(key string, params ...string) *Error {
	return &Error{Key: key, Params: params}
}

func Approval(action string, params ...string) *Error {
	return &Error{Key: "cli.member.human_approval_required", Action: action, Params: params}
}

func optionError(key, spelling string) *Error {
	return Refusal("cli.member."+key, "option", spelling)
}

func (e *Error) ExitCode() int {
	switch e.Key {
	case "cli.member.option_choice", "cli.member.option_flag", "cli.member.option_integer",
		"cli.member.option_required", "cli.member.option_value", "cli.member.unknown_command",
		"cli.member.unknown_option", "cli.member.procedure_unknown", "cli.member.content.empty", "cli.member.content.exclusive",
		"cli.member.content.file_in_environment", "cli.member.content.required",
		"cli.member.title_invalid", "cli.member.params_invalid", "cli.member.state_reason",
		"cli.member.ticket_links_exclusive", "cli.member.ticket_links_required", "cli.member.ticket_links_invalid",
		"capabilities.member_git.prepare_anchor", "cli.member.prepare_repo_pr",
		"cli.member.prepare_branch_anchor", "cli.member.ticket_order_conflict", "cli.member.ticket_update_empty",
		"cli.member.pr_update_empty", "cli.member.public_content_json", "cli.member.public_content_pair",
		"cli.member.time_invalid":
		return 2
	default:
		return 1
	}
}
