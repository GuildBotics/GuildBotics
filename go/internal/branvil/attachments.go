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

// Images attached to a repository's tickets. The bytes are files in
// `<data>/attachments/`, the records are in Attachments, and the bodies and
// comments of the repository's tickets refer to them by id
// (IxAttachmentRefs). An attachment belongs to the repository, not to a
// ticket, so it can be uploaded before its ticket exists; one no ticket
// refers to is deleted attachmentGrace after its upload. The tickets of
// every repository of its workspace may refer to it: a ticket moved to
// another repository keeps its images where they are.

// maxAttachmentBytes is the largest image a ticket may have attached.
const maxAttachmentBytes = 10 << 20

// attachmentGrace is how long an attachment no ticket refers to is kept
// after its upload.
const attachmentGrace = 24 * time.Hour

const maxAttachmentName = 255

// AttachmentView is an attachment as the API shows it.
type AttachmentView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	MediaType string `json:"media_type"`
	Size      uint64 `json:"size"`
	// URL is the same-origin path of the image, which a body refers to it by.
	URL       string `json:"url"`
	CreatedAt string `json:"created_at"`
}

// TicketAttachment is an attachment a ticket refers to, and where: `body`,
// or a comment's id.
type TicketAttachment struct {
	AttachmentView
	ReferencedBy []string `json:"referenced_by"`
}

func attachmentView(repo *Repo, a *Attachment) AttachmentView {
	return AttachmentView{ID: a.ID, Name: a.Name, MediaType: a.MediaType, Size: a.Size,
		URL:       "/api/v1/repos/" + strings.ReplaceAll(repo.Path, "/", "%2F") + "/attachments/" + a.ID,
		CreatedAt: a.CreatedAt}
}

func (a *App) attachmentFile(id string) string { return filepath.Join(a.Layout.Attachments(), id) }

// neighbours are the repositories whose tickets may refer to the
// attachments of repo: those of its workspace, repo first.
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

// uploadAttachment keeps an image for the repository's tickets, by any
// member who sees it.
func (a *App) uploadAttachment(c *caller, repoPath string, name *string, data []byte) (*AttachmentView, error) {
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return nil, err
	}
	if len(data) > maxAttachmentBytes {
		return nil, errTooLarge("An image may be at most %d MiB.", maxAttachmentBytes>>20)
	}
	mediaType := imageType(data)
	if mediaType == "" {
		return nil, errInvalid("An image must be a PNG, JPEG, GIF, or WebP image.")
	}
	n := "image"
	if name != nil && strings.TrimSpace(*name) != "" {
		n = strings.TrimSpace(*name)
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
func (a *App) attachment(c *caller, repoPath, id string) (string, []byte, error) {
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return "", nil, err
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
		return "", nil, err
	}
	data, err := os.ReadFile(a.attachmentFile(at.ID))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", nil, notFound
	case err != nil:
		return "", nil, errInternal(err)
	}
	return at.MediaType, data, nil
}

// ticketAttachments are the attachments of the repository the ticket's body
// and comments refer to, in the order of their first reference.
func (a *App) ticketAttachments(c *caller, repoPath, key string, page *pageReq) (Page[TicketAttachment], error) {
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return Page[TicketAttachment]{}, err
	}
	return read(a.Store, func(r *store.Reader) (Page[TicketAttachment], error) {
		repo, t, err := ticketByKey(r, repo, key)
		if err != nil {
			return Page[TicketAttachment]{}, err
		}
		repos, err := neighbours(r, repo)
		if err != nil {
			return Page[TicketAttachment]{}, err
		}
		comments, err := commentsOf(r, ticketTarget(t))
		if err != nil {
			return Page[TicketAttachment]{}, err
		}
		sources := [][2]string{{"body", t.Body}}
		for _, c := range comments {
			sources = append(sources, [2]string{c.ID, c.Body})
		}
		var items []TicketAttachment
		for _, s := range sources {
		refs:
			for _, id := range attachmentIDs(s[1]) {
				for i := range items {
					if items[i].ID == id {
						items[i].ReferencedBy = append(items[i].ReferencedBy, s[0])
						continue refs
					}
				}
				for i := range repos {
					var at Attachment
					found, err := r.Get(store.Attachments, attachmentKey(repos[i].ID, id), &at)
					if err != nil {
						return Page[TicketAttachment]{}, err
					}
					if found {
						items = append(items, TicketAttachment{attachmentView(&repos[i], &at), []string{s[0]}})
						break
					}
				}
			}
		}
		positionedItems := make([]positioned[TicketAttachment], len(items))
		for i, item := range items {
			positionedItems[i] = positioned[TicketAttachment]{store.Key{}.U(uint64(i)), item}
		}
		return slicePage(page, positionedItems), nil
	})
}

// sweepAttachments deletes the attachments no ticket refers to once their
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
	removed := 0
	for _, at := range all {
		path := a.attachmentFile(at.ID)
		// One that cannot be looked at is kept, and the others are swept.
		_, statErr := os.Stat(path)
		present := !errors.Is(statErr, os.ErrNotExist)
		if present && at.CreatedAt > cutoff {
			kept[at.ID] = true
			continue
		}
		// Checked in the transaction that deletes it, so a ticket written
		// meanwhile keeps it.
		deleted, err := write(a.Store, func(w *store.Writer) (bool, error) {
			if present {
				var repo Repo
				found, err := w.Get(store.Repos, idKey(at.Repo), &repo)
				if err != nil {
					return false, err
				}
				var repos []Repo
				if found {
					if repos, err = neighbours(&w.Reader, &repo); err != nil {
						return false, err
					}
				}
				for _, repo := range repos {
					refs, err := w.PrefixRaw(store.IxAttachmentRefs, attachmentKey(repo.ID, at.ID), nil, 1)
					if err != nil || len(refs) > 0 {
						return false, err
					}
				}
			}
			_, err := w.Del(store.Attachments, attachmentKey(at.Repo, at.ID))
			return err == nil, err
		})
		if err != nil {
			return removed, err
		}
		if deleted {
			_ = os.Remove(path)
			removed++
		} else {
			kept[at.ID] = true
		}
	}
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
