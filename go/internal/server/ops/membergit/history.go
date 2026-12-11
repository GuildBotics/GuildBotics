package membergit

import (
	"context"
	"encoding/base64"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/environment"
)

// RecognizedRemotes are the names of remotes whose URL names a repository
// of the code host code.
func RecognizedRemotes(code *branvil.Agent, remotes map[string]string) []string {
	names := []string{}
	for name, url := range remotes {
		if _, ok := code.RepositoryFromRemote(url); ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// CompleteClientHistory completes the history a client sent of its
// repository from the code host: the repositories of the remote-tracking
// refs it named as its bases are fetched into the member's host
// repositories under root, holding the member's Git lock, and bundled with
// what it sent. The credentials stay on the host.
func CompleteClientHistory(ctx context.Context, program, root string, code *branvil.Agent, git *environment.WorktreeRepository, deadline time.Time) error {
	lock, err := hold(filepath.Join(root, "git.lock"), deadline)
	if err != nil {
		return err
	}
	defer lock.Release()
	var repositories []string
	for _, ref := range git.Bases {
		if _, ok := git.Refs[ref]; !ok {
			return errors.New("unknown tracking ref")
		}
		rest, ok := strings.CutPrefix(ref, "refs/remotes/")
		name, _, named := strings.Cut(rest, "/")
		if !ok || !named {
			return errors.New("invalid tracking ref")
		}
		url, ok := git.Remotes[name]
		if !ok {
			return errors.New("unknown remote")
		}
		repository, ok := code.RepositoryFromRemote(url)
		if !ok {
			return errors.New("unknown remote")
		}
		repositories = append(repositories, repository)
	}
	slices.Sort(repositories)
	var origins []*Origin
	for _, repository := range slices.Compact(repositories) {
		url, err := code.CloneURL(repository)
		if err != nil {
			return err
		}
		origin, err := OpenOrigin(ctx, program, root, repository, url, deadline)
		if err != nil {
			return err
		}
		credential, err := code.GitCredential(ctx)
		if err != nil {
			return err
		}
		if err := origin.Fetch(ctx, &credential); err != nil {
			return err
		}
		origins = append(origins, origin)
	}
	incoming, err := base64.StdEncoding.Strict().DecodeString(git.Bundle)
	if err != nil {
		return err
	}
	bundle, err := origins[0].CompleteHistory(ctx, incoming, origins[1:], git.Refs, git.Head)
	if err != nil {
		return err
	}
	git.Bundle, git.Bases = base64.StdEncoding.EncodeToString(bundle), nil
	return nil
}
