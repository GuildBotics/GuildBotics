package hubcli

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/client"
	"guildbotics/go/internal/workspace"
)

func printJSON(w io.Writer, value any, pretty bool) error {
	options := []json.Options{json.Deterministic(true)}
	if pretty {
		options = append(options, jsontext.WithIndent("  "))
	}
	text, err := json.Marshal(value, options...)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(text))
	return err
}

func (e cliEntry) workspace(_ context.Context, action string, options workspaceArguments) error {
	data, err := base.DataDir(os.LookupEnv)
	if err != nil {
		return err
	}
	var root, format string
	if action == "use" {
		format = options.Use.Format
		root, err = client.WorkspaceLocation(options.Use.WorkspaceDir, e.language, os.LookupEnv)
		if err != nil {
			return err
		}
		if err := workspace.WriteActive(data, root); err != nil {
			return client.RegistryError(err, e.language)
		}
	} else {
		root, err = workspace.ReadActive(data)
		if err != nil {
			return err
		}
		if action == "current" {
			if root == "" {
				return errors.New(base.T(e.language, "cli.workspace.not_configured"))
			}
			format = options.Current.Format
		} else {
			format = options.Status.Format
		}
	}
	state := filepath.Join(data, workspace.ActiveFile)
	if root == "" {
		if format == "json" {
			return printJSON(e.stdout, map[string]any{"configured": false, "state_file": state}, false)
		}
		fmt.Fprintln(e.stdout, base.T(e.language, "cli.workspace.missing", "state_file", state))
		return nil
	}
	config := filepath.Join(root, ".guildbotics", "config")
	info, err := base.WorkspaceArea(root).Stat(config)
	if base.IsManagedLink(err) {
		return err
	}
	exists := err == nil && info.IsDir()
	if format == "json" {
		return printJSON(e.stdout, map[string]any{"configured": true, "state_file": state, "workspace": root,
			"workspace_exists": true, "config_dir": config, "config_dir_exists": exists}, false)
	}
	fmt.Fprintln(e.stdout, base.T(e.language, "cli.workspace.selected", "workspace", root, "config_dir", config,
		"exists", strconv.FormatBool(exists), "state_file", state))
	return nil
}
