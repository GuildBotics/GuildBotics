package branvil

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"guildbotics/go/internal/branvil/store"
)

// Files attached to a repository's tickets and pull requests. The bytes are
// files in `<data>/attachments/`, the records are in Attachments, and ticket
// bodies and comments (IxAttachmentRefs) and pull request bodies refer to
// them by id. An attachment belongs to the repository, so it can be uploaded
// before the item that refers to it exists; one nothing refers to is deleted
// attachmentGrace after its upload. The items of every repository of its
// workspace may refer to it: a ticket moved to another repository keeps its
// files where they are.

// maxAttachmentBytes is the largest file that may be attached.
const maxAttachmentBytes = 10 << 20

// attachmentGrace is how long an attachment nothing refers to is kept after
// its upload.
const attachmentGrace = 24 * time.Hour

const maxAttachmentName = 255

// AttachmentView is an attachment as the API shows it.
type AttachmentView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	MediaType string `json:"media_type"`
	Size      uint64 `json:"size"`
	// URL is the same-origin path of the file, which a body refers to it by.
	URL       string `json:"url"`
	CreatedAt string `json:"created_at"`
}

// ReferencedAttachment is an attachment a ticket or a pull request refers to,
// and where: `body`, or a ticket comment's id.
type ReferencedAttachment struct {
	AttachmentView
	ReferencedBy []string `json:"referenced_by"`
	// repo is the path of the repository the attachment belongs to.
	repo string
}

func attachmentView(repo *Repo, a *Attachment) AttachmentView {
	return AttachmentView{ID: a.ID, Name: a.Name, MediaType: a.MediaType, Size: a.Size,
		URL:       "/api/v1/repos/" + strings.ReplaceAll(repo.Path, "/", "%2F") + "/attachments/" + a.ID,
		CreatedAt: a.CreatedAt}
}

func (a *App) attachmentFile(id string) string { return filepath.Join(a.Layout.Attachments(), id) }

// neighbours are the repositories whose items may refer to the attachments of
// repo: those of its workspace, repo first.
func neighbours(r *store.Reader, repo *Repo) ([]Repo, error) {
	all, err := store.PrefixAll[Repo](r, store.Repos, nil)
	all = slices.DeleteFunc(all, func(x Repo) bool { return x.Workspace != repo.Workspace })
	slices.SortStableFunc(all, func(x, _ Repo) int {
		if x.ID == repo.ID {
			return -1
		}
		return 0
	})
	return all, err
}

// uploadAttachment keeps a file for the repository's items, by any member who
// sees it.
func (a *App) uploadAttachment(c *caller, repoPath string, name *string, data []byte) (*AttachmentView, error) {
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return nil, err
	}
	if len(data) > maxAttachmentBytes {
		return nil, errTooLarge("A file may be at most %d MiB.", maxAttachmentBytes>>20)
	}
	mediaType := imageType(data)
	n := "image"
	if mediaType == "" {
		mediaType = "application/octet-stream"
		n = "file"
	}
	if name != nil && strings.TrimSpace(*name) != "" {
		n = *name
	}
	if len(n) > maxAttachmentName || strings.ContainsFunc(n, unicode.IsControl) {
		return nil, errInvalid("name must be at most %d bytes without control characters.", maxAttachmentName)
	}
	at := &Attachment{ID: newID("atc"), Repo: repo.ID, Name: n, MediaType: mediaType, Size: uint64(len(data)),
		Author: c.name(), CreatedAt: now()}
	// The whole file before its record: a crash between them leaves a file
	// without a record, which the sweep removes.
	path := a.attachmentFile(at.ID)
	if err := writeSynced(path+".tmp", data); err != nil {
		return nil, errInternal(err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return nil, errInternal(err)
	}
	err = a.Store.Write(func(w *store.Writer) error {
		if _, err := writableByID(&w.Reader, at.Repo); err != nil {
			return err
		}
		return w.Put(store.Attachments, attachmentKey(at.Repo, at.ID), at)
	})
	if err != nil {
		return nil, err
	}
	view := attachmentView(repo, at)
	return &view, nil
}

func writeSynced(path string, data []byte) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// attachment is an attachment's bytes and media type, for any member who
// sees its repository.
func (a *App) attachment(c *caller, repoPath, id string) (*Attachment, []byte, error) {
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return nil, nil, err
	}
	notFound := errNotFound("Attachment %s was not found in %s.", id, repo.Path)
	at, err := read(a.Store, func(r *store.Reader) (*Attachment, error) {
		var at Attachment
		found, err := r.Get(store.Attachments, attachmentKey(repo.ID, id), &at)
		if err != nil || !found {
			return nil, cmpErr(err, notFound)
		}
		return &at, nil
	})
	if err != nil {
		return nil, nil, err
	}
	data, err := os.ReadFile(a.attachmentFile(at.ID))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, nil, notFound
	case err != nil:
		return nil, nil, errInternal(err)
	}
	return at, data, nil
}

// ticketAttachments are the attachments the ticket's body and comments refer
// to, in the order of their first reference.
func (a *App) ticketAttachments(c *caller, repoPath, key string, page *pageReq) (Page[ReferencedAttachment], error) {
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return Page[ReferencedAttachment]{}, err
	}
	return read(a.Store, func(r *store.Reader) (Page[ReferencedAttachment], error) {
		repo, t, err := ticketByKey(r, repo, key)
		if err != nil {
			return Page[ReferencedAttachment]{}, err
		}
		comments, err := commentsOf(r, ticketTarget(t))
		if err != nil {
			return Page[ReferencedAttachment]{}, err
		}
		sources := [][2]string{{"body", t.Body}}
		for _, c := range comments {
			sources = append(sources, [2]string{c.ID, c.Body})
		}
		return referencedAttachments(r, repo, sources, page)
	})
}

// pullAttachments are the attachments the pull request's body refers to, in
// the order of their first reference.
func (a *App) pullAttachments(c *caller, repoPath string, number uint64, page *pageReq) (Page[ReferencedAttachment], error) {
	repo, p, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return Page[ReferencedAttachment]{}, err
	}
	return read(a.Store, func(r *store.Reader) (Page[ReferencedAttachment], error) {
		return referencedAttachments(r, repo, [][2]string{{"body", p.Body}}, page)
	})
}

// referencedAttachments are the attachments that sources, each a name and its
// text, of an item of repo refer to.
func referencedAttachments(r *store.Reader, repo *Repo, sources [][2]string, page *pageReq) (Page[ReferencedAttachment], error) {
	repos, err := neighbours(r, repo)
	if err != nil {
		return Page[ReferencedAttachment]{}, err
	}
	var items []positioned[ReferencedAttachment]
	for _, s := range sources {
	refs:
		for _, id := range attachmentIDs(s[1]) {
			for i := range items {
				if item := &items[i].item; item.ID == id {
					item.ReferencedBy = append(item.ReferencedBy, s[0])
					continue refs
				}
			}
			for i := range repos {
				var at Attachment
				found, err := r.Get(store.Attachments, attachmentKey(repos[i].ID, id), &at)
				if err != nil {
					return Page[ReferencedAttachment]{}, err
				}
				if found {
					items = append(items, positioned[ReferencedAttachment]{store.Key{}.U(uint64(len(items))),
						ReferencedAttachment{attachmentView(&repos[i], &at), []string{s[0]}, repos[i].Path}})
					break
				}
			}
		}
	}
	return slicePage(page, items), nil
}

// sweepAttachments deletes the attachments nothing refers to once their
// grace has passed, the records whose file is gone, and the files that have
// had no record for as long. Returns how many it deleted.
func (a *App) sweepAttachments() (int, error) {
	// During a backup it leaves them to the next sweep.
	if !a.FileDeletions.TryRLock() {
		return 0, nil
	}
	defer a.FileDeletions.RUnlock()
	cutoff := formatTime(time.Now().Add(-attachmentGrace))
	all, err := read(a.Store, func(r *store.Reader) ([]Attachment, error) {
		return store.PrefixAll[Attachment](r, store.Attachments, nil)
	})
	if err != nil {
		return 0, err
	}
	kept := map[string]bool{}
	missing := map[string]bool{}
	var aged, deleted []Attachment
	for _, at := range all {
		// One that cannot be looked at is kept, and the others are swept.
		_, statErr := os.Stat(a.attachmentFile(at.ID))
		missing[at.ID] = errors.Is(statErr, os.ErrNotExist)
		if !missing[at.ID] && at.CreatedAt > cutoff {
			kept[at.ID] = true
		} else {
			aged = append(aged, at)
		}
	}
	if len(aged) > 0 {
		// Checked in the transaction that deletes them, so an item written
		// meanwhile keeps what it refers to.
		err := a.Store.Write(func(w *store.Writer) error {
			inPulls, err := pullAttachmentRefs(&w.Reader)
			if err != nil {
				return err
			}
			for _, at := range aged {
				if !missing[at.ID] {
					if kept[at.ID], err = attachmentReferenced(&w.Reader, &at, inPulls); err != nil {
						return err
					}
				}
				if kept[at.ID] {
					continue
				}
				if _, err := w.Del(store.Attachments, attachmentKey(at.Repo, at.ID)); err != nil {
					return err
				}
				deleted = append(deleted, at)
			}
			return nil
		})
		if err != nil {
			return 0, err
		}
	}
	for _, at := range deleted {
		_ = os.Remove(a.attachmentFile(at.ID))
	}
	removed := len(deleted)
	entries, err := os.ReadDir(a.Layout.Attachments())
	if err != nil {
		return removed, nil
	}
	for _, e := range entries {
		info, err := e.Info()
		if err == nil && time.Since(info.ModTime()) > attachmentGrace && !kept[e.Name()] &&
			os.Remove(filepath.Join(a.Layout.Attachments(), e.Name())) == nil {
			removed++
		}
	}
	return removed, nil
}

// pullAttachmentRefs are the attachments pull request bodies refer to, each by
// the attachmentKey of the pull request's repository. Only the hourly sweep
// asks, once for all attachments, so it reads the bodies and no index is kept.
func pullAttachmentRefs(r *store.Reader) (map[string]bool, error) {
	pulls, err := store.PrefixAll[Pull](r, store.Pulls, nil)
	refs := map[string]bool{}
	for _, p := range pulls {
		for _, id := range attachmentIDs(p.Body) {
			refs[string(attachmentKey(p.Repo, id))] = true
		}
	}
	return refs, err
}

// attachmentReferenced is whether a ticket, or a pull request by inPulls
// (pullAttachmentRefs), of the attachment's workspace refers to it.
func attachmentReferenced(r *store.Reader, at *Attachment, inPulls map[string]bool) (bool, error) {
	var repo Repo
	found, err := r.Get(store.Repos, idKey(at.Repo), &repo)
	if err != nil || !found {
		return false, err
	}
	repos, err := neighbours(r, &repo)
	if err != nil {
		return false, err
	}
	for _, repo := range repos {
		key := attachmentKey(repo.ID, at.ID)
		if inPulls[string(key)] {
			return true, nil
		}
		refs, err := r.PrefixRaw(store.IxAttachmentRefs, key, nil, 1)
		if err != nil || len(refs) > 0 {
			return err == nil, err
		}
	}
	return false, nil
}

// sweepAttachmentsHourly sweeps at start and every hour until ctx ends.
func (a *App) sweepAttachmentsHourly(ctx context.Context) {
	for {
		switch n, err := a.sweepAttachments(); {
		case err != nil:
			slog.Warn("attachments: sweep failed", "error", err)
		case n > 0:
			slog.Info("attachments: removed unreferenced attachments or files", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}
