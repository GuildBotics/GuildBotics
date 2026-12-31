package branvil

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

const (
	hookPrefix = "/-/hooks/"
	hookHeader = "X-Branvil-Hook"
	hookURL    = "GUILDBOTICS_HOOK_URL"
	hookSecret = "GUILDBOTICS_HOOK_SECRET"
	hookRepo   = "GUILDBOTICS_HOOK_REPO"
	hookMember = "GUILDBOTICS_HOOK_MEMBER"
)

func (a *App) hookEnv(repo, member string) []string {
	return []string{hookURL + "=" + a.BaseURL, hookSecret + "=" + a.hookKey, hookRepo + "=" + repo, hookMember + "=" + member}
}

func installHooks(layout Layout) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	quoted := "'" + strings.ReplaceAll(filepath.ToSlash(exe), "'", "'\\''") + "'"
	for _, kind := range []string{"pre-receive", "post-receive"} {
		script := "#!/bin/sh\nexec " + quoted + " server git-hook " + kind + "\n"
		if err := base.AtomicWriteMode(filepath.Join(layout.Hooks(), kind), []byte(script), 0o700); err != nil {
			return err
		}
	}
	return nil
}

type hookRequest struct {
	Repo    string      `json:"repo"`
	Member  string      `json:"member"`
	Updates []refChange `json:"updates,omitempty"`
}

type hookAnswer struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

// RunHook is the git-hook CLI, invoked by Git with the ref updates on stdin.
func RunHook(kind string, env func(string) string, stdin io.Reader, stderr io.Writer) int {
	pre := kind == "pre-receive"
	if !pre && kind != "post-receive" {
		return 1
	}
	if err := callHook(kind, env, stdin); err != nil {
		fmt.Fprintln(stderr, "guildbotics:", err)
		if pre {
			return 1
		}
	}
	return 0
}

func callHook(kind string, env func(string) string, stdin io.Reader) error {
	url, secret := env(hookURL), env(hookSecret)
	input := hookRequest{Repo: env(hookRepo), Member: env(hookMember)}
	if url == "" || secret == "" || input.Repo == "" || input.Member == "" {
		return errors.New("this push did not come through GuildBotics; refused")
	}
	if kind == "pre-receive" {
		limited := &io.LimitedReader{R: stdin, N: (1 << 20) + 1}
		scanner := bufio.NewScanner(limited)
		for scanner.Scan() {
			parts := strings.Fields(scanner.Text())
			if len(parts) != 3 || !oid(parts[0]) || !oid(parts[1]) {
				return errors.New("cannot read the hook input")
			}
			input.Updates = append(input.Updates, refChange{Old: parts[0], New: parts[1], Ref: parts[2]})
		}
		if scanner.Err() != nil || limited.N == 0 || len(input.Updates) == 0 {
			return errors.New("cannot read the hook input")
		}
	} else {
		if _, err := io.Copy(io.Discard, stdin); err != nil {
			return errors.New("cannot read the hook input")
		}
	}
	req, err := http.NewRequest(http.MethodPost, url+hookPrefix+kind, bytes.NewReader(mustJSON(input)))
	if err != nil {
		return errors.New("cannot reach the service")
	}
	req.Header.Set(hookHeader, secret)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("the service cannot be reached")
	}
	defer resp.Body.Close()
	var answer hookAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&answer); err != nil {
		return base.ResponseDecodeError("", "Branvil Git "+kind+" hook", err)
	}
	if !answer.OK {
		return errors.New(answer.Message)
	}
	return nil
}

func (a *App) receiveHook(w http.ResponseWriter, r *http.Request, pre bool) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get(hookHeader)), []byte(a.hookKey)) != 1 {
		writeError(w, errForbidden("Bad hook secret."))
		return
	}
	var input hookRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, hookAnswer{Message: "Cannot read the hook request."})
		return
	}
	err := a.applyHook(r, input, pre)
	answer := hookAnswer{OK: err == nil}
	if err != nil {
		answer.Message = appError(err).Message
	}
	writeJSON(w, http.StatusOK, answer)
}

func (a *App) applyHook(r *http.Request, input hookRequest, pre bool) error {
	return a.Locked(r.Context(), input.Repo, func(ctx context.Context) error {
		repo, err := read(a.Store, func(rd *store.Reader) (*Repo, error) { return repoByID(rd, input.Repo) })
		if err != nil {
			return err
		}
		member, err := read(a.Store, func(rd *store.Reader) (*Member, error) { return memberByName(rd, input.Member) })
		if !pre {
			a.failpoint("post_receive_before_record")
			// A removed member can still have completed an authorized push.
			var actor *MemberKind
			if err == nil {
				actor = &member.Kind
			}
			return a.recordRefs(ctx, repo, actor)
		}
		if err != nil {
			return err
		}
		existing, err := a.git.allRefs(ctx, a.Layout.RepoDir(repo.Path))
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(input.Updates, func(change refChange) bool { return strings.HasPrefix(change.Ref, "refs/tags/") }) {
			return checkPush(repo, member, input.Updates, existing, defaultTagPrefix, nil)
		}
		rule, _, err := a.releaseRuleAt(ctx, repo, existing["refs/heads/"+repo.DefaultBranch])
		if err != nil {
			return err
		}
		state, err := read(a.Store, func(r *store.Reader) (*releaseState, error) { return releasesOf(r, repo.ID) })
		if err != nil {
			return err
		}
		return checkPush(repo, member, input.Updates, existing, rule.prefix, state.Released)
	})
}
