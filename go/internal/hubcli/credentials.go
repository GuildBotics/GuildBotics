package hubcli

import (
	"os"
	"runtime"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/config/keychain"
)

func hubKey(root, language string) config.Keychain {
	if runtime.GOOS == "linux" {
		return keychain.HubCredential{Root: root, Language: language, Name: keychain.Device}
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
	item := keychain.HubCredential{Root: root, Language: language, Name: keychain.Device, Install: true}
	device := config.DeviceKey{MachineRoot: root, Keychain: item}
	if err := device.Ensure(); err != nil {
		return err
	}
	item.Name = keychain.Git
	_, err = item.GitTokens(false)
	return err
}
