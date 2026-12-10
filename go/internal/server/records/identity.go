package records

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"guildbotics/go/internal/base"
)

// The identities are each generated once, on first use, and the one already
// on disk always wins. Neither authenticates anything.

const deviceLockTimeout = 5 * time.Second

// WorkspaceIdentity names one workspace wherever it is
// (<workspace>/.guildbotics/state/workspace.json).
type WorkspaceIdentity struct {
	SchemaVersion *uint64 `json:"schema_version"`
	WorkspaceID   string  `json:"workspace_id"`
	CreatedAt     string  `json:"created_at"`
}

// DeviceIdentity names this machine (<machine root>/data/device.json, never
// shared).
type DeviceIdentity struct {
	SchemaVersion *uint64 `json:"schema_version"`
	DeviceID      string  `json:"device_id"`
	DisplayName   string  `json:"display_name"`
	OS            string  `json:"os"`
}

func (w *WorkspaceIdentity) check() error {
	if err := checkCommon(w.SchemaVersion, w.WorkspaceID); err != nil {
		return err
	}
	if _, ok := base.ParseTimestamp(w.CreatedAt); !ok {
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

func checkCommon(schema *uint64, id string) error {
	if schema != nil && (*schema < 1 || *schema > base.SharedRecordSchemaVersion) {
		return fmt.Errorf("schema_version must be between 1 and %d, got %d", base.SharedRecordSchemaVersion, *schema)
	}
	if !isUUID(id) {
		return fmt.Errorf("%q is not a UUID", id)
	}
	return nil
}

// readIdentity reads the record at path into r, false before it is
// created; a record in another shape is refused rather than read as this
// one.
func readIdentity[R interface{ check() error }](path string, r R) (bool, error) {
	text, found, err := base.ReadIfPresent(path)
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

func schema() *uint64 {
	version := uint64(base.SharedRecordSchemaVersion)
	return &version
}

// WorkspaceIdentityPath is where workspace keeps its identity.
func WorkspaceIdentityPath(workspace string) string {
	return filepath.Join(workspace, ".guildbotics", "state", "workspace.json")
}

// ReadWorkspaceIdentity is the workspace's identity, if it has one yet.
func ReadWorkspaceIdentity(workspace string) (WorkspaceIdentity, bool, error) {
	var identity WorkspaceIdentity
	found, err := readIdentity(WorkspaceIdentityPath(workspace), &identity)
	return identity, found, err
}

// EnsureWorkspaceIdentity is the workspace's identity, created at now on
// first use through the shared writes of the identity root and workspace.
func EnsureWorkspaceIdentity(identityRoot, workspace string, now time.Time) (WorkspaceIdentity, error) {
	path := WorkspaceIdentityPath(workspace)
	var identity WorkspaceIdentity
	err := base.NewSharedWrites(identityRoot, workspace).At(path, func(w *base.Writer) error {
		found, err := readIdentity(path, &identity)
		if err != nil || found {
			return err
		}
		identity = WorkspaceIdentity{schema(), newUUID7(now), base.FormatUTC(now, "2006-01-02T15:04:05.000000Z")}
		return w.WriteJSON(path, identity)
	})
	return identity, err
}

// EnsureDeviceIdentity is this machine's identity (data is <machine
// root>/data), created at now on first use and named after the host, so
// setup never has to ask for a name. The decision is made under the lock
// that writes, so two processes starting together never differ.
func EnsureDeviceIdentity(data string, now time.Time) (DeviceIdentity, error) {
	path := filepath.Join(data, "device.json")
	var identity DeviceIdentity
	if found, err := readIdentity(path, &identity); err != nil || found {
		return identity, err
	}
	lock, err := base.HoldLock(filepath.Join(data, "run", "device-identity.lock"), deviceLockTimeout)
	if err != nil {
		return identity, err
	}
	defer lock.Release()
	if found, err := readIdentity(path, &identity); err != nil || found {
		return identity, err
	}
	identity = DeviceIdentity{schema(), newUUID7(now), displayName(), currentOS()}
	text, err := base.DumpSharedJSON(identity)
	if err != nil {
		return identity, err
	}
	return identity, base.AtomicWrite(path, []byte(text))
}

func currentOS() string {
	if runtime.GOOS == "darwin" {
		return "macos"
	}
	if runtime.GOOS == "windows" {
		return "windows"
	}
	return "linux"
}

func displayName() string {
	host, _ := os.Hostname()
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
