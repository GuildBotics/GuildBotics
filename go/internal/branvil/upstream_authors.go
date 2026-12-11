package branvil

import (
	"strings"

	"guildbotics/go/internal/branvil/store"
)

type commitAuthors struct {
	local, github map[string]*string
}

func (a *App) commitAuthors() (commitAuthors, error) {
	return read(a.Store, func(r *store.Reader) (commitAuthors, error) {
		members, err := store.PrefixAll[Member](r, store.Members, nil)
		out := commitAuthors{make(map[string]*string), make(map[string]*string)}
		for _, m := range members {
			out.local[fold(m.Name)] = &m.Name
			if account, ok := githubAccount(&m); ok && account.Login != "" {
				login := fold(account.Login)
				if _, duplicate := out.github[login]; duplicate {
					out.github[login] = nil
				} else {
					out.github[login] = &m.Name
				}
			}
		}
		return out, err
	})
}

func (a commitAuthors) member(email string) *string {
	local, domain, ok := strings.Cut(email, "@")
	if !ok {
		return nil
	}
	if domain == "guildbotics.local" {
		return a.local[fold(local)]
	}
	if !strings.EqualFold(domain, "users.noreply.github.com") {
		return nil
	}
	if id, login, ok := strings.Cut(local, "+"); ok {
		if id == "" || strings.Trim(id, "0123456789") != "" {
			return nil
		}
		local = login
	}
	stem := strings.TrimSuffix(local, "[bot]")
	if stem == "" {
		return nil
	}
	for _, c := range stem {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return nil
		}
	}
	return a.github[fold(local)]
}
