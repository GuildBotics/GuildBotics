package branvil

import (
	"fmt"
	"html"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
	nethtml "golang.org/x/net/html"
	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

var absoluteLink = regexp.MustCompile("(?i)(?:https?:)?//[^\\s\\x{0B}\\x{85}\\p{Z}<>\"')" + "\x60" + "]+")
var hubPaths = []string{"/api/v1", "/workspaces", "/-/guildbotics"}

func containsHubLink(markdown, hubURL string) bool {
	hub, err := base.ParseURL(hubURL)
	if err != nil {
		return false
	}
	loopback := func(u *base.URL) bool {
		ip, err := netip.ParseAddr(strings.Trim(u.Host(), "[]"))
		return u.Host() == "localhost" || err == nil && ip.IsLoopback()
	}
	same := func(u *base.URL) bool {
		port, _ := u.PortOrDefault()
		hubPort, _ := hub.PortOrDefault()
		return hub.SameOrigin(u) || u.Scheme() == hub.Scheme() && port == hubPort && loopback(u) && loopback(hub)
	}
	link := func(raw string) bool {
		raw = html.UnescapeString(raw)
		u, err := hub.Join(raw)
		if err != nil || !same(u) {
			return false
		}
		if _, err = base.ParseURL(raw); err == nil || strings.HasPrefix(raw, "//") {
			return true
		}
		path, err := url.PathUnescape(u.Path())
		if err != nil {
			path = u.Path()
		}
		for _, prefix := range hubPaths {
			if path == prefix || strings.HasPrefix(path, prefix+"/") {
				return true
			}
		}
		return false
	}
	for _, raw := range absoluteLink.FindAllString(markdown, -1) {
		if u, err := hub.Join(strings.TrimRight(raw, ".,;!?")); err == nil && same(u) {
			return true
		}
	}
	htmlLinks := func(raw string) bool {
		tokens := nethtml.NewTokenizer(strings.NewReader(raw))
		for {
			switch tokens.Next() {
			case nethtml.ErrorToken:
				return false
			case nethtml.StartTagToken, nethtml.SelfClosingTagToken:
				for _, attr := range tokens.Token().Attr {
					switch attr.Key {
					case "href", "src":
						if link(attr.Val) {
							return true
						}
					case "srcset":
						for _, candidate := range strings.Split(attr.Val, ",") {
							fields := strings.Fields(candidate)
							if len(fields) > 0 && link(fields[0]) {
								return true
							}
						}
					}
				}
			}
		}
	}
	source := []byte(markdown)
	found := false
	_ = ast.Walk(referenceMarkdown.Parser().Parse(text.NewReader(source)), func(node ast.Node, enter bool) (ast.WalkStatus, error) {
		if !enter {
			return ast.WalkContinue, nil
		}
		switch n := node.(type) {
		case *ast.Link:
			found = link(string(n.Destination))
		case *ast.Image:
			found = link(string(n.Destination))
		case *ast.AutoLink:
			found = link(string(n.URL(source)))
		case *ast.RawHTML:
			var raw strings.Builder
			for i := 0; i < n.Segments.Len(); i++ {
				s := n.Segments.At(i)
				raw.Write(s.Value(source))
			}
			found = htmlLinks(raw.String())
		case *ast.HTMLBlock:
			var raw strings.Builder
			for i := 0; i < n.Lines().Len(); i++ {
				s := n.Lines().At(i)
				raw.Write(s.Value(source))
			}
			found = htmlLinks(raw.String())
		}
		if found {
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return found
}

func githubReference(here, there string, number uint64) string {
	if strings.EqualFold(here, there) {
		return fmt.Sprintf("#%d", number)
	}
	return fmt.Sprintf("%s#%d", there, number)
}

func (a *App) composeUpstream(repo *Repo, p *Pull, repository string) (PublicPullText, error) {
	if p.PublicText == nil {
		return PublicPullText{}, nil
	}
	return read(a.Store, func(r *store.Reader) (PublicPullText, error) {
		g := a.upstream.github
		rewrite := func(source string) (string, error) {
			var body strings.Builder
			at := 0
			for _, found := range referencesIn(source, a.BaseURL) {
				target, err := resolveReference(r, repo, found.ref)
				if err != nil {
					return "", err
				}
				if target == nil {
					continue
				}
				mark := "#"
				if target.pull != nil {
					mark = "!"
				}
				replacement := fmt.Sprintf("`%s%s%d`", target.repo.Path, mark, target.number())
				if target.ticket != nil && target.ticket.UpstreamIssue != nil {
					raw := *target.ticket.UpstreamIssue
					if there, n := g.issue(raw); n != 0 {
						replacement = githubReference(repository, there, n)
						if found.ref.url {
							replacement = raw
						}
					}
				} else if target.pull != nil {
					pub, err := publication(target.pull)
					if err != nil {
						return "", err
					}
					if pub != nil && pub.Provider != "github" && pub.Number != nil {
						replacement = fmt.Sprintf("`!%d`", *pub.Number)
					} else if pub != nil && pub.Number != nil {
						replacement = githubReference(repository, pub.Repository, *pub.Number)
						if found.ref.url && pub.URL != nil {
							replacement = *pub.URL
						}
					}
				}
				body.WriteString(source[at:found.start])
				body.WriteString(replacement)
				at = found.end
			}
			body.WriteString(source[at:])
			return body.String(), nil
		}
		out := *p.PublicText
		imported := p.PublicTextImported
		var err error
		if imported == nil || !imported.Title {
			out.Title, err = rewrite(out.Title)
			if err != nil {
				return out, err
			}
		}
		type issueLine struct {
			reference string
			closes    bool
		}
		var issues []issueLine
		for _, l := range p.Tickets {
			raw := ""
			if l.Local != nil {
				var t Ticket
				found, err := r.Get(store.Tickets, itemKey(l.Local.Repo, l.Local.Number), &t)
				if err != nil {
					return out, err
				}
				if found && t.UpstreamIssue != nil {
					raw = *t.UpstreamIssue
				}
			} else {
				raw = l.URL
			}
			there, n := g.issue(raw)
			if n == 0 {
				continue
			}
			ref := githubReference(repository, there, n)
			found := false
			for i := range issues {
				if issues[i].reference == ref {
					issues[i].closes = issues[i].closes || l.Closes && l.Local != nil
					found = true
					break
				}
			}
			if !found {
				issues = append(issues, issueLine{ref, l.Closes && l.Local != nil})
			}
		}
		foot := make([]string, 0, len(issues))
		for _, issue := range issues {
			action := "Refs "
			if issue.closes {
				action = "Closes "
			}
			foot = append(foot, action+issue.reference)
		}
		if imported != nil && imported.Body != nil {
			old := strings.Join(imported.Body.IssueLines, "\n")
			if old == strings.Join(foot, "\n") {
				return out, nil
			}
			if imported.Body.HasGeneratedFooter {
				if out.Body == old {
					out.Body = ""
				} else {
					out.Body = strings.TrimSuffix(out.Body, "\n\n"+old)
				}
			}
		} else {
			out.Body, err = rewrite(strings.TrimRight(out.Body, " \r\n\t"))
			if err != nil {
				return out, err
			}
		}
		existing := map[string]bool{}
		for line := range strings.SplitSeq(out.Body, "\n") {
			existing[line] = true
		}
		foot = slices.DeleteFunc(foot, func(line string) bool { return existing[line] })
		if len(foot) > 0 {
			if out.Body != "" {
				out.Body += "\n\n"
			}
			out.Body += strings.Join(foot, "\n")
		}
		return out, nil
	})
}

func (a *App) checkedUpstreamText(repo *Repo, p *Pull, repository string) (PublicPullText, error) {
	out, err := a.composeUpstream(repo, p, repository)
	if err != nil {
		return out, err
	}
	if p.PublicText == nil || strings.TrimSpace(out.Title) == "" || strings.TrimSpace(p.PublicText.Body) == "" {
		return out, newError(400, "public_text_missing", "Provide a public title and description.")
	}
	return out, a.checkComposedText(out)
}

func (a *App) checkComposedText(out PublicPullText) error {
	if containsHubLink(out.Title, a.BaseURL) || containsHubLink(out.Body, a.BaseURL) {
		return newError(400, "public_text_hub_links", "Remove links to Hub pages and attachments from the public text.")
	}
	return nil
}
