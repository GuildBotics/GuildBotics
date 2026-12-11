package environment

import (
	"context"

	"guildbotics/go/internal/config"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/vm"
)

// ToolLogin supplies the same device preflight to the API and the command
// runner's credential operations.
func (s *Service) ToolLogin(keychain config.Keychain) *toollogin.Service {
	return &toollogin.Service{
		Data: s.Data, Package: s.Package, Keychain: keychain, Log: s.Log,
		Prepare: func(ctx context.Context, workspace string) (vm.Boot, toollogin.Private, error) {
			device, err := s.device(ctx, workspace)
			if err != nil {
				return vm.Boot{}, nil, err
			}
			if device.Refusal != nil {
				return vm.Boot{}, nil, device.Refusal
			}
			runtime, err := s.Runtime(ctx)
			if err != nil {
				return vm.Boot{}, nil, err
			}
			return vm.Boot{
				Snapshot: device.Snapshot, MemoryMiB: device.Resources.MemoryMiB, CPUs: device.Resources.CPUs,
				Network: vm.Network{Nameservers: device.View("en").DNS.Nameservers}, Log: s.Log,
			}, runtime.Private, nil
		},
	}
}
