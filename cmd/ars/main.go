// Command ars is a local-first skill manager for AI coding agents.
//
// It installs signal handling on the root context, delegates argument parsing
// and command execution to internal/cli, and exits with the returned status
// code.
package main

import (
	"context"
	"os"

	"github.com/not-lucky/ars/internal/cli"
)

func main() {
	ctx, cancel := cli.WithSignalContext(context.Background())
	code := cli.Run(
		ctx,
		os.Args[1:],
		os.Stdin,
		os.Stdout,
		os.Stderr,
	)

	// os.Exit skips deferred calls, so stop signal notification explicitly first.
	cancel()
	os.Exit(code)
}
