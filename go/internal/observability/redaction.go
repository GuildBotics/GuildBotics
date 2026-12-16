package observability

// Values cross the shared boundary once, before serialization. Secret
// discovery belongs to the host; recording never opens a keychain.

import (
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// MaxSharedTextChars bounds every text of a shared record.
const MaxSharedTextChars = 500

var localOnly = []string{"stdout", "stderr", "prompt", "response", "messages"}

// Redactor is a snapshot of the indexed secrets visible to the recording
// host. Its zero value masks nothing. It holds secret material: do not
// print it.
type Redactor struct {
	secrets []string
}

// NewRedactor ignores short values in shared records to avoid masking common
// words and IDs.
func NewRedactor(values []string) Redactor {
	return RedactorWithMinLength(values, 8)
}

// RedactorWithMinLength uses a boundary-specific minimum, such as four
// characters for memory.
func RedactorWithMinLength(values []string, minimumChars int) Redactor {
	var secrets []string
	for _, v := range values {
		if utf8.RuneCountInString(v) >= minimumChars {
			secrets = append(secrets, v)
		}
	}
	sort.SliceStable(secrets, func(i, j int) bool {
		return utf8.RuneCountInString(secrets[i]) > utf8.RuneCountInString(secrets[j])
	})
	deduped := secrets[:0]
	for i, v := range secrets {
		if i == 0 || v != secrets[i-1] {
			deduped = append(deduped, v)
		}
	}
	return Redactor{deduped}
}

// Union preserves longest-first masking across two secret snapshots.
func (r Redactor) Union(other Redactor) Redactor {
	return RedactorWithMinLength(slices.Concat(r.secrets, other.secrets), 0)
}

func (r Redactor) mask(text string) string {
	for _, secret := range r.secrets {
		text = strings.ReplaceAll(text, secret, "***")
	}
	return text
}

// Text masks text and bounds it for a shared record.
func (r Redactor) Text(text string) string {
	return takeChars(r.mask(text), MaxSharedTextChars)
}

// TextTail masks before keeping the most recent part of a diagnostic log.
func (r Redactor) TextTail(text string) string {
	chars := []rune(r.mask(text))
	return string(chars[max(len(chars)-MaxSharedTextChars, 0):])
}

// Local masks a local transcript without dropping its request/response
// detail. The shared projection remains governed by Redact and Text.
func (r Redactor) Local(value any) any {
	switch v := value.(type) {
	case string:
		return r.mask(v)
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = r.Local(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			out[k] = r.Local(item)
		}
		return out
	}
	return value
}

// Redact masks and bounds every text of value, leaving out local-only keys.
func (r Redactor) Redact(value any) any {
	switch v := value.(type) {
	case string:
		return r.Text(v)
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = r.Redact(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			if !slices.Contains(localOnly, k) {
				out[k] = r.Redact(item)
			}
		}
		return out
	}
	return value
}
