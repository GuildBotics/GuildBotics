package branvil

import (
	"context"
	"encoding/hex"
	"maps"
	"slices"
	"strconv"
	"strings"

	"guildbotics/go/internal/branvil/store"
)

const zeroSHA = "0000000000000000000000000000000000000000"

type refChange struct {
	Ref string `json:"refname"`
	Old string `json:"old"`
	New string `json:"new"`
}

func oid(s string) bool {
	if len(s) != len(zeroSHA) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func checkPush(repo *Repo, member *Member, updates []refChange, existing map[string]string, releasePrefix string, released map[string]string) error {
	if member.Kind == MemberRunner {
		return errForbidden("%s cannot push to %s.", member.Name, repo.Path)
	}
	if err := writable(repo); err != nil {
		return err
	}
	for _, u := range updates {
		creating := u.Old == zeroSHA
		switch {
		case strings.HasPrefix(u.Ref, "refs/heads/"):
			branch := strings.TrimPrefix(u.Ref, "refs/heads/")
			if !validBranch(branch) {
				return errInvalid("%s is not a branch name GuildBotics accepts.", branch)
			}
			if repo.Upstream != nil && branch == repo.DefaultBranch {
				return errForbidden("%s follows the upstream: it changes there, and GuildBotics follows it.", branch)
			}
			initial := branch == repo.DefaultBranch && creating && existing[u.Ref] == ""
			if repo.IsProtected(branch) && !initial {
				return errForbidden("%s is protected: change it through a pull request (direct pushes, deletions, and force pushes are refused).", branch)
			}
		case strings.HasPrefix(u.Ref, "refs/tags/"):
			tag := strings.TrimPrefix(u.Ref, "refs/tags/")
			if strings.HasPrefix(tag, "stable/") || strings.HasPrefix(tag, releasePrefix) || released[tag] != "" {
				return errForbidden("%s is a release tag: releases are made on the repository's Releases page.", u.Ref)
			}
			if !creating && member.Kind != MemberOwner {
				return errForbidden("%s exists; only the owner moves or deletes a tag.", u.Ref)
			}
		default:
			return errForbidden("%s is not a branch or tag; GuildBotics refuses it.", u.Ref)
		}
	}
	return nil
}

func (a *App) recordRefs(ctx context.Context, repo *Repo, actor *MemberKind) error {
	actual, err := a.git.allRefs(ctx, a.Layout.RepoDir(repo.Path))
	if err != nil {
		return err
	}
	changes, err := write(a.Store, func(w *store.Writer) ([]refChange, error) { return applySnapshot(w, repo, actual) })
	if err == nil && len(changes) > 0 {
		a.Events.PublishAs("repo", repo.Path, "", actor)
		a.onRefChanges(ctx, repo, changes)
		if repo.Upstream != nil && slices.ContainsFunc(changes, func(c refChange) bool {
			return strings.HasPrefix(c.Ref, "refs/heads/") && c.Ref != "refs/heads/"+repo.DefaultBranch
		}) {
			a.upstream.signal()
		}
	}
	return err
}

func applySnapshot(w *store.Writer, repo *Repo, actual map[string]string) ([]refChange, error) {
	recorded := map[string]string{}
	prefix := store.Key{}.S(repo.ID)
	entries, err := w.PrefixRaw(store.Refs, prefix, nil, store.NoLimit)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		fields, ok := store.DecodeKey(entry.Key, "ss")
		if !ok {
			return nil, errInternal("bad ref key")
		}
		var sha string
		if err := store.Decode(entry.Value, &sha); err != nil {
			return nil, err
		}
		recorded[fields[1].Str] = sha
	}
	var changes []refChange
	for _, name := range slices.Sorted(maps.Keys(actual)) {
		sha := actual[name]
		old, ok := recorded[name]
		if !ok {
			old = zeroSHA
		}
		if old != sha {
			if err := w.Put(store.Refs, prefix.S(name), sha); err != nil {
				return nil, err
			}
			changes = append(changes, refChange{name, old, sha})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(recorded)) {
		if _, ok := actual[name]; !ok {
			if _, err := w.Del(store.Refs, prefix.S(name)); err != nil {
				return nil, err
			}
			changes = append(changes, refChange{name, recorded[name], zeroSHA})
		}
	}
	at := now()
	for _, change := range changes {
		branch, ok := strings.CutPrefix(change.Ref, "refs/heads/")
		if !ok {
			continue
		}
		open, err := w.PrefixRaw(store.IxOpenPulls, prefix.S(branch), nil, store.NoLimit)
		if err != nil {
			return nil, err
		}
		for _, entry := range open {
			number, err := strconv.ParseUint(string(entry.Value), 10, 64)
			if err != nil {
				return nil, err
			}
			pull, err := loadPull(&w.Reader, repo, number)
			if err != nil {
				return nil, err
			}
			pull.UpdatedAt = at
			if err := w.Put(store.Pulls, itemKey(repo.ID, number), pull); err != nil {
				return nil, err
			}
		}
	}
	return changes, nil
}
