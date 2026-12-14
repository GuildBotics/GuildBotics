package hubcli

import (
	"os"
	"os/exec"
	"runtime"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/client"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/config/keychain"
)

func deviceCredential(root, language string) keychain.HubCredential {
	return client.HubCredential(root, language, keychain.Device, os.LookupEnv, exec.LookPath)
}

func hubKey(root, language string) config.Keychain {
	if runtime.GOOS == "linux" {
		return deviceCredential(root, language)
	}
	return keychain.OS(config.KeyService, config.KeyAccount)
}

func installCredentials(language string) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	root, err := base.MachineRoot(os.LookupEnv)
	if err != nil {
		return err
	}
	item := deviceCredential(root, language)
	item.Install = true
	device := config.DeviceKey{MachineRoot: root, Keychain: item}
	if err := device.Ensure(); err != nil {
		return err
	}
	item.Name = keychain.Git
	_, err = item.GitTokens(false)
	return err
}
