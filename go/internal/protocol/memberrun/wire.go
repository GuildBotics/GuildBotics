// Package memberrun implements what the Hub and an enrolled runner exchange for
// a member run: the controls and their packets, the relay that carries them
// and the run's TCP connections over one WebSocket, and the archives of the
// run's files.
//
// The JSON is the one Rust's serde writes and reads, so that a Rust runner
// and a Go Hub (or the reverse) understand each other. The command's request
// and reply stay JSON text here (protocol does not import wire): the Hub and
// the runner read them as wire.CommandRequestJson and wire.CommandReplyJson.
package memberrun

import (
	"encoding/binary"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/sampling"
)

// Plan is what a runner needs to run the member command in its microVM.
type Plan struct {
	WorkspaceKey    string      `json:"workspace_key"`
	Slots           uint32      `json:"slots"`
	LogicalCPUs     uint32      `json:"logical_cpus"`
	ReadOnly        bool        `json:"read_only"`
	Key             string      `json:"key"`
	BuildCache      string      `json:"build_cache"`
	Snapshot        string      `json:"snapshot"`
	MemoryMiB       uint32      `json:"memory_mib"`
	CPUs            uint8       `json:"cpus"`
	Mounts          []Mount     `json:"mounts"`
	ConnectionPorts []uint16    `json:"connection_ports"`
	Domains         []string    `json:"domains"`
	Unrestricted    bool        `json:"unrestricted"`
	LocalNetwork    bool        `json:"local_network"`
	Nameservers     []string    `json:"nameservers"`
	Cwd             string      `json:"cwd"`
	Env             [][2]string `json:"env"`
	// Claude is set for a run of Claude Code, which boots that tool's own
	// environment.
	Claude *Claude `json:"claude,omitzero"`
	// Request is the command's gb_wire::CommandRequest.
	Request jsontext.Value `json:"request"`
}

// Claude is the contract a run of Claude Code is charged to, and the name of
// the member's conversations on the machine.
type Claude struct {
	Contract      string `json:"contract"`
	Conversations string `json:"conversations"`
}

// Mount is a directory or disk of the member's microVM.
type Mount struct {
	At        string      `json:"at"`
	Source    Source      `json:"source"`
	QuotaMiB  *uint32     `json:"quota_mib"`
	Generated []Generated `json:"generated"`
}

// Generated is a tool's state file the entry writes as Leaf in the mount's
// directory, returned as the run's file numbered Index.
type Generated struct {
	Leaf  string
	Index uint64
}

// MarshalJSONTo writes the pair as Rust's tuple: [leaf, index].
func (g Generated) MarshalJSONTo(enc *jsontext.Encoder) error {
	return json.MarshalEncode(enc, []any{g.Leaf, g.Index})
}

// UnmarshalJSONFrom reads [leaf, index].
func (g *Generated) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	var pair []jsontext.Value
	if err := json.UnmarshalDecode(dec, &pair); err != nil {
		return err
	}
	if len(pair) != 2 {
		return fmt.Errorf("invalid length %d, expected a tuple of size 2", len(pair))
	}
	if err := base.DecodeJSON(pair[0], &g.Leaf); err != nil {
		return err
	}
	return base.DecodeJSON(pair[1], &g.Index)
}

// Source is where a mount's contents come from.
type Source string

const (
	SourceCode        Source = "code"
	SourceCheckout    Source = "checkout"
	SourceBuildCache  Source = "build_cache"
	SourcePrivate     Source = "private"
	SourceArtifacts   Source = "artifacts"
	SourceReadOnly    Source = "read_only"
	SourceStandIn     Source = "stand_in"
	SourceSessionDir  Source = "session_dir"
	SourceSessionFile Source = "session_file"
)

// UnmarshalText refuses other sources.
func (s *Source) UnmarshalText(text []byte) error {
	switch source := Source(text); source {
	case SourceCode, SourceCheckout, SourceBuildCache, SourcePrivate, SourceArtifacts, SourceReadOnly,
		SourceStandIn, SourceSessionDir, SourceSessionFile:
		*s = source
		return nil
	}
	return fmt.Errorf("unknown variant `%s`", text)
}

// ControlKind is the variant of a Control.
type ControlKind string

const (
	// ControlStart offers the run (Start) with its staged files as payload.
	ControlStart ControlKind = "Start"
	// ControlRun asks the runner to run a member process (Run), its stdin
	// as payload.
	ControlRun ControlKind = "Run"
	// ControlOutput is a process's result (Output); the payload is its
	// stdout then its stderr.
	ControlOutput ControlKind = "Output"
	// ControlError is a process that did not run (Error).
	ControlError ControlKind = "Error"
	// ControlCaptureSession asks for a tool's session files
	// (CaptureSession).
	ControlCaptureSession ControlKind = "CaptureSession"
	// ControlSessionCaptured answers it, the archive as payload (none when
	// nothing matched).
	ControlSessionCaptured ControlKind = "SessionCaptured"
	// ControlInterrupt asks the entry to interrupt its work so that a
	// later run resumes it.
	ControlInterrupt ControlKind = "Interrupt"
	ControlStop      ControlKind = "Stop"
	// ControlFinish is the run's result (Finish), the returned files'
	// archive as payload.
	ControlFinish ControlKind = "Finish"
	// ControlFinished acknowledges the result.
	ControlFinished ControlKind = "Finished"
)

// Control is Rust's externally tagged enum: a unit variant is its name as a
// string, the others {"<name>": <contents>}. Only the field of Kind is used.
type Control struct {
	Kind           ControlKind
	Start          Plan
	Run            Run
	Output         Output
	Error          RemoteFailure
	CaptureSession CaptureSession
	Finish         Finish
}

// Run is a member process the Hub asks the runner to run in the microVM.
type Run struct {
	Argv        []string    `json:"argv"`
	Cwd         string      `json:"cwd"`
	Environment [][2]string `json:"environment"`
	Limit       uint64      `json:"limit"`
	TimeoutMS   uint64      `json:"timeout_ms"`
}

// Output is a member process's exit code and how many payload bytes are
// its stdout.
type Output struct {
	Code      int32  `json:"code"`
	StdoutLen uint64 `json:"stdout_len"`
}

// CaptureSession asks for the files of session ID under the session mount
// numbered Index that match Patterns.
type CaptureSession struct {
	Index    uint64   `json:"index"`
	ID       string   `json:"id"`
	Patterns []string `json:"patterns"`
}

// Finish is the run's result.
type Finish struct {
	Usage    *sampling.Usage   `json:"usage,omitempty"`
	Reply    MemberReply       `json:"reply"`
	BootLogs map[string]string `json:"boot_logs,omitempty"`
	// ArtifactsUnsaved is the size of returned files over the limits, whose
	// artifacts the archive leaves out.
	ArtifactsUnsaved *Returned `json:"artifacts_unsaved,omitempty"`
}

// Returned is the size of a run's returned files, its artifacts and sessions.
type Returned struct {
	Bytes   uint64 `json:"bytes"`
	Entries uint64 `json:"entries"`
}

// contents is what the variant holds; nil for a unit variant, false for an
// unknown one.
func (c *Control) contents() (any, bool) {
	switch c.Kind {
	case ControlSessionCaptured, ControlInterrupt, ControlStop, ControlFinished:
		return nil, true
	case ControlStart:
		return &c.Start, true
	case ControlRun:
		return &c.Run, true
	case ControlOutput:
		return &c.Output, true
	case ControlError:
		return &c.Error, true
	case ControlCaptureSession:
		return &c.CaptureSession, true
	case ControlFinish:
		return &c.Finish, true
	}
	return nil, false
}

// MarshalJSONTo writes the control as serde does.
func (c Control) MarshalJSONTo(enc *jsontext.Encoder) error {
	contents, known := c.contents()
	switch {
	case !known:
		return fmt.Errorf("unknown member control `%s`", c.Kind)
	case contents == nil:
		return enc.WriteToken(jsontext.String(string(c.Kind)))
	}
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return err
	}
	if err := enc.WriteToken(jsontext.String(string(c.Kind))); err != nil {
		return err
	}
	if err := json.MarshalEncode(enc, contents); err != nil {
		return err
	}
	return enc.WriteToken(jsontext.EndObject)
}

// UnmarshalJSONFrom reads the control as serde does: a known variant, with
// what its contents require.
func (c *Control) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	var next Control
	var raw jsontext.Value
	if dec.PeekKind() == '"' {
		if err := json.UnmarshalDecode(dec, (*string)(&next.Kind)); err != nil {
			return err
		}
	} else {
		var tagged map[ControlKind]jsontext.Value
		if err := json.UnmarshalDecode(dec, &tagged); err != nil {
			return err
		}
		if len(tagged) != 1 {
			return errors.New("expected a member control with one variant")
		}
		for kind, value := range tagged {
			next.Kind, raw = kind, value
		}
	}
	contents, known := next.contents()
	switch {
	case !known:
		return fmt.Errorf("unknown variant `%s`", next.Kind)
	case (contents == nil) != (raw == nil):
		return fmt.Errorf("invalid type for member control `%s`", next.Kind)
	case contents != nil:
		if err := base.DecodeJSON(raw, contents); err != nil {
			return err
		}
	}
	*c = next
	return nil
}

// RemoteFailure is a failure sent as the text its reader sees:
// {"Command": text} or, for a failure of the runtime, {"Runtime": text}.
type RemoteFailure struct {
	Runtime bool
	Text    string
}

func (f RemoteFailure) variant() string {
	if f.Runtime {
		return "Runtime"
	}
	return "Command"
}

// MarshalJSONTo writes {"Command": text} or {"Runtime": text}.
func (f RemoteFailure) MarshalJSONTo(enc *jsontext.Encoder) error {
	return json.MarshalEncode(enc, map[string]string{f.variant(): f.Text})
}

// UnmarshalJSONFrom reads {"Command": text} or {"Runtime": text}.
func (f *RemoteFailure) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	var tagged map[string]*string
	if err := json.UnmarshalDecode(dec, &tagged); err != nil {
		return err
	}
	for variant, text := range tagged {
		if len(tagged) == 1 && text != nil && (variant == "Command" || variant == "Runtime") {
			*f = RemoteFailure{Runtime: variant == "Runtime", Text: *text}
			return nil
		}
	}
	return errors.New("expected a remote failure")
}

// MemberReply is Rust's Result<CommandReply, RemoteFailure>: {"Ok": reply}
// or {"Err": failure}. Failure is set for Err; otherwise Reply is the
// command's gb_wire::CommandReply.
type MemberReply struct {
	Reply   jsontext.Value
	Failure *RemoteFailure
}

// MarshalJSONTo writes {"Ok": reply} or {"Err": failure}.
func (r MemberReply) MarshalJSONTo(enc *jsontext.Encoder) error {
	if r.Failure != nil {
		return json.MarshalEncode(enc, map[string]*RemoteFailure{"Err": r.Failure})
	}
	return json.MarshalEncode(enc, map[string]jsontext.Value{"Ok": r.Reply})
}

// UnmarshalJSONFrom reads {"Ok": reply} or {"Err": failure}.
func (r *MemberReply) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	var tagged map[string]jsontext.Value
	if err := json.UnmarshalDecode(dec, &tagged); err != nil {
		return err
	}
	ok, isOk := tagged["Ok"]
	failure, isErr := tagged["Err"]
	switch {
	case len(tagged) != 1:
	case isOk && ok.Kind() != 'n':
		*r = MemberReply{Reply: ok.Clone()}
		return nil
	case isErr:
		var f RemoteFailure
		if err := json.Unmarshal(failure, &f); err != nil {
			return err
		}
		*r = MemberReply{Failure: &f}
		return nil
	}
	return errors.New("expected a member reply")
}

var errInvalidPacket = errors.New("invalid member control packet")

// Encode is the packet of control and payload: the JSON's length as a
// big-endian u32, the JSON, then the payload.
func Encode(control Control, payload []byte) ([]byte, error) {
	data, err := json.Marshal(control)
	if err != nil {
		return nil, err
	}
	if len(data) > math.MaxUint32 {
		return nil, errInvalidPacket
	}
	packet := make([]byte, 4, 4+len(data)+len(payload))
	binary.BigEndian.PutUint32(packet, uint32(len(data)))
	return append(append(packet, data...), payload...), nil
}

// Decode is the control of a packet and the payload after it.
func Decode(packet []byte) (Control, []byte, error) {
	var control Control
	if len(packet) < 4 {
		return control, nil, errInvalidPacket
	}
	n, contents := binary.BigEndian.Uint32(packet), packet[4:]
	if uint64(n) > uint64(len(contents)) {
		return control, nil, errInvalidPacket
	}
	if err := json.Unmarshal(contents[:n], &control); err != nil {
		return control, nil, err
	}
	return control, contents[n:], nil
}
