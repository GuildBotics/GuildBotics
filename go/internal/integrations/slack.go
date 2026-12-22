package integrations

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptrace"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"guildbotics/go/internal/base"
)

// Slack's Web API and Socket Mode. The factory resolves the credentials.

const slackBaseURL = "https://slack.com/api"

// slackAPI calls the Web API at base. The calls follow the transport's
// proxy; the socket never does.
type slackAPI struct {
	base   string
	web    *http.Client
	socket *http.Client
}

func newSlackAPI(base string, transport http.RoundTripper) slackAPI {
	socket := transport
	if proxied, ok := transport.(*http.Transport); ok {
		direct := proxied.Clone()
		direct.Proxy = nil
		socket = direct
	}
	return slackAPI{base, &http.Client{Transport: transport, Timeout: 10 * time.Second}, &http.Client{Transport: socket}}
}

type slackErrorKind int

const (
	slackUnavailable slackErrorKind = iota
	slackInvalidResult
	slackFailed
	// slackCoded is a failure with a known code that may be shown.
	slackCoded
	slackAuth
	slackThreadMissing
	slackAlreadyReacted
	slackMissingScope
	slackMissingCredential
	slackInvalidJSON
)

// slackError is how a call failed. It holds only a classification and the
// values safe to show, never a URL, a response body or a token.
type slackError struct {
	kind             slackErrorKind
	code             string
	needed, provided string
	source, reason   string
}

func (e *slackError) Error() string { return "slack: " + e.code }

// port is the failure as the chat's operations report it.
func (e *slackError) port() error {
	switch e.kind {
	case slackUnavailable:
		return base.ErrServiceUnavailable
	case slackInvalidResult:
		return base.ErrServiceInvalidResult
	case slackInvalidJSON:
		return base.ServiceDiagnostic(base.ServiceFailure, base.ResponseDecodeKey,
			map[string]string{"source": e.source, "reason": e.reason})
	case slackThreadMissing:
		return base.ErrServiceNotFound
	case slackMissingCredential:
		return base.MissingCredentialError(e.code)
	case slackMissingScope:
		return base.ServiceDiagnostic(base.ServiceFailure, "integrations.slack.chat_service.missing_scope",
			map[string]string{"needed": e.needed, "provided": e.provided})
	}
	return base.ErrServiceFailed
}

// credentialError is the locale key and arguments of a failed credential
// check of the member's token named tokenName.
func (e *slackError) credentialError(member, tokenName string) (string, map[string]string) {
	switch e.kind {
	case slackInvalidJSON:
		return base.ResponseDecodeKey, map[string]string{"source": e.source, "reason": e.reason}
	case slackAuth:
		return "integrations.slack.chat_service.authentication_failed",
			map[string]string{"member": member, "code": e.code, "name": tokenName}
	case slackCoded:
		return "integrations.slack.chat_service.api_failed", map[string]string{"code": e.code}
	case slackMissingScope:
		return "integrations.slack.chat_service.missing_scope", map[string]string{"needed": e.needed, "provided": e.provided}
	}
	return "integrations.slack.chat_service.request_failed", nil
}

func portError(err error) error {
	if failure, ok := errors.AsType[*slackError](err); ok {
		return failure.port()
	}
	return err
}

// form is a Web API call's fields.
type form map[string]string

// post calls method with token and returns its answer, which says it is ok.
// A call that never got a connection did not reach Slack.
func (a slackAPI) post(ctx context.Context, method, token string, fields form) (map[string]any, error) {
	payload, err := a.postPayload(ctx, method, token, fields, nil)
	if err != nil {
		return nil, err
	}
	return answer(payload)
}

func (a slackAPI) postPayload(ctx context.Context, method, token string, fields form, status *int) (any, error) {
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	pairs := make([][2]string, 0, len(fields))
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		pairs = append(pairs, [2]string{name, fields[name]})
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+"/"+method,
		strings.NewReader(base.FormURLEncode(pairs)))
	if err != nil {
		return nil, &slackError{kind: slackUnavailable}
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := a.web.Do(request)
	if err != nil {
		if !connected.Load() {
			return nil, &slackError{kind: slackUnavailable}
		}
		return nil, &slackError{kind: slackFailed}
	}
	defer func() { _ = response.Body.Close() }()
	if status != nil {
		*status = response.StatusCode
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		if status != nil {
			return nil, slackResponseFailure(response)
		}
		if response.StatusCode == http.StatusUnauthorized {
			return nil, &slackError{kind: slackAuth, code: "unauthorized"}
		}
		return nil, &slackError{kind: slackFailed}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, (16<<20)+1))
	if err != nil || len(body) > 16<<20 {
		return nil, &slackError{kind: slackInvalidResult}
	}
	payload, err := base.ParseJSON(body)
	if err != nil {
		return nil, &slackError{kind: slackInvalidJSON, source: "Slack " + method, reason: base.DecodeReason("", err)}
	}
	return payload, nil
}

// answer is the payload when it says it is ok (the JSON true only), and
// otherwise its error code, kept only when it is one of the known codes.
func answer(payload any) (map[string]any, error) {
	object, ok := payload.(map[string]any)
	if !ok {
		return nil, &slackError{kind: slackInvalidResult}
	}
	if object["ok"] == true {
		return object, nil
	}
	switch code := text(object, "error"); code {
	case "invalid_auth", "not_authed", "token_revoked", "token_expired", "account_inactive", "no_permission",
		"not_allowed_token_type":
		return nil, &slackError{kind: slackAuth, code: code}
	case "thread_not_found":
		return nil, &slackError{kind: slackThreadMissing, code: code}
	case "already_reacted":
		return nil, &slackError{kind: slackAlreadyReacted, code: code}
	case "missing_scope":
		return nil, &slackError{kind: slackMissingScope, code: code,
			needed: safeScopes(text(object, "needed")), provided: safeScopes(text(object, "provided"))}
	case "ratelimited", "team_access_not_granted", "file_not_found", "invalid_blocks", "invalid_arguments",
		"channel_not_found", "not_in_channel", "is_archived", "msg_too_long", "internal_error", "service_unavailable",
		"invalid_arg_name", "invalid_array_arg", "invalid_charset", "invalid_form_data", "invalid_post_type", "request_timeout", "upload_failed", "file_uploads_disabled":
		return nil, &slackError{kind: slackCoded, code: code}
	}
	return nil, &slackError{kind: slackFailed}
}

var scopePart = regexp.MustCompile(`^[a-z_]+$`)

// safeScopes keeps the OAuth scopes of value, whose grammar leaves out
// tokens, URLs, controls and any other text.
func safeScopes(value string) string {
	if len(value) > 2048 {
		return ""
	}
	var scopes []string
	for i, scope := range strings.Split(value, ",") {
		if i == 32 {
			break
		}
		scope = strings.TrimSpace(scope)
		parts := strings.Split(scope, ":")
		if scope == "identify" || len(scope) <= 64 && len(parts) > 1 &&
			!slices.ContainsFunc(parts, func(part string) bool { return !scopePart.MatchString(part) }) {
			scopes = append(scopes, scope)
		}
	}
	return strings.Join(scopes, ",")
}

// text is the string member key of v, or "".
func text(v any, key string) string {
	object, _ := v.(map[string]any)
	s, _ := object[key].(string)
	return s
}

// ChatIdentities retains one successful lookup per member in the Hub.
type ChatIdentities struct{ members sync.Map }
type cachedIdentity struct {
	mu        sync.Mutex
	base      string
	tokenHash [32]byte
	identity  ChatIdentity
}

type slackChat struct {
	identities *ChatIdentities
	api        slackAPI
	member     string
	token      string
	tokenName  string
	appToken   string

	mu       sync.Mutex
	channels map[string]string
}

func (s *slackChat) post(ctx context.Context, method string, fields form) (map[string]any, error) {
	if s.token == "" {
		return nil, &slackError{kind: slackMissingCredential, code: s.tokenName}
	}
	return s.api.post(ctx, method, s.token, fields)
}

// named is the non-empty string member key of payload.
func named(payload map[string]any, key string) (string, error) {
	if value := text(payload, key); value != "" {
		return value, nil
	}
	return "", base.ErrServiceInvalidResult
}

// listing is payload's list key, every item an object, and the cursor of
// the next page.
func listing(payload map[string]any, key string) ([]map[string]any, string, error) {
	list, ok := payload[key].([]any)
	if !ok {
		return nil, "", base.ErrServiceInvalidResult
	}
	items := make([]map[string]any, len(list))
	for i, item := range list {
		if items[i], ok = item.(map[string]any); !ok {
			return nil, "", base.ErrServiceInvalidResult
		}
	}
	metadata, present := payload["response_metadata"]
	if _, isObject := metadata.(map[string]any); present && !isObject {
		return nil, "", base.ErrServiceInvalidResult
	}
	return items, text(metadata, "next_cursor"), nil
}

// page is a history's events: one message that is not an object or has a
// bad timestamp makes the whole page invalid.
func page(channel string, payload map[string]any) (ChatEventPage, error) {
	messages, cursor, err := listing(payload, "messages")
	if err != nil {
		return ChatEventPage{}, err
	}
	events := []ChatEvent{}
	for _, raw := range messages {
		event, ok, err := slackEvent(channel, raw)
		if err != nil {
			return ChatEventPage{}, err
		}
		if ok {
			if ts := text(raw, "latest_reply"); ts != "" {
				event.LatestReply, err = slackTime(ts)
				if err != nil {
					return ChatEventPage{}, err
				}
			}
			events = append(events, event)
		}
	}
	return ChatEventPage{events, cursor}, nil
}

func slackIdentityReason(err error) string {
	if failure, ok := errors.AsType[*slackError](err); ok && (failure.kind == slackAuth || failure.kind == slackCoded) {
		return failure.code
	}
	if service, ok := errors.AsType[*base.ServiceError](portError(err)); ok {
		return service.Key()
	}
	return base.ErrServiceFailed.Key()
}

func (s *slackChat) BotIdentity(ctx context.Context) (ChatIdentity, error) {
	identity, err := s.botIdentity(ctx)
	return identity, portError(err)
}

func (s *slackChat) botIdentity(ctx context.Context) (ChatIdentity, error) {
	if s.identities == nil {
		return s.lookupIdentity(ctx)
	}
	value, _ := s.identities.members.LoadOrStore(s.member, &cachedIdentity{})
	entry := value.(*cachedIdentity)
	entry.mu.Lock()
	defer entry.mu.Unlock()
	hash := sha256.Sum256([]byte(s.token))
	if entry.base == s.api.base && entry.tokenHash == hash && entry.identity.UserID != "" {
		return entry.identity, nil
	}
	identity, err := s.lookupIdentity(ctx)
	entry.base, entry.tokenHash, entry.identity = s.api.base, hash, identity
	return identity, err
}

func (s *slackChat) lookupIdentity(ctx context.Context) (ChatIdentity, error) {
	payload, err := s.post(ctx, "auth.test", form{})
	if err != nil {
		return ChatIdentity{}, err
	}
	user, err := named(payload, "user_id")
	if err != nil {
		return ChatIdentity{}, err
	}
	return ChatIdentity{user, text(payload, "user"), text(payload, "team")}, nil
}

// CheckCredentials tries the bot token with auth.test and the app token by
// opening a socket address. A failure keeps only the codes known safe.
func (s *slackChat) CheckCredentials(ctx context.Context) ([]CredentialCheck, error) {
	appTokenName := "SLACK_APP_TOKEN"
	if prefix, found := strings.CutSuffix(s.tokenName, "BOT_TOKEN"); found {
		appTokenName = prefix + "APP_TOKEN"
	}
	var checks []CredentialCheck
	for _, credential := range []struct{ name, token, method, tokenName string }{
		{"bot_token", s.token, "auth.test", s.tokenName},
		{"app_token", s.appToken, "apps.connections.open", appTokenName},
	} {
		check := CredentialCheck{Name: credential.name, Status: CredentialUnconfigured}
		if credential.token != "" {
			check.Status = CredentialOK
			payload, err := s.api.post(ctx, credential.method, credential.token, form{})
			if _, missing := named(payload, "user_id"); err == nil && credential.name == "bot_token" && missing != nil {
				err = &slackError{kind: slackInvalidResult}
			}
			if failure, failed := errors.AsType[*slackError](err); failed {
				check.Status = CredentialFailed
				check.Error, check.ErrorArgs = failure.credentialError(s.member, credential.tokenName)
			}
		}
		checks = append(checks, check)
	}
	return checks, nil
}

// ParseMessageURL reads a permalink, .../archives/<channel>/p<digits>, or a
// path of one, whose last six digits are the timestamp's microseconds.
func (s *slackChat) ParseMessageURL(link string) (ChatMessageRef, error) {
	parsed, err := base.ParseURL(link)
	if err != nil {
		origin, _ := base.ParseURL("https://slack.invalid/")
		if parsed, err = origin.Join(link); err != nil {
			return ChatMessageRef{}, base.ErrServiceNotFound
		}
	}
	parts := strings.Split(strings.Trim(parsed.Path(), "/"), "/")
	if len(parts) < 3 || parts[len(parts)-3] != "archives" {
		return ChatMessageRef{}, base.ErrServiceNotFound
	}
	digits := strings.TrimPrefix(parts[len(parts)-1], "p")
	if len(digits) <= 6 || strings.Trim(digits, "0123456789") != "" {
		return ChatMessageRef{}, base.ErrServiceNotFound
	}
	ts := digits[:len(digits)-6] + "." + digits[len(digits)-6:]
	return ChatMessageRef{parts[len(parts)-2], ts, queryValue(parsed, "thread_ts", ts)}, nil
}

// queryValue is the first non-empty value of name in u's query, or
// fallback.
func queryValue(u *base.URL, name, fallback string) string {
	for _, pair := range u.QueryPairs() {
		if pair[0] == name && pair[1] != "" {
			return pair[1]
		}
	}
	return fallback
}

func (s *slackChat) MentionedUserIDs(text string) []string { return slackMentions(text) }

func (s *slackChat) ListChannelEvents(ctx context.Context, channel string, query ChannelEventsQuery) (ChatEventPage, error) {
	fields := form{"channel": channel, "limit": strconv.Itoa(query.Limit), "include_all_metadata": "true",
		"inclusive": "true"}
	if query.Cursor != "" {
		fields["cursor"] = query.Cursor
	}
	if !query.Since.IsZero() {
		fields["oldest"] = slackTS(query.Since)
	}
	if !query.Until.IsZero() {
		fields["latest"] = slackTS(query.Until)
	}
	payload, err := s.post(ctx, "conversations.history", fields)
	if err != nil {
		return ChatEventPage{}, portError(err)
	}
	return page(channel, payload)
}

func (s *slackChat) ListThreadEvents(ctx context.Context, channel, thread, cursor string, limit int) (ChatEventPage, error) {
	fields := form{"channel": channel, "ts": thread, "limit": strconv.Itoa(limit), "include_all_metadata": "true"}
	if cursor != "" {
		fields["cursor"] = cursor
	}
	payload, err := s.post(ctx, "conversations.replies", fields)
	if err != nil {
		return ChatEventPage{}, portError(err)
	}
	return page(channel, payload)
}

// ResolveChannelID matches name, without spaces around it or a leading "#",
// against each channel's name and normalized name, and caches what it
// finds. A cursor that comes back again is an invalid answer.
func (s *slackChat) ResolveChannelID(ctx context.Context, name string) (string, bool, error) {
	name = strings.TrimLeft(strings.TrimSpace(name), "#")
	if name == "" {
		return "", false, nil
	}
	s.mu.Lock()
	id, cached := s.channels[name]
	s.mu.Unlock()
	if cached {
		return id, true, nil
	}
	seen := map[string]bool{}
	for cursor := ""; ; {
		fields := form{"limit": "1000", "exclude_archived": "true", "types": "public_channel,private_channel"}
		if cursor != "" {
			fields["cursor"] = cursor
		}
		payload, err := s.post(ctx, "conversations.list", fields)
		if err != nil {
			return "", false, portError(err)
		}
		channels, next, err := listing(payload, "channels")
		if err != nil {
			return "", false, err
		}
		for _, channel := range channels {
			if id := text(channel, "id"); id != "" && (text(channel, "name") == name || text(channel, "name_normalized") == name) {
				s.mu.Lock()
				s.channels[name] = id
				s.mu.Unlock()
				return id, true, nil
			}
		}
		if next == "" {
			return "", false, nil
		}
		if seen[next] {
			return "", false, base.ErrServiceInvalidResult
		}
		seen[next], cursor = true, next
	}
}

// Uploads normally return plain text. Only an explicit JSON failure overrides HTTP success.
func slackResponseFailure(resp *http.Response) error {
	body, err := io.ReadAll(io.LimitReader(resp.Body, (16<<20)+1))
	if err == nil && len(body) <= 16<<20 {
		value, _ := base.ParseJSON(body)
		if obj, ok := value.(map[string]any); ok && (obj["ok"] == false || resp.StatusCode != http.StatusOK && obj["ok"] != true) {
			_, failure := answer(obj)
			return failure
		}
	}
	if resp.StatusCode != http.StatusOK {
		return &slackError{kind: slackFailed}
	}
	return nil
}

func imageFailure(operation string, status int, err error) error {
	args := map[string]string{"operation": operation, "code": ""}
	key := "image_failed"
	if status == 0 {
		key = "image_no_response"
	} else {
		args["status"] = strconv.Itoa(status)
		if failure, ok := errors.AsType[*slackError](err); ok {
			if failure.code != "" {
				args["code"] = " (" + failure.code + ")"
			}
			if failure.kind == slackMissingScope {
				key = "image_scope"
				args["needed"], args["provided"] = failure.needed, failure.provided
			}
		}
	}
	return base.ServiceDiagnostic(base.ServiceFailure, "integrations.slack.chat_service."+key, args)
}

// Keep the status through validation of the method-specific success fields.
func (s *slackChat) imagePost(ctx context.Context, method string, fields form) (map[string]any, int, error) {
	if s.token == "" {
		return nil, 0, base.MissingCredentialError(s.tokenName)
	}
	var status int
	raw, err := s.api.postPayload(ctx, method, s.token, fields, &status)
	var payload map[string]any
	if err == nil {
		payload, err = answer(raw)
	}
	if err != nil {
		return nil, status, imageFailure(method, status, err)
	}
	return payload, status, nil
}

func (s *slackChat) uploadImage(ctx context.Context, image ChatImage) (string, error) {
	const method = "files.getUploadURLExternal"
	payload, status, err := s.imagePost(ctx, method, form{"filename": image.Name, "length": strconv.Itoa(len(image.Data))})
	if err != nil {
		return "", err
	}
	id, err := named(payload, "file_id")
	if err != nil {
		return "", imageFailure(method, status, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, text(payload, "upload_url"), bytes.NewReader(image.Data))
	if err != nil || req.URL.Host == "" || (req.URL.Scheme != "https" && !strings.HasPrefix(s.api.base, "http://")) {
		return "", imageFailure(method, status, nil)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := s.api.web.Do(req)
	if err != nil {
		return "", imageFailure("image upload", 0, nil)
	}
	defer resp.Body.Close()
	if failure := slackResponseFailure(resp); failure != nil {
		return "", imageFailure("image upload", resp.StatusCode, failure)
	}
	return id, nil
}

// Complete privately so only chat.postMessage publishes to the thread and returns its timestamp.
func (s *slackChat) imageBlocks(ctx context.Context, body string, images []ChatImage) (string, error) {
	// Keep mrkdwn intact in one section and reject oversize text before uploading any files.
	if utf8.RuneCountInString(body) > 3000 {
		return "", base.ServiceDiagnostic(base.ServiceFailure, "integrations.slack.chat_service.image_text_limit", nil)
	}
	blocks := []map[string]any{{"type": "section", "text": form{"type": "mrkdwn", "text": body}}}
	var files []form
	for _, img := range images {
		id, err := s.uploadImage(ctx, img)
		if err != nil {
			return "", err
		}
		files = append(files, form{"id": id, "title": img.Name})
		blocks = append(blocks, map[string]any{"type": "image", "slack_file": form{"id": id}, "alt_text": img.Name})
	}
	encoded, err := base.EncodeJSON(files)
	if err != nil {
		return "", err
	}
	const method = "files.completeUploadExternal"
	result, httpStatus, err := s.imagePost(ctx, method, form{"files": string(encoded)})
	if err != nil {
		return "", err
	}
	completed, _, err := listing(result, "files")
	if err != nil || len(completed) != len(files) {
		return "", imageFailure(method, httpStatus, nil)
	}
	for _, file := range files {
		if !slices.ContainsFunc(completed, func(c map[string]any) bool { return text(c, "id") == file["id"] }) {
			return "", imageFailure(method, httpStatus, nil)
		}
	}
	data, err := base.EncodeJSON(blocks)
	return string(data), err
}

func (s *slackChat) PostMessage(ctx context.Context, channel, body, thread string, options ChatPostOptions) (ChatPostResult, error) {
	status, images := options.Status, options.Images
	fields := form{"channel": channel, "text": body}
	if thread != "" {
		fields["thread_ts"] = thread
	}
	if status != nil {
		fields["metadata"] = string(slackMetadata(*status))
	}
	if len(images) > 0 {
		blocks, err := s.imageBlocks(ctx, body, images)
		if err != nil {
			return ChatPostResult{}, portError(err)
		}
		fields["blocks"] = blocks
		if options.AfterUpload != nil {
			if err := options.AfterUpload(); err != nil {
				return ChatPostResult{}, err
			}
		}
	}
	const method = "chat.postMessage"
	var payload map[string]any
	var err error
	var httpStatus int
	if len(images) > 0 {
		payload, httpStatus, err = s.imagePost(ctx, method, fields)
	} else {
		payload, err = s.post(ctx, method, fields)
	}
	if err != nil {
		return ChatPostResult{}, portError(err)
	}
	ts := text(payload, "ts")
	occurredAt, err := slackTime(ts)
	if err != nil {
		if httpStatus != 0 {
			return ChatPostResult{}, imageFailure(method, httpStatus, err)
		}
		return ChatPostResult{}, err
	}
	if thread == "" {
		thread = ts
	}
	return ChatPostResult{channel, ts, thread, occurredAt}, nil
}

var slackReactions = map[base.SemanticReaction]string{
	base.ReactionAck:       "white_check_mark",
	base.ReactionAgree:     "thumbsup",
	base.ReactionCelebrate: "tada",
	base.ReactionSupport:   "heart",
}

func (s *slackChat) AddReaction(ctx context.Context, channel, message string, reaction base.SemanticReaction) error {
	_, err := s.post(ctx, "reactions.add", form{"channel": channel, "timestamp": message, "name": slackReactions[reaction]})
	if failure, ok := errors.AsType[*slackError](err); ok && failure.kind == slackAlreadyReacted {
		return nil
	}
	return portError(err)
}

func (s *slackChat) NormalizeParticipantText(text string, labels map[string]string) string {
	return slackMention.ReplaceAllStringFunc(text, func(mention string) string {
		if label, ok := labels[slackMention.FindStringSubmatch(mention)[1]]; ok {
			return "@" + label
		}
		return "@participant"
	})
}

var (
	participantLabel = regexp.MustCompile(`@([A-Za-z0-9_-]+)`)
	// ephemeralLabel names a participant only for one conversation.
	ephemeralLabel = regexp.MustCompile(`(?i)^(?:user|agent)_\p{Nd}+$`)
)

func EphemeralLabel(label string) bool { return ephemeralLabel.MatchString(label) }

// RenderParticipantText writes each @label as a mention of the user it
// labels, ignoring ASCII case; among users with the same label, the last
// by ID wins. A label that is ephemeral for anyone is written without its
// "@", and an unknown one as it is.
func (s *slackChat) RenderParticipantText(text string, labels map[string]string) string {
	ids := slices.Sorted(maps.Keys(labels))
	return participantLabel.ReplaceAllStringFunc(text, func(match string) string {
		label := match[1:]
		for _, value := range labels {
			if asciiEqualFold(value, label) && EphemeralLabel(value) {
				return label
			}
		}
		for _, id := range slices.Backward(ids) {
			if value := labels[id]; id != "" && value != "" && asciiEqualFold(value, label) {
				return "<@" + id + ">"
			}
		}
		return match
	})
}

// asciiEqualFold compares as Rust's eq_ignore_ascii_case: only ASCII
// letters fold.
func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		if lowerASCII(a[i]) != lowerASCII(b[i]) {
			return false
		}
	}
	return true
}

func lowerASCII(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}
