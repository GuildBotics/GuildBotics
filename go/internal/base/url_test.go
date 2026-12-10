package base

import (
	"slices"
	"testing"
)

// urlWant is what the Rust url crate answers for one parse: the
// serialization and its parts, `?`/`#` marking a present query or fragment,
// port -1 for none; or the error.
type urlWant struct {
	href, scheme, username, password, host string
	port                                   int
	path, query, fragment, origin, err     string
}

func urlGot(u *URL) urlWant {
	query, hasQuery := u.Query()
	if hasQuery {
		query = "?" + query
	}
	fragment, hasFragment := u.Fragment()
	if hasFragment {
		fragment = "#" + fragment
	}
	port, ok := u.PortOrDefault()
	if !ok {
		port = -1
	}
	return urlWant{u.String(), u.Scheme(), u.Username(), u.Password(), u.Host(), port,
		u.Path(), query, fragment, u.Origin(), ""}
}

// Covers loopbackauth's return targets and Host checks, the Hub origin and
// link detection, the gateway's provider origins and the credential-free
// remotes (ssh:// and other non-special schemes).
func TestURLMatchesRustURLCrate(t *testing.T) {
	t.Parallel()
	for _, c := range urlCases {
		var u *URL
		var err error
		if c.base == "" {
			u, err = ParseURL(c.input)
		} else {
			base, baseErr := ParseURL(c.base)
			if baseErr != nil {
				t.Fatalf("base %q: %v", c.base, baseErr)
			}
			u, err = base.Join(c.input)
		}
		var got urlWant
		if err != nil {
			got.err = err.Error()
		} else {
			got = urlGot(u)
		}
		if got != c.want {
			t.Errorf("%q joined with %q:\n got %+v\nwant %+v", c.base, c.input, got, c.want)
		}
	}
}

func TestURLQueryPairs(t *testing.T) {
	t.Parallel()
	for _, c := range urlPairCases {
		u, err := ParseURL(c.input)
		if err != nil {
			t.Fatal(err)
		}
		if got := u.QueryPairs(); !slices.Equal(got, c.want) {
			t.Errorf("%q: got %q, want %q", c.input, got, c.want)
		}
	}
	for _, c := range urlAppendCases {
		u, err := ParseURL(c.input)
		if err != nil {
			t.Fatal(err)
		}
		for _, pair := range c.pairs {
			u.AppendQueryPair(pair[0], pair[1])
		}
		if got := u.String(); got != c.want {
			t.Errorf("%q + %q: got %q, want %q", c.input, c.pairs, got, c.want)
		}
	}
}

func TestURLClearCredentials(t *testing.T) {
	t.Parallel()
	for _, c := range urlClearCases {
		u, err := ParseURL(c[0])
		if err != nil {
			t.Fatal(err)
		}
		u.ClearCredentials()
		if got := u.String(); got != c[1] {
			t.Errorf("%q: got %q, want %q", c[0], got, c[1])
		}
	}
}

func TestURLSameOrigin(t *testing.T) {
	t.Parallel()
	for _, c := range urlSameOriginCases {
		a, errA := ParseURL(c.a)
		b, errB := ParseURL(c.b)
		if errA != nil || errB != nil {
			t.Fatal(errA, errB)
		}
		if got := a.SameOrigin(b); got != c.want {
			t.Errorf("%q, %q: got %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// urlCases are the Rust url crate 2.5.8's answers (generated with a probe).
var urlCases = []struct {
	base, input string
	want        urlWant
}{
	{"", "http://127.0.0.1:53682/callback", urlWant{"http://127.0.0.1:53682/callback", "http", "", "", "127.0.0.1", 53682, "/callback", "", "", "http://127.0.0.1:53682", ""}},
	{"", "http://localhost/cb?x=1", urlWant{"http://localhost/cb?x=1", "http", "", "", "localhost", 80, "/cb", "?x=1", "", "http://localhost", ""}},
	{"", "http://[::1]:8080/", urlWant{"http://[::1]:8080/", "http", "", "", "[::1]", 8080, "/", "", "", "http://[::1]:8080", ""}},
	{"", "https://127.0.0.1/cb", urlWant{"https://127.0.0.1/cb", "https", "", "", "127.0.0.1", 443, "/cb", "", "", "https://127.0.0.1", ""}},
	{"", "http://example.com/cb", urlWant{"http://example.com/cb", "http", "", "", "example.com", 80, "/cb", "", "", "http://example.com", ""}},
	{"", "http://localhost.example.com/cb", urlWant{"http://localhost.example.com/cb", "http", "", "", "localhost.example.com", 80, "/cb", "", "", "http://localhost.example.com", ""}},
	{"", "http://127.0.0.1.example.com/cb", urlWant{"http://127.0.0.1.example.com/cb", "http", "", "", "127.0.0.1.example.com", 80, "/cb", "", "", "http://127.0.0.1.example.com", ""}},
	{"", "http://user@127.0.0.1/cb", urlWant{"http://user@127.0.0.1/cb", "http", "user", "", "127.0.0.1", 80, "/cb", "", "", "http://127.0.0.1", ""}},
	{"", "http://127.0.0.1@example.com/cb", urlWant{"http://127.0.0.1@example.com/cb", "http", "127.0.0.1", "", "example.com", 80, "/cb", "", "", "http://example.com", ""}},
	{"", "http://127.0.0.2/cb", urlWant{"http://127.0.0.2/cb", "http", "", "", "127.0.0.2", 80, "/cb", "", "", "http://127.0.0.2", ""}},
	{"", "http://127.0.0.1/cb#frag", urlWant{"http://127.0.0.1/cb#frag", "http", "", "", "127.0.0.1", 80, "/cb", "", "#frag", "http://127.0.0.1", ""}},
	{"", "http://127.0.0.1/cb#", urlWant{"http://127.0.0.1/cb#", "http", "", "", "127.0.0.1", 80, "/cb", "", "#", "http://127.0.0.1", ""}},
	{"", "file:///tmp/x", urlWant{"file:///tmp/x", "file", "", "", "", -1, "/tmp/x", "", "", "null", ""}},
	{"", "/relative", urlWant{err: "relative URL without a base"}},
	{"", "http://u:@127.0.0.1/cb", urlWant{"http://u@127.0.0.1/cb", "http", "u", "", "127.0.0.1", 80, "/cb", "", "", "http://127.0.0.1", ""}},
	{"", "http://:p@127.0.0.1/cb", urlWant{"http://:p@127.0.0.1/cb", "http", "", "p", "127.0.0.1", 80, "/cb", "", "", "http://127.0.0.1", ""}},
	{"", "http://@127.0.0.1/cb", urlWant{"http://127.0.0.1/cb", "http", "", "", "127.0.0.1", 80, "/cb", "", "", "http://127.0.0.1", ""}},
	{"", "http://LOCALHOST/", urlWant{"http://localhost/", "http", "", "", "localhost", 80, "/", "", "", "http://localhost", ""}},
	{"", "http://LocalHost:53682/cb", urlWant{"http://localhost:53682/cb", "http", "", "", "localhost", 53682, "/cb", "", "", "http://localhost:53682", ""}},
	{"", "http://127.1/", urlWant{"http://127.0.0.1/", "http", "", "", "127.0.0.1", 80, "/", "", "", "http://127.0.0.1", ""}},
	{"", "http://[0::1]/", urlWant{"http://[::1]/", "http", "", "", "[::1]", 80, "/", "", "", "http://[::1]", ""}},
	{"", "http://[0:0:0:0:0:0:0:1]:80/", urlWant{"http://[::1]/", "http", "", "", "[::1]", 80, "/", "", "", "http://[::1]", ""}},
	{"", "http://0x7f.1/", urlWant{"http://127.0.0.1/", "http", "", "", "127.0.0.1", 80, "/", "", "", "http://127.0.0.1", ""}},
	{"", "http://0X7F.0.0.1/", urlWant{"http://127.0.0.1/", "http", "", "", "127.0.0.1", 80, "/", "", "", "http://127.0.0.1", ""}},
	{"", "http://0177.0.0.1/", urlWant{"http://127.0.0.1/", "http", "", "", "127.0.0.1", 80, "/", "", "", "http://127.0.0.1", ""}},
	{"", "http://2130706433/", urlWant{"http://127.0.0.1/", "http", "", "", "127.0.0.1", 80, "/", "", "", "http://127.0.0.1", ""}},
	{"", "http://127.0.0.1./", urlWant{"http://127.0.0.1/", "http", "", "", "127.0.0.1", 80, "/", "", "", "http://127.0.0.1", ""}},
	{"", "http://0x/", urlWant{"http://0.0.0.0/", "http", "", "", "0.0.0.0", 80, "/", "", "", "http://0.0.0.0", ""}},
	{"", "http://1.2.3.4.5/", urlWant{err: "invalid IPv4 address"}},
	{"", "http://256.0.0.1/", urlWant{err: "invalid IPv4 address"}},
	{"", "http://1.2.3.09/", urlWant{err: "invalid IPv4 address"}},
	{"", "http://0x100000000/", urlWant{err: "invalid IPv4 address"}},
	{"", "http://4294967295/", urlWant{"http://255.255.255.255/", "http", "", "", "255.255.255.255", 80, "/", "", "", "http://255.255.255.255", ""}},
	{"", "http://4294967296/", urlWant{err: "invalid IPv4 address"}},
	{"", "http://foo.09/", urlWant{err: "invalid IPv4 address"}},
	{"", "http://foo.0x/", urlWant{err: "invalid IPv4 address"}},
	{"", "http://foo.1a/", urlWant{"http://foo.1a/", "http", "", "", "foo.1a", 80, "/", "", "", "http://foo.1a", ""}},
	{"", "http://1..2/", urlWant{err: "invalid IPv4 address"}},
	{"", "http://[::ffff:127.0.0.1]/", urlWant{"http://[::ffff:7f00:1]/", "http", "", "", "[::ffff:7f00:1]", 80, "/", "", "", "http://[::ffff:7f00:1]", ""}},
	{"", "http://[1:0:0:2::3:0]/", urlWant{"http://[1::2:0:0:3:0]/", "http", "", "", "[1::2:0:0:3:0]", 80, "/", "", "", "http://[1::2:0:0:3:0]", ""}},
	{"", "http://[::]/", urlWant{"http://[::]/", "http", "", "", "[::]", 80, "/", "", "", "http://[::]", ""}},
	{"", "http://[1::]/", urlWant{"http://[1::]/", "http", "", "", "[1::]", 80, "/", "", "", "http://[1::]", ""}},
	{"", "http://[1:0:0:0:0:0:0:0]/", urlWant{"http://[1::]/", "http", "", "", "[1::]", 80, "/", "", "", "http://[1::]", ""}},
	{"", "http://[2001:DB8::1]/", urlWant{"http://[2001:db8::1]/", "http", "", "", "[2001:db8::1]", 80, "/", "", "", "http://[2001:db8::1]", ""}},
	{"", "http://[::1/", urlWant{err: "invalid IPv6 address"}},
	{"", "http://[::1]x/", urlWant{err: "invalid IPv6 address"}},
	{"", "http://[:1]/", urlWant{err: "invalid IPv6 address"}},
	{"", "http://[1:2:3:4:5:6:7:8:9]/", urlWant{err: "invalid IPv6 address"}},
	{"", "http://[::1.2.3.04]/", urlWant{err: "invalid IPv6 address"}},
	{"", "http://ex%41mple.com/", urlWant{"http://example.com/", "http", "", "", "example.com", 80, "/", "", "", "http://example.com", ""}},
	{"", "http://EXAMPLE.com./", urlWant{"http://example.com./", "http", "", "", "example.com.", 80, "/", "", "", "http://example.com.", ""}},
	{"", "http://münchen.de/", urlWant{"http://xn--mnchen-3ya.de/", "http", "", "", "xn--mnchen-3ya.de", 80, "/", "", "", "http://xn--mnchen-3ya.de", ""}},
	{"", "http://MÜNCHEN.de/", urlWant{"http://xn--mnchen-3ya.de/", "http", "", "", "xn--mnchen-3ya.de", 80, "/", "", "", "http://xn--mnchen-3ya.de", ""}},
	{"", "http://xn--mnchen-3ya.de/", urlWant{"http://xn--mnchen-3ya.de/", "http", "", "", "xn--mnchen-3ya.de", 80, "/", "", "", "http://xn--mnchen-3ya.de", ""}},
	{"", "http://ＥＸＡＭＰＬＥ.com/", urlWant{"http://example.com/", "http", "", "", "example.com", 80, "/", "", "", "http://example.com", ""}},
	{"", "http://a..b/", urlWant{"http://a..b/", "http", "", "", "a..b", 80, "/", "", "", "http://a..b", ""}},
	{"", "http://.a/", urlWant{"http://.a/", "http", "", "", ".a", 80, "/", "", "", "http://.a", ""}},
	{"", "http://-x-.com/", urlWant{"http://-x-.com/", "http", "", "", "-x-.com", 80, "/", "", "", "http://-x-.com", ""}},
	{"", "http://a_b.com/", urlWant{"http://a_b.com/", "http", "", "", "a_b.com", 80, "/", "", "", "http://a_b.com", ""}},
	{"", "http://xn--/", urlWant{err: "invalid international domain name"}},
	{"", "http://xn--a/", urlWant{err: "invalid international domain name"}},
	{"", "http://a%25b/", urlWant{err: "invalid international domain name"}},
	{"", "http://exa mple/", urlWant{err: "invalid international domain name"}},
	{"", "http://a<b/", urlWant{err: "invalid international domain name"}},
	{"", "http://a^b/", urlWant{err: "invalid international domain name"}},
	{"", "http://a|b/", urlWant{err: "invalid international domain name"}},
	{"", "http://a%00b/", urlWant{err: "invalid international domain name"}},
	{"", "http://％41.com/", urlWant{err: "invalid international domain name"}},
	{"", "http://faß.de/", urlWant{"http://xn--fa-hia.de/", "http", "", "", "xn--fa-hia.de", 80, "/", "", "", "http://xn--fa-hia.de", ""}},
	{"", "http://\u00ad.com/", urlWant{"http://.com/", "http", "", "", ".com", 80, "/", "", "", "http://.com", ""}},
	{"", "http://a\u200db/", urlWant{err: "invalid international domain name"}},
	{"", "http://日本.jp/", urlWant{"http://xn--wgv71a.jp/", "http", "", "", "xn--wgv71a.jp", 80, "/", "", "", "http://xn--wgv71a.jp", ""}},
	{"", "http://例え.テスト/", urlWant{"http://xn--r8jz45g.xn--zckzah/", "http", "", "", "xn--r8jz45g.xn--zckzah", 80, "/", "", "", "http://xn--r8jz45g.xn--zckzah", ""}},
	{"", "http://%E6%97%A5%E6%9C%AC.jp/", urlWant{"http://xn--wgv71a.jp/", "http", "", "", "xn--wgv71a.jp", 80, "/", "", "", "http://xn--wgv71a.jp", ""}},
	{"", "http://%ff/", urlWant{err: "invalid international domain name"}},
	{"", "http://a。b/", urlWant{"http://a.b/", "http", "", "", "a.b", 80, "/", "", "", "http://a.b", ""}},
	{"", "http://ab--c.com/", urlWant{"http://ab--c.com/", "http", "", "", "ab--c.com", 80, "/", "", "", "http://ab--c.com", ""}},
	{"", "http://xn--ls8h.la/", urlWant{"http://xn--ls8h.la/", "http", "", "", "xn--ls8h.la", 80, "/", "", "", "http://xn--ls8h.la", ""}},
	{"", "http://العربية.com/", urlWant{"http://xn--mgbcd4a2b0d2b.com/", "http", "", "", "xn--mgbcd4a2b0d2b.com", 80, "/", "", "", "http://xn--mgbcd4a2b0d2b.com", ""}},
	{"", "http://aا.com/", urlWant{err: "invalid international domain name"}},
	{"", "http://127.0.0.1:80/", urlWant{"http://127.0.0.1/", "http", "", "", "127.0.0.1", 80, "/", "", "", "http://127.0.0.1", ""}},
	{"", "https://h:443/", urlWant{"https://h/", "https", "", "", "h", 443, "/", "", "", "https://h", ""}},
	{"", "https://h:80/", urlWant{"https://h:80/", "https", "", "", "h", 80, "/", "", "", "https://h:80", ""}},
	{"", "http://h:0080/", urlWant{"http://h/", "http", "", "", "h", 80, "/", "", "", "http://h", ""}},
	{"", "http://h:0/", urlWant{"http://h:0/", "http", "", "", "h", 0, "/", "", "", "http://h:0", ""}},
	{"", "ws://h:80", urlWant{"ws://h/", "ws", "", "", "h", 80, "/", "", "", "ws://h", ""}},
	{"", "wss://h:443/x", urlWant{"wss://h/x", "wss", "", "", "h", 443, "/x", "", "", "wss://h", ""}},
	{"", "ftp://h:21/", urlWant{"ftp://h/", "ftp", "", "", "h", 21, "/", "", "", "ftp://h", ""}},
	{"", "ftp://h:22/", urlWant{"ftp://h:22/", "ftp", "", "", "h", 22, "/", "", "", "ftp://h:22", ""}},
	{"", "http://h:65535/", urlWant{"http://h:65535/", "http", "", "", "h", 65535, "/", "", "", "http://h:65535", ""}},
	{"", "http://h:65536/", urlWant{err: "invalid port number"}},
	{"", "http://h:99999999999/", urlWant{err: "invalid port number"}},
	{"", "http://h:12a/", urlWant{err: "invalid port number"}},
	{"", "http://h:/", urlWant{"http://h/", "http", "", "", "h", 80, "/", "", "", "http://h", ""}},
	{"", "http://h:7878?x", urlWant{"http://h:7878/?x", "http", "", "", "h", 7878, "/", "?x", "", "http://h:7878", ""}},
	{"", "http://h:7878#x", urlWant{"http://h:7878/#x", "http", "", "", "h", 7878, "/", "", "#x", "http://h:7878", ""}},
	{"", "http://h:7878\\x", urlWant{"http://h:7878/x", "http", "", "", "h", 7878, "/x", "", "", "http://h:7878", ""}},
	{"", "http://:80/", urlWant{err: "empty host"}},
	{"", "foo://h:0/", urlWant{"foo://h:0/", "foo", "", "", "h", 0, "/", "", "", "null", ""}},
	{"", "foo://h:1\\x", urlWant{"foo://h:1/\\x", "foo", "", "", "h", 1, "/\\x", "", "", "null", ""}},
	{"", "foo://:1/", urlWant{err: "empty host"}},
	{"", "http:///x", urlWant{"http://x/", "http", "", "", "x", 80, "/", "", "", "http://x", ""}},
	{"", "http:/x", urlWant{"http://x/", "http", "", "", "x", 80, "/", "", "", "http://x", ""}},
	{"", "http:x", urlWant{"http://x/", "http", "", "", "x", 80, "/", "", "", "http://x", ""}},
	{"", "http:\\\\h\\p\\q", urlWant{"http://h/p/q", "http", "", "", "h", 80, "/p/q", "", "", "http://h", ""}},
	{"", "http:/\\h/", urlWant{"http://h/", "http", "", "", "h", 80, "/", "", "", "http://h", ""}},
	{"", "HTTP://H/", urlWant{"http://h/", "http", "", "", "h", 80, "/", "", "", "http://h", ""}},
	{"", "http://", urlWant{err: "empty host"}},
	{"", "http:", urlWant{err: "empty host"}},
	{"", "http://@/", urlWant{err: "empty host"}},
	{"", "http://u@/", urlWant{err: "empty host"}},
	{"", "http://u:p@h/", urlWant{"http://u:p@h/", "http", "u", "p", "h", 80, "/", "", "", "http://h", ""}},
	{"", "http://a@b@h/", urlWant{"http://a%40b@h/", "http", "a%40b", "", "h", 80, "/", "", "", "http://h", ""}},
	{"", "http://u:p:q@h/", urlWant{"http://u:p%3Aq@h/", "http", "u", "p%3Aq", "h", 80, "/", "", "", "http://h", ""}},
	{"", "http://ü:ö@h/", urlWant{"http://%C3%BC:%C3%B6@h/", "http", "%C3%BC", "%C3%B6", "h", 80, "/", "", "", "http://h", ""}},
	{"", "http://u%40:p@h/", urlWant{"http://u%40:p@h/", "http", "u%40", "p", "h", 80, "/", "", "", "http://h", ""}},
	{"", "http://a b@h/", urlWant{"http://a%20b@h/", "http", "a%20b", "", "h", 80, "/", "", "", "http://h", ""}},
	{"", "http://[::1]:7878", urlWant{"http://[::1]:7878/", "http", "", "", "[::1]", 7878, "/", "", "", "http://[::1]:7878", ""}},
	{"", "http://localhost:7878", urlWant{"http://localhost:7878/", "http", "", "", "localhost", 7878, "/", "", "", "http://localhost:7878", ""}},
	{"", "https://api.example.com:8443/v1/", urlWant{"https://api.example.com:8443/v1/", "https", "", "", "api.example.com", 8443, "/v1/", "", "", "https://api.example.com:8443", ""}},
	{"", " \t http://h/a\tb\n ", urlWant{"http://h/ab", "http", "", "", "h", 80, "/ab", "", "", "http://h", ""}},
	{"", "http://h\t\n/x", urlWant{"http://h/x", "http", "", "", "h", 80, "/x", "", "", "http://h", ""}},
	{"", "ht\ttp://h/", urlWant{"http://h/", "http", "", "", "h", 80, "/", "", "", "http://h", ""}},
	{"", "\x00http://h/\x01", urlWant{"http://h/", "http", "", "", "h", 80, "/", "", "", "http://h", ""}},
	{"", "http://h/a\rb", urlWant{"http://h/ab", "http", "", "", "h", 80, "/ab", "", "", "http://h", ""}},
	{"", "http://h/a b?c d#e f", urlWant{"http://h/a%20b?c%20d#e%20f", "http", "", "", "h", 80, "/a%20b", "?c%20d", "#e%20f", "http://h", ""}},
	{"", "http://h/%7e/../x", urlWant{"http://h/x", "http", "", "", "h", 80, "/x", "", "", "http://h", ""}},
	{"", "http://h/a/./b/../c", urlWant{"http://h/a/c", "http", "", "", "h", 80, "/a/c", "", "", "http://h", ""}},
	{"", "http://h/a/%2e%2E/b", urlWant{"http://h/b", "http", "", "", "h", 80, "/b", "", "", "http://h", ""}},
	{"", "http://h/a/.%2e/b", urlWant{"http://h/b", "http", "", "", "h", 80, "/b", "", "", "http://h", ""}},
	{"", "http://h/a/%2e/b", urlWant{"http://h/a/b", "http", "", "", "h", 80, "/a/b", "", "", "http://h", ""}},
	{"", "http://h/a/..", urlWant{"http://h/", "http", "", "", "h", 80, "/", "", "", "http://h", ""}},
	{"", "http://h/a/.", urlWant{"http://h/a/", "http", "", "", "h", 80, "/a/", "", "", "http://h", ""}},
	{"", "http://h/..", urlWant{"http://h/", "http", "", "", "h", 80, "/", "", "", "http://h", ""}},
	{"", "http://h/a/b/../../..", urlWant{"http://h/", "http", "", "", "h", 80, "/", "", "", "http://h", ""}},
	{"", "http://h/a\\b", urlWant{"http://h/a/b", "http", "", "", "h", 80, "/a/b", "", "", "http://h", ""}},
	{"", "http://h/\x00x", urlWant{"http://h/%00x", "http", "", "", "h", 80, "/%00x", "", "", "http://h", ""}},
	{"", "http://h/ü?ü#ü", urlWant{"http://h/%C3%BC?%C3%BC#%C3%BC", "http", "", "", "h", 80, "/%C3%BC", "?%C3%BC", "#%C3%BC", "http://h", ""}},
	{"", "http://h/{x}`y^z|w", urlWant{"http://h/%7Bx%7D%60y^z|w", "http", "", "", "h", 80, "/%7Bx%7D%60y^z|w", "", "", "http://h", ""}},
	{"", "http://h/a%2Fb", urlWant{"http://h/a%2Fb", "http", "", "", "h", 80, "/a%2Fb", "", "", "http://h", ""}},
	{"", "http://h/a?b?c", urlWant{"http://h/a?b?c", "http", "", "", "h", 80, "/a", "?b?c", "", "http://h", ""}},
	{"", "http://h/a#b#c", urlWant{"http://h/a#b#c", "http", "", "", "h", 80, "/a", "", "#b#c", "http://h", ""}},
	{"", "http://h/?q='x'", urlWant{"http://h/?q=%27x%27", "http", "", "", "h", 80, "/", "?q=%27x%27", "", "http://h", ""}},
	{"", "foo://h/?q='x'", urlWant{"foo://h/?q='x'", "foo", "", "", "h", -1, "/", "?q='x'", "", "null", ""}},
	{"", "http://h/?a\"b<c>d", urlWant{"http://h/?a%22b%3Cc%3Ed", "http", "", "", "h", 80, "/", "?a%22b%3Cc%3Ed", "", "http://h", ""}},
	{"", "http://h/#a\"b<c>d`e", urlWant{"http://h/#a%22b%3Cc%3Ed%60e", "http", "", "", "h", 80, "/", "", "#a%22b%3Cc%3Ed%60e", "http://h", ""}},
	{"", "http://h/#", urlWant{"http://h/#", "http", "", "", "h", 80, "/", "", "#", "http://h", ""}},
	{"", "http://h/?", urlWant{"http://h/?", "http", "", "", "h", 80, "/", "?", "", "http://h", ""}},
	{"", "http://h?x#y", urlWant{"http://h/?x#y", "http", "", "", "h", 80, "/", "?x", "#y", "http://h", ""}},
	{"", "http://h", urlWant{"http://h/", "http", "", "", "h", 80, "/", "", "", "http://h", ""}},
	{"", "http://h/a//b", urlWant{"http://h/a//b", "http", "", "", "h", 80, "/a//b", "", "", "http://h", ""}},
	{"", "ssh://git@github.com/org/repo.git", urlWant{"ssh://git@github.com/org/repo.git", "ssh", "git", "", "github.com", -1, "/org/repo.git", "", "", "null", ""}},
	{"", "ssh://git@[::1]:22/x", urlWant{"ssh://git@[::1]:22/x", "ssh", "git", "", "[::1]", 22, "/x", "", "", "null", ""}},
	{"", "git+ssh://u:p@Host.Example/x", urlWant{"git+ssh://u:p@Host.Example/x", "git+ssh", "u", "p", "Host.Example", -1, "/x", "", "", "null", ""}},
	{"", "ssh://GIT@EXAMPLE.COM:2222/a/b.git", urlWant{"ssh://GIT@EXAMPLE.COM:2222/a/b.git", "ssh", "GIT", "", "EXAMPLE.COM", 2222, "/a/b.git", "", "", "null", ""}},
	{"", "git@github.com:org/repo.git", urlWant{err: "relative URL without a base"}},
	{"", "foo://", urlWant{"foo://", "foo", "", "", "", -1, "", "", "", "null", ""}},
	{"", "foo:/x", urlWant{"foo:/x", "foo", "", "", "", -1, "/x", "", "", "null", ""}},
	{"", "foo:x y", urlWant{"foo:x y", "foo", "", "", "", -1, "x y", "", "", "null", ""}},
	{"", "foo:x y ?q", urlWant{"foo:x y ?q", "foo", "", "", "", -1, "x y ", "?q", "", "null", ""}},
	{"", "foo:/.//x", urlWant{"foo:/.//x", "foo", "", "", "", -1, "//x", "", "", "null", ""}},
	{"", "foo://EXAMPLE/", urlWant{"foo://EXAMPLE/", "foo", "", "", "EXAMPLE", -1, "/", "", "", "null", ""}},
	{"", "foo://ex%41/", urlWant{"foo://ex%41/", "foo", "", "", "ex%41", -1, "/", "", "", "null", ""}},
	{"", "foo://ü/", urlWant{"foo://%C3%BC/", "foo", "", "", "%C3%BC", -1, "/", "", "", "null", ""}},
	{"", "foo://a b/", urlWant{err: "invalid domain character"}},
	{"", "foo://a%zz/", urlWant{"foo://a%zz/", "foo", "", "", "a%zz", -1, "/", "", "", "null", ""}},
	{"", "foo://[::1]/", urlWant{"foo://[::1]/", "foo", "", "", "[::1]", -1, "/", "", "", "null", ""}},
	{"", "foo://[::1/", urlWant{err: "invalid IPv6 address"}},
	{"", "foo://h", urlWant{"foo://h", "foo", "", "", "h", -1, "", "", "", "null", ""}},
	{"", "foo://h/a/../b", urlWant{"foo://h/b", "foo", "", "", "h", -1, "/b", "", "", "null", ""}},
	{"", "foo://h/a\\b", urlWant{"foo://h/a\\b", "foo", "", "", "h", -1, "/a\\b", "", "", "null", ""}},
	{"", "foo://h/a/%2e./b", urlWant{"foo://h/b", "foo", "", "", "h", -1, "/b", "", "", "null", ""}},
	{"", "foo:///x", urlWant{"foo:///x", "foo", "", "", "", -1, "/x", "", "", "null", ""}},
	{"", "foo://u@/x", urlWant{err: "empty host"}},
	{"", "foo://@h/", urlWant{"foo://h/", "foo", "", "", "h", -1, "/", "", "", "null", ""}},
	{"", "foo:", urlWant{"foo:", "foo", "", "", "", -1, "", "", "", "null", ""}},
	{"", "foo:#f", urlWant{"foo:#f", "foo", "", "", "", -1, "", "", "#f", "null", ""}},
	{"", "web+demo:/.//not-a-host/", urlWant{"web+demo:/.//not-a-host/", "web+demo", "", "", "", -1, "//not-a-host/", "", "", "null", ""}},
	{"", "web+demo:/path/..//not-a-host/", urlWant{"web+demo:/.//not-a-host/", "web+demo", "", "", "", -1, "//not-a-host/", "", "", "null", ""}},
	{"", "data:text/plain,hi", urlWant{"data:text/plain,hi", "data", "", "", "", -1, "text/plain,hi", "", "", "null", ""}},
	{"", "mailto:a@b", urlWant{"mailto:a@b", "mailto", "", "", "", -1, "a@b", "", "", "null", ""}},
	{"", "javascript:alert(1)", urlWant{"javascript:alert(1)", "javascript", "", "", "", -1, "alert(1)", "", "", "null", ""}},
	{"", "a+b-c.d:x", urlWant{"a+b-c.d:x", "a+b-c.d", "", "", "", -1, "x", "", "", "null", ""}},
	{"", "1abc:x", urlWant{err: "relative URL without a base"}},
	{"", "-x:y", urlWant{err: "relative URL without a base"}},
	{"", "git://h.example/x", urlWant{"git://h.example/x", "git", "", "", "h.example", -1, "/x", "", "", "null", ""}},
	{"", "svn+ssh://h/x", urlWant{"svn+ssh://h/x", "svn+ssh", "", "", "h", -1, "/x", "", "", "null", ""}},
	{"", "file:///C:/x", urlWant{"file:///C:/x", "file", "", "", "", -1, "/C:/x", "", "", "null", ""}},
	{"", "file://localhost/x", urlWant{"file:///x", "file", "", "", "", -1, "/x", "", "", "null", ""}},
	{"", "file://LOCALHOST/x", urlWant{"file:///x", "file", "", "", "", -1, "/x", "", "", "null", ""}},
	{"", "file://host/x", urlWant{"file://host/x", "file", "", "", "host", -1, "/x", "", "", "null", ""}},
	{"", "file://HOST/x", urlWant{"file://host/x", "file", "", "", "host", -1, "/x", "", "", "null", ""}},
	{"", "file:/x", urlWant{"file:///x", "file", "", "", "", -1, "/x", "", "", "null", ""}},
	{"", "file:x", urlWant{"file:///x", "file", "", "", "", -1, "/x", "", "", "null", ""}},
	{"", "file:////x", urlWant{"file:///x", "file", "", "", "", -1, "/x", "", "", "null", ""}},
	{"", "file://host/C:/x", urlWant{"file:///C:/x", "file", "", "", "", -1, "/C:/x", "", "", "null", ""}},
	{"", "file:///C|/x", urlWant{"file:///C|/x", "file", "", "", "", -1, "/C|/x", "", "", "null", ""}},
	{"", "file:C:/x", urlWant{"file:///C:/x", "file", "", "", "", -1, "/C:/x", "", "", "null", ""}},
	{"", "file://C:/x", urlWant{"file:///C:/x", "file", "", "", "", -1, "/C:/x", "", "", "null", ""}},
	{"", "file://127.1/x", urlWant{"file://127.0.0.1/x", "file", "", "", "127.0.0.1", -1, "/x", "", "", "null", ""}},
	{"", "file://[::1]/x", urlWant{"file://[::1]/x", "file", "", "", "[::1]", -1, "/x", "", "", "null", ""}},
	{"", "file:///a/../../b", urlWant{"file:///b", "file", "", "", "", -1, "/b", "", "", "null", ""}},
	{"", "file:///C:/../..", urlWant{"file:///C:/", "file", "", "", "", -1, "/C:/", "", "", "null", ""}},
	{"", "file://u@h/x", urlWant{err: "invalid international domain name"}},
	{"", "file://h:1/x", urlWant{err: "invalid international domain name"}},
	{"", "file:", urlWant{"file:///", "file", "", "", "", -1, "/", "", "", "null", ""}},
	{"", "file://", urlWant{"file:///", "file", "", "", "", -1, "/", "", "", "null", ""}},
	{"", "file:///", urlWant{"file:///", "file", "", "", "", -1, "/", "", "", "null", ""}},
	{"", "file:\\\\h\\x", urlWant{"file://h/x", "file", "", "", "h", -1, "/x", "", "", "null", ""}},
	{"", "file://localhost/C|/x", urlWant{"file:///C|/x", "file", "", "", "", -1, "/C|/x", "", "", "null", ""}},
	{"", "file:/C|/x", urlWant{"file:///C:/x", "file", "", "", "", -1, "/C:/x", "", "", "null", ""}},
	{"", "file://?q", urlWant{"file:///?q", "file", "", "", "", -1, "/", "?q", "", "null", ""}},
	{"", "file://#f", urlWant{"file:///#f", "file", "", "", "", -1, "/", "", "#f", "null", ""}},
	{"", "file:///?q", urlWant{"file:///?q", "file", "", "", "", -1, "/", "?q", "", "null", ""}},
	{"", "file:C|/x", urlWant{"file:///C:/x", "file", "", "", "", -1, "/C:/x", "", "", "null", ""}},
	{"", "file:///C:", urlWant{"file:///C:", "file", "", "", "", -1, "/C:", "", "", "null", ""}},
	{"", "file:///C|", urlWant{"file:///C|", "file", "", "", "", -1, "/C|", "", "", "null", ""}},
	{"", "file://host/C|/x", urlWant{"file:///C:/x", "file", "", "", "", -1, "/C:/x", "", "", "null", ""}},
	{"", "file://host", urlWant{"file://host/", "file", "", "", "host", -1, "/", "", "", "null", ""}},
	{"", "file://host?q", urlWant{"file://host/?q", "file", "", "", "host", -1, "/", "?q", "", "null", ""}},
	{"", "file://LOCALHOST", urlWant{"file:///", "file", "", "", "", -1, "/", "", "", "null", ""}},
	{"", "file:///a/./b/../c", urlWant{"file:///a/c", "file", "", "", "", -1, "/a/c", "", "", "null", ""}},
	{"", "http://h:00/", urlWant{"http://h:0/", "http", "", "", "h", 0, "/", "", "", "http://h:0", ""}},
	{"", "http://[::1]:0080", urlWant{"http://[::1]/", "http", "", "", "[::1]", 80, "/", "", "", "http://[::1]", ""}},
	{"", "http://1.2.3.4:65535", urlWant{"http://1.2.3.4:65535/", "http", "", "", "1.2.3.4", 65535, "/", "", "", "http://1.2.3.4:65535", ""}},
	{"", "http://[fe80::1%25en0]/", urlWant{err: "invalid IPv6 address"}},
	{"", "http://[::1]:7878x", urlWant{err: "invalid port number"}},
	{"", "HTTP://[::1]:7878/", urlWant{"http://[::1]:7878/", "http", "", "", "[::1]", 7878, "/", "", "", "http://[::1]:7878", ""}},
	{"", "http://u\tser:p\nw@h/", urlWant{"http://user:pw@h/", "http", "user", "pw", "h", 80, "/", "", "", "http://h", ""}},
	{"", "http://h/%zz", urlWant{"http://h/%zz", "http", "", "", "h", 80, "/%zz", "", "", "http://h", ""}},
	{"", "http://h/%", urlWant{"http://h/%", "http", "", "", "h", 80, "/%", "", "", "http://h", ""}},
	{"", "http://%41.com", urlWant{"http://a.com/", "http", "", "", "a.com", 80, "/", "", "", "http://a.com", ""}},
	{"", "http://a.b.c.d.1/", urlWant{err: "invalid IPv4 address"}},
	{"", "http://0..0x300/", urlWant{err: "invalid IPv4 address"}},
	{"", "http://1.0x2.3/", urlWant{"http://1.2.0.3/", "http", "", "", "1.2.0.3", 80, "/", "", "", "http://1.2.0.3", ""}},
	{"", "http://0x7f000001/", urlWant{"http://127.0.0.1/", "http", "", "", "127.0.0.1", 80, "/", "", "", "http://127.0.0.1", ""}},
	{"", "http://077777777777/", urlWant{err: "invalid IPv4 address"}},
	{"", "http://08/", urlWant{err: "invalid IPv4 address"}},
	{"", "http://0x7g/", urlWant{"http://0x7g/", "http", "", "", "0x7g", 80, "/", "", "", "http://0x7g", ""}},
	{"", "http://☃.net/", urlWant{"http://xn--n3h.net/", "http", "", "", "xn--n3h.net", 80, "/", "", "", "http://xn--n3h.net", ""}},
	{"", "http://ﬀ.com/", urlWant{"http://ff.com/", "http", "", "", "ff.com", 80, "/", "", "", "http://ff.com", ""}},
	{"", "http://ΣΑΣ.gr/", urlWant{"http://xn--mxa9ab.gr/", "http", "", "", "xn--mxa9ab.gr", 80, "/", "", "", "http://xn--mxa9ab.gr", ""}},
	{"", "http://a.א/", urlWant{"http://a.xn--4db/", "http", "", "", "a.xn--4db", 80, "/", "", "", "http://a.xn--4db", ""}},
	{"", "http://א.ב/", urlWant{"http://xn--4db.xn--5db/", "http", "", "", "xn--4db.xn--5db", 80, "/", "", "", "http://xn--4db.xn--5db", ""}},
	{"", "http://1.א/", urlWant{err: "invalid international domain name"}},
	{"", "http://ǅ.com/", urlWant{"http://xn--d-toa.com/", "http", "", "", "xn--d-toa.com", 80, "/", "", "", "http://xn--d-toa.com", ""}},
	{"", "http://İ.com/", urlWant{"http://xn--i-9bb.com/", "http", "", "", "xn--i-9bb.com", 80, "/", "", "", "http://xn--i-9bb.com", ""}},
	{"", "http://x́.com/", urlWant{"http://xn--x-xbb.com/", "http", "", "", "xn--x-xbb.com", 80, "/", "", "", "http://xn--x-xbb.com", ""}},
	{"", "http://xn--nxasmq6b.gr/", urlWant{"http://xn--nxasmq6b.gr/", "http", "", "", "xn--nxasmq6b.gr", 80, "/", "", "", "http://xn--nxasmq6b.gr", ""}},
	{"", "http://XN--MNCHEN-3YA.de/", urlWant{"http://xn--mnchen-3ya.de/", "http", "", "", "xn--mnchen-3ya.de", 80, "/", "", "", "http://xn--mnchen-3ya.de", ""}},
	{"", "http://xn--abc-.com/", urlWant{err: "invalid international domain name"}},
	{"", "http://a․b/", urlWant{err: "invalid international domain name"}},
	{"", "http://a．b/", urlWant{"http://a.b/", "http", "", "", "a.b", 80, "/", "", "", "http://a.b", ""}},
	{"", "http://　/", urlWant{err: "invalid international domain name"}},
	{"", "http://a\x00b/", urlWant{err: "invalid international domain name"}},
	{"", "http://[0:0:0:0:0:ffff:1.2.3.4]/", urlWant{"http://[::ffff:102:304]/", "http", "", "", "[::ffff:102:304]", 80, "/", "", "", "http://[::ffff:102:304]", ""}},
	{"", "http://[::1.2.3.4]/", urlWant{"http://[::102:304]/", "http", "", "", "[::102:304]", 80, "/", "", "", "http://[::102:304]", ""}},
	{"", "http://[1:2:3:4:5:6:1.2.3.4]/", urlWant{"http://[1:2:3:4:5:6:102:304]/", "http", "", "", "[1:2:3:4:5:6:102:304]", 80, "/", "", "", "http://[1:2:3:4:5:6:102:304]", ""}},
	{"", "http://[1:2:3:4:5:6:7:1.2.3.4]/", urlWant{err: "invalid IPv6 address"}},
	{"", "http://[1:2::3:4]/", urlWant{"http://[1:2::3:4]/", "http", "", "", "[1:2::3:4]", 80, "/", "", "", "http://[1:2::3:4]", ""}},
	{"", "http://[1:0:0:2:0:0:0:3]/", urlWant{"http://[1:0:0:2::3]/", "http", "", "", "[1:0:0:2::3]", 80, "/", "", "", "http://[1:0:0:2::3]", ""}},
	{"", "http://[::1:2]/", urlWant{"http://[::1:2]/", "http", "", "", "[::1:2]", 80, "/", "", "", "http://[::1:2]", ""}},
	{"", "http://[1:]/", urlWant{err: "invalid IPv6 address"}},
	{"", "http://[]/", urlWant{err: "invalid IPv6 address"}},
	{"", "http://[::1::2]/", urlWant{err: "invalid IPv6 address"}},
	{"", "http://[::12345]/", urlWant{err: "invalid IPv6 address"}},
	{"", "http://[::1.2.3]/", urlWant{err: "invalid IPv6 address"}},
	{"", "http://[::1.2.3.4.5]/", urlWant{err: "invalid IPv6 address"}},
	{"", "http://[::256.1.1.1]/", urlWant{err: "invalid IPv6 address"}},
	{"", "http://[::01.1.1.1]/", urlWant{err: "invalid IPv6 address"}},
	{"", "ssh://git@host.example:22/x", urlWant{"ssh://git@host.example:22/x", "ssh", "git", "", "host.example", 22, "/x", "", "", "null", ""}},
	{"", "ssh://host.example:/x", urlWant{"ssh://host.example/x", "ssh", "", "", "host.example", -1, "/x", "", "", "null", ""}},
	{"", "ssh://h:99999/", urlWant{err: "invalid port number"}},
	{"", "ssh://[::1]:x/", urlWant{err: "invalid port number"}},
	{"", "ssh://ü@h/", urlWant{"ssh://%C3%BC@h/", "ssh", "%C3%BC", "", "h", -1, "/", "", "", "null", ""}},
	{"", "ssh://h/ü", urlWant{"ssh://h/%C3%BC", "ssh", "", "", "h", -1, "/%C3%BC", "", "", "null", ""}},
	{"", "ssh://h/a b?c d#e f", urlWant{"ssh://h/a%20b?c%20d#e%20f", "ssh", "", "", "h", -1, "/a%20b", "?c%20d", "#e%20f", "null", ""}},
	{"", "ssh://h/?a'b", urlWant{"ssh://h/?a'b", "ssh", "", "", "h", -1, "/", "?a'b", "", "null", ""}},
	{"", "ssh://h/#a`b", urlWant{"ssh://h/#a%60b", "ssh", "", "", "h", -1, "/", "", "#a%60b", "null", ""}},
	{"", "sftp://u:p@h/", urlWant{"sftp://u:p@h/", "sftp", "u", "p", "h", -1, "/", "", "", "null", ""}},
	{"", "ssh:h:x", urlWant{"ssh:h:x", "ssh", "", "", "", -1, "h:x", "", "", "null", ""}},
	{"", "ssh:", urlWant{"ssh:", "ssh", "", "", "", -1, "", "", "", "null", ""}},
	{"", "ssh://", urlWant{"ssh://", "ssh", "", "", "", -1, "", "", "", "null", ""}},
	{"", "ssh:///", urlWant{"ssh:///", "ssh", "", "", "", -1, "/", "", "", "null", ""}},
	{"", "foo:x  ?q", urlWant{"foo:x  ?q", "foo", "", "", "", -1, "x  ", "?q", "", "null", ""}},
	{"", "foo:x \x01y", urlWant{"foo:x %01y", "foo", "", "", "", -1, "x %01y", "", "", "null", ""}},
	{"", "foo:é", urlWant{"foo:%C3%A9", "foo", "", "", "", -1, "%C3%A9", "", "", "null", ""}},
	{"", "foo://h/é", urlWant{"foo://h/%C3%A9", "foo", "", "", "h", -1, "/%C3%A9", "", "", "null", ""}},
	{"", "foo://é:1/", urlWant{"foo://%C3%A9:1/", "foo", "", "", "%C3%A9", 1, "/", "", "", "null", ""}},
	{"", "foo://h:1:2/", urlWant{err: "invalid port number"}},
	{"", "https://user:pa%20ss@api.example.com:443/v1?x#y", urlWant{"https://user:pa%20ss@api.example.com/v1?x#y", "https", "user", "pa%20ss", "api.example.com", 443, "/v1", "?x", "#y", "https://api.example.com", ""}},
	{"", "wss://[::1]:443", urlWant{"wss://[::1]/", "wss", "", "", "[::1]", 443, "/", "", "", "wss://[::1]", ""}},
	{"", "http://h/a/b/c/./../../g", urlWant{"http://h/a/g", "http", "", "", "h", 80, "/a/g", "", "", "http://h", ""}},
	{"", "http://h/a/b/..%2f", urlWant{"http://h/a/b/..%2f", "http", "", "", "h", 80, "/a/b/..%2f", "", "", "http://h", ""}},
	{"", "blob:https://a.com/x", urlWant{"blob:https://a.com/x", "blob", "", "", "", -1, "https://a.com/x", "", "", "https://a.com", ""}},
	{"", "blob:http://a.com:80/x", urlWant{"blob:http://a.com:80/x", "blob", "", "", "", -1, "http://a.com:80/x", "", "", "http://a.com", ""}},
	{"", "blob:foo", urlWant{"blob:foo", "blob", "", "", "", -1, "foo", "", "", "null", ""}},
	{"", "blob:blob:https://a.com/x", urlWant{"blob:blob:https://a.com/x", "blob", "", "", "", -1, "blob:https://a.com/x", "", "", "https://a.com", ""}},
	{"", "blob:ftp://h/x", urlWant{"blob:ftp://h/x", "blob", "", "", "", -1, "ftp://h/x", "", "", "ftp://h", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "", urlWant{"http://127.0.0.1:7878/x/y?q", "http", "", "", "127.0.0.1", 7878, "/x/y", "?q", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "?a", urlWant{"http://127.0.0.1:7878/x/y?a", "http", "", "", "127.0.0.1", 7878, "/x/y", "?a", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "#b", urlWant{"http://127.0.0.1:7878/x/y?q#b", "http", "", "", "127.0.0.1", 7878, "/x/y", "?q", "#b", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "z", urlWant{"http://127.0.0.1:7878/x/z", "http", "", "", "127.0.0.1", 7878, "/x/z", "", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "../z", urlWant{"http://127.0.0.1:7878/z", "http", "", "", "127.0.0.1", 7878, "/z", "", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "/z", urlWant{"http://127.0.0.1:7878/z", "http", "", "", "127.0.0.1", 7878, "/z", "", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "//other/z", urlWant{"http://other/z", "http", "", "", "other", 80, "/z", "", "", "http://other", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "\\\\other\\z", urlWant{"http://other/z", "http", "", "", "other", 80, "/z", "", "", "http://other", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "https://h/", urlWant{"https://h/", "https", "", "", "h", 443, "/", "", "", "https://h", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "//localhost:7878/api/v1", urlWant{"http://localhost:7878/api/v1", "http", "", "", "localhost", 7878, "/api/v1", "", "", "http://localhost:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "/-/guildbotics/api", urlWant{"http://127.0.0.1:7878/-/guildbotics/api", "http", "", "", "127.0.0.1", 7878, "/-/guildbotics/api", "", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "http:z", urlWant{"http://127.0.0.1:7878/x/z", "http", "", "", "127.0.0.1", 7878, "/x/z", "", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "http:/z", urlWant{"http://127.0.0.1:7878/z", "http", "", "", "127.0.0.1", 7878, "/z", "", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "http://z", urlWant{"http://z/", "http", "", "", "z", 80, "/", "", "", "http://z", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "https:z", urlWant{"https://z/", "https", "", "", "z", 443, "/", "", "", "https://z", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "javascript:x", urlWant{"javascript:x", "javascript", "", "", "", -1, "x", "", "", "null", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "./", urlWant{"http://127.0.0.1:7878/x/", "http", "", "", "127.0.0.1", 7878, "/x/", "", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", ".", urlWant{"http://127.0.0.1:7878/x/", "http", "", "", "127.0.0.1", 7878, "/x/", "", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "..", urlWant{"http://127.0.0.1:7878/", "http", "", "", "127.0.0.1", 7878, "/", "", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "../../../..", urlWant{"http://127.0.0.1:7878/", "http", "", "", "127.0.0.1", 7878, "/", "", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "a?b#c", urlWant{"http://127.0.0.1:7878/x/a?b#c", "http", "", "", "127.0.0.1", 7878, "/x/a", "?b", "#c", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "  /api/v1  ", urlWant{"http://127.0.0.1:7878/api/v1", "http", "", "", "127.0.0.1", 7878, "/api/v1", "", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "/api/v1/../../workspaces", urlWant{"http://127.0.0.1:7878/workspaces", "http", "", "", "127.0.0.1", 7878, "/workspaces", "", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "/%2e%2e/x", urlWant{"http://127.0.0.1:7878/x", "http", "", "", "127.0.0.1", 7878, "/x", "", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "//[::1]:7878/x", urlWant{"http://[::1]:7878/x", "http", "", "", "[::1]", 7878, "/x", "", "", "http://[::1]:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "//127.1:7878/", urlWant{"http://127.0.0.1:7878/", "http", "", "", "127.0.0.1", 7878, "/", "", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "\\z", urlWant{"http://127.0.0.1:7878/z", "http", "", "", "127.0.0.1", 7878, "/z", "", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "/\\z", urlWant{"http://z/", "http", "", "", "z", 80, "/", "", "", "http://z", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "?", urlWant{"http://127.0.0.1:7878/x/y?", "http", "", "", "127.0.0.1", 7878, "/x/y", "?", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "#", urlWant{"http://127.0.0.1:7878/x/y?q#", "http", "", "", "127.0.0.1", 7878, "/x/y", "?q", "#", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "z/./w", urlWant{"http://127.0.0.1:7878/x/z/w", "http", "", "", "127.0.0.1", 7878, "/x/z/w", "", "", "http://127.0.0.1:7878", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "data:x", urlWant{"data:x", "data", "", "", "", -1, "x", "", "", "null", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "mailto:x", urlWant{"mailto:x", "mailto", "", "", "", -1, "x", "", "", "null", ""}},
	{"http://127.0.0.1:7878/x/y?q#f", "%2e%2e/w", urlWant{"http://127.0.0.1:7878/w", "http", "", "", "127.0.0.1", 7878, "/w", "", "", "http://127.0.0.1:7878", ""}},
	{"http://h", "z", urlWant{"http://h/z", "http", "", "", "h", 80, "/z", "", "", "http://h", ""}},
	{"http://h", "../z", urlWant{"http://h/z", "http", "", "", "h", 80, "/z", "", "", "http://h", ""}},
	{"foo://h/a/b", "\\\\x/y", urlWant{"foo://x/y", "foo", "", "", "x", -1, "/y", "", "", "null", ""}},
	{"foo://h/a/b", "/\\x", urlWant{"foo://x", "foo", "", "", "x", -1, "", "", "", "null", ""}},
	{"foo://h/a/b", "//x", urlWant{"foo://x", "foo", "", "", "x", -1, "", "", "", "null", ""}},
	{"foo://h/a/b", "///x", urlWant{"foo:///x", "foo", "", "", "", -1, "/x", "", "", "null", ""}},
	{"foo://h/a/b", "\\/x", urlWant{"foo://x", "foo", "", "", "x", -1, "", "", "", "null", ""}},
	{"foo://h/a/b", "/\\/x", urlWant{"foo://x", "foo", "", "", "x", -1, "", "", "", "null", ""}},
	{"foo://h/a/b", "#", urlWant{"foo://h/a/b#", "foo", "", "", "h", -1, "/a/b", "", "#", "null", ""}},
	{"foo://h/a/b", "?", urlWant{"foo://h/a/b?", "foo", "", "", "h", -1, "/a/b", "?", "", "null", ""}},
	{"foo://h/a/b", "../../..", urlWant{"foo://h/", "foo", "", "", "h", -1, "/", "", "", "null", ""}},
	{"ssh://git@h.example:22/o/r.git", "../other.git", urlWant{"ssh://git@h.example:22/other.git", "ssh", "git", "", "h.example", 22, "/other.git", "", "", "null", ""}},
	{"ssh://git@h.example:22/o/r.git", "//x/y", urlWant{"ssh://x/y", "ssh", "", "", "x", -1, "/y", "", "", "null", ""}},
	{"ssh://git@h.example:22/o/r.git", "/y", urlWant{"ssh://git@h.example:22/y", "ssh", "git", "", "h.example", 22, "/y", "", "", "null", ""}},
	{"ssh://git@h.example:22/o/r.git", "?q", urlWant{"ssh://git@h.example:22/o/r.git?q", "ssh", "git", "", "h.example", 22, "/o/r.git", "?q", "", "null", ""}},
	{"file://h/a", "//localhost/x", urlWant{"file:///x", "file", "", "", "", -1, "/x", "", "", "null", ""}},
	{"file://h/a", "\\x", urlWant{"file://h/x", "file", "", "", "h", -1, "/x", "", "", "null", ""}},
	{"file://h/a", "\\\\x\\y", urlWant{"file://x/y", "file", "", "", "x", -1, "/y", "", "", "null", ""}},
	{"file://h/a", "..\\c", urlWant{"file://h/c", "file", "", "", "h", -1, "/c", "", "", "null", ""}},
	{"file://h/a", "file://localhost", urlWant{"file:///", "file", "", "", "", -1, "/", "", "", "null", ""}},
	{"file://h/a", "file:///x", urlWant{"file:///x", "file", "", "", "", -1, "/x", "", "", "null", ""}},
	{"https://hub.example:8443/base/", "api/v1", urlWant{"https://hub.example:8443/base/api/v1", "https", "", "", "hub.example", 8443, "/base/api/v1", "", "", "https://hub.example:8443", ""}},
	{"https://hub.example:8443/base/", "/api/v1/x", urlWant{"https://hub.example:8443/api/v1/x", "https", "", "", "hub.example", 8443, "/api/v1/x", "", "", "https://hub.example:8443", ""}},
	{"https://hub.example:8443/base/", "//hub.example:8443/x", urlWant{"https://hub.example:8443/x", "https", "", "", "hub.example", 8443, "/x", "", "", "https://hub.example:8443", ""}},
	{"https://hub.example:8443/base/", "HTTPS://HUB.EXAMPLE:8443/y", urlWant{"https://hub.example:8443/y", "https", "", "", "hub.example", 8443, "/y", "", "", "https://hub.example:8443", ""}},
	{"https://hub.example:8443/base/", "https://hub.example/z", urlWant{"https://hub.example/z", "https", "", "", "hub.example", 443, "/z", "", "", "https://hub.example", ""}},
	{"https://hub.example:8443/base/", "/%61pi/v1", urlWant{"https://hub.example:8443/%61pi/v1", "https", "", "", "hub.example", 8443, "/%61pi/v1", "", "", "https://hub.example:8443", ""}},
	{"https://hub.example:8443/base/", "/api%2Fv1", urlWant{"https://hub.example:8443/api%2Fv1", "https", "", "", "hub.example", 8443, "/api%2Fv1", "", "", "https://hub.example:8443", ""}},
	{"https://hub.example:8443/base/", " \t/workspaces\n", urlWant{"https://hub.example:8443/workspaces", "https", "", "", "hub.example", 8443, "/workspaces", "", "", "https://hub.example:8443", ""}},
	{"https://hub.example:8443/base/", "/api/v1/../v1", urlWant{"https://hub.example:8443/api/v1", "https", "", "", "hub.example", 8443, "/api/v1", "", "", "https://hub.example:8443", ""}},
	{"foo://h/a/b", "c", urlWant{"foo://h/a/c", "foo", "", "", "h", -1, "/a/c", "", "", "null", ""}},
	{"foo://h/a/b", "../c", urlWant{"foo://h/c", "foo", "", "", "h", -1, "/c", "", "", "null", ""}},
	{"foo://h/a/b", "//x/y", urlWant{"foo://x/y", "foo", "", "", "x", -1, "/y", "", "", "null", ""}},
	{"foo://h/a/b", "?q", urlWant{"foo://h/a/b?q", "foo", "", "", "h", -1, "/a/b", "?q", "", "null", ""}},
	{"foo://h/a/b", "/c", urlWant{"foo://h/c", "foo", "", "", "h", -1, "/c", "", "", "null", ""}},
	{"foo://h/a/b", "\\c", urlWant{"foo://h/c", "foo", "", "", "h", -1, "/c", "", "", "null", ""}},
	{"foo://h/a/b", "", urlWant{"foo://h/a/b", "foo", "", "", "h", -1, "/a/b", "", "", "null", ""}},
	{"foo://h", "c", urlWant{"foo://h/c", "foo", "", "", "h", -1, "/c", "", "", "null", ""}},
	{"foo://h", "?q", urlWant{"foo://h?q", "foo", "", "", "h", -1, "", "?q", "", "null", ""}},
	{"foo:/a/b", "..//x", urlWant{"foo:/.//x", "foo", "", "", "", -1, "//x", "", "", "null", ""}},
	{"foo:/a/b", "c", urlWant{"foo:/a/c", "foo", "", "", "", -1, "/a/c", "", "", "null", ""}},
	{"web+demo:/.//x/y", "z", urlWant{"web+demo:/.//x/z", "web+demo", "", "", "", -1, "//x/z", "", "", "null", ""}},
	{"web+demo:/.//x/y", "../z", urlWant{"web+demo:/.//z", "web+demo", "", "", "", -1, "//z", "", "", "null", ""}},
	{"web+demo:/.//x/y", "/w", urlWant{"web+demo:/w", "web+demo", "", "", "", -1, "/w", "", "", "null", ""}},
	{"data:x", "#f", urlWant{"data:x#f", "data", "", "", "", -1, "x", "", "#f", "null", ""}},
	{"data:x", "y", urlWant{err: "relative URL with a cannot-be-a-base base"}},
	{"data:x", "?q", urlWant{err: "relative URL with a cannot-be-a-base base"}},
	{"data:x", "", urlWant{err: "relative URL with a cannot-be-a-base base"}},
	{"file:///a/b", "c", urlWant{"file:///a/c", "file", "", "", "", -1, "/a/c", "", "", "null", ""}},
	{"file:///a/b", "/c", urlWant{"file:///c", "file", "", "", "", -1, "/c", "", "", "null", ""}},
	{"file:///a/b", "//h/c", urlWant{"file://h/c", "file", "", "", "h", -1, "/c", "", "", "null", ""}},
	{"file:///a/b", "C:/x", urlWant{"c:/x", "c", "", "", "", -1, "/x", "", "", "null", ""}},
	{"file:///a/b", "?q", urlWant{"file:///a/b?q", "file", "", "", "", -1, "/a/b", "?q", "", "null", ""}},
	{"file:///a/b", "#f", urlWant{"file:///a/b#f", "file", "", "", "", -1, "/a/b", "", "#f", "null", ""}},
	{"file:///a/b", "", urlWant{"file:///a/b", "file", "", "", "", -1, "/a/b", "", "", "null", ""}},
	{"file:///a/b", "../../..", urlWant{"file:///", "file", "", "", "", -1, "/", "", "", "null", ""}},
	{"file:///a/b", "file:c", urlWant{"file:///a/c", "file", "", "", "", -1, "/a/c", "", "", "null", ""}},
	{"file:///a/b", "/C:/x", urlWant{"file:///C:/x", "file", "", "", "", -1, "/C:/x", "", "", "null", ""}},
	{"file:///C:/a", "..", urlWant{"file:///C:/", "file", "", "", "", -1, "/C:/", "", "", "null", ""}},
	{"file:///C:/a", "../..", urlWant{"file:///C:/", "file", "", "", "", -1, "/C:/", "", "", "null", ""}},
	{"file:///C:/a", "/x", urlWant{"file:///C:/x", "file", "", "", "", -1, "/C:/x", "", "", "null", ""}},
	{"file:///C:/a", "x", urlWant{"file:///C:/x", "file", "", "", "", -1, "/C:/x", "", "", "null", ""}},
	{"file:///C:/a", "file:/y", urlWant{"file:///C:/y", "file", "", "", "", -1, "/C:/y", "", "", "null", ""}},
	{"file:///C:/a", "//h/y", urlWant{"file://h/y", "file", "", "", "h", -1, "/y", "", "", "null", ""}},
	{"file://h/a/b", "c", urlWant{"file://h/a/c", "file", "", "", "h", -1, "/a/c", "", "", "null", ""}},
	{"file://h/a/b", "/c", urlWant{"file://h/c", "file", "", "", "h", -1, "/c", "", "", "null", ""}},
	{"file://h/a/b", "?q", urlWant{"file://h/a/b?q", "file", "", "", "h", -1, "/a/b", "?q", "", "null", ""}},
	{"file://h/a/b", "/C:/x", urlWant{"file:///C:/x", "file", "", "", "", -1, "/C:/x", "", "", "null", ""}},
	{"file://h/a/b", "C|/x", urlWant{"file:///C:/x", "file", "", "", "", -1, "/C:/x", "", "", "null", ""}},
}

var urlPairCases = []struct {
	input string
	want  [][2]string
}{
	{"http://h/?a=1&b=%41+c&&=x&code", [][2]string{{"a", "1"}, {"b", "A c"}, {"", "x"}, {"code", ""}}},
	{"http://h/?code=1&state=", [][2]string{{"code", "1"}, {"state", ""}}},
	{"http://h/", nil},
	{"http://h/?", nil},
	{"http://h/?a=%zz&b=%E6%97%A5&c=%ff", [][2]string{{"a", "%zz"}, {"b", "日"}, {"c", "�"}}},
	{"http://h/?x=a=b;c=d", [][2]string{{"x", "a=b;c=d"}}},
}

var urlAppendCases = []struct {
	input string
	pairs [][2]string
	want  string
}{
	{"http://127.0.0.1:53682/cb", [][2]string{{"code", "abc-_"}, {"state", "a b&c=d/~*é"}}, "http://127.0.0.1:53682/cb?code=abc-_&state=a+b%26c%3Dd%2F%7E*%C3%A9"},
	{"http://127.0.0.1:53682/cb?x=1", [][2]string{{"code", "c"}, {"state", "s"}}, "http://127.0.0.1:53682/cb?x=1&code=c&state=s"},
	{"http://127.0.0.1:53682/cb?", [][2]string{{"code", "c"}}, "http://127.0.0.1:53682/cb?code=c"},
	{"http://127.0.0.1:53682/cb#f", [][2]string{{"code", "c"}}, "http://127.0.0.1:53682/cb?code=c#f"},
	{"http://LOCALHOST:53682/cb?y=%7e", [][2]string{{"state", "+%\x00\n"}}, "http://localhost:53682/cb?y=%7e&state=%2B%25%00%0A"},
}

var urlClearCases = [][2]string{
	{"ssh://git@github.com/o/r.git", "ssh://github.com/o/r.git"},
	{"https://u:p@h/x", "https://h/x"},
	{"https://:p@h/x", "https://h/x"},
	{"http://h/", "http://h/"},
	{"file:///x", "file:///x"},
	{"foo:bar", "foo:bar"},
	{"git+ssh://u@h:22/x?y#z", "git+ssh://h:22/x?y#z"},
	{"foo://u@h", "foo://h"},
}

var urlSameOriginCases = []struct {
	a, b string
	want bool
}{
	{"http://h/", "http://h:80/x", true},
	{"http://h/", "https://h/", false},
	{"http://h/", "http://H:80", true},
	{"foo://h/", "foo://h/", false},
	{"data:x", "data:x", false},
	{"http://127.0.0.1/", "http://127.1/", true},
	{"http://localhost:7878/", "http://127.0.0.1:7878/", false},
	{"blob:https://a.com/x", "https://a.com/y", true},
	{"file:///x", "file:///x", false},
}
