//go:build !unix

package vm

var sigchldRoles map[string]func() int
