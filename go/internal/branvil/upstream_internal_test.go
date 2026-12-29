package branvil

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"guildbotics/go/internal/base/basetest"
)

func TestGitHubReadIdentifiesAnInvalidResponse(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/acme/demo/pulls/1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"number":"fixture-private-value"}`))
	})
	g := newGitHub(GitHubConfig{APIURL: "http://github.test"})
	g.http = basetest.ServeInMemory(t, mux)
	var pull githubPull
	err := g.get(t.Context(), upstreamUser{member: "fixture", token: "fixture"}, "/repos/acme/demo/pulls/1", &pull)
	if err == nil || !strings.Contains(err.Error(), "GitHub") || !strings.Contains(err.Error(), "uint64") ||
		strings.Contains(err.Error(), "fixture-private-value") {
		t.Fatalf("GitHub pull response: %v", err)
	}
}

func TestGitHubRepositoryNamesAndReferenceEncoding(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"GuildBotics/GuildBotics", "a-b/c.d_e", "o/n"} {
		if !githubRepo.MatchString(name) {
			t.Errorf("refused %q", name)
		}
	}
	for _, name := range []string{"", "o", "o/n/x", "o/.n", "o_x/n", "-/n", "o/n?x", "../n"} {
		if githubRepo.MatchString(name) {
			t.Errorf("accepted %q", name)
		}
	}
	if got := githubEscape("ticket/c++#2&x%", true); got != "ticket/c%2B%2B%232%26x%25" {
		t.Error(got)
	}
	if got := githubEscape("o:fix/c++", false); got != "o%3Afix%2Fc%2B%2B" {
		t.Error(got)
	}
	g := newGitHub(defaultConfigFile().Upstream.GitHub)
	repo, n := g.issue("https://github.com/acme/demo/issues/12")
	if githubReference("acme/demo", repo, n) != "#12" || githubReference("ACME/Demo", repo, n) != "#12" || githubReference("acme/other", repo, n) != "acme/demo#12" {
		t.Fatal("wrong GitHub issue reference")
	}
	for _, link := range []string{"https://github.com/acme/demo/pull/12", "https://github.com/acme/demo/issues/012", "https://github.com/acme/demo/issues/12/x", "http://127.0.0.1:7878/workspaces/acme/repos/demo/tickets/12"} {
		if _, n := g.issue(link); n != 0 {
			t.Errorf("accepted %q", link)
		}
	}
}

func TestUpstreamGitErrorsChooseUsefulLineAndRedact(t *testing.T) {
	t.Parallel()
	if got := redactUpstream(" fatal: bad fixture-password value ", "fixture-password"); got != "fatal: bad *** value" {
		t.Error(got)
	}
	if got := redactUpstream(strings.Repeat("x", 5000), "fixture-password"); len(got) >= 700 {
		t.Error("Git message exceeded the bound")
	}
	out := &Output{Stderr: "error: failed to push some refs to 'x'\nfatal: Authentication failed for 'https://h/x.git/'\n"}
	if got := upstreamGitFailure(out, ""); got != "fatal: Authentication failed for 'https://h/x.git/'" {
		t.Error(got)
	}
}

func TestGitHubCursorsKeepLiteralPlus(t *testing.T) {
	t.Parallel()
	for _, item := range []struct {
		header, want string
		bad          bool
	}{
		{"", "", false},
		{"<https://api.github.com/repositories/9/dependabot/alerts?per_page=2&after=a+b%2F%3D>; rel=\"next\"", "a+b/=", false},
		{"<https://x/a?before=z>; rel=\"prev\", <https://x/a?after=y>; rel=\"next\"", "y", false},
		{"<https://x/a?before=z>; rel=\"prev\"", "", false},
		{"<https://x/a?per_page=30&page=2>; rel=\"next\"", "", true},
		{"<https://x/a>; rel=\"next\"", "", true},
	} {
		got, err := cursorFromGitHub(item.header)
		if got != item.want || (err != nil) != item.bad {
			t.Errorf("Link %q gave %q %v", item.header, got, err)
		}
	}
}

func TestGitHubPublicTextOnlyRejectsHubLinks(t *testing.T) {
	t.Parallel()
	hub := "http://127.0.0.1:7878"
	for _, link := range []string{
		"See http://127.0.0.1:7878/workspaces/demo.",
		"Visit http://localhost:7878.",
		"![Avatar](/api/v1/members/alice/avatar?v=1)",
		"![Avatar](/%61pi/v1/members/alice/avatar?v=1)",
		"<picture><source srcset='public.png 1x, /api/v1/members/alice/avatar 2x'><img src='public.png'></picture>",
		"[Workspaces](/api/v1/workspaces)",
		"<img src='&#47;api/v1/repos/demo/attachments/1'>",
		"[Review](http://localhost:7878/workspaces/demo)",
		"<http://[::1]:7878/workspaces/demo>",
		"[Review](/workspaces/demo/repos/project/pulls/1)",
		"![Screenshot](/api/v1/repos/demo%2Fproject/attachments/1)",
		"<img src='/api/v1/repos/demo%2Fproject/attachments/1'>",
		"[Review][1]\n\n[1]: /workspaces/demo/repos/project/pulls/1",
		"http://127.0.0.1:7878　x",
	} {
		if !containsHubLink(link, hub) {
			t.Errorf("missed Hub link %q", link)
		}
	}
	for _, text := range []string{
		"Run the app at http://localhost:3000.",
		"[Dev app](http://127.0.0.1:3000/workspaces/demo)",
		"[IPv6 dev app](http://[::1]:3000/workspaces/demo)",
		"[External](https://example.test/workspaces/demo)",
		"[Docs](docs/README.md)",
		"The `workspaces/` directory",
	} {
		if containsHubLink(text, hub) {
			t.Errorf("refused public text %q", text)
		}
	}
}

func TestLandingActionUsesThisPullAndItsConditions(t *testing.T) {
	t.Parallel()
	r := Repo{DefaultBranch: "main", AutoLand: true}
	p := Pull{Base: "main"}
	v := landingView{landingState: landingState{Head: "head"}}
	var f followingView
	var x *publishedPull
	check := func(want string) {
		t.Helper()
		if got, _ := nextLanding(&r, &p, &v, x, f); got != want {
			t.Errorf("action = %s, want %s", got, want)
		}
	}
	check("auto_merge")
	r.AutoLand = false
	check("owner_merge")
	r.Upstream = &Upstream{Provider: "github", Repository: "octo/demo"}
	check("owner_publish")
	p.Base = "ticket/parent"
	check("owner_merge")
	r.AutoLand = true
	check("auto_merge")
	p.Base = "main"
	check("publishing")
	problem := "failed"
	v.Error = &problem
	check("owner_fix_auto")
	v.Blockers = []landingReason{{Code: "unanswered"}}
	check("conditions")
	v.Blockers = nil
	n, head := uint64(2), "head"
	x = &publishedPull{Number: &n, State: "open", Pushed: &head}
	check("host_checks")
	x.MergeableHead = &head
	check("owner_merge_host")
	f.Error = &problem
	check("host_checks")
	f.Error = nil
	x.register(60)
	check("host_checks")
	x.Stopped = &problem
	check("owner_publish")
	x.State = "closed"
	v.Blockers = []landingReason{{Code: "host_failed"}}
	check("host_closed")
	x.State = "merged"
	v.Blockers = []landingReason{{Code: "already_in_base"}}
	check("following")
	f.Stopped = &problem
	check("owner_fix_following")
}

type failedGitHubTransport struct{ cause error }

func (f failedGitHubTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.cause }

func TestGitHubNetworkFailuresOmitRequestAndPeerData(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cause error
		want  string
	}{
		{&net.DNSError{Name: "private-host"}, "DNS"},
		{tls.RecordHeaderError{Msg: "private-record"}, "TLS"},
		{context.DeadlineExceeded, "timed out"},
	} {
		g := newGitHub(GitHubConfig{APIURL: "https://github.test"})
		g.http.Transport = failedGitHubTransport{tc.cause}
		err := g.get(t.Context(), upstreamUser{token: "private-value"}, "/private-path", nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private") {
			t.Errorf("%s: %v", tc.want, err)
		}
	}
}

func TestGitHubTLSAlert(t *testing.T) {
	t.Parallel()
	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13}
	server.StartTLS()
	defer server.Close()
	proxy, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, viaProxy := range []bool{false, true} {
		g := newGitHub(GitHubConfig{APIURL: server.URL})
		transport := server.Client().Transport.(*http.Transport).Clone()
		defer transport.CloseIdleConnections()
		transport.TLSClientConfig.MaxVersion = tls.VersionTLS12
		if viaProxy {
			transport.Proxy = http.ProxyURL(proxy)
			g.api = "https://github.test"
		}
		g.http.Transport = transport
		err := g.get(t.Context(), upstreamUser{token: "private-value"}, "/private-path", nil)
		if err == nil || !strings.Contains(err.Error(), "TLS") || strings.Contains(err.Error(), "private") {
			t.Errorf("proxy=%v: %v", viaProxy, err)
		}
	}
}
