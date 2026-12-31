package protocol

import (
	"bufio"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"strings"

	"guildbotics/go/internal/base"
)

const (
	MaxMemberRequest    = 4 << 20
	MaxMemberResult     = 32 << 20
	MaxMemberContent    = 2 << 20
	MaxMemberBundle     = 1 << 30
	MaxMemberAttachment = 10 << 20
)

// MemberPhase is the optional phase of a bundle exchange.
type MemberPhase string

const (
	MemberRelease  MemberPhase = "release"
	MemberIdentity MemberPhase = "identity"
	MemberRecord   MemberPhase = "record"
	MemberKnown    MemberPhase = "known"
	MemberPush     MemberPhase = "push"
	MemberTracking MemberPhase = "tracking"
)

func (p *MemberPhase) UnmarshalText(data []byte) error {
	switch value := MemberPhase(data); value {
	case MemberRelease, MemberIdentity, MemberRecord, MemberKnown, MemberPush, MemberTracking:
		*p = value
		return nil
	default:
		return errors.New("invalid member exchange phase")
	}
}

// MemberRequest is the wire request shared by the server and client. It
// carries no delegation identity: the broker supplies that independently.
type MemberRequest struct {
	Version              string         `json:"version"`
	WorkspaceID          string         `json:"workspace_id"`
	Arguments            []string       `json:"arguments"`
	Stdin                string         `json:"stdin,omitzero"`
	InteractiveHost      string         `json:"interactive_host,omitzero"`
	InteractiveThreadKey string         `json:"interactive_thread_key,omitzero"`
	Phase                *MemberPhase   `json:"phase"`
	Data                 map[string]any `json:"data,omitzero"`
}

func ReadMemberRequest(data []byte) (MemberRequest, error) {
	var request MemberRequest
	err := base.DecodeJSON(data, &request, json.RejectUnknownMembers(true))
	return request, err
}

// MemberResult is the metadata line. The optional binary payload follows it.
type MemberResult struct {
	ExitCode int            `json:"exit_code"`
	Stdout   string         `json:"stdout"`
	Stderr   string         `json:"stderr"`
	Metadata map[string]any `json:"-"`
}

// ErrorText returns the diagnostic without the CLI formatting so the
// caller can report it as an error or a warning.
func (r MemberResult) ErrorText() string {
	return strings.TrimRight(strings.TrimPrefix(r.Stderr, "Error: "), " \t\r\n")
}

func (r MemberResult) MarshalJSON() ([]byte, error) {
	value := map[string]any{}
	maps.Copy(value, r.Metadata)
	value["exit_code"], value["stdout"], value["stderr"] = r.ExitCode, r.Stdout, r.Stderr
	return base.EncodeJSON(value)
}

func (r *MemberResult) UnmarshalJSON(data []byte) error {
	value, err := base.ParseJSON(data)
	if err != nil {
		return err
	}
	fields, _ := value.(map[string]any)
	code, codeOK := fields["exit_code"].(uint64)
	stdout, stdoutOK := fields["stdout"].(string)
	stderr, stderrOK := fields["stderr"].(string)
	if !codeOK || code > math.MaxInt32 || !stdoutOK || !stderrOK {
		return errors.New("invalid member result")
	}
	delete(fields, "exit_code")
	delete(fields, "stdout")
	delete(fields, "stderr")
	*r = MemberResult{ExitCode: int(code), Stdout: stdout, Stderr: stderr, Metadata: fields}
	return nil
}

// ReadMemberLine reads a bounded metadata line and leaves binary data unread.
func ReadMemberLine(r *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if err == nil {
			chunk = chunk[:len(chunk)-1]
		}
		if len(chunk) > limit-len(line) {
			return nil, ErrMemberLimit
		}
		line = append(line, chunk...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

var ErrMemberLimit = errors.New("member transfer exceeds the size limit")

func WriteMemberLine(w io.Writer, value any) error {
	line, err := base.CompactJSON(value)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, line)
	return err
}

// ValidateMemberRequest returns the transport error code before dispatch.
func ValidateMemberRequest(r MemberRequest, version, workspace string, exchange bool) string {
	switch {
	case r.Version != version:
		return "member_version_mismatch"
	case r.WorkspaceID != workspace:
		return "member_workspace_mismatch"
	case r.Phase != nil && !exchange:
		return "member_invalid_request"
	case len(r.Arguments) > 128 || len(r.Stdin) > MaxMemberContent || len(r.InteractiveHost) > 1024 || len(r.InteractiveThreadKey) > 4096:
		return "member_request_too_large"
	}
	size := 0
	for _, arg := range r.Arguments {
		size += len(arg)
	}
	if size > 64<<10 {
		return "member_request_too_large"
	}
	for _, arg := range r.Arguments {
		if strings.ContainsRune(arg, 0) {
			return "member_invalid_request"
		}
	}
	for i := 0; i < len(r.Arguments); i++ {
		arg := r.Arguments[i]
		if arg == "--workspace" || strings.HasPrefix(arg, "--workspace=") {
			return "member_workspace_argument"
		}
		if !strings.HasPrefix(arg, "-") {
			break
		}
		if arg == "--person" {
			i++
		}
	}
	return ""
}

// GitObject is whether name is a full object name as Git spells it: 40 or 64
// lowercase hexadecimal digits, never a revision expression or an option.
func GitObject(name string) bool {
	if len(name) != 40 && len(name) != 64 {
		return false
	}
	for _, c := range []byte(name) {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}
