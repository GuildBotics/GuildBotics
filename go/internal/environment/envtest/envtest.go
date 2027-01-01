// Package envtest stands in for the guest entry's microVM; a test is given what the entry would be and replies
// for it.
package envtest

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"

	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/wire"
)

// Guest stands in for the microVM: it is given the entry and replies as the
// guest entry would.
type Guest func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error)

// Run calls g as a microVM runs the entry: it runs none of the host's
// processes and settles g's reply.
func (g Guest) Run(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
	if entry.Processes != nil {
		if jobs, err := entry.Processes.Take(); err == nil {
			for _, job := range jobs.Close() {
				job.Reply <- environment.GuestResult{Err: errors.New("the stand-in runs no host process")}
			}
			jobs.Done()
		}
	}
	reply, err := g(ctx, entry)
	if entry.Settle != nil {
		return entry.Settle(reply, err)
	}
	return reply, err
}

// Machine is a runtime that is ready and holds the workspace's snapshot.
func (g Guest) Machine() environment.Machine { return environment.Machine{StandIn: true} }

// Request is the request the entry reads on its standard input.
func Request(entry environment.Entry) (wire.CommandRequestJson, error) {
	var request wire.CommandRequestJson
	return request, wire.Read(entry.Process.Stdin, &request)
}

// Facts are the command's facts the entry is given in GUILDBOTICS_COMMAND.
func Facts(entry environment.Entry) (wire.CommandFactsJson, error) {
	var facts wire.CommandFactsJson
	return facts, wire.Read([]byte(entry.Process.Env["GUILDBOTICS_COMMAND"]), &facts)
}

// HostCall makes a guest request through the command window.
func HostCall(ctx context.Context, entry environment.Entry, call string, payload any) (int, map[string]any, error) {
	origin := strings.Replace(entry.Process.Env["GUILDBOTICS_HOST_URL"], "host.microsandbox.internal", "127.0.0.1", 1)
	data, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	request, err := http.NewRequestWithContext(ctx, "POST", origin+"/"+call, bytes.NewReader(data))
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Authorization", "Bearer "+entry.Process.Env["GUILDBOTICS_HOST_TOKEN"])
	request.Header.Set("Content-Type", "application/json")
	// Another httptest.Server can close idle default connections outside our synctest bubble.
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	data, err = io.ReadAll(response.Body)
	if err != nil {
		return 0, nil, err
	}
	var answer map[string]any
	if err := json.Unmarshal(data, &answer); err != nil {
		return 0, nil, err
	}
	return response.StatusCode, answer, nil
}
