package client

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
)

// memoryKeychain is a keychain item that lives in memory.
type memoryKeychain struct {
	mu     sync.Mutex
	stored *string
}

func (k *memoryKeychain) Read() (string, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.stored == nil {
		return "", false, nil
	}
	return *k.stored, true, nil
}

func (k *memoryKeychain) Create(key string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.stored != nil {
		return errors.New("an item exists")
	}
	k.stored = &key
	return nil
}

// workspaceSecrets is the workspace store of workspace, with identity's
// members, the device key of machine in a memory keychain, and stdout.
func workspaceSecrets(t *testing.T, machine, identity, workspace string, stdout *strings.Builder) Secrets {
	t.Helper()
	chain := &memoryKeychain{}
	store, err := config.NewSecretStore(base.NewSharedWrites(identity, workspace), config.WorkspaceScope,
		config.DeviceKey{MachineRoot: machine, Keychain: chain})
	if err != nil {
		t.Fatal(err)
	}
	return Secrets{
		Store: store, Keychain: chain, Root: workspace, Identity: identity, Scope: config.WorkspaceScope,
		Language: "en", Prompt: func(string) (string, error) { t.Fatal("prompted"); return "", nil }, Stdout: stdout,
	}
}

func TestSecretsCommandsKeepValuesOutOfRecordsAndExportWithPrivatePermissions(t *testing.T) {
	root, err := base.Canonicalize(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, workspace := filepath.Join(root, "identity"), filepath.Join(root, "workspace")
	for _, dir := range []string{identity, workspace} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var stdout strings.Builder
	s := workspaceSecrets(t, root, identity, workspace, &stdout)
	run := func(command SecretsCommand) error { return RunSecrets(s, command) }
	source := filepath.Join(root, "source")
	if err := os.WriteFile(source, []byte("fake-private-value\nsecond line"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(SecretsCommand{Kind: SecretsSet, Key: "SECRET", FromFile: source}); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(workspace, ".guildbotics", "config", "secrets.yml")
	if keys, err := s.Store.Keys(); err != nil || len(keys) != 1 || keys[0] != "SECRET" {
		t.Fatal(keys, err)
	}
	if data, err := os.ReadFile(config); err != nil || strings.Contains(string(data), "fake-private-value") {
		t.Fatalf("%v: the record holds the value", err)
	}
	exported := filepath.Join(root, "exported.env")
	if err := run(SecretsCommand{Kind: SecretsExport, File: filepath.Join(workspace, "..", "exported.env")}); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(exported); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatal(info, err)
		}
	}
	if err := run(SecretsCommand{Kind: SecretsDelete, Key: "SECRET"}); err != nil {
		t.Fatal(err)
	}
	if keys, err := s.Store.Keys(); err != nil || len(keys) != 0 {
		t.Fatal(keys, err)
	}
	if err := run(SecretsCommand{Kind: SecretsImport, File: exported}); err != nil {
		t.Fatal(err)
	}
	if value, found, err := s.Store.Get("SECRET"); err != nil || !found || value != "fake-private-value\nsecond line" {
		t.Fatalf("%q %v %v", value, found, err)
	}
	if err := os.WriteFile(config, []byte("broken: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	err = run(SecretsCommand{Kind: SecretsList})
	if err == nil || !strings.Contains(err.Error(), "could not be used") || strings.Contains(err.Error(), "fake-private-value") {
		t.Fatal(err)
	}
}

func TestSecretsStatusAndStdoutExportReportTheStoreWithoutAFile(t *testing.T) {
	root, err := base.Canonicalize(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var stdout strings.Builder
	s := workspaceSecrets(t, root, root, root, &stdout)
	secret := "-----BEGIN PRIVATE KEY-----\n" + strings.Repeat("x", 1679) + "\n-----END PRIVATE KEY-----\n"
	source := filepath.Join(root, "import.env")
	if err := os.WriteFile(source, []byte(dotenv(map[string]string{"OPENAI_API_KEY": "sk-fixture", "ALICE_GITHUB_PRIVATE_KEY": secret})), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, command := range []SecretsCommand{{Kind: SecretsImport, File: source}, {Kind: SecretsStatus}, {Kind: SecretsExport}} {
		if err := RunSecrets(s, command); err != nil {
			t.Fatal(err)
		}
	}
	if value, _, err := s.Store.Get("ALICE_GITHUB_PRIVATE_KEY"); err != nil || value != secret {
		t.Fatal(err)
	}
	for _, expected := range []string{"os_secret_store: available", "locked: no", "OPENAI_API_KEY=sk-fixture"} {
		if !strings.Contains(stdout.String(), expected) {
			t.Errorf("%q not in %s", expected, stdout.String())
		}
	}
	if _, err := os.Stat(filepath.Join(root, "export.env")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestImportsFrozenExportsAndHandwrittenDollarsWithoutInterpolation(t *testing.T) {
	values, err := readDotenv([]byte(`WORD=fixture
PASSWORD=pa$WORD
BRACED=abc${WORD}
QUOTED="abc$WORD"
PEM="-----BEGIN KEY-----\r\nfixture\r\n-----END KEY-----\r\n"
`))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"PASSWORD": "pa$WORD", "BRACED": "abc${WORD}", "QUOTED": "abc$WORD",
		"PEM": "-----BEGIN KEY-----\r\nfixture\r\n-----END KEY-----\r\n",
	} {
		if values[key] != want {
			t.Errorf("%s: %q", key, values[key])
		}
	}
	for _, malformed := range []string{"GOOD=fixture\nBROKEN=\"unfinished", "API_KEY'=replacement", "'API_KEY=replacement"} {
		if _, err := readDotenv([]byte(malformed)); err == nil {
			t.Errorf("%q", malformed)
		}
	}
}

func TestDotenvExportsPlainAndMultilineValuesWithoutInterpolation(t *testing.T) {
	values := map[string]string{
		"KEY":    "abc-12",
		"PEM":    "-----BEGIN KEY-----\na\\b\r\nc\n-----END KEY-----\n",
		"QUOTED": `a "b" # c ${KEY}`,
		"EMPTY":  "",
	}
	exported := dotenv(values)
	if !strings.Contains(exported, "KEY=abc-12\n") {
		t.Fatal(exported)
	}
	if read, err := readDotenv([]byte(exported)); err != nil || !maps.Equal(read, values) {
		t.Fatalf("%q %v", read, err)
	}
}
