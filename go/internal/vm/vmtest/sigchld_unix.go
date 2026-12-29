//go:build unix

package vmtest

/*
#include <signal.h>
#include <stdint.h>
#include <stddef.h>

static uintptr_t sigchld(void) {
	struct sigaction action;
	if (sigaction(SIGCHLD, NULL, &action) != 0 || !(action.sa_flags & SA_ONSTACK)) return 0;
	return (uintptr_t)action.sa_sigaction;
}
*/
import "C"

// Sigchld returns the signal-stack handler, or zero if there is none.
func Sigchld() uintptr { return uintptr(C.sigchld()) }
