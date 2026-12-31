// Package accept implements the Windows OpenSSH key lookup and forced command.
// Never evaluate SSH_ORIGINAL_COMMAND, or pass a Hub response to a shell.
package accept

import (
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

type helper struct {
	port       int
	command    string
	startWatch func(key, approval string) bool
}

var keyBlob = regexp.MustCompile("^[A-Za-z0-9+/]{68}$")

func (h helper) post(path, body string, timeout time.Duration, out io.Writer) bool {
	client := http.Client{Timeout: timeout, Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	url := fmt.Sprintf("http://127.0.0.1:%d/%s", 1024+(h.port+32000)%64512, path)
	req, err := http.NewRequest("POST", url, strings.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("X-GuildBotics-SSH", "1")
	res, err := client.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return false
	}
	n, err := io.Copy(out, io.LimitReader(res.Body, 512))
	return err == nil && n < 512
}

func (h helper) keys(key string, out io.Writer) bool {
	var answer strings.Builder
	if !keyBlob.MatchString(key) || !h.post("keys", key, 3*time.Second, &answer) {
		return false
	}
	suffix := ",command=\"apply " + key + "\" ssh-ed25519 " + key
	options := "restrict"
	if answer.String() != options+suffix {
		options += fmt.Sprintf(",port-forwarding,permitopen=\"127.0.0.1:%d\"", h.port)
		approval, ok := strings.CutPrefix(answer.String(), options+suffix+" ")
		if !ok || len(approval) != 64 {
			return false
		}
		if _, err := hex.DecodeString(approval); err != nil || !h.startWatch(key, approval) {
			return false
		}
	}
	_, err := fmt.Fprintln(out, options+strings.Replace(suffix, "apply", h.command+" apply", 1))
	return err == nil
}

func (h helper) apply(key, original string, out io.Writer) bool {
	return keyBlob.MatchString(key) && len(original) <= 133 && (original == "leave" || strings.HasPrefix(original, "join ")) && h.post("apply", key+" "+original, 310*time.Second, out)
}

func (h helper) renew(key, approval string) bool {
	var answer strings.Builder
	return h.post("watch", key+" "+approval, 35*time.Second, &answer) && answer.String() == "active\nrenew\n"
}

// Only the trusted absolute executable name goes inside shell quotes.
func forcedCommand(exe, shell string) string {
	path := strings.ReplaceAll(exe, "\\", "/")
	if !regexp.MustCompile("^[a-zA-Z]:/[a-zA-Z0-9_./ ()-]+$").MatchString(path) {
		return ""
	}
	quoted := "\\\"" + path + "\\\""
	switch strings.ToLower(shell) {
	case "powershell.exe", "pwsh.exe", "powershell", "pwsh":
		return "& " + quoted
	default:
		return quoted
	}
}
