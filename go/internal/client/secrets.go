package client

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/config/keychain"
)

// SecretsKind is what `guildbotics secrets` does.
type SecretsKind uint8

const (
	SecretsStatus SecretsKind = iota
	SecretsList
	SecretsSet
	SecretsDelete
	SecretsExport
	SecretsImport
)

// SecretsCommand is a secrets command: Key and Value (HasValue when given)
// or FromFile for Set, Key for Delete, File for Export (stdout when "") and
// Import.
type SecretsCommand struct {
	Kind     SecretsKind
	Key      string
	Value    string
	HasValue bool
	FromFile string
	File     string
}

// Secrets is where a secrets command runs: the store of Scope's Root, the
// keychain of its device key, the identity root whose members' secrets the
// workspace store refuses, and the caller's HOME and working directory an
// export's path is relative to. Prompt asks for a value Set was not given.
type Secrets struct {
	Store          *config.SecretStore
	Keychain       config.Keychain
	Root, Identity string
	Scope          config.Scope
	Language       string
	Home, Cwd      string
	Prompt         func(text string) (string, error)
	Stdout         io.Writer
}

// RunSecrets runs a secrets command; values reach only the store, the
// export's file or stdout.
func RunSecrets(s Secrets, command SecretsCommand) error {
	text := func(key string, params ...string) string { return base.T(s.Language, "cli.secrets."+key, params...) }
	storeError := func(err error) error { return errors.New(text("store_failed", "error", err.Error())) }
	set := func(values map[string]string) error {
		if s.Scope == config.WorkspaceScope {
			prefixes, err := memberPrefixes(s.Identity)
			if err != nil {
				return err
			}
			var misplaced []string
			for _, key := range slices.Sorted(maps.Keys(values)) {
				if slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(key, prefix) }) {
					misplaced = append(misplaced, key)
				}
			}
			if len(misplaced) > 0 {
				return errors.New(text("member_key", "keys", strings.Join(misplaced, ", ")))
			}
		}
		if err := s.Store.SetMany(values); err != nil {
			return storeError(err)
		}
		return nil
	}
	switch command.Kind {
	case SecretsStatus:
		_, _, err := s.Keychain.Read()
		if _, ok := errors.AsType[*keychain.CredentialError](err); ok {
			return err
		}
		keys, keysErr := s.Store.Keys()
		count := strconv.Itoa(len(keys))
		if keysErr != nil {
			count = text("unknown_count", "error", keysErr.Error())
		}
		available, locked := "available", "no"
		if err != nil {
			available = "unavailable"
		}
		if errors.Is(err, keychain.ErrLocked) {
			locked = "yes"
		}
		_, err = fmt.Fprintln(s.Stdout, text("status", "workspace", s.Root, "available", text(available), "locked", text(locked),
			"path", filepath.Join(s.Root, ".guildbotics", "config", "secrets.yml"), "count", count))
		return err
	case SecretsList:
		keys, err := s.Store.Keys()
		if err != nil {
			return storeError(err)
		}
		for _, key := range keys {
			if _, err := fmt.Fprintln(s.Stdout, key); err != nil {
				return err
			}
		}
	case SecretsSet:
		value := command.Value
		switch {
		case command.HasValue:
		case command.FromFile != "":
			data, err := os.ReadFile(command.FromFile)
			if err != nil || !utf8.Valid(data) {
				return errors.New(text("read_failed"))
			}
			value = string(data)
		default:
			var err error
			if value, err = s.Prompt(text("prompt", "key", command.Key)); err != nil {
				return err
			}
		}
		if err := set(map[string]string{command.Key: value}); err != nil {
			return err
		}
		_, err := fmt.Fprintln(s.Stdout, text("stored", "key", command.Key))
		return err
	case SecretsDelete:
		if err := s.Store.Delete(command.Key); err != nil {
			return storeError(err)
		}
		_, err := fmt.Fprintln(s.Stdout, text("deleted", "key", command.Key))
		return err
	case SecretsExport:
		values, err := s.Store.Values()
		if err != nil {
			return storeError(err)
		}
		contents := dotenv(values)
		if command.File == "" {
			_, err := io.WriteString(s.Stdout, contents)
			return err
		}
		path, err := callerPath(command.File, s.Home, s.Cwd)
		if err != nil {
			return err
		}
		if err := base.AtomicWrite(path, []byte(contents)); err != nil {
			return err
		}
		_, err = fmt.Fprintln(s.Stdout, text("exported", "count", strconv.Itoa(len(values)), "path", path))
		return err
	case SecretsImport:
		data, err := os.ReadFile(command.File)
		if err != nil {
			return errors.New(text("read_failed"))
		}
		values, err := readDotenv(data)
		if err != nil {
			return errors.New(text("invalid_dotenv"))
		}
		if len(values) == 0 {
			return errors.New(text("empty_dotenv", "path", command.File))
		}
		if err := set(values); err != nil {
			return err
		}
		_, err = fmt.Fprintln(s.Stdout, text("imported", "count", strconv.Itoa(len(values)), "path", command.File))
		return err
	}
	return nil
}

// memberPrefixes are the prefixes of the members' secret names, NAME_ for
// each member with an identity.
func memberPrefixes(identity string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(identity, ".guildbotics", "config", "team", "members"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var prefixes []string
	for _, entry := range entries {
		name := entry.Name()
		if !config.ValidPersonID(name) || !entry.IsDir() {
			continue
		}
		if info, err := os.Stat(filepath.Join(identity, ".guildbotics", "config", "team", "members", name, "identity.yml")); err == nil && info.Mode().IsRegular() {
			prefixes = append(prefixes, strings.ToUpper(strings.ReplaceAll(name, "-", "_"))+"_")
		}
	}
	return prefixes, nil
}

var errDotenv = errors.New("invalid dotenv")

// readDotenv reads a dotenv file without interpolation: what export wrote,
// and handwritten files with dollars in their values.
func readDotenv(data []byte) (map[string]string, error) {
	if !utf8.Valid(data) {
		return nil, errDotenv
	}
	rest := strings.TrimLeft(string(data), "\ufeff")
	values := map[string]string{}
	for {
		rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
		if rest == "" {
			return values, nil
		}
		line, following, _ := strings.Cut(rest, "\n")
		if strings.HasPrefix(line, "#") {
			rest = following
			continue
		}
		entry := rest
		if after, ok := strings.CutPrefix(rest, "export"); ok && (strings.HasPrefix(after, " ") || strings.HasPrefix(after, "\t")) {
			entry = strings.TrimLeft(after, " \t")
		}
		key, raw, found := strings.Cut(entry, "=")
		if !found {
			return nil, errDotenv
		}
		key = strings.Trim(key, " \t")
		if len(key) >= 2 && key[0] == '\'' && key[len(key)-1] == '\'' {
			key = key[1 : len(key)-1]
		}
		if key == "" || strings.ContainsFunc(key, func(c rune) bool { return unicode.IsSpace(c) || strings.ContainsRune(`#'"`, c) }) {
			return nil, errDotenv
		}
		value := strings.TrimLeft(raw, " \t")
		var parsed string
		if value != "" && (value[0] == '\'' || value[0] == '"') {
			var err error
			if parsed, following, err = quotedValue(value, value[0]); err != nil {
				return nil, err
			}
		} else {
			line, following, _ = strings.Cut(value, "\n")
			end := len(line)
			for i := 0; i < len(line); i++ {
				if line[i] == '#' && (i == 0 && len(raw) != len(value) || i > 0 && (line[i-1] == ' ' || line[i-1] == '\t')) {
					end = i
					break
				}
			}
			parsed = strings.TrimRightFunc(line[:end], unicode.IsSpace)
		}
		values[key] = parsed
		rest = following
	}
}

// quotedValue reads the value value starts quoting, and what follows its
// line. Double quotes take the escapes export writes and C's; single
// quotes only escape themselves and backslashes.
func quotedValue(value string, quote byte) (string, string, error) {
	var parsed strings.Builder
	for i := 1; i < len(value); i++ {
		c := value[i]
		if c == quote {
			tail, following, _ := strings.Cut(value[i+1:], "\n")
			if tail = strings.TrimLeftFunc(tail, unicode.IsSpace); tail != "" && tail[0] != '#' {
				return "", "", errDotenv
			}
			return parsed.String(), following, nil
		}
		if c != '\\' {
			parsed.WriteByte(c)
			continue
		}
		if i++; i == len(value) {
			break
		}
		escaped := value[i]
		switch {
		case escaped == '\\' || escaped == quote || quote == '"' && escaped == '$':
			parsed.WriteByte(escaped)
		case quote == '"' && strings.IndexByte("abfnrtv", escaped) >= 0:
			parsed.WriteByte("\a\b\f\n\r\t\v"[strings.IndexByte("abfnrtv", escaped)])
		default:
			parsed.WriteByte('\\')
			parsed.WriteByte(escaped)
		}
	}
	return "", "", errDotenv
}

// dotenv writes values as a dotenv file, quoting any value but a plain
// word, so no reader interpolates it.
func dotenv(values map[string]string) string {
	var out strings.Builder
	for _, key := range slices.Sorted(maps.Keys(values)) {
		value := values[key]
		out.WriteString(key + "=")
		if !strings.ContainsFunc(value, func(c rune) bool {
			return !(c < utf8.RuneSelf && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_./:@+-", c)))
		}) {
			out.WriteString(value)
		} else {
			out.WriteString(`"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "\n", `\n`, "\r", `\r`).Replace(value) + `"`)
		}
		out.WriteByte('\n')
	}
	return out.String()
}
