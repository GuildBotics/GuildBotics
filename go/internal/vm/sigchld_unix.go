//go:build unix

package vm

/*
#include <pthread.h>
#include <signal.h>
#include <stdatomic.h>
#include <stddef.h>
#include <time.h>
#include <unistd.h>

static struct sigaction go_sigchld;
static atomic_int watching;
static pthread_t watcher;

static void *sigchld_handler(const struct sigaction *action) {
	if (action->sa_flags & SA_SIGINFO) return (void *)action->sa_sigaction;
	return (void *)action->sa_handler;
}

// Go's handler is on the signal stack; another one is put there. Whether
// the handler is on it now.
static int sigchld_onstack(void) {
	struct sigaction action;
	if (sigaction(SIGCHLD, NULL, &action) != 0) return 0;
	if (action.sa_flags & SA_ONSTACK) return 1;
	if (action.sa_handler == SIG_DFL || action.sa_handler == SIG_IGN) return 0;
	action.sa_flags |= SA_ONSTACK;
	return sigaction(SIGCHLD, &action, NULL) == 0;
}

// guard_sigchld stands under every SIGCHLD handler installed after it and
// passes each signal on to Go's, except one that a handler off the signal
// stack passed on, on a thread that has one: Go would stop the process.
// That handler is put on the stack, and the signal raised again.
static void guard_sigchld(int sig, siginfo_t *info, void *context) {
	stack_t stack;
	if (sigaltstack(NULL, &stack) == 0 && !(stack.ss_flags & (SS_DISABLE | SS_ONSTACK))) {
		if (sigchld_onstack()) kill(getpid(), SIGCHLD);
		return;
	}
	go_sigchld.sa_sigaction(sig, info, context);
}

static void guard_go_sigchld(void) {
	struct sigaction action;
	if (sigaction(SIGCHLD, NULL, &go_sigchld) != 0 || !(go_sigchld.sa_flags & SA_SIGINFO)) return;
	action = go_sigchld;
	action.sa_sigaction = guard_sigchld;
	action.sa_flags |= SA_ONSTACK;
	sigaction(SIGCHLD, &action, NULL);
}

static int foreign_sigchld_onstack(void) {
	struct sigaction action;
	void *handler;
	if (sigaction(SIGCHLD, NULL, &action) != 0 || !(action.sa_flags & SA_ONSTACK)) return 0;
	handler = sigchld_handler(&action);
	return handler != (void *)guard_sigchld && handler != (void *)go_sigchld.sa_sigaction;
}

// The SDK installs one handler per process: once it is on the stack, the
// watch is over.
static void *watch(void *unused) {
	struct timespec pause = {0, 20000};
	while (atomic_load(&watching) && !foreign_sigchld_onstack()) {
		sigchld_onstack();
		nanosleep(&pause, NULL);
	}
	sigchld_onstack();
	return NULL;
}

static int watch_start(void) {
	atomic_store(&watching, 1);
	return pthread_create(&watcher, NULL, watch, NULL);
}

static void watch_stop(void) {
	atomic_store(&watching, 0);
	pthread_join(watcher, NULL);
}
*/
import "C"

import "sync"

// sigchld is the watch over SIGCHLD's handler while microVMs boot in this
// process. Go stops the process when a signal reaches one of its threads
// through a handler off the signal stack, and the SDK installs its SIGCHLD
// handler that way at its first child, putting it on the stack only later in
// the boot. A child of this process ending in between reaches the guard,
// which keeps the process running. The SDK's handler has then run once on a
// goroutine's stack, which has no guard page below it: the watch keeps that
// moment to microseconds once per process, where Go would stop the process
// at every such signal.
var sigchld struct {
	sync.Mutex
	booting  int
	watching bool
	settled  bool
}

func init() { C.guard_go_sigchld() }

// watchSigchld puts a SIGCHLD handler installed off the signal stack on it
// until the returned function, called when the boot ends, stops the watch.
func watchSigchld() (unwatch func()) {
	sigchld.Lock()
	defer sigchld.Unlock()
	if sigchld.settled {
		return func() {}
	}
	if sigchld.booting == 0 {
		sigchld.watching = C.watch_start() == 0
	}
	sigchld.booting++
	return func() {
		sigchld.Lock()
		defer sigchld.Unlock()
		sigchld.booting--
		if sigchld.booting > 0 {
			return
		}
		if sigchld.watching {
			C.watch_stop()
			sigchld.watching = false
		}
		sigchld.settled = C.foreign_sigchld_onstack() != 0
	}
}
