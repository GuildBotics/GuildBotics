//go:build unix

package vmtest

/*
#include <signal.h>
#include <string.h>

static struct sigaction previous;

static void chained(int sig, siginfo_t *info, void *context) {
	if (previous.sa_flags & SA_SIGINFO) {
		previous.sa_sigaction(sig, info, context);
	} else if (previous.sa_handler != SIG_DFL && previous.sa_handler != SIG_IGN) {
		previous.sa_handler(sig);
	}
}

static int install_chained(void) {
	struct sigaction action;
	memset(&action, 0, sizeof action);
	action.sa_sigaction = chained;
	action.sa_flags = SA_RESTART | SA_SIGINFO;
	return sigaction(SIGCHLD, &action, &previous);
}
*/
import "C"

import "errors"

// InstallSdkSigchld installs a SIGCHLD handler as the SDK's first child does
// (tokio through signal-hook-registry): off the signal stack, passing each
// signal on to the handler before it, Go's.
func InstallSdkSigchld() error {
	if C.install_chained() != 0 {
		return errors.New("sigaction failed")
	}
	return nil
}
