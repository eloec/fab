// Command fab is the FAB foundry CLI.
//
// FAB is a Yocto-style framework for composable software stacks. The fab CLI
// installs upstream layer bundles, scaffolds and resolves foundries, and drives
// the schema → ontology → OSDK → assembly pipeline described in
// .claude/plans/genesis/.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/fab-oss/foundry/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := cli.NewRoot().ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "fab:", err)
		os.Exit(1)
	}
}
