//go:build !windows || !amd64

package client

import "context"

func ProtectedRunner() bool { return false }

func InstallWindowsRunner(ctx context.Context, m Machine, _, _, _, _ string) error {
	return serviceError(language(ctx, m.Env.Lookup))
}

func RegisterWindowsImage(ctx context.Context, m Machine, _, _, _ string, _ func(string) (string, error)) error {
	return serviceError(language(ctx, m.Env.Lookup))
}

func protectedMachineRoot(language string) (string, error) { return "", nil }
func protectedCommand() string                             { return "" }
func secureWindowsStorage(data, language string) error     { return nil }
