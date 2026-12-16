package client

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"guildbotics/go/internal/config/keychain"
)

// serverService is the keychain service of the CLI's consent token.
const serverService = "guildbotics-server"

// Machine is what the connect and runner commands take from the process at
// entry. Keychain opens an item of the OS keychain; LookPath finds a
// program the commands start (systemctl, powershell.exe, ...); Open shows
// an address in the browser.
type Machine struct {
	runnerTarget   *runnerTarget
	Env            Environment
	Executable     string
	Keychain       func(service, account string) keychain.Item
	LookPath       func(program string) (string, error)
	Transport      http.RoundTripper
	Open           func(url string)
	Stdout, Stderr io.Writer
}

func account(port int) string { return "127.0.0.1:" + strconv.Itoa(port) }

// withoutURL keeps a request's failure but not the address it went to.
func withoutURL(err error) error {
	if failure, ok := errors.AsType[*url.Error](err); ok {
		return failure.Err
	}
	return err
}
