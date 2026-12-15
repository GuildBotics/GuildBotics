package branvil

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	"guildbotics/go/internal/branvil/store"
)

// MemberView is a member as the API shows it.
type MemberView struct {
	Name        string     `json:"name"`
	DisplayName string     `json:"display_name"`
	Kind        MemberKind `json:"kind"`
	// Accounts on upstream hosts (their tokens are never returned).
	Accounts []Account `json:"accounts"`
	// Reviewers are the members asked to review every pull request this
	// member opens.
	Reviewers []string `json:"reviewers"`
	// AvatarURL is where the member's picture is, changing with the picture;
	// null for none.
	AvatarURL *string `json:"avatar_url"`
}

func memberView(m *Member) MemberView {
	v := MemberView{Name: m.Name, DisplayName: m.DisplayName, Kind: m.Kind, Accounts: m.Accounts, Reviewers: m.Reviewers}
	if m.Avatar != nil {
		url := "/api/v1/members/" + m.Name + "/avatar?v=" + *m.Avatar
		v.AvatarURL = &url
	}
	return v
}

// maxAvatarBytes is the largest picture a member may have.
const maxAvatarBytes = 4 << 20

// setAvatar sets (image not nil) or removes a member's picture, by the owner
// or the member itself. The same picture again changes nothing.
func (a *App) setAvatar(c *caller, name string, image []byte) (MemberView, error) {
	if err := c.requireSelfOrOwner(name); err != nil {
		return MemberView{}, err
	}
	var version *string
	if image != nil {
		if len(image) > maxAvatarBytes {
			return MemberView{}, errTooLarge("A picture may be at most %d MiB.", maxAvatarBytes>>20)
		}
		if imageType(image) == "" {
			return MemberView{}, errInvalid("A picture must be a PNG, JPEG, GIF, or WebP image.")
		}
		sum := sha256.Sum256(image)
		v := hex.EncodeToString(sum[:])[:16]
		version = &v
	}
	m, err := write(a.Store, func(w *store.Writer) (*Member, error) {
		m, err := memberByName(&w.Reader, name)
		if err != nil || equalPtr(version, m.Avatar) {
			return m, err
		}
		key := memberKey(name)
		if image != nil {
			err = w.PutRaw(store.Avatars, key, image)
		} else {
			_, err = w.Del(store.Avatars, key)
		}
		if err != nil {
			return nil, err
		}
		m.Avatar = version
		return m, w.Put(store.Members, key, m)
	})
	if err != nil {
		return MemberView{}, err
	}
	return memberView(m), nil
}

func equalPtr[T comparable](a, b *T) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// avatar is a member's picture and its media type, for any signed-in member.
func (a *App) avatar(name string) (string, []byte, error) {
	raw, err := read(a.Store, func(r *store.Reader) ([]byte, error) { return r.GetRaw(store.Avatars, memberKey(name)) })
	if err != nil || raw == nil {
		return "", nil, cmpErr(err, errNotFound("The member has no picture."))
	}
	kind := imageType(raw)
	if kind == "" {
		return "", nil, errInternal("unreadable picture")
	}
	return kind, raw, nil
}

// NewMember is a member to create.
type NewMember struct {
	Name        string     `json:"name"`
	DisplayName *string    `json:"display_name"`
	Kind        MemberKind `json:"kind"`
}

// checkMemberName is whether a member may have name.
func checkMemberName(name string) error {
	if err := validateMemberName(name); err != nil {
		return err
	}
	if fold(name) == "branvil" {
		return errInvalid("The member name branvil is reserved.")
	}
	return nil
}

// InsertMember inserts a member in a write transaction (shared by the API,
// the first start, and the automatic runner).
func InsertMember(w *store.Writer, input NewMember) (*Member, error) {
	if err := checkMemberName(input.Name); err != nil {
		return nil, err
	}
	key := memberKey(input.Name)
	if there, err := w.Exists(store.Members, key); err != nil || there {
		return nil, cmpErr(err, errConflict("A member named %s already exists.", input.Name))
	}
	m := &Member{Name: input.Name, DisplayName: input.Name, Kind: input.Kind,
		Accounts: []Account{}, Reviewers: []string{}, CreatedAt: now()}
	if input.DisplayName != nil && strings.TrimSpace(*input.DisplayName) != "" {
		m.DisplayName = *input.DisplayName
	}
	if err := checkText("display_name", m.DisplayName, 256); err != nil {
		return nil, err
	}
	return m, w.Put(store.Members, key, m)
}

// getMember is a member, read by the owner or by the member itself.
func (a *App) getMember(c *caller, name string) (MemberView, error) {
	if err := c.requireSelfOrOwner(name); err != nil {
		return MemberView{}, err
	}
	m, err := read(a.Store, func(r *store.Reader) (*Member, error) { return memberByName(r, name) })
	if err != nil {
		return MemberView{}, err
	}
	return memberView(m), nil
}

func (a *App) listMembers(c *caller, page *pageReq) (Page[MemberView], error) {
	if err := c.requireOwner(); err != nil {
		return Page[MemberView]{}, err
	}
	return read(a.Store, func(r *store.Reader) (Page[MemberView], error) {
		return scanPrefixes(page, r, store.Members, [][]byte{nil}, func(_, v []byte) (*MemberView, error) {
			var m Member
			if err := store.Decode(v, &m); err != nil {
				return nil, err
			}
			view := memberView(&m)
			return &view, nil
		})
	})
}

// createMember creates an agent or a runner; the one owner comes from the
// first start.
func (a *App) createMember(c *caller, input NewMember) (MemberView, error) {
	if err := c.requireOwner(); err != nil {
		return MemberView{}, err
	}
	if input.Kind != MemberAgent && input.Kind != MemberRunner {
		return MemberView{}, errInvalid("kind must be agent or runner.")
	}
	m, err := write(a.Store, func(w *store.Writer) (*Member, error) { return InsertMember(w, input) })
	if err != nil {
		return MemberView{}, err
	}
	return memberView(m), nil
}

// MemberPatch is a member's new display name.
type MemberPatch struct {
	DisplayName string `json:"display_name"`
}

func (a *App) updateMember(c *caller, name string, patch MemberPatch) (MemberView, error) {
	if err := c.requireOwner(); err != nil {
		return MemberView{}, err
	}
	if err := checkText("display_name", patch.DisplayName, 256); err != nil {
		return MemberView{}, err
	}
	return a.changeMember(name, func(_ *store.Writer, m *Member) (bool, error) {
		m.DisplayName = patch.DisplayName
		return true, nil
	})
}

// changeMember writes what change does to member name, when it says so.
func (a *App) changeMember(name string, change func(w *store.Writer, m *Member) (bool, error)) (MemberView, error) {
	m, err := write(a.Store, func(w *store.Writer) (*Member, error) {
		m, err := memberByName(&w.Reader, name)
		if err != nil {
			return nil, err
		}
		changed, err := change(w, m)
		if err != nil || !changed {
			return m, err
		}
		return m, w.Put(store.Members, memberKey(name), m)
	})
	if err != nil {
		return MemberView{}, err
	}
	return memberView(m), nil
}

// setReviewer asks (add) or stops asking reviewer to review every pull
// request member name opens. A reviewer is an owner or an agent other than
// the member, which is not a runner (a runner opens no pull requests).
func (a *App) setReviewer(c *caller, name, reviewer string, add bool) (MemberView, error) {
	if err := c.requireOwner(); err != nil {
		return MemberView{}, err
	}
	return a.changeMember(name, func(w *store.Writer, m *Member) (bool, error) {
		r, err := memberByName(&w.Reader, reviewer)
		switch {
		case err != nil:
			return false, err
		case m.Kind == MemberRunner:
			return false, errInvalid("A runner opens no pull requests and has no reviewers.")
		case add && r.Kind == MemberRunner:
			return false, errInvalid("%s is a runner, which reviews nothing.", r.Name)
		case add && fold(r.Name) == fold(m.Name):
			return false, errInvalid("A member cannot review their own pull requests.")
		}
		same := func(x string) bool { return fold(x) == fold(r.Name) }
		present := slices.ContainsFunc(m.Reviewers, same)
		switch {
		case add && !present:
			m.Reviewers = append(m.Reviewers, r.Name)
		case !add && present:
			m.Reviewers = slices.DeleteFunc(m.Reviewers, same)
		default:
			return false, nil
		}
		return true, nil
	})
}

// IssuedToken is a new token, shown once.
type IssuedToken struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Token     string `json:"token"`
	CreatedAt string `json:"created_at"`
}

// TokenView is a token as the API shows it.
type TokenView struct {
	ID         string  `json:"id"`
	Label      string  `json:"label"`
	CreatedAt  string  `json:"created_at"`
	LastUsedAt *string `json:"last_used_at"`
}

// NewToken is a token to issue.
type NewToken struct {
	Label string `json:"label,omitzero"`
	// Replace revokes the member's tokens of this label in the same write.
	Replace bool `json:"replace,omitzero"`
}

// issueMemberToken issues a token. The owner issues for anyone; a member may
// issue its own. The labels Branvil issues itself are refused.
func (a *App) issueMemberToken(c *caller, name string, input NewToken) (IssuedToken, error) {
	if err := c.requireSelfOrOwner(name); err != nil {
		return IssuedToken{}, err
	}
	if err := checkText("label", input.Label, 256); err != nil {
		return IssuedToken{}, err
	}
	if isReservedLabel(input.Label) {
		return IssuedToken{}, errInvalid("The label %s is reserved for tokens GuildBotics issues itself.", input.Label)
	}
	return write(a.Store, func(w *store.Writer) (IssuedToken, error) {
		member, err := memberByName(&w.Reader, name)
		if err != nil {
			return IssuedToken{}, err
		}
		if member.Kind == MemberRunner {
			return IssuedToken{}, errForbidden("Runner credentials require machine approval.")
		}
		if input.Replace {
			if err := revokeAll(w, name, &input.Label); err != nil {
				return IssuedToken{}, err
			}
		}
		t, text, err := issueToken(w, name, input.Label)
		if err != nil {
			return IssuedToken{}, err
		}
		return IssuedToken{ID: t.ID, Label: t.Label, Token: text, CreatedAt: t.CreatedAt}, nil
	})
}

func (a *App) MachineRunner(device, generation, display string) (string, error) {
	name, label := "runner-"+device, "runner-join"
	return write(a.Store, func(w *store.Writer) (string, error) {
		m, err := memberByName(&w.Reader, name)
		if err != nil && appError(err).Code == "not_found" {
			m, err = InsertMember(w, NewMember{Name: name, Kind: MemberRunner, DisplayName: &display})
		}
		if err != nil {
			return "", err
		}
		if m.Kind != MemberRunner {
			return "", errInternal("runner name occupied")
		}
		if err := revokeAll(w, name, &label); err != nil {
			return "", err
		}
		_, text, err := issueScopedToken(w, name, label, machineScope(runnerScope, generation))
		return text, err
	})
}

func (a *App) listTokens(c *caller, name string, page *pageReq) (Page[TokenView], error) {
	if err := c.requireSelfOrOwner(name); err != nil {
		return Page[TokenView]{}, err
	}
	return read(a.Store, func(r *store.Reader) (Page[TokenView], error) {
		if _, err := memberByName(r, name); err != nil {
			return Page[TokenView]{}, err
		}
		prefix := store.Key{}.S(fold(name))
		return scanPrefixes(page, r, store.IxMemberTokens, [][]byte{prefix}, func(k, _ []byte) (*TokenView, error) {
			parts, ok := store.DecodeKey(k, "ss")
			if !ok {
				return nil, errInternal("bad token index")
			}
			var t Token
			found, err := r.Get(store.Tokens, idKey(parts[1].Str), &t)
			if err != nil || !found {
				return nil, err
			}
			return &TokenView{ID: t.ID, Label: t.Label, CreatedAt: t.CreatedAt, LastUsedAt: t.LastUsedAt}, nil
		})
	})
}

func (a *App) revokeToken(c *caller, name, id string) error {
	if err := c.requireSelfOrOwner(name); err != nil {
		return err
	}
	return a.Store.Write(func(w *store.Writer) error {
		var t Token
		found, err := w.Get(store.Tokens, idKey(id), &t)
		if err != nil || !found || t.Member != fold(name) {
			return cmpErr(err, errNotFound("Token %s of %s was not found.", id, name))
		}
		return revoke(w, &t)
	})
}

// SessionView is the signed-in member and the session's CSRF value.
type SessionView struct {
	Me   MemberView `json:"me"`
	CSRF string     `json:"csrf"`
}

// EnsureAgents registers the valid missing roster agents (name, display
// name) without overwriting existing identities.
func (a *App) EnsureAgents(members [][2]string) error {
	var wanted [][2]string
	for _, m := range members {
		if checkMemberName(m[0]) == nil {
			wanted = append(wanted, m)
		}
	}
	missing, err := read(a.Store, func(r *store.Reader) ([][2]string, error) { return absentMembers(r, wanted) })
	if err != nil || len(missing) == 0 {
		return err
	}
	// The write rereads, so a concurrent creation is kept rather than refused.
	return a.Store.Write(func(w *store.Writer) error {
		missing, err := absentMembers(&w.Reader, missing)
		for _, m := range missing {
			if err != nil {
				break
			}
			input := NewMember{Name: m[0], Kind: MemberAgent}
			if checkText("display_name", m[1], 256) == nil {
				input.DisplayName = &m[1]
			}
			_, err = InsertMember(w, input)
		}
		return err
	})
}

func absentMembers(r *store.Reader, members [][2]string) ([][2]string, error) {
	var out [][2]string
	for _, m := range members {
		there, err := r.Exists(store.Members, memberKey(m[0]))
		if err != nil {
			return nil, err
		}
		if !there {
			out = append(out, m)
		}
	}
	return out, nil
}
