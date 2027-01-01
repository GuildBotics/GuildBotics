package hubcli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"golang.org/x/term"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/client"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/workspace"
)

func (e cliEntry) secrets(_ context.Context, action string, args secretsArguments) error {
	machine, err := base.MachineRoot(os.LookupEnv)
	if err != nil {
		return err
	}
	identity, err := base.IdentityRoot(os.LookupEnv)
	if err != nil {
		return err
	}
	root, scope := identity, config.IdentityScope
	var selected string
	if !args.Identities {
		data, err := base.DataDir(os.LookupEnv)
		if err != nil {
			return err
		}
		selected, err = e.workspaceFor(data, args.Workspace, "cli.member.client.workspace_required", true)
		if err != nil {
			return err
		}
		root, scope = selected, config.WorkspaceScope
	}
	key := e.keys(machine, e.language)
	store, err := config.NewSecretStore(base.NewSharedWrites(identity, selected), scope, config.DeviceKey{
		MachineRoot: machine, Keychain: key,
	})
	if err != nil {
		return err
	}
	var command client.SecretsCommand
	switch action {
	case "list":
		command.Kind = client.SecretsList
	case "set":
		command.Kind, command.Key, command.FromFile = client.SecretsSet, args.Set.Key, args.Set.FromFile
		if args.Set.Value != nil {
			command.HasValue, command.Value = true, *args.Set.Value
		}
	case "delete":
		command.Kind, command.Key = client.SecretsDelete, args.Delete.Key
	case "export":
		command.Kind, command.File = client.SecretsExport, args.Export.File
	case "import":
		command.Kind, command.File = client.SecretsImport, args.Import.File
	}
	cwd, _ := os.Getwd()
	return client.RunSecrets(client.Secrets{
		Store: store, Keychain: key, Root: root, Identity: identity, Scope: scope,
		Language: e.language, Home: base.UserHome(os.LookupEnv), Cwd: cwd, Prompt: e.secretPrompt, Stdout: e.stdout,
	}, command)
}

func (e cliEntry) workspaceFor(data, explicit, missing string, register bool) (string, error) {
	root, err := client.WorkspaceSelection(data, explicit, e.language, missing, os.LookupEnv)
	if err != nil || !register {
		return root, err
	}
	if root, err = workspace.Spelled(data, root); err == nil {
		err = workspace.Register(data, root)
	}
	return root, client.RegistryError(err, e.language)
}

func (e cliEntry) secretPrompt(label string) (string, error) {
	if _, err := fmt.Fprint(e.stderr, label+" "); err != nil {
		return "", err
	}
	reader := bufio.NewReader(e.stdin)
	if file, ok := e.stdin.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		return readHidden(int(file.Fd()), reader, e.stderr, label)
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		if line = strings.TrimRight(line, "\r\n"); line != "" {
			if !utf8.ValidString(line) {
				return "", errors.New("stream did not contain valid UTF-8")
			}
			return line, nil
		}
		if err != nil {
			return "", io.ErrUnexpectedEOF
		}
	}
}

func readHidden(fd int, reader *bufio.Reader, output io.Writer, label string) (result string, err error) {
	state, err := term.MakeRaw(fd)
	if err != nil {
		return "", err
	}
	defer func() {
		restoreErr := term.Restore(fd, state)
		_, newlineErr := fmt.Fprintln(output)
		if err == nil {
			err = errors.Join(restoreErr, newlineErr)
		}
	}()
	return hiddenInput(reader, output, label)
}

func hiddenInput(reader *bufio.Reader, output io.Writer, label string) (string, error) {
	var value []rune
	defer func() { clear(value) }()
	for {
		character, _, err := reader.ReadRune()
		if err != nil {
			return "", err
		}
		switch character {
		case 3:
			return "", syscall.EINTR
		case 4:
			return "", io.ErrUnexpectedEOF
		case '\r', '\n':
			if len(value) != 0 {
				return string(value), nil
			}
			if _, err := fmt.Fprint(output, "\r\n"+label+" "); err != nil {
				return "", err
			}
		case '\b', 127:
			if len(value) > 0 {
				value[len(value)-1] = 0
				value = value[:len(value)-1]
			}
		case '\x1b':
			// Ignore a terminal escape sequence such as an arrow key.
			if next, err := reader.Peek(1); err == nil && (next[0] == '[' || next[0] == 'O') {
				_, _ = reader.Discard(1)
				for {
					byte, err := reader.ReadByte()
					if err != nil || byte >= 0x40 && byte <= 0x7e {
						break
					}
				}
			}
		default:
			if !unicode.IsControl(character) {
				value = append(value, character)
			}
		}
	}
}
