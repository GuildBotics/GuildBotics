//go:build !unix

package vm

// The additional real-device probes use Unix process and disk APIs.
var realDeviceRoles map[string]func() int
