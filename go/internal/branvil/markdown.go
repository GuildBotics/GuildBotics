package branvil

import (
	"strconv"
	"strings"

	"guildbotics/go/internal/branvil/store"
)

// Markdown references resolved for display. Parsing and target lookup are
// shared with the upstream publisher; the GUI never interprets references.

// refTarget is what a reference names: a ticket or a pull request, in the
// repository it is in now.
type refTarget struct {
	repo   *Repo
	ticket *Ticket
	pull   *Pull
}

// number is its number in its repository, which a reference to a moved
// ticket does not carry.
func (t *refTarget) number() uint64 {
	if t.ticket != nil {
		return t.ticket.Number
	}
	return t.pull.Number
}

// resolveReference is what ref names, nil when nothing: a missing target
// belongs to neither display linking nor host rewriting. Storage errors,
// unlike a missing repository, are not hidden.
func resolveReference(r *store.Reader, own *Repo, ref reference) (*refTarget, error) {
	notFound := func(err error) bool { return appError(err).Code == "not_found" }
	repo := own
	if ref.repository != "" {
		var err error
		if repo, err = repoByPath(r, ref.repository); err != nil {
			if notFound(err) {
				return nil, nil
			}
			return nil, err
		}
	}
	if ref.kind == refTicket {
		// A ticket moved to another repository is what its old reference
		// names, where it is now.
		repo, t, err := ticketByKey(r, repo, strconv.FormatUint(ref.number, 10))
		if err != nil {
			if notFound(err) {
				return nil, nil
			}
			return nil, err
		}
		return &refTarget{repo: repo, ticket: t}, nil
	}
	var p Pull
	found, err := r.Get(store.Pulls, itemKey(repo.ID, ref.number), &p)
	if err != nil || !found {
		return nil, err
	}
	return &refTarget{repo: repo, pull: &p}, nil
}

// MarkdownInput is Markdown to resolve.
type MarkdownInput struct {
	Source string `json:"source"`
}

// MarkdownView is Markdown with its references resolved.
type MarkdownView struct {
	// Markdown is the original Markdown with resolved prose references
	// replaced by HTML anchors. Still untrusted content: clients must
	// sanitize after rendering.
	Markdown string `json:"markdown"`
}

var attributeText = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;",
	// These are HTML attribute text embedded in Markdown (including table
	// rows); raw pipes and line breaks would change its structure.
	"|", "&#124;", "\n", "&#10;", "\r", "&#13;")

func (a *App) renderMarkdown(c *caller, path, source string) (*MarkdownView, error) {
	own, err := a.visible(c, path)
	if err != nil {
		return nil, err
	}
	if err := checkText("source", source, maxText); err != nil {
		return nil, err
	}
	return read(a.Store, func(r *store.Reader) (*MarkdownView, error) {
		targets := map[reference]*refTarget{}
		var out strings.Builder
		at := 0
		for _, found := range referencesIn(source, a.BaseURL) {
			target, seen := targets[found.ref]
			if !seen {
				var err error
				if target, err = resolveReference(r, own, found.ref); err != nil {
					return nil, err
				}
				targets[found.ref] = target
			}
			out.WriteString(source[at:found.start])
			label := source[found.start:found.end]
			switch {
			case target != nil:
				kind, state, title, route := "ticket", "", "", "tickets"
				if t := target.ticket; t != nil {
					state, title = t.State, t.Title
				} else {
					p := target.pull
					kind, state, title, route = "pull", p.State, p.Title, "pulls"
					if p.Merged {
						state = "merged"
					}
				}
				url := itemURL(a.BaseURL, target.repo.Path, route, target.number())
				out.WriteString(`<a href="` + attributeText.Replace(url) + `" data-branvil-kind="` + kind +
					`" data-branvil-state="` + state + `" title="` + attributeText.Replace(title) + `">` +
					attributeText.Replace(label) + "</a>")
			case found.ref.url:
				// GFM auto-links bare URLs even when they name nothing. An
				// entity keeps this unresolved URL literal without changing
				// its displayed text (explicit Markdown links stay links).
				out.WriteString("&#104;" + label[1:])
			default:
				out.WriteString(label)
			}
			at = found.end
		}
		out.WriteString(source[at:])
		return &MarkdownView{out.String()}, nil
	})
}
