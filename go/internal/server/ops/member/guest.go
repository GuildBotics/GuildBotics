package member

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path"
	"strconv"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	capability "guildbotics/go/internal/member"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/vm"
)

// Guest runs in the invocation's scope. Files belong to the microVM, so
// transfer processes run there rather than opening guest paths on the host.
func (s Service) Guest(ctx context.Context, args []string, stdin string, inv host.Invocation, guest *environment.GuestProcesses) host.MemberResult {
	request := protocol.MemberRequest{Arguments: args, Stdin: stdin}
	var incoming io.Reader
	parsed, err := capability.Parse(args)
	if err == nil && !parsed.Help && parsed.Has("file") && !inv.Access.ReadOnly {
		cwd, err := environment.GuestPath(inv.Cwd)
		if err != nil {
			return guestError("cli.member.attachment_upload_read")
		}
		plan := parsed.Plan()
		var data []byte
		for _, file := range plan.AttachmentFiles {
			content, err := guest.Execute(ctx, vm.GuestProcess{
				Argv: environment.GuestArgv("guildbotics.guest.attachment_upload", file, strconv.Itoa(protocol.MaxMemberAttachment)),
				Cwd:  cwd, Limit: protocol.MaxMemberAttachment,
			})
			if err != nil || content.Code != 0 && content.Code != 2 {
				return guestError("cli.member.attachment_upload_read")
			}
			if content.Code == 2 {
				return guestError("cli.member.attachment_upload_size")
			}
			data = plan.AppendAttachment(data, content.Stdout)
		}
		incoming = bytes.NewReader(data)
		if parsed.Name == "ticket attachment upload" {
			request.Data = map[string]any{"attachment_name": path.Base(parsed.Text("file"))}
		}
	}
	s.processes = guest
	response := s.Execute(ctx, request, false, incoming, &inv)
	result := response.Result
	if result.ExitCode != 0 || result.Metadata["download"] == nil {
		return host.MemberResult{ExitCode: result.ExitCode, Stdout: result.Stdout, Stderr: result.Stderr}
	}
	cwd, err := environment.GuestPath(inv.Cwd)
	if err != nil {
		return guestError("cli.member.execution_failed")
	}
	meta := asObject(result.Metadata["download"])
	argv := environment.GuestArgv("guildbotics.guest.artifact_archive", textAt(meta, "destination"))
	if attachment, ok := meta["attachment"].([]string); ok {
		argv = append(argv, attachment...)
	}
	reply, err := guest.Execute(ctx, vm.GuestProcess{Argv: argv, Cwd: cwd, Stdin: response.Payload, Limit: 10 << 20})
	if failure, ok := errors.AsType[*vm.Failure](err); ok {
		return host.MemberResult{ExitCode: 1, Stderr: base.T("en", failure.Key, failure.Params...)}
	}
	if err != nil {
		return guestError("cli.member.execution_failed")
	}
	return host.MemberResult{ExitCode: reply.Code, Stdout: base.UTF8Lossy(reply.Stdout), Stderr: base.UTF8Lossy(reply.Stderr)}
}

func guestError(key string) host.MemberResult {
	return host.MemberResult{ExitCode: 1, Stderr: base.T("en", key)}
}
