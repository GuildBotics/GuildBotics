package branvil

import (
	"context"
	"math"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

// NoticeKind is what kind of event a notice tells of, which the notifications
// screen names.
type NoticeKind string

const (
	NoticeQuestion     NoticeKind = "question"
	NoticeStopped      NoticeKind = "stopped"
	NoticeMergeReady   NoticeKind = "merge_ready"
	NoticeStartable    NoticeKind = "startable"
	NoticeVerification NoticeKind = "verification"
	NoticeAutomation   NoticeKind = "automation"
	NoticeHubUpdate    NoticeKind = "hub_update"
)

// OwnerNotice is what the owner is told of: shown on the notifications
// screen, and sent to the webhook when one is set.
type OwnerNotice struct {
	Kind NoticeKind
	// Key tells the notice apart for a source that may send it again after a
	// failed delivery: until the webhook has the notice, its key is kept once.
	// Without one it is always new.
	Key string
	// Again is a new occurrence, even if the webhook lacks the last one.
	Again bool
	// Workspace is the name of the workspace it is about; empty is the Hub.
	Workspace string
	// Title says what happened in one line, without the URL of the subject.
	Title string
	// URL is the subject, if it has one page.
	URL  string
	Body string
}

func noticeMessage(title, url, body string) string {
	return strings.Join(slices.DeleteFunc([]string{title, url, body}, func(s string) bool { return s == "" }), "\n")
}

// notice is the record of an OwnerNotice.
type notice struct {
	ID uint64 `json:"id"`
	// Kind is empty on a notice kept before kinds were.
	Kind NoticeKind `json:"kind,omitempty"`
	Key  string     `json:"key,omitempty"`
	// Workspace is a workspace's id; empty is the Hub.
	Workspace string `json:"workspace,omitempty"`
	Title     string `json:"title"`
	URL       string `json:"url,omitempty"`
	Body      string `json:"body,omitempty"`
	CreatedAt string `json:"created_at"`
	// Unsent is whether the webhook has yet to get it. The source of one with a
	// key asks again; the landing sweep delivers the rest.
	Unsent bool `json:"unsent,omitzero"`
}

// noticeKey orders the newest first.
func noticeKey(id uint64) []byte { return store.Key{}.U(math.MaxUint64 - id) }

func noticeIndex(n *notice) []ixEntry {
	var out []ixEntry
	if n.Key != "" {
		out = append(out, mark(store.IxNoticeKeys, append(store.Key{}.S(n.Key), noticeKey(n.ID)...)))
	}
	if n.Unsent && n.Key == "" {
		out = append(out, mark(store.IxNoticesUnsent, noticeKey(n.ID)))
	}
	return out
}

func insertNotice(w *store.Writer, n *notice) error {
	var err error
	if n.ID, err = w.Next("notice"); err != nil {
		return err
	}
	return putIndexed(w, store.Notices, noticeKey(n.ID), nil, n, noticeIndex(n))
}

// keepNotice keeps n unless one with its key waits for the webhook, and returns
// the notice to send: the one kept, or nil when the webhook has it. With once,
// the key never stands for a later occurrence; with sent, the webhook has n.
func (a *App) keepNotice(n OwnerNotice, once, sent bool) (*notice, error) {
	added := false
	unsent, err := write(a.Store, func(w *store.Writer) (*notice, error) {
		if n.Key != "" && !n.Again {
			prefix := store.Key{}.S(n.Key)
			known, err := w.PrefixRaw(store.IxNoticeKeys, prefix, nil, 1)
			if err != nil {
				return nil, err
			}
			if len(known) > 0 {
				var kept notice
				if found, err := w.Get(store.Notices, known[0].Key[len(prefix):], &kept); err != nil || !found {
					return nil, cmpErr(err, errInternal("kept notice is missing"))
				}
				switch {
				case kept.Unsent && sent:
					return nil, markNoticeSent(w, kept)
				case kept.Unsent:
					return &kept, nil
				case once:
					return nil, nil
				}
			}
		}
		record := &notice{Kind: n.Kind, Key: n.Key, Title: n.Title, URL: n.URL, Body: n.Body, CreatedAt: now(), Unsent: n.Key != "" && !sent}
		if n.Workspace != "" {
			ws, err := workspaceByName(&w.Reader, n.Workspace)
			if err != nil {
				return nil, err
			}
			record.Workspace = ws.ID
		}
		added = true
		if err := insertNotice(w, record); err != nil || sent {
			return nil, err
		}
		return record, nil
	})
	if err == nil && added {
		a.Events.Publish("notice", n.Workspace, "")
	}
	return unsent, err
}

func markNoticeSent(w *store.Writer, n notice) error {
	sent := n
	sent.Unsent = false
	return putIndexed(w, store.Notices, noticeKey(n.ID), noticeIndex(&n), &sent, noticeIndex(&sent))
}

// deliverNotice sends a kept notice to the webhook and records that it has it.
func (a *App) deliverNotice(ctx context.Context, n *notice) error {
	if err := a.sendNotice(ctx, n); err != nil || !n.Unsent {
		return err
	}
	return a.recordSent(n)
}

func (a *App) sendNotice(ctx context.Context, n *notice) error {
	return a.sendWebhook(ctx, noticeMessage(n.Title, n.URL, n.Body))
}

func (a *App) recordSent(n *notice) error {
	return a.Store.Write(func(w *store.Writer) error { return markNoticeSent(w, *n) })
}

// Notify keeps n for the notifications screen and sends it to the webhook.
// It succeeds without a webhook: the screen has it. After a failed delivery
// the source decides whether to call again, which sends the notice as kept.
func (a *App) Notify(ctx context.Context, n OwnerNotice) error {
	unsent, err := a.keepNotice(n, false, false)
	if err != nil {
		return err
	}
	return a.deliverNotice(ctx, unsent)
}

// sweepNotices delivers, oldest first, the notices that were kept together
// with the change they tell of.
func (a *App) sweepNotices(ctx context.Context) error {
	unsent, err := read(a.Store, func(r *store.Reader) ([]notice, error) {
		keys, err := r.PrefixKeys(store.IxNoticesUnsent, nil)
		if err != nil {
			return nil, err
		}
		out := make([]notice, len(keys))
		for i, key := range keys {
			if found, err := r.Get(store.Notices, key, &out[i]); err != nil || !found {
				return nil, cmpErr(err, errInternal("unsent notice is missing"))
			}
		}
		return out, nil
	})
	if err != nil {
		return err
	}
	for _, n := range slices.Backward(unsent) {
		if err := a.deliverNotice(ctx, &n); err != nil {
			return err
		}
	}
	return nil
}

// OwnerLanguage is the language of what the owner is told.
func (l Layout) OwnerLanguage() (string, error) {
	chosen, err := l.ownerLanguage()
	return base.Language(chosen.Language), err
}

// NoticeView is a notice on the notifications screen.
type NoticeView struct {
	ID uint64 `json:"id"`
	// Hub is whether it is about the Hub rather than the workspace.
	Hub bool `json:"hub"`
	// Kind is empty on a notice kept before kinds were.
	Kind      NoticeKind `json:"kind"`
	Title     string     `json:"title"`
	URL       string     `json:"url"`
	Body      string     `json:"body"`
	CreatedAt string     `json:"created_at"`
}

// notices are those of a workspace and of the Hub, newest first.
func (a *App) notices(c *caller, workspace string, page *pageReq) (Page[NoticeView], error) {
	if err := c.requireOwner(); err != nil {
		return Page[NoticeView]{}, err
	}
	return read(a.Store, func(r *store.Reader) (Page[NoticeView], error) {
		ws, err := workspaceByName(r, workspace)
		if err != nil {
			return Page[NoticeView]{}, err
		}
		return scanPrefixes(page, r, store.Notices, [][]byte{{}}, func(_, value []byte) (*NoticeView, error) {
			var n notice
			if err := store.Decode(value, &n); err != nil || n.Workspace != "" && n.Workspace != ws.ID {
				return nil, err
			}
			return &NoticeView{n.ID, n.Workspace == "", n.Kind, n.Title, n.URL, n.Body, n.CreatedAt}, nil
		})
	})
}

// UnseenNotices counts the notices of a workspace and of the Hub that are
// newer than the last one the owner has seen of each.
type UnseenNotices struct {
	Count   uint64 `json:"count"`
	Seen    uint64 `json:"seen"`
	HubSeen uint64 `json:"hub_seen"`
}

// seenNotice is the counter of the last notice seen of the workspace with
// the id, or of the Hub.
func seenNotice(workspace string) []byte { return store.Key{}.S("notice_seen:" + workspace) }

func (a *App) unseenNotices(c *caller, workspace string) (UnseenNotices, error) {
	if err := c.requireOwner(); err != nil {
		return UnseenNotices{}, err
	}
	return read(a.Store, func(r *store.Reader) (UnseenNotices, error) {
		var out UnseenNotices
		ws, err := workspaceByName(r, workspace)
		if err != nil {
			return out, err
		}
		if _, err := r.Get(store.Counters, seenNotice(ws.ID), &out.Seen); err != nil {
			return out, err
		}
		if _, err := r.Get(store.Counters, seenNotice(""), &out.HubSeen); err != nil {
			return out, err
		}
		newer, err := r.Range(store.Notices, store.Bound{}, store.Excluded(noticeKey(min(out.Seen, out.HubSeen))), store.NoLimit, false)
		if err != nil {
			return out, err
		}
		for _, raw := range newer {
			var n notice
			if err := store.Decode(raw.Value, &n); err != nil {
				return out, err
			}
			if n.Workspace == ws.ID && n.ID > out.Seen || n.Workspace == "" && n.ID > out.HubSeen {
				out.Count++
			}
		}
		return out, nil
	})
}

// seenNotices is the newest notice the owner has seen in a list.
type seenNotices struct {
	Through uint64 `json:"through"`
}

// markNoticesSeen records that the owner has seen the notices of a workspace
// and of the Hub up to one of them.
func (a *App) markNoticesSeen(c *caller, workspace string, input seenNotices) error {
	if err := c.requireOwner(); err != nil {
		return err
	}
	changed, err := write(a.Store, func(w *store.Writer) (bool, error) {
		ws, err := workspaceByName(&w.Reader, workspace)
		if err != nil {
			return false, err
		}
		if there, err := w.Exists(store.Notices, noticeKey(input.Through)); err != nil || !there {
			return false, cmpErr(err, errNotFound("Notice %d was not found.", input.Through))
		}
		changed := false
		for _, scope := range []string{ws.ID, ""} {
			var seen uint64
			if _, err := w.Get(store.Counters, seenNotice(scope), &seen); err != nil {
				return false, err
			}
			if seen < input.Through {
				changed = true
				if err := w.Put(store.Counters, seenNotice(scope), input.Through); err != nil {
					return false, err
				}
			}
		}
		return changed, nil
	})
	if err == nil && changed {
		// Those of the Hub are seen in every workspace.
		a.Events.PublishAs("notice", "", "", &c.member.Kind)
	}
	return err
}

// hubNotice is a notice from the Hub's processes outside the server.
type hubNotice struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	Body  string `json:"body"`
	// Sent is whether the webhook has it already.
	Sent bool `json:"sent"`
}

// hubNoticeResult says why a kept notice did not reach the webhook.
type hubNoticeResult struct {
	Problem string `json:"problem"`
}

func (a *App) takeHubNotice(ctx context.Context, c *caller, input hubNotice) (hubNoticeResult, error) {
	if err := c.requireOwner(); err != nil {
		return hubNoticeResult{}, err
	}
	var result hubNoticeResult
	unlock, err := a.hubNotices.lock(ctx, input.Key)
	if err != nil {
		return result, err
	}
	defer unlock()
	// Neither a caller that goes away nor a stopping Hub leaves a delivery
	// unrecorded, which would be repeated.
	err = a.Finish(ctx, func(ctx context.Context) error {
		unsent, err := a.keepNotice(OwnerNotice{Kind: NoticeHubUpdate, Key: input.Key, Title: input.Title, Body: input.Body}, true, input.Sent)
		if err != nil || unsent == nil {
			return err
		}
		if err := a.sendNotice(ctx, unsent); err != nil {
			result.Problem = err.Error()
			return nil
		}
		return a.recordSent(unsent)
	})
	return result, err
}
