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
	secrets, arguments []string
}

const minSecretChars = 8

// NewRedactor ignores short values in shared records to avoid masking common
// words and IDs.
func NewRedactor(values []string) Redactor {
	return RedactorWithMinLength(values, minSecretChars)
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
	return Redactor{secrets: deduped}
}

// Union preserves longest-first masking across two secret snapshots.
func (r Redactor) Union(other Redactor) Redactor {
	combined := RedactorWithMinLength(slices.Concat(r.secrets, other.secrets), 0)
	combined.arguments = slices.Concat(r.arguments, other.arguments)
	return combined
}

// WithArguments also hides echoed arguments and named values in runtime
// diagnostics. Unlike secrets, short arguments may be part of ordinary words.
func (r Redactor) WithArguments(args []string) Redactor {
	values := slices.Clip(args)
	for _, arg := range args {
		if _, value, ok := strings.Cut(arg, "="); ok {
			values = append(values, value)
		}
	}
	args = RedactorWithMinLength(values, 1).secrets
	split := len(args)
	for i, arg := range args {
		if utf8.RuneCountInString(arg) < minSecretChars {
			split = i
			break
		}
	}
	return r.Union(Redactor{secrets: args[:split], arguments: args[split:]})
}

func maskArgument(text, arg string) string {
	// Keep ASCII identifiers and paths intact. A separator can prefix a
	// component (./a) but does not join a trailing period to a name.
	alnum := func(i int) bool {
		if i < 0 || i >= len(text) {
			return false
		}
		c := text[i]
		return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
	}
	joined := func(edge, step int) bool {
		next := edge + step
		if text[edge] >= utf8.RuneSelf || next < 0 || next >= len(text) {
			return false
		}
		return alnum(next) || strings.ContainsRune(`_./\-`, rune(text[next])) && (step < 0 || alnum(next+step))
	}
	var out strings.Builder
	start := 0
	for i := 0; i < len(text); {
		offset := strings.Index(text[i:], arg)
		if offset < 0 {
			break
		}
		i += offset
		end := i + len(arg)
		if !joined(i, -1) && !joined(end-1, 1) {
			out.WriteString(text[start:i])
			out.WriteString("***")
			start = end
		}
		i = end
	}
	if start == 0 {
		return text
	}
	out.WriteString(text[start:])
	return out.String()
}

func (r Redactor) mask(text string) string {
	for _, secret := range r.secrets {
		text = strings.ReplaceAll(text, secret, "***")
	}
	for _, arg := range r.arguments {
		text = maskArgument(text, arg)
	}
	return text
}

// StreamCut returns the byte boundary before a possible split secret.
// Check longer candidates before consuming a complete shorter match.
// The caller must still mask both parts before recording them.
func (r Redactor) StreamCut(text string) int {
next:
	for i := 0; i < len(text); {
		for _, secret := range r.secrets {
			if secret == "" {
				continue
			}
			if strings.HasPrefix(text[i:], secret) {
				i += len(secret)
				continue next
			}
			if strings.HasPrefix(secret, text[i:]) {
				return i
			}
		}
		i++
	}
	return len(text)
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
