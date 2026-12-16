package ci

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"guildbotics/go/internal/base"
)

// RunnerConfig is the machine-wide storage setting shared by all runner roles.
type RunnerConfig struct {
	DataDir string `toml:"data_dir,omitempty"`
}

func (r RunnerConfig) Root(fallback string) string {
	if r.DataDir != "" {
		return r.DataDir
	}
	return fallback
}

func (r RunnerConfig) Validate() error {
	if r.DataDir == "" {
		return nil
	}
	_, err := base.NormalizePath(r.DataDir, "")
	return err
}

// ConfigFile is the configuration the runner read.
type ConfigFile struct {
	DataDir string
	// File is the configuration file: the one read, or where it would be.
	File   string
	CI     Config
	Runner RunnerConfig
}

// Load reads the CI and runner settings of path, else of the data directory's
// `config.toml`. A missing default file means the defaults; the other
// tables of the file are not looked at.
func Load(path, dataDir string) (ConfigFile, error) {
	file := path
	if file == "" {
		file = filepath.Join(dataDir, "config.toml")
	}
	loaded := ConfigFile{DataDir: dataDir, File: file, CI: DefaultConfig()}
	text, err := os.ReadFile(file)
	if path == "" && errors.Is(err, fs.ErrNotExist) {
		return loaded, nil
	}
	if err != nil {
		return ConfigFile{}, err
	}
	var document struct {
		Runner RunnerConfig   `toml:"runner"`
		CI     map[string]any `toml:"ci"`
	}
	if err := toml.Unmarshal(text, &document); err != nil {
		return ConfigFile{}, err
	}
	if loaded.CI, err = ParseConfig(document.CI); err != nil {
		return ConfigFile{}, err
	}
	loaded.Runner = document.Runner
	return loaded, loaded.Runner.Validate()
}

// NormalizeBaseURL checks that value is the origin of an HTTP(S) server,
// with no credentials, query or fragment, and drops its trailing slashes.
func NormalizeBaseURL(value string) (string, error) {
	url, err := base.ParseURL(value)
	if err != nil {
		return "", err
	}
	_, hasQuery := url.Query()
	_, hasFragment := url.Fragment()
	if url.Scheme() != "http" && url.Scheme() != "https" || url.Host() == "" || url.Username() != "" ||
		url.Password() != "" || hasQuery || hasFragment || url.Path() != "/" {
		return "", message("Invalid server URL")
	}
	return strings.TrimRight(value, "/"), nil
}
