package workspace

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"guildbotics/go/internal/base"
)

// The identities of a workspace and of this machine are each generated
// once, on first use, and the one already on disk always wins. Neither
// authenticates anything.

const deviceLockTimeout = 5 * time.Second

// WorkspaceIdentity names one workspace wherever it is
// (<workspace>/.guildbotics/state/workspace.json).
type WorkspaceIdentity struct {
	// SchemaVersion is the current version when a record leaves it out.
	SchemaVersion uint64 `json:"schema_version,omitzero"`
	WorkspaceID   string `json:"workspace_id"`
	CreatedAt     string `json:"created_at"`
}

// DeviceIdentity names this machine (<machine root>/data/device.json, never
// shared).
type DeviceIdentity struct {
	// SchemaVersion is the current version when a record leaves it out.
	SchemaVersion uint64 `json:"schema_version,omitzero"`
	DeviceID      string `json:"device_id"`
	DisplayName   string `json:"display_name"`
	// OS is "macos", "windows" or "linux".
	OS string `json:"os"`
}

func (w *WorkspaceIdentity) check() error {
	if err := checkCommon(w.SchemaVersion, w.WorkspaceID); err != nil {
		return err
	}
	if !isoTimestamp(w.CreatedAt) {
		return fmt.Errorf("%q is not an ISO 8601 timestamp", w.CreatedAt)
	}
	return nil
}

func (d *DeviceIdentity) check() error {
	if err := checkCommon(d.SchemaVersion, d.DeviceID); err != nil {
		return err
	}
	if d.DisplayName == "" {
		return errors.New("display_name is empty")
	}
	if d.OS != "macos" && d.OS != "windows" && d.OS != "linux" {
		return fmt.Errorf("%q is not an operating system", d.OS)
	}
	return nil
}

func checkCommon(schema uint64, id string) error {
	if schema < 1 || schema > base.SharedRecordSchemaVersion {
		return fmt.Errorf("schema_version must be between 1 and %d, got %d", base.SharedRecordSchemaVersion, schema)
	}
	if !isUUID(id) {
		return fmt.Errorf("%q is not a UUID", id)
	}
	return nil
}

// readIdentity reads the record at path into r, false before it is
// created; a record in another shape is refused rather than read as this
// one.
func readIdentity[R interface{ check() error }](read func(string) ([]byte, bool, error), path string, r R) (bool, error) {
	text, found, err := read(path)
	if err != nil || !found {
		return false, err
	}
	if err := base.DecodeJSON(text, r, json.RejectUnknownMembers(true)); err != nil {
		return false, fmt.Errorf("%s is not a valid record: %w", path, err)
	}
	if err := r.check(); err != nil {
		return false, fmt.Errorf("%s is not a valid record: %w", path, err)
	}
	return true, nil
}

// WorkspaceIdentityPath is where workspace keeps its identity.
func WorkspaceIdentityPath(workspace string) string {
	return filepath.Join(workspace, ".guildbotics", "state", "workspace.json")
}

// ReadWorkspaceIdentity is the workspace's identity, if it has one yet,
// read without changing the workspace.
func ReadWorkspaceIdentity(workspace string) (WorkspaceIdentity, bool, error) {
	identity := WorkspaceIdentity{SchemaVersion: base.SharedRecordSchemaVersion}
	found, err := readIdentity(base.WorkspaceArea(workspace).ReadIfPresent, WorkspaceIdentityPath(workspace), &identity)
	return identity, found, err
}

// EnsureWorkspaceIdentity is the workspace's identity, created at now on
// first use. It is decided under the shared write lock of the identity root
// and the workspace, so two processes starting together never differ.
func EnsureWorkspaceIdentity(identityRoot, workspace string, now time.Time) (WorkspaceIdentity, error) {
	if identity, found, err := ReadWorkspaceIdentity(workspace); err != nil || found {
		return identity, err
	}
	path := WorkspaceIdentityPath(workspace)
	identity := WorkspaceIdentity{SchemaVersion: base.SharedRecordSchemaVersion}
	err := base.NewSharedWrites(identityRoot, workspace).At(path, func(w *base.Writer) error {
		found, err := readIdentity(base.WorkspaceArea(workspace).ReadIfPresent, path, &identity)
		if err != nil || found {
			return err
		}
		identity.WorkspaceID = newUUID7(now)
		identity.CreatedAt = base.FormatUTC(now, "2006-01-02T15:04:05.000000Z")
		return w.WriteJSON(path, identity)
	})
	return identity, err
}

// EnsureDeviceIdentity is this machine's identity (data is <machine
// root>/data), created at now on first use and named name (MachineName),
// so setup never has to ask for one. The decision is made under the lock
// that writes, so two processes starting together never differ.
func EnsureDeviceIdentity(data, name string, now time.Time) (DeviceIdentity, error) {
	path := filepath.Join(data, "device.json")
	identity := DeviceIdentity{SchemaVersion: base.SharedRecordSchemaVersion}
	if found, err := readIdentity(base.ReadIfPresent, path, &identity); err != nil || found {
		return identity, err
	}
	lock, err := base.HoldLock(filepath.Join(data, "run", "device-identity.lock"), deviceLockTimeout)
	if err != nil {
		return identity, err
	}
	defer lock.Release()
	if found, err := readIdentity(base.ReadIfPresent, path, &identity); err != nil || found {
		return identity, err
	}
	identity.DeviceID, identity.DisplayName, identity.OS = newUUID7(now), name, currentOS()
	text, err := base.DumpSharedJSON(identity)
	if err != nil {
		return identity, err
	}
	return identity, base.AtomicWrite(path, []byte(text))
}

func currentOS() string {
	switch runtime.GOOS {
	case "darwin":
		return "macos"
	case "windows":
		return "windows"
	}
	return "linux"
}

// MachineName is the name a new machine identity gets: the host's name up
// to its first dot. Windows names it by COMPUTERNAME, read through env, as
// os.Hostname there is the DNS name.
func MachineName(env base.LookupEnv) string {
	var host string
	if runtime.GOOS == "windows" {
		host, _ = env("COMPUTERNAME")
	} else {
		host, _ = os.Hostname()
	}
	if short, _, _ := strings.Cut(host, "."); short != "" {
		return short
	}
	return "GuildBotics device"
}

// newUUID7 is a UUID version 7 at now, so listings of records stay roughly
// chronological.
func newUUID7(now time.Time) string {
	var u [16]byte
	rand.Read(u[6:])
	ms := uint64(now.UnixMilli())
	for i := range 6 {
		u[i] = byte(ms >> (40 - 8*i))
	}
	u[6] = u[6]&0x0f | 0x70
	u[8] = u[8]&0x3f | 0x80
	h := hex.EncodeToString(u[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// isUUID reads a UUID in the forms the Rust uuid crate reads: hyphenated,
// simple, braced or as a URN.
func isUUID(s string) bool {
	if rest, ok := strings.CutPrefix(s, "urn:uuid:"); ok {
		s = rest
	} else if len(s) == 38 && s[0] == '{' && s[37] == '}' {
		s = s[1:37]
	}
	if len(s) == 36 {
		for _, i := range []int{8, 13, 18, 23} {
			if s[i] != '-' {
				return false
			}
		}
		s = s[:8] + s[9:13] + s[14:18] + s[19:23] + s[24:]
	}
	_, err := hex.DecodeString(s)
	return len(s) == 32 && err == nil
}

// isoTimestamp says whether value is an ISO 8601 date, with or without a
// time and an offset, in the forms Python's datetime.fromisoformat reads:
// an extended or basic date, then any one character and a time, the
// offset Z or ±hh[[:]mm[[:]ss]].
func isoTimestamp(value string) bool {
	value = strings.TrimFunc(value, unicode.IsSpace)
	date, clock, timed := value, "", false
	for _, width := range []int{10, 8} {
		if width < len(value) && utf8.RuneStart(value[width]) && parses(value[:width], "2006-01-02", "20060102") {
			_, size := utf8.DecodeRuneInString(value[width:])
			date, clock, timed = value[:width], value[width+size:], true
			break
		}
	}
	if !parses(date, "2006-01-02", "20060102") {
		return false
	}
	if !timed {
		return true
	}
	offset := ""
	if i := strings.IndexAny(clock, "+-Z"); i >= 0 {
		clock, offset = clock[:i], clock[i:]
	}
	// Go reads a fraction after the seconds without the layout naming it.
	if !parses(clock, "15:04:05", "15:04", "150405", "1504") {
		return false
	}
	if offset == "" || offset == "Z" {
		return true
	}
	if offset[0] == 'Z' {
		return false
	}
	rest := offset[1:]
	digits := strings.ReplaceAll(rest, ":", "")
	if len(digits) != 2 && len(digits) != 4 && len(digits) != 6 || strings.Trim(digits, "0123456789") != "" {
		return false
	}
	for i := 2; i < len(rest) && rest != digits; i += 3 {
		if rest[i] != ':' {
			return false
		}
	}
	return true
}

// parses says whether one of the layouts reads value whole.
func parses(value string, layouts ...string) bool {
	return slices.ContainsFunc(layouts, func(layout string) bool {
		_, err := time.Parse(layout, value)
		return err == nil
	})
}
