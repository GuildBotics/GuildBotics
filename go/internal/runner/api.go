package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
	"guildbotics/go/internal/vm"
)

var (
	// ErrLost is a request of a lease that is not current any more: stop,
	// report nothing.
	ErrLost = errors.New("the lease is no longer current")
	// ErrUnauthorized is the runner's token refused (revoked): the runner
	// stops.
	ErrUnauthorized = errors.New("the runner token is not valid (revoked?)")
)

// message is an error whose text is a sentence shown as it is.
type message string

func (m message) Error() string { return string(m) }

// requestLimit is the longest a request to the Hub, its body included, may
// take; quickLimit that of the requests of every poll.
const (
	requestLimit = 600 * time.Second
	quickLimit   = 10 * time.Second
)

// API is the Hub's runner API, called with the runner's token.
type API struct {
	url   string
	token string
	http  *http.Client
}

// NewAPI is the runner API of the server at url (its base URL), called with
// token through transport: the proxy the entry chose, or a test's in-memory
// connections. Nil is a transport without a proxy.
func NewAPI(url, token string, transport http.RoundTripper) *API {
	return &API{url: strings.TrimRight(url, "/"), token: token, http: newClient(transport)}
}

// newClient follows up to 10 redirects, dropping the token when one leaves
// the server it was sent to.
func newClient(transport http.RoundTripper) *http.Client {
	if transport == nil {
		transport = &http.Transport{}
	}
	return &http.Client{
		Transport: transport,
		Timeout:   requestLimit,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if previous := via[len(via)-1].URL; req.URL.Scheme != previous.Scheme || req.URL.Host != previous.Host {
				req.Header.Del("Authorization")
			}
			return nil
		},
	}
}

func (a *API) at(path string) string { return a.url + "/api/v1" + path }

// request is one call of the runner API.
type request struct {
	method, path string
	// lease, when set, goes in ci.LeaseHeader.
	lease string
	// json, when set, is the body as JSON; else body is.
	json any
	body []byte
	// limit, when set, bounds the call, reading the reply included.
	limit time.Duration
}

// unreachable is a request that got no reply, or a reply that could not be
// read. The URL stays out of it.
func unreachable(err error) error {
	return message("The GuildBotics server is not reachable: " + withoutURL(err).Error())
}

// withoutURL is err without the URL a failed request names.
func withoutURL(err error) error {
	if failed, ok := errors.AsType[*url.Error](err); ok {
		return failed.Err
	}
	return err
}

// open sends r and checks its reply, whose body the caller closes.
func (a *API) open(ctx context.Context, r request) (*http.Response, error) {
	body := r.body
	if r.json != nil {
		encoded, err := json.Marshal(r.json)
		if err != nil {
			return nil, err
		}
		body = encoded
	}
	req, err := http.NewRequestWithContext(ctx, r.method, a.at(r.path), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	if r.json != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if r.lease != "" {
		req.Header.Set(ci.LeaseHeader, r.lease)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, unreachable(err)
	}
	return MemberResponse(resp)
}

// call sends r and reads its JSON reply into out, unless out is nil or the
// reply has no content. Returns the reply's status.
func (a *API) call(ctx context.Context, r request, out any) (int, error) {
	if r.limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.limit)
		defer cancel()
	}
	resp, err := a.open(ctx, r)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return resp.StatusCode, nil
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, unreachable(err)
	}
	if err := base.DecodeJSON(data, out); err != nil {
		path, _, _ := strings.Cut(r.path, "?")
		return 0, base.ResponseDecodeError("", "Hub "+r.method+" "+path, err)
	}
	return resp.StatusCode, nil
}

// MemberResponse is resp when it succeeded. Otherwise it is closed, and the
// error is ErrLost (409), ErrUnauthorized (401), or the Hub's message with
// the status.
func MemberResponse(resp *http.Response) (*http.Response, error) {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	switch resp.StatusCode {
	case http.StatusConflict:
		return nil, ErrLost
	case http.StatusUnauthorized:
		return nil, ErrUnauthorized
	}
	message, ok := errorMessage(data)
	if !ok {
		message = "request failed"
	}
	return nil, errors.New(message + " (" + strconv.Itoa(resp.StatusCode) + ")")
}

// MemberRequest is a request to path of the member-run API, with the
// runner's token, for Do.
func (a *API) MemberRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, a.at("/runner/member-runs/"+path), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	return req, nil
}

// Do sends req with the API's client.
func (a *API) Do(req *http.Request) (*http.Response, error) { return a.http.Do(req) }

// Health is the Hub's version and what it lets the runner take.
func (a *API) Health(ctx context.Context) (ci.RunnerHealth, error) {
	var health ci.RunnerHealth
	_, err := a.call(ctx, request{method: http.MethodGet, path: "/runner/health", limit: quickLimit}, &health)
	return health, err
}

// Me is the member the token belongs to.
func (a *API) Me(ctx context.Context) (any, error) {
	var me any
	_, err := a.call(ctx, request{method: http.MethodGet, path: "/me"}, &me)
	return me, err
}

// SyncImages loads the Hub's archives of this CPU whose configuration
// digests the image cache of ms does not hold.
func (a *API) SyncImages(ctx context.Context, ms *executor.Microsandbox) error {
	inventory, err := ms.Inventory(ctx)
	if err != nil {
		return err
	}
	var archives []ci.Archive
	if _, err := a.call(ctx, request{method: http.MethodGet, path: "/runner/images?architecture=" + ci.Architecture()}, &archives); err != nil {
		return err
	}
	var failures []string
	for _, archive := range archives {
		references := make([]string, len(archive.Images))
		for i, image := range archive.Images {
			references[i] = image.Reference
		}
		err := a.syncArchive(ctx, ms, inventory.Images, archive)
		if errors.Is(err, ErrUnauthorized) {
			return err
		}
		if err != nil {
			failures = append(failures, strings.Join(references, ", ")+": "+err.Error())
		}
	}
	ms.Collect(ctx)
	if len(failures) > 0 {
		return errors.New(strings.Join(failures, "; "))
	}
	return nil
}

// syncArchive loads the images of archive whose digests snapshot, the
// cache before the synchronization, does not hold.
func (a *API) syncArchive(ctx context.Context, ms *executor.Microsandbox, snapshot []ci.Image, archive ci.Archive) error {
	type need struct {
		image  ci.Image
		before string // "" when the cache held none
	}
	var needed []need
	for _, image := range archive.Images {
		if image.Architecture != ci.Architecture() {
			continue
		}
		before := ""
		for _, held := range snapshot {
			if held.Supports(image.Reference) {
				before = held.Digest
				break
			}
		}
		if before != image.Digest {
			needed = append(needed, need{image, before})
		}
	}
	if len(needed) == 0 {
		return nil
	}
	if err := os.MkdirAll(ms.Home(), 0o777); err != nil {
		return err
	}
	temp, err := os.CreateTemp(ms.Home(), ".tmp")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	hash, _, err := a.download(ctx, "/runner/images/"+archive.ID, "", temp, func(err error) error { return err })
	if err != nil {
		return err
	}
	if hex.EncodeToString(hash) != archive.ID {
		return errors.New("CI archive digest mismatch")
	}
	lock, err := ms.LockImages(ctx, true, nil)
	if err != nil {
		return err
	}
	defer lock.Release()
	digest := func(reference string) (string, error) {
		held, err := ms.Inspect(ctx, reference)
		// Match Inventory: an unusable entry has no runnable digest.
		if vm.ImageNeedsReload(err) {
			return "", nil
		}
		if err != nil || held == nil {
			return "", err
		}
		return held.ConfigDigest, nil
	}
	for _, n := range needed {
		held, err := digest(n.image.Reference)
		if err != nil {
			return err
		}
		// A concurrent writer owns any version installed during the download.
		if held != n.before || held == n.image.Digest {
			continue
		}
		if err := ms.LoadAs(ctx, temp.Name(), n.image.Reference); err != nil {
			return err
		}
		if held, err := digest(n.image.Reference); err != nil {
			return err
		} else if held != n.image.Digest {
			return message("Loaded image " + n.image.Reference + " has an unexpected digest")
		}
	}
	return nil
}

// download writes the body of GET path to file, which it closes: the body's
// SHA-256 and size. writing says what a failed write of the file is.
func (a *API) download(ctx context.Context, path, lease string, file *os.File, writing func(error) error) ([]byte, uint64, error) {
	defer file.Close()
	resp, err := a.open(ctx, request{method: http.MethodGet, path: path, lease: lease})
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	hash := sha256.New()
	var size uint64
	chunk := make([]byte, 64<<10)
	for {
		n, err := resp.Body.Read(chunk)
		hash.Write(chunk[:n])
		size += uint64(n)
		if _, err := file.Write(chunk[:n]); err != nil {
			return nil, 0, writing(err)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, unreachable(err)
		}
	}
	if err := file.Close(); err != nil {
		return nil, 0, writing(err)
	}
	return hash.Sum(nil), size, nil
}

// work is what a claim handed out: a CI attempt, with the executor's health
// as reported, or a member run's work.
type work struct {
	attempt *Claim
	health  executor.Health
	member  *ci.ClaimedWork
}

// Claim is a claimed CI attempt.
type Claim struct {
	Execution ci.ExecutionLimits `json:",embed"`
	AttemptID string             `json:"attempt_id"`
	Lease     string             `json:"lease"`
	LeaseSecs uint64             `json:"lease_secs"`
	ReuseOnly bool               `json:"reuse_only"`
	Repo      string             `json:"repo"`
	SHA       string             `json:"sha"`
	Attempt   uint64             `json:"attempt"`
	Job       ci.JobDef          `json:"job"`
	// VerifiedSHA reaches a job that declares verified_sha.
	VerifiedSHA *string   `json:"verified_sha"`
	CacheWrite  bool      `json:"cache_write"`
	Network     bool      `json:"network"`
	QueuedSecs  uint64    `json:"queued_secs"`
	Reuse       *ci.Reuse `json:"reuse"`
	// MemberKeep, when set, is the member runs' checkouts to keep.
	MemberKeep *[]string `json:"member_keep,omitzero"`
}

// claim reports the runner and claims work, nil when there is none.
func (a *API) claim(ctx context.Context, report *ci.RunnerReport) (*work, error) {
	var body jsontext.Value
	status, err := a.call(ctx, request{method: http.MethodPost, path: "/runner/claim", json: report, limit: quickLimit}, &body)
	if err != nil || status == http.StatusNoContent {
		return nil, err
	}
	var members map[string]jsontext.Value
	_ = json.Unmarshal(body, &members)
	if _, isMember := members["work"]; isMember {
		var claimed ci.ClaimedWork
		if err := json.Unmarshal(body, &claimed); err != nil {
			return nil, base.ResponseDecodeError("", "Hub POST /runner/claim", err)
		}
		return &work{member: &claimed}, nil
	}
	var claim Claim
	if err := base.DecodeJSON(body, &claim); err != nil {
		return nil, base.ResponseDecodeError("", "Hub POST /runner/claim", err)
	}
	return &work{attempt: &claim}, nil
}

// cacheDecisions are the Hub's decisions on the pending cache images ids.
func (a *API) cacheDecisions(ctx context.Context, ids []string) (map[string]ci.CacheDecision, error) {
	var decisions map[string]ci.CacheDecision
	_, err := a.call(ctx, request{method: http.MethodPost, path: "/runner/cache", json: ids, limit: quickLimit}, &decisions)
	return decisions, err
}

// Source writes the commit's Git bundle to dest; returns its size.
func (a *API) Source(ctx context.Context, c *Claim, dest string) (uint64, error) {
	writing := func(err error) error { return fmt.Errorf("cannot write the source: %w", err) }
	file, err := os.Create(dest)
	if err != nil {
		return 0, writing(err)
	}
	_, size, err := a.download(ctx, "/runner/attempts/"+c.AttemptID+"/source", c.Lease, file, writing)
	return size, err
}

// Heartbeat renews the lease: whether the Hub asks the runner to stop.
func (a *API) Heartbeat(ctx context.Context, c *Claim) (bool, error) {
	var reply map[string]any
	_, err := a.call(ctx, request{method: http.MethodPost, path: "/runner/attempts/" + c.AttemptID + "/heartbeat",
		json: map[string]string{"lease": c.Lease}}, &reply)
	stop, _ := reply["cancel"].(bool)
	return stop, err
}

// Log appends data to the attempt's log: whether the Hub truncated it.
func (a *API) Log(ctx context.Context, c *Claim, data []byte) (bool, error) {
	var reply map[string]any
	_, err := a.call(ctx, request{method: http.MethodPost, path: "/runner/attempts/" + c.AttemptID + "/log",
		lease: c.Lease, body: data}, &reply)
	truncated, _ := reply["truncated"].(bool)
	return truncated, err
}

// Artifact uploads the artifact name, a zip archive.
func (a *API) Artifact(ctx context.Context, c *Claim, name string, data []byte) error {
	_, err := a.call(ctx, request{method: http.MethodPut, path: "/runner/attempts/" + c.AttemptID + "/artifacts/" + name,
		lease: c.Lease, body: data}, nil)
	return err
}

// Finish reports how the attempt ended.
func (a *API) Finish(ctx context.Context, c *Claim, conclusion string, details *string, info ci.ResultInfo, releasePoints []string) error {
	_, err := a.call(ctx, request{method: http.MethodPost, path: "/runner/attempts/" + c.AttemptID + "/finish", json: struct {
		Lease         string               `json:"lease"`
		Conclusion    string               `json:"conclusion"`
		Details       *string              `json:"details"`
		ImageDigest   *string              `json:"image_digest"`
		PeakMemoryMiB *uint64              `json:"peak_memory_mib"`
		Resources     *ci.AttemptResources `json:"resources"`
		ReusedFrom    *string              `json:"reused_from"`
		CacheKey      *string              `json:"cache_key"`
		ReleasePoints []string             `json:"release_points"`
		ImageMissing  bool                 `json:"image_missing,omitzero"`
	}{c.Lease, conclusion, details, info.ImageDigest, info.PeakMemoryMiB, info.Resources, info.ReusedFrom,
		info.CacheKey, releasePoints, info.ImageMissing}}, nil)
	return err
}
