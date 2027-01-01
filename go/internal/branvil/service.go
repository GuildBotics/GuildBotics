package branvil

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"guildbotics/go/internal/branvil/store"
)

// The service on its data directory, prepared for its host, which owns the
// listener.

// ownerName is the owner's member name, given to the owner a new data
// directory gets.
const ownerName = "owner"

// Service is a running service: its state, and the work it does in the
// background until it is closed.
type Service struct {
	*App
	ctx        context.Context
	stop       context.CancelFunc
	gitLock    *os.File
	background sync.WaitGroup
}

// Open prepares the service on cfg's data directory: it creates what is
// missing, gives a new directory its owner, and brings every managed
// repository's configuration back to Branvil's. gitPath is the absolute
// path of the git it runs. The caller can interrupt the wait for an old Git
// without tying the running service to the startup context.
func Open(ctx context.Context, cfg *Config, vault Vault, baseURL, gitPath string) (*Service, error) {
	layout := Layout(cfg.DataDir)
	if err := unconverted(layout); err != nil {
		return nil, err
	}
	if err := layout.Create(); err != nil {
		return nil, err
	}
	// Check the database's own exclusivity before waiting for an old Git.
	s, err := store.Open(layout.DB(), cfg.Storage.ReadConcurrency)
	if err != nil {
		return nil, err
	}
	if unchecked, err := read(s, func(r *store.Reader) (bool, error) { return r.Unchecked() }); err != nil || unchecked {
		_ = s.Close()
		if err == nil {
			err = fmt.Errorf("%s was upgraded and has not passed `guildbotics server hub-data check` since; run it with the server stopped, then start the server",
				layout.DB())
		}
		return nil, err
	}
	svc, err := prepare(ctx, cfg, vault, baseURL, gitPath, s)
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	return svc, nil
}

func prepare(startup context.Context, cfg *Config, vault Vault, baseURL, gitPath string, s *store.Store) (*Service, error) {
	err := s.Write(func(w *store.Writer) error {
		members, err := store.PrefixAll[Member](&w.Reader, store.Members, nil)
		if err != nil {
			return err
		}
		for _, m := range members {
			if m.Kind == MemberOwner {
				return revokeRunGitTokens(w)
			}
		}
		if _, err := InsertMember(w, NewMember{Name: ownerName, Kind: MemberOwner}); err != nil {
			return err
		}
		return revokeRunGitTokens(w)
	})
	if err != nil {
		return nil, err
	}
	app := NewApp(cfg, baseURL, s, vault, gitPath)
	if err := s.Read(app.merges.load); err != nil {
		return nil, err
	}
	lock, err := app.Layout.gitLock(startup)
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	defer func() {
		if err != nil {
			stop()
			_ = lock.Close()
		}
	}()
	app.git.lock = lock
	if _, err = app.git.version(ctx); err != nil {
		return nil, fmt.Errorf("git is not usable: %s", appError(err).Message)
	}
	if err = installHooks(app.Layout); err != nil {
		return nil, err
	}
	last, err := app.Layout.place()
	if err != nil {
		return nil, err
	}
	// A start at another place moves no secrets, so the record waits for
	// Relocate.
	if last.Place == "" {
		if err = last.move(app.Layout, app.secrets.place); err != nil {
			return nil, err
		}
	}
	// Every managed repository carries Branvil's configuration even if it
	// was changed on disk.
	repos, err := read(s, func(r *store.Reader) ([]Repo, error) { return store.PrefixAll[Repo](r, store.Repos, nil) })
	for _, repo := range repos {
		dir := app.Layout.RepoDir(repo.Path)
		if err == nil {
			err = removeStaleLocks(dir)
		}
		if err == nil {
			err = app.git.configure(ctx, dir)
		}
		if err == nil {
			err = app.git.setHead(ctx, dir, repo.DefaultBranch)
		}
	}
	if err != nil {
		return nil, err
	}
	if err = app.recoverJournal(ctx); err != nil {
		return nil, err
	}
	for _, repo := range repos {
		if err = app.recordRefs(ctx, &repo, nil); err != nil {
			return nil, err
		}
	}
	svc := &Service{App: app, ctx: ctx, stop: stop, gitLock: lock}
	svc.background.Go(func() { app.spaceHistoryIndex.prepare(s, ctx.Done()) })
	verificationEvents := app.Events.Subscribe()
	svc.background.Go(func() { app.runVerification(ctx, verificationEvents) })
	svc.background.Go(func() { app.runCI(ctx) })
	svc.background.Go(func() { app.sweepAttachmentsHourly(ctx) })
	events := app.Events.Subscribe()
	svc.background.Go(func() { app.runLanding(ctx, events, false) })
	previewEvents := app.Events.Subscribe()
	svc.background.Go(func() { app.runLanding(ctx, previewEvents, true) })
	svc.background.Go(func() { app.runUpstream(ctx) })
	return svc, nil
}

// Drain is the first part of a stop (StopCI): it gives out no more CI jobs
// and waits for the running ones, at most `ci.stop_wait_secs`; ctx ending
// (a second signal) ends the wait at once. It returns how many jobs were
// cut at the deadline.
func (s *Service) Drain(ctx context.Context) (int, error) {
	cut, err := s.StopCI(ctx)
	if cut > 0 {
		s.ci.log.Warn(fmt.Sprintf("stopped with %d CI job(s) interrupted at the drain deadline", cut))
	}
	return cut, err
}

// SuperviseHubRunner runs the Hub's own runner (`<program> runner`, the
// program SetHubRunner gave) against the service at url, restarting it
// whenever it exits, until the service closes.
func (s *Service) SuperviseHubRunner(url string) {
	s.background.Go(func() { s.superviseHubRunner(s.ctx, url, sleepFor) })
}

// Close stops the background work and the operations, and closes the
// store.
func (s *Service) Close() error {
	s.stop()
	s.background.Wait()
	s.App.Close()
	return errors.Join(s.Store.Close(), s.gitLock.Close())
}
