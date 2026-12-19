package integrations

import (
	"context"
	"net/http"
	"regexp"
	"strings"
)

// SlackProbe checks the credentials entered in setup without opening a
// listener. Only the sanitized error code and needed scopes are returned.
type SlackProbe struct{ api slackAPI }

func NewSlackProbe(address string) SlackProbe {
	if address == "" {
		address = slackBaseURL
	}
	api := newSlackAPI(strings.TrimRight(address, "/"), nil)
	api.web.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return SlackProbe{api}
}

var setupSlackCode = regexp.MustCompile("^[a-z_]{1,80}$")
var setupSlackScopes = regexp.MustCompile("^[a-z_:, ]*$")

func (p SlackProbe) Call(ctx context.Context, method, token string, fields map[string]string) (map[string]any, string, string) {
	value, err := p.api.postPayload(ctx, method, token, fields, nil)
	reply, ok := value.(map[string]any)
	if err != nil || !ok {
		return nil, "unreachable", ""
	}
	if reply["ok"] == true {
		return reply, "", ""
	}
	code := text(reply, "error")
	if !setupSlackCode.MatchString(code) {
		code = "unknown_error"
	}
	needed := text(reply, "needed")
	if len(needed) >= 2048 || !setupSlackScopes.MatchString(needed) {
		needed = ""
	}
	return nil, code, needed
}
