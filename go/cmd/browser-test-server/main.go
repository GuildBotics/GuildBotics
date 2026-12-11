// Command browser-test-server is the real server with an ephemeral
// credential vault, for the browser and blackbox tests: no test secret
// reaches the operating system's keychain.
package main

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"sync"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/hubcli"
	"guildbotics/go/internal/server"
)

// vault is a keychain that lives as long as the process.
type vault struct {
	mu  sync.Mutex
	key string
}

func (v *vault) Read() (string, bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.key, v.key != "", nil
}

func (v *vault) Create(key string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.key != "" {
		return errors.New("test vault already initialized")
	}
	v.key = key
	return nil
}

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "member" || os.Args[1] == "server") {
		os.Exit(hubcli.Run(os.Args[1:], os.Stdout, os.Stderr))
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) > 1 {
		return errors.New("unsupported test launcher command")
	}
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	opts, err := hubcli.ServerOptions(hubcli.Language(os.LookupEnv))
	if err != nil {
		return err
	}
	opts.Keychain = &vault{}
	app := make(chan *branvil.App, 1)
	if os.Getenv("GUILDBOTICS_BROWSER_TEST_BRANVIL") != "" {
		gitPath, err := exec.LookPath("git")
		if err != nil {
			return err
		}
		opts.CodeHost = server.Branvil(os.Getenv("GUILDBOTICS_CODE_HOST_DATA_DIR"), gitPath, &branvil.MemoryVault{}, func(ready *branvil.App) error {
			app <- ready
			return nil
		})
	}
	s, err := server.Start(opts)
	if err != nil {
		return err
	}
	go func() {
		<-interrupts
		s.Stop(false)
	}()
	if _, ok := os.LookupEnv("GUILDBOTICS_BLACKBOX_CONTROL"); ok {
		go controls(app, opts.WorkspaceRoot)
	}
	held, err := s.Serve()
	held.Release()
	return err
}

// controls are this process's own protocol on stdin, never the product
// router's: a JSON request a line, each acknowledged on stdout, which is
// stderr once the server listens.
func controls(ready chan *branvil.App, root string) {
	// on runs op on the code host once it is ready.
	on := func(op func(app *branvil.App) error) error {
		app := <-ready
		defer func() { ready <- app }()
		return op(app)
	}
	text := func(request map[string]any, key string) string { value, _ := request[key].(string); return value }
	actions := map[string]func(request map[string]any) error{
		// check queues the commit's single CI job anew and, with a
		// conclusion, finishes it without a runner.
		"check": func(request map[string]any) error {
			var conclusion *string
			if value, ok := request["conclusion"].(string); ok {
				conclusion = &value
			}
			return on(func(app *branvil.App) error {
				return app.FixtureCheck(context.Background(), text(request, "repo"), text(request, "branch"), text(request, "sha"), conclusion)
			})
		},
		// merge approves the pull request as the owner and merges it.
		"merge": func(request map[string]any) error {
			number, _ := request["number"].(float64)
			return on(func(app *branvil.App) error {
				return app.FixtureMerge(context.Background(), text(request, "repo"), uint64(number), text(request, "head"), text(request, "base"))
			})
		},
		"bind_workspace": func(request map[string]any) error {
			app := <-ready
			defer func() { ready <- app }()
			return app.Store.Write(func(w *store.Writer) error {
				name, _ := request["name"].(string)
				_, err := branvil.InsertWorkspace(w, name, &root)
				return err
			})
		},
	}
	lines := bufio.NewScanner(os.Stdin)
	for lines.Scan() {
		var request map[string]any
		if err := json.Unmarshal(lines.Bytes(), &request); err != nil {
			fmt.Fprintln(os.Stderr, "test controls:", err)
			return
		}
		name, _ := request["action"].(string)
		action, ok := actions[name]
		if !ok {
			fmt.Fprintln(os.Stderr, "test controls: unknown test control", name)
			return
		}
		if err := action(request); err != nil {
			fmt.Fprintln(os.Stderr, "test controls:", err)
			return
		}
		fmt.Fprintln(os.Stdout, "BLACKBOX_CONTROL_OK")
	}
}
