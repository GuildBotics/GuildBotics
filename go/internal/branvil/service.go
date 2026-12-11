package branvil

import (
	"context"
	"fmt"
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
	stop       context.CancelFunc
	background sync.WaitGroup
}

// Open prepares the service on cfg's data directory: it creates what is
// missing, gives a new directory its owner, and brings every managed
// repository's configuration back to Branvil's. gitPath is the absolute
// path of the git it runs.
func Open(cfg *Config, vault Vault, baseURL, gitPath string) (*Service, error) {
	layout := Layout(cfg.DataDir)
	if err := layout.Create(); err != nil {
		return nil, err
	}
	s, err := store.Open(layout.DB(), cfg.Storage.ReadConcurrency)
	if err != nil {
		return nil, err
	}
	svc, err := prepare(cfg, vault, baseURL, gitPath, s)
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	return svc, nil
}

func prepare(cfg *Config, vault Vault, baseURL, gitPath string, s *store.Store) (*Service, error) {
	err := s.Write(func(w *store.Writer) error {
		members, err := store.PrefixAll[Member](&w.Reader, store.Members, nil)
		for _, m := range members {
			if m.Kind == MemberOwner {
				return err
			}
		}
		if err == nil {
			_, err = InsertMember(w, NewMember{Name: ownerName, Kind: MemberOwner})
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	app := NewApp(cfg, baseURL, s, vault, gitPath)
	ctx, stop := context.WithCancel(context.Background())
	defer func() {
		if err != nil {
			stop()
		}
	}()
	if _, err = app.git.version(ctx); err != nil {
		return nil, fmt.Errorf("git is not usable: %s", appError(err).Message)
	}
	// Every managed repository carries Branvil's configuration even if it
	// was changed on disk.
	repos, err := read(s, func(r *store.Reader) ([]Repo, error) { return store.PrefixAll[Repo](r, store.Repos, nil) })
	for _, repo := range repos {
		dir := app.Layout.RepoDir(repo.Path)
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
	svc := &Service{App: app, stop: stop}
	svc.background.Go(func() { app.sweepAttachmentsHourly(ctx) })
	return svc, nil
}

// Close stops the background work and the operations, and closes the
// store.
func (s *Service) Close() error {
	s.stop()
	s.background.Wait()
	s.App.Close()
	return s.Store.Close()
}
