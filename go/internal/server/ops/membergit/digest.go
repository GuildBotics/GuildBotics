package membergit

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
)

// Digest identifies a tuple of strings, integers and tuples ([]any) by the
// SHA-256 of the spelling the Rust host gave it, so names it chose stay
// found: "[a, b]", strings as JSON with every non-ASCII UTF-16 unit escaped.
func Digest(values ...any) string {
	sum := sha256.Sum256([]byte(render(values)))
	return hex.EncodeToString(sum[:])
}

func render(value any) string {
	switch v := value.(type) {
	case []any:
		parts := make([]string, len(v))
		for i, item := range v {
			parts[i] = render(item)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case string:
		encoded, _ := base.CompactJSON(v)
		var ascii strings.Builder
		for _, r := range encoded {
			switch {
			case r < 128:
				ascii.WriteRune(r)
			case r <= 0xffff:
				fmt.Fprintf(&ascii, `\u%04x`, r)
			default:
				r -= 0x10000
				fmt.Fprintf(&ascii, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
			}
		}
		return ascii.String()
	case int:
		return strconv.Itoa(v)
	}
	panic(fmt.Sprintf("membergit: no identity spelling for %T", value))
}
