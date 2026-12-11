//go:build !unix

package vm

// realDeviceRoles are none where the real-device tests do not build.
var realDeviceRoles map[string]func() int
