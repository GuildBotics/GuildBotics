package base

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

// URL is a URL as browsers parse it: the WHATWG URL Standard as the Rust url
// crate 2.5 implements it. net/url follows RFC 3986 and gives other answers
// for hosts (`127.1`, `LOCALHOST`, IDNA), backslashes, tabs and dot segments.
type URL struct {
	scheme, username, password string
	host                       string // serialized; "" when null or empty
	hostKind                   urlHostKind
	port                       int      // -1 when absent or the scheme's default
	path                       []string // segments, unless opaque
	opaque                     string   // the path of a URL that cannot be a base
	isOpaque                   bool
	query, fragment            string
	hasQuery, hasFragment      bool
}

type urlHostKind int

const (
	urlHostNull urlHostKind = iota // no `//` authority
	urlHostEmpty
	urlHostSet
)

var (
	errURLEmptyHost           = errors.New("empty host")
	errURLIDNA                = errors.New("invalid international domain name")
	errURLPort                = errors.New("invalid port number")
	errURLIPv4                = errors.New("invalid IPv4 address")
	errURLIPv6                = errors.New("invalid IPv6 address")
	errURLDomainCharacter     = errors.New("invalid domain character")
	errURLRelativeWithoutBase = errors.New("relative URL without a base")
	errURLCannotBeABase       = errors.New("relative URL with a cannot-be-a-base base")
)

// ParseURL parses an absolute URL.
func ParseURL(input string) (*URL, error) { return parseURL(input, nil) }

// Join resolves ref against u, as a browser resolves a link on u's page.
func (u *URL) Join(ref string) (*URL, error) { return parseURL(ref, u) }

// Scheme is the lowercase scheme, without the colon.
func (u *URL) Scheme() string { return u.scheme }

// Username is the percent-encoded user name, or "".
func (u *URL) Username() string { return u.username }

// Password is the percent-encoded password, or "" when there is none.
func (u *URL) Password() string { return u.password }

// Host is the serialized host (IPv6 in brackets), or "" when there is none.
func (u *URL) Host() string { return u.host }

// PortOrDefault is the port, or the scheme's default; false when neither.
func (u *URL) PortOrDefault() (int, bool) {
	if u.port >= 0 {
		return u.port, true
	}
	port := urlDefaultPort(u.scheme)
	return port, port >= 0
}

// Path is the serialized path.
func (u *URL) Path() string {
	if u.isOpaque {
		return u.opaque
	}
	var b strings.Builder
	for _, segment := range u.path {
		b.WriteByte('/')
		b.WriteString(segment)
	}
	return b.String()
}

// Query is the percent-encoded query without its `?`; false when absent.
func (u *URL) Query() (string, bool) { return u.query, u.hasQuery }

// Fragment is the percent-encoded fragment without its `#`; false when
// absent.
func (u *URL) Fragment() (string, bool) { return u.fragment, u.hasFragment }

// String is the serialization of u.
func (u *URL) String() string {
	var b strings.Builder
	b.WriteString(u.scheme)
	b.WriteByte(':')
	if u.hostKind != urlHostNull {
		b.WriteString("//")
		if u.username != "" || u.password != "" {
			b.WriteString(u.username)
			if u.password != "" {
				b.WriteByte(':')
				b.WriteString(u.password)
			}
			b.WriteByte('@')
		}
		b.WriteString(u.host)
		if u.port >= 0 {
			b.WriteByte(':')
			b.WriteString(strconv.Itoa(u.port))
		}
	} else if !u.isOpaque && len(u.path) > 1 && u.path[0] == "" {
		// Keeps a leading empty segment from reading as a host.
		b.WriteString("/.")
	}
	b.WriteString(u.Path())
	if u.hasQuery {
		b.WriteByte('?')
		b.WriteString(u.query)
	}
	if u.hasFragment {
		b.WriteByte('#')
		b.WriteString(u.fragment)
	}
	return b.String()
}

// Origin is the ASCII serialization of u's origin: `scheme://host[:port]`,
// or "null" for an opaque origin.
func (u *URL) Origin() string {
	origin, _ := u.origin()
	return origin
}

// SameOrigin reports whether u and v have the same origin. Opaque origins
// are never the same.
func (u *URL) SameOrigin(v *URL) bool {
	a, tuple := u.origin()
	b, _ := v.origin()
	return tuple && a == b
}

func (u *URL) origin() (string, bool) {
	switch u.scheme {
	case "blob":
		if inner, err := ParseURL(u.Path()); err == nil {
			return inner.origin()
		}
	case "ftp", "http", "https", "ws", "wss":
		if u.port < 0 {
			return u.scheme + "://" + u.host, true
		}
		return u.scheme + "://" + u.host + ":" + strconv.Itoa(u.port), true
	}
	return "null", false
}

// QueryPairs decodes the query as application/x-www-form-urlencoded.
func (u *URL) QueryPairs() [][2]string {
	var pairs [][2]string
	for part := range strings.SplitSeq(u.query, "&") {
		if part == "" {
			continue
		}
		name, value, _ := strings.Cut(part, "=")
		pairs = append(pairs, [2]string{urlFormDecode(name), urlFormDecode(value)})
	}
	return pairs
}

// AppendQueryPair appends `name=value`, form-urlencoded, to the query.
func (u *URL) AppendQueryPair(name, value string) {
	if u.query != "" {
		u.query += "&"
	}
	u.hasQuery = true
	u.query += urlFormEncode(name) + "=" + urlFormEncode(value)
}

// FormURLEncode writes pairs, in order, as an
// application/x-www-form-urlencoded body.
func FormURLEncode(pairs [][2]string) string {
	encoded := make([]string, len(pairs))
	for i, pair := range pairs {
		encoded[i] = urlFormEncode(pair[0]) + "=" + urlFormEncode(pair[1])
	}
	return strings.Join(encoded, "&")
}

// ClearCredentials removes the user name and password.
func (u *URL) ClearCredentials() {
	u.username, u.password = "", ""
}

func (u *URL) special() bool { return urlDefaultPort(u.scheme) >= 0 || u.scheme == "file" }

func (u *URL) copyAuthority(base *URL) {
	u.username, u.password = base.username, base.password
	u.host, u.hostKind, u.port = base.host, base.hostKind, base.port
}

func (u *URL) setEmptyHost() { u.host, u.hostKind = "", urlHostEmpty }

// popPath removes the last segment; a file URL keeps a drive letter.
func (u *URL) popPath() {
	if n := len(u.path); n > 0 && !(u.scheme == "file" && urlNormalizedDriveLetter(u.path[n-1])) {
		u.path = u.path[:n-1]
	}
}

type urlState int

const (
	urlSchemeStart urlState = iota
	urlScheme
	urlNoScheme
	urlSpecialRelativeOrAuthority
	urlPathOrAuthority
	urlRelative
	urlRelativeSlash
	urlSpecialAuthoritySlashes
	urlSpecialAuthorityIgnoreSlashes
	urlAuthority
	urlHost
	urlPort
	urlFile
	urlFileSlash
	urlFileHost
	urlPathStart
	urlPath
	urlOpaquePath
	urlQuery
	urlFragment
)

const urlEOF = -1

// parseURL is the basic URL parser of the URL Standard, where the url crate
// differs from it: a file URL drops a host before a drive letter and its
// leading empty segments, a port ends at `\` in any scheme, and the path
// percent-encode set leaves `^` alone.
func parseURL(input string, base *URL) (*URL, error) {
	input = strings.TrimFunc(input, func(r rune) bool { return r <= ' ' })
	in := []rune(strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(input))
	u := &URL{port: -1}
	var buf []rune
	atSign, inBrackets, passwordSeen := false, false, false
	state := urlSchemeStart
	next := func(p int) rune {
		if p+1 < len(in) {
			return in[p+1]
		}
		return urlEOF
	}
	for p := 0; ; p++ {
		c := rune(urlEOF)
		if p < len(in) {
			c = in[p]
		}
		slash := c == '/' || (c == '\\' && u.special())
		hostEnd := c == urlEOF || slash || c == '?' || c == '#'
		switch state {
		case urlSchemeStart:
			if urlASCIIAlpha(c) {
				buf = append(buf, urlASCIILower(c))
				state = urlScheme
			} else {
				state, p = urlNoScheme, p-1
			}
		case urlScheme:
			switch {
			case urlASCIIAlpha(c) || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.':
				buf = append(buf, urlASCIILower(c))
			case c == ':':
				u.scheme, buf = string(buf), buf[:0]
				switch {
				case u.scheme == "file":
					state = urlFile
				case u.special() && base != nil && base.scheme == u.scheme:
					state = urlSpecialRelativeOrAuthority
				case u.special():
					state = urlSpecialAuthoritySlashes
				case next(p) == '/':
					state, p = urlPathOrAuthority, p+1
				default:
					u.isOpaque, state = true, urlOpaquePath
				}
			default:
				buf, state, p = buf[:0], urlNoScheme, -1
			}
		case urlNoScheme:
			switch {
			case base == nil:
				return nil, errURLRelativeWithoutBase
			case base.isOpaque && c != '#':
				return nil, errURLCannotBeABase
			case base.isOpaque:
				u.scheme, u.isOpaque, u.opaque = base.scheme, true, base.opaque
				u.query, u.hasQuery = base.query, base.hasQuery
				u.hasFragment, state = true, urlFragment
			case base.scheme != "file":
				u.scheme, state, p = base.scheme, urlRelative, p-1
			default:
				state, p = urlFile, p-1
			}
		case urlSpecialRelativeOrAuthority:
			if c == '/' && next(p) == '/' {
				state, p = urlSpecialAuthorityIgnoreSlashes, p+1
			} else {
				state, p = urlRelative, p-1
			}
		case urlPathOrAuthority:
			if c == '/' {
				state = urlAuthority
			} else {
				state, p = urlPath, p-1
			}
		case urlRelative:
			if c == '/' || c == '\\' { // `\` in any scheme, as in the url crate.
				state = urlRelativeSlash
				break
			}
			u.copyAuthority(base)
			u.path = append([]string(nil), base.path...)
			u.query, u.hasQuery = base.query, base.hasQuery
			switch c {
			case '?':
				u.query, u.hasQuery, state = "", true, urlQuery
			case '#':
				u.hasFragment, state = true, urlFragment
			case urlEOF:
			default:
				u.query, u.hasQuery = "", false
				if n := len(u.path); n > 0 {
					u.path = u.path[:n-1]
				}
				state, p = urlPath, p-1
			}
		case urlRelativeSlash:
			switch {
			case c == '/' && in[p-1] == '/' && !u.special():
				state = urlAuthority
			case c == '/' || c == '\\':
				state = urlSpecialAuthorityIgnoreSlashes
			default:
				u.copyAuthority(base)
				state, p = urlPath, p-1
			}
		case urlSpecialAuthoritySlashes:
			if c == '/' && next(p) == '/' {
				state, p = urlSpecialAuthorityIgnoreSlashes, p+1
			} else {
				state, p = urlSpecialAuthorityIgnoreSlashes, p-1
			}
		case urlSpecialAuthorityIgnoreSlashes:
			if c != '/' && c != '\\' {
				state, p = urlAuthority, p-1
			}
		case urlAuthority:
			switch {
			case c == '@':
				if atSign {
					buf = append([]rune("%40"), buf...)
				}
				atSign = true
				for _, r := range buf {
					if r == ':' && !passwordSeen {
						passwordSeen = true
						continue
					}
					if passwordSeen {
						u.password += urlEncode(string(r), urlUserinfoSet)
					} else {
						u.username += urlEncode(string(r), urlUserinfoSet)
					}
				}
				buf = buf[:0]
			case hostEnd:
				if atSign && len(buf) == 0 {
					return nil, errURLEmptyHost
				}
				p -= len(buf) + 1
				buf, state = buf[:0], urlHost
			default:
				buf = append(buf, c)
			}
		case urlHost:
			switch {
			case c == ':' && !inBrackets:
				if len(buf) == 0 {
					return nil, errURLEmptyHost
				}
				if err := u.parseHost(string(buf)); err != nil {
					return nil, err
				}
				buf, state = buf[:0], urlPort
			case hostEnd:
				p--
				if u.special() && len(buf) == 0 {
					return nil, errURLEmptyHost
				}
				if err := u.parseHost(string(buf)); err != nil {
					return nil, err
				}
				buf, state = buf[:0], urlPathStart
			default:
				if c == '[' {
					inBrackets = true
				} else if c == ']' {
					inBrackets = false
				}
				buf = append(buf, c)
			}
		case urlPort:
			switch {
			case c >= '0' && c <= '9':
				buf = append(buf, c)
				if port, _ := strconv.Atoi(string(buf)); port > 65535 {
					return nil, errURLPort
				}
			case hostEnd || c == '\\':
				if len(buf) > 0 {
					u.port, _ = strconv.Atoi(string(buf))
					if u.port == urlDefaultPort(u.scheme) {
						u.port = -1
					}
				}
				buf, state, p = buf[:0], urlPathStart, p-1
			default:
				return nil, errURLPort
			}
		case urlFile:
			u.scheme = "file"
			u.setEmptyHost()
			switch {
			case c == '/' || c == '\\':
				state = urlFileSlash
			case base == nil || base.scheme != "file":
				state, p = urlPath, p-1
			case c == urlEOF || c == '?' || c == '#':
				u.copyAuthority(base)
				u.path = append([]string(nil), base.path...)
				u.query, u.hasQuery = base.query, base.hasQuery
				if c == '?' {
					u.query, u.hasQuery, state = "", true, urlQuery
				} else if c == '#' {
					u.hasFragment, state = true, urlFragment
				}
			case !urlStartsWithDriveLetter(in[p:]):
				u.copyAuthority(base)
				u.path = append([]string(nil), base.path...)
				u.popPath()
				state, p = urlPath, p-1
			default:
				state, p = urlPath, p-1
			}
		case urlFileSlash:
			if c == '/' || c == '\\' {
				state = urlFileHost
				break
			}
			if base != nil && base.scheme == "file" && !urlStartsWithDriveLetter(in[p:]) {
				if len(base.path) > 0 && urlNormalizedDriveLetter(base.path[0]) {
					u.path = append(u.path, base.path[0])
				} else if base.host != "" {
					u.copyAuthority(base)
				}
			}
			state, p = urlPath, p-1
		case urlFileHost:
			if !hostEnd && c != '\\' {
				buf = append(buf, c)
				break
			}
			p--
			if urlDriveLetter(string(buf)) {
				state = urlPath // The drive letter starts the path.
				break
			}
			if len(buf) > 0 {
				if err := u.parseHost(string(buf)); err != nil {
					return nil, err
				}
				if u.host == "localhost" {
					u.setEmptyHost()
				}
			}
			// Without a host, the url crate starts the path with an empty
			// segment, so a drive letter after it stays as written.
			buf, state = buf[:0], urlPathStart
			if u.host == "" {
				state = urlPath
			}
		case urlPathStart:
			switch {
			case u.special():
				state = urlPath
				if !slash {
					p--
				}
			case c == '?':
				u.hasQuery, state = true, urlQuery
			case c == '#':
				u.hasFragment, state = true, urlFragment
			case c != urlEOF:
				state = urlPath
				if c != '/' {
					p--
				}
			}
		case urlPath:
			if !hostEnd {
				buf = append(buf, []rune(urlEncode(string(c), urlPathSet))...)
				break
			}
			segment := string(buf)
			switch lower := urlASCIILowerString(segment); {
			case lower == ".." || lower == ".%2e" || lower == "%2e." || lower == "%2e%2e":
				u.popPath()
				if !slash {
					u.path = append(u.path, "")
				}
			case lower == "." || lower == "%2e":
				if !slash {
					u.path = append(u.path, "")
				}
			default:
				if u.scheme == "file" && len(u.path) == 0 && urlDriveLetter(segment) {
					segment = segment[:1] + ":"
					u.setEmptyHost() // The url crate drops a host before a drive letter.
				}
				u.path = append(u.path, segment)
			}
			buf = buf[:0]
			if c == '?' {
				u.hasQuery, state = true, urlQuery
			} else if c == '#' {
				u.hasFragment, state = true, urlFragment
			}
		case urlOpaquePath:
			switch c {
			case '?':
				u.hasQuery, state = true, urlQuery
			case '#':
				u.hasFragment, state = true, urlFragment
			case urlEOF:
			default:
				u.opaque += urlEncode(string(c), urlControlSet)
			}
		case urlQuery:
			switch {
			case c == '#':
				u.hasFragment, state = true, urlFragment
			case c == urlEOF:
			case u.special():
				u.query += urlEncode(string(c), urlSpecialQuerySet)
			default:
				u.query += urlEncode(string(c), urlQuerySet)
			}
		case urlFragment:
			if c != urlEOF {
				u.fragment += urlEncode(string(c), urlFragmentSet)
			}
		}
		if p >= len(in) {
			break
		}
	}
	if u.scheme == "file" {
		for len(u.path) > 1 && u.path[0] == "" {
			u.path = u.path[1:]
		}
	}
	return u, nil
}

// parseHost sets u's host from the text between the authority and the port
// or path.
func (u *URL) parseHost(input string) error {
	if strings.HasPrefix(input, "[") {
		if !strings.HasSuffix(input, "]") {
			return errURLIPv6
		}
		host, err := urlParseIPv6(input[1 : len(input)-1])
		if err != nil {
			return err
		}
		u.host, u.hostKind = host, urlHostSet
		return nil
	}
	if !u.special() {
		if strings.ContainsAny(input, "\x00\t\n\r #/:<>?@[\\]^|") {
			return errURLDomainCharacter
		}
		u.host, u.hostKind = urlEncode(input, urlControlSet), urlHostSet
		if u.host == "" {
			u.hostKind = urlHostEmpty
		}
		return nil
	}
	domain := urlPercentDecode(input)
	if !utf8.ValidString(domain) {
		return errURLIDNA
	}
	domain, err := urlIDNA.ToASCII(domain)
	if err != nil || strings.ContainsFunc(domain, urlForbiddenDomainRune) {
		return errURLIDNA
	}
	if domain == "" {
		return errURLEmptyHost
	}
	if urlEndsInANumber(domain) {
		host, err := urlParseIPv4(domain)
		if err != nil {
			return err
		}
		u.host, u.hostKind = host, urlHostSet
		return nil
	}
	u.host, u.hostKind = domain, urlHostSet
	return nil
}

// urlIDNA is UTS 46 ToASCII with the URL Standard's flags: CheckHyphens,
// UseSTD3ASCIIRules and VerifyDnsLength off; CheckBidi and CheckJoiners on;
// nontransitional.
var urlIDNA = idna.New(
	idna.MapForLookup(),
	idna.BidiRule(),
	idna.Transitional(false),
	idna.StrictDomainName(false),
	idna.CheckHyphens(false),
	idna.CheckJoiners(true),
	idna.VerifyDNSLength(false),
)

func urlForbiddenDomainRune(r rune) bool {
	return r <= ' ' || r == 0x7f || strings.ContainsRune("%#/:<>?@[\\]^|", r)
}

func urlEndsInANumber(domain string) bool {
	parts := strings.Split(domain, ".")
	if parts[len(parts)-1] == "" {
		if len(parts) == 1 {
			return false
		}
		parts = parts[:len(parts)-1]
	}
	last := parts[len(parts)-1]
	if last != "" && strings.Trim(last, "0123456789") == "" {
		return true
	}
	_, _, err := urlParseIPv4Number(last)
	return err == nil
}

// urlParseIPv4Number parses a decimal, `0x` hex or `0` octal part; overflow
// is false.
func urlParseIPv4Number(s string) (uint64, bool, error) {
	if s == "" {
		return 0, false, errURLIPv4
	}
	base, digits := 10, "0123456789"
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		s, base, digits = s[2:], 16, "0123456789abcdefABCDEF"
	} else if len(s) >= 2 && s[0] == '0' {
		s, base, digits = s[1:], 8, "01234567"
	}
	if s == "" {
		return 0, true, nil
	}
	if strings.Trim(s, digits) != "" {
		return 0, false, errURLIPv4
	}
	n, err := strconv.ParseUint(s, base, 32)
	return n, err == nil, nil
}

func urlParseIPv4(domain string) (string, error) {
	parts := strings.Split(domain, ".")
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	if len(parts) > 4 {
		return "", errURLIPv4
	}
	numbers := make([]uint64, len(parts))
	for i, part := range parts {
		n, ok, err := urlParseIPv4Number(part)
		if err != nil || !ok {
			return "", errURLIPv4
		}
		numbers[i] = n
	}
	last := numbers[len(numbers)-1]
	if last > 0xffffffff>>(8*(len(numbers)-1)) {
		return "", errURLIPv4
	}
	address := last
	for i, n := range numbers[:len(numbers)-1] {
		if n > 255 {
			return "", errURLIPv4
		}
		address += n << (8 * (3 - i))
	}
	return strconv.FormatUint(address>>24, 10) + "." + strconv.FormatUint(address>>16&255, 10) + "." +
		strconv.FormatUint(address>>8&255, 10) + "." + strconv.FormatUint(address&255, 10), nil
}

// urlParseIPv6 parses the text between the brackets and returns the
// bracketed, compressed, lowercase serialization.
func urlParseIPv6(s string) (string, error) {
	var pieces [8]uint16
	piece, compress, i := 0, -1, 0
	if len(s) < 2 {
		return "", errURLIPv6
	}
	if s[0] == ':' {
		if s[1] != ':' {
			return "", errURLIPv6
		}
		i, piece, compress = 2, 1, 1
	}
	ipv4 := false
	for i < len(s) {
		if piece == 8 {
			return "", errURLIPv6
		}
		if s[i] == ':' {
			if compress >= 0 {
				return "", errURLIPv6
			}
			i++
			piece++
			compress = piece
			continue
		}
		start, value := i, uint16(0)
		for i < len(s) && i < start+4 {
			d, ok := urlHexDigit(s[i])
			if !ok {
				break
			}
			value = value<<4 | uint16(d)
			i++
		}
		if i < len(s) {
			switch s[i] {
			case '.':
				if i == start || piece > 6 {
					return "", errURLIPv6
				}
				i, ipv4 = start, true
			case ':':
				i++
				if i == len(s) {
					return "", errURLIPv6
				}
			default:
				return "", errURLIPv6
			}
		}
		if ipv4 {
			break
		}
		pieces[piece] = value
		piece++
	}
	if ipv4 {
		seen := 0
		for i < len(s) {
			if seen > 0 {
				if seen >= 4 || s[i] != '.' {
					return "", errURLIPv6
				}
				i++
			}
			value := -1
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				switch {
				case value < 0:
					value = int(s[i] - '0')
				case value == 0:
					return "", errURLIPv6
				default:
					if value = value*10 + int(s[i]-'0'); value > 255 {
						return "", errURLIPv6
					}
				}
				i++
			}
			if value < 0 {
				return "", errURLIPv6
			}
			pieces[piece] = pieces[piece]<<8 | uint16(value)
			if seen++; seen == 2 || seen == 4 {
				piece++
			}
		}
		if seen != 4 {
			return "", errURLIPv6
		}
	}
	if i < len(s) {
		return "", errURLIPv6
	}
	if compress >= 0 {
		moved := piece - compress
		copy(pieces[8-moved:], pieces[compress:piece])
		clear(pieces[compress : 8-moved])
	} else if piece != 8 {
		return "", errURLIPv6
	}
	// Compress the first longest run of two or more zero pieces.
	best, bestLen := -1, 1
	for i := 0; i < 8; {
		j := i
		for j < 8 && pieces[j] == 0 {
			j++
		}
		if j-i > bestLen {
			best, bestLen = i, j-i
		}
		i = max(j, i+1)
	}
	var b strings.Builder
	b.WriteByte('[')
	for i := 0; i < 8; i++ {
		if i == best {
			b.WriteString("::")
			i += bestLen - 1
			continue
		}
		if i > 0 && i != best+bestLen {
			b.WriteByte(':')
		}
		b.WriteString(strconv.FormatUint(uint64(pieces[i]), 16))
	}
	b.WriteByte(']')
	return b.String(), nil
}

func urlDefaultPort(scheme string) int {
	switch scheme {
	case "http", "ws":
		return 80
	case "https", "wss":
		return 443
	case "ftp":
		return 21
	}
	return -1
}

// urlDriveLetter is a Windows drive letter: an ASCII letter and `:` or `|`.
func urlDriveLetter(s string) bool {
	return len(s) == 2 && urlASCIIAlpha(rune(s[0])) && (s[1] == ':' || s[1] == '|')
}

func urlNormalizedDriveLetter(s string) bool { return urlDriveLetter(s) && s[1] == ':' }

// urlStartsWithDriveLetter: a drive letter, then the end or one of `/\?#`.
func urlStartsWithDriveLetter(in []rune) bool {
	if len(in) < 2 || !urlASCIIAlpha(in[0]) || (in[1] != ':' && in[1] != '|') {
		return false
	}
	return len(in) == 2 || strings.ContainsRune(`/\?#`, in[2])
}

func urlASCIIAlpha(c rune) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

func urlASCIILower(c rune) rune {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

func urlASCIILowerString(s string) string {
	return strings.Map(urlASCIILower, s)
}

func urlHexDigit(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// Percent-encode sets: whether an ASCII byte is encoded. Bytes above 0x7e
// always are.
func urlControlSet(b byte) bool      { return b < 0x20 }
func urlFragmentSet(b byte) bool     { return b < 0x20 || strings.IndexByte(" \"<>`", b) >= 0 }
func urlQuerySet(b byte) bool        { return b < 0x20 || strings.IndexByte(" \"#<>", b) >= 0 }
func urlSpecialQuerySet(b byte) bool { return urlQuerySet(b) || b == '\'' }
func urlPathSet(b byte) bool         { return urlFragmentSet(b) || strings.IndexByte("#?{}", b) >= 0 }
func urlUserinfoSet(b byte) bool     { return urlPathSet(b) || strings.IndexByte("/:;=@[\\]^|", b) >= 0 }

func urlEncode(s string, set func(byte) bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if c := s[i]; c > 0x7e || set(c) {
			b.WriteByte('%')
			b.WriteByte("0123456789ABCDEF"[c>>4])
			b.WriteByte("0123456789ABCDEF"[c&15])
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// urlPercentDecode decodes `%XX`; any other `%` stays.
func urlPercentDecode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			hi, ok1 := urlHexDigit(s[i+1])
			lo, ok2 := urlHexDigit(s[i+2])
			if ok1 && ok2 {
				b.WriteByte(hi<<4 | lo)
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// urlFormDecode decodes one application/x-www-form-urlencoded name or value.
func urlFormDecode(s string) string {
	return UTF8Lossy([]byte(urlPercentDecode(strings.ReplaceAll(s, "+", " "))))
}

func urlFormEncode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == ' ':
			b.WriteByte('+')
		case urlASCIIAlpha(rune(c)) || (c >= '0' && c <= '9') || strings.IndexByte("*-._", c) >= 0:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte("0123456789ABCDEF"[c>>4])
			b.WriteByte("0123456789ABCDEF"[c&15])
		}
	}
	return b.String()
}
