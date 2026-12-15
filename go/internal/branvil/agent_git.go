package branvil

import (
	"context"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

func (a *Agent) CloneURL(repo string) (string, error) {
	if err := agentRepo(repo); err != nil {
		return "", err
	}
	return a.app.BaseURL + "/git/" + repo + ".git", nil
}

func (a *Agent) RepositoryFromRemote(remote string) (string, bool) {
	path, ok := strings.CutPrefix(strings.TrimSpace(remote), a.app.BaseURL+"/git/")
	repo := strings.TrimSuffix(path, ".git")
	if !ok || !ValidAgentRepository(repo) {
		return "", false
	}
	return repo, true
}

func (a *Agent) CommitURL(repo, sha string) string {
	return itemURL(a.app.BaseURL, repo, "commits", sha)
}

func (a *Agent) DefaultBranch(ctx context.Context, path string) (string, error) {
	if err := agentRepo(path); err != nil {
		return "", err
	}
	return agentCall(ctx, a, "repos_get", func(c *caller) (string, error) {
		repo, err := a.app.visible(c, path)
		if err != nil {
			return "", err
		}
		return repo.DefaultBranch, nil
	})
}

const deviceGitPrefix = "git:"
const gitReadScope = "read-"

// OwnerGitCredential rotates this device's own Git token for the embedded
// service. Other devices keep their credentials.
func (a *App) OwnerGitCredential(origin, deviceID, display string) (*base.GitCredential, error) {
	return a.MachineGitCredential(origin, deviceID, display, "")
}
func (a *App) MachineGitCredential(origin, deviceID, display, generation string) (*base.GitCredential, error) {
	if !strings.EqualFold(origin, strings.TrimRight(a.BaseURL, "/")) {
		return nil, nil
	}
	if len(deviceID) < 8 {
		return nil, base.ErrServiceInvalidParameters
	}
	if !a.agentRequests.TryRLock() {
		return nil, agentDiagnostic(base.ServiceUnavailable, "stopped")
	}
	defer a.agentRequests.RUnlock()
	select {
	case <-a.closing:
		return nil, agentDiagnostic(base.ServiceUnavailable, "stopped")
	default:
	}
	suffix := "(" + deviceID[len(deviceID)-8:] + ")"
	label := deviceGitPrefix + display + " " + suffix
	if err := checkText("label", label, 256); err != nil {
		return nil, agentError(err, "members_issue_token")
	}
	credential, err := write(a.Store, func(w *store.Writer) (*base.GitCredential, error) {
		owner, err := owner(&w.Reader)
		if err != nil {
			return nil, err
		}
		entries, err := store.PrefixAll[Token](&w.Reader, store.Tokens, nil)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.Member == fold(owner.Name) && strings.HasPrefix(entry.Label, deviceGitPrefix) && strings.HasSuffix(entry.Label, suffix) {
				if err := revoke(w, &entry); err != nil {
					return nil, err
				}
			}
		}
		_, value, err := issueScopedToken(w, owner.Name, label, machineScope(gitReadScope, generation))
		if err != nil {
			return nil, err
		}
		return ptr(base.NewGitCredential(owner.Name, value)), nil
	})
	return credential, agentError(err, "members_issue_token")
}

func revokeRunGitTokens(w *store.Writer) error {
	tokens, err := store.PrefixAll[Token](&w.Reader, store.Tokens, nil)
	if err != nil {
		return err
	}
	for _, token := range tokens {
		if token.Label == GitTokenLabel {
			if err := revoke(w, &token); err != nil {
				return err
			}
		}
	}
	return nil
}

// GitProgram is the Git the service runs, which the member Git of its host
// runs too.
func (a *App) GitProgram() string { return a.git.program }
