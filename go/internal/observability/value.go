package observability

// The records are JSON values as base reads them (nil, bool, string, the
// integers, float64, []any and map[string]any), indexed as serde_json's
// Value is: a missing member, or a member of a value that is not an object,
// is null.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
)

// get is v[key] for each key in turn: null unless v is an object holding it.
func get(v any, keys ...string) any {
	for _, key := range keys {
		object, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = object[key]
	}
	return v
}

// lookup is v.get(key): whether v is an object holding key.
func lookup(v any, key string) (any, bool) {
	object, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	item, ok := object[key]
	return item, ok
}

// asString is as_str.
func asString(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

// asText is as_str().unwrap_or("").
func asText(v any) string {
	s, _ := v.(string)
	return s
}

// str is v[key] as a string, empty when it is not one.
func str(v any, key string) string {
	return asText(get(v, key))
}

func asObject(v any) (map[string]any, bool) {
	object, ok := v.(map[string]any)
	return object, ok
}

func asArray(v any) ([]any, bool) {
	items, ok := v.([]any)
	return items, ok
}

func isObject(v any) bool { _, ok := v.(map[string]any); return ok }
func isArray(v any) bool  { _, ok := v.([]any); return ok }

// asU64 is as_u64: a non-negative integer.
func asU64(v any) (uint64, bool) {
	switch n := v.(type) {
	case uint64:
		return n, true
	case int64:
		return uint64(n), n >= 0
	case int:
		return uint64(n), n >= 0
	}
	return 0, false
}

func isU64(v any) bool { _, ok := asU64(v); return ok }

// asI64 is as_i64: an integer that fits.
func asI64(v any) (int64, bool) {
	switch n := v.(type) {
	case uint64:
		return int64(n), n <= math.MaxInt64
	case int64:
		return n, true
	case int:
		return int64(n), true
	}
	return 0, false
}

func eqStr(v any, s string) bool { t, ok := v.(string); return ok && t == s }
func eqBool(v any, b bool) bool  { x, ok := v.(bool); return ok && x == b }
func eqU64(v any, n uint64) bool { u, ok := asU64(v); return ok && u == n }
func isNumber(v any) (kind int) { // 1 integer, 2 float, 0 not a number
	if _, ok := asI64(v); ok {
		return 1
	}
	if _, ok := asU64(v); ok {
		return 1
	}
	if _, ok := v.(float64); ok {
		return 2
	}
	return 0
}

// equal is serde_json's Value == Value: integers and floats differ.
func equal(a, b any) bool {
	if ka, kb := isNumber(a), isNumber(b); ka != 0 || kb != 0 {
		if ka != kb {
			return false
		}
		if ka == 2 {
			return a.(float64) == b.(float64)
		}
		ia, aSigned := asI64(a)
		ib, bSigned := asI64(b)
		if aSigned && bSigned {
			return ia == ib
		}
		ua, _ := asU64(a)
		ub, _ := asU64(b)
		return !aSigned && !bSigned && ua == ub
	}
	switch x := a.(type) {
	case nil:
		return b == nil
	case bool:
		return eqBool(b, x)
	case string:
		return eqStr(b, x)
	case []any:
		y, ok := b.([]any)
		return ok && slices.EqualFunc(x, y, equal)
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			if w, ok := y[k]; !ok || !equal(v, w) {
				return false
			}
		}
		return true
	}
	return false
}

// clone copies v deeply.
func clone(v any) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = clone(item)
		}
		return out
	case map[string]any:
		return cloneObject(x)
	}
	return v
}

// cloneObject copies an object deeply; nil copies as an empty one.
func cloneObject(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, item := range m {
		out[k] = clone(item)
	}
	return out
}

// compact is serde_json's to_string of a value base can write.
func compact(v any) string {
	text, err := base.CompactJSON(v)
	if err != nil {
		panic(err) // Only values built of JSON values reach here.
	}
	return text
}

// newID is a random (version 4) UUID's 32 hexadecimal digits.
func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return hex.EncodeToString(b[:])
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// lines is Rust's str::lines: split at "\n", a "\r" before it dropped, and
// no empty line after a final newline.
func lines(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	for i, line := range parts {
		parts[i] = strings.TrimSuffix(line, "\r")
	}
	return parts
}

// takeChars is the first n characters of s.
func takeChars(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

// firstNonEmpty is the first of values that is not empty.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// hasExtension is Rust's path.extension() == Some(ext): the name's part
// after its last dot, where the dot does not start the name.
func hasExtension(path, ext string) bool {
	name := filepath.Base(path)
	i := strings.LastIndexByte(name, '.')
	return i > 0 && name != ".." && name[i+1:] == ext
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// readableChildren lists a directory for display scans, which keep the
// readable siblings when a directory or an entry fails.
func readableChildren(path string) []string {
	entries, _ := os.ReadDir(path)
	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		paths = append(paths, filepath.Join(path, entry.Name()))
	}
	return paths
}

// children lists a directory, none when it is missing.
func children(path string) ([]string, error) {
	entries, err := os.ReadDir(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		paths = append(paths, filepath.Join(path, entry.Name()))
	}
	return paths, nil
}

// childrenInside is children for a recovery, which decides from what it
// finds: a directory outside the workspace's .guildbotics fails as one whose
// entries cannot be inspected does, naming it, and an entry a link leads
// outside to is left out.
func childrenInside(workspace, path string) ([]string, error) {
	var inside []string
	err := base.CheckInside(workspace, path)
	if err == nil {
		var paths []string
		paths, err = children(path)
		for _, entry := range paths {
			info, failed := os.Lstat(entry)
			if failed != nil {
				err = failed
				break
			}
			if info.Mode()&fs.ModeSymlink != 0 {
				if failed := base.CheckInside(workspace, entry); failed != nil {
					slog.Warn("recovery leaves out " + entry + ": " + failed.Error())
					continue
				}
			}
			inside = append(inside, entry)
		}
	}
	if failed, ok := errors.AsType[*fs.PathError](err); ok {
		return nil, &base.PathProblem{Kind: base.PathUnavailable, Path: path, Err: failed}
	}
	if err != nil {
		return nil, &base.PathProblem{Kind: base.PathLink, Path: path, Err: err}
	}
	return inside, nil
}

// anyAsBase reads every Go any as base.ParseJSON does, keeping integers
// apart from floats.
var anyAsBase = json.WithUnmarshalers(json.UnmarshalFromFunc(func(dec *jsontext.Decoder, v *any) error {
	raw, err := dec.ReadValue()
	if err != nil {
		return err
	}
	*v, err = base.ParseJSON(raw)
	return err
}))

// decodeRecord reads the next object of dec into v, which holds the
// defaults of the members the object may lack, as serde's derived
// Deserialize did: the required members present and not null, and with
// strict no unknown member.
func decodeRecord(dec *jsontext.Decoder, v any, strict bool, required ...string) error {
	raw, err := dec.ReadValue()
	if err != nil {
		return err
	}
	var members map[string]jsontext.Value
	if err := json.Unmarshal(raw, &members); err != nil {
		return err
	}
	for _, name := range required {
		if value, ok := members[name]; !ok || value.Kind() == 'n' {
			return fmt.Errorf("missing field `%s`", name)
		}
	}
	return json.Unmarshal(raw, v, anyAsBase, json.RejectUnknownMembers(strict))
}

// variant reads the next string of dec into v when it is one of variants,
// as serde reads a unit enum.
func variant[T ~string](dec *jsontext.Decoder, v *T, variants ...T) error {
	var text string
	if err := json.UnmarshalDecode(dec, &text); err != nil {
		return err
	}
	if !slices.Contains(variants, T(text)) {
		return fmt.Errorf("unknown variant `%s`", text)
	}
	*v = T(text)
	return nil
}

// strMapValue is a map of strings as a JSON object.
func strMapValue(m map[string]string) map[string]any {
	object := make(map[string]any, len(m))
	for k, v := range m {
		object[k] = v
	}
	return object
}
