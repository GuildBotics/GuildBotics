// Command msb-runtime is a build helper, not a product command: it installs
// the microVM runtime this module's microsandbox SDK pins under the runtime
// home its argument names, for scripts/go-build.sh --embed-runtime to embed.
package main

import (
	"context"
	"fmt"
	"os"

	"guildbotics/go/internal/vm"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintf(os.Stderr, "usage: %s <runtime home>\n", os.Args[0])
		os.Exit(2)
	}
	if err := vm.Install(context.Background(), os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
