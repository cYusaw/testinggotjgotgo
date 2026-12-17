// Command ars is a local-first skill manager for AI coding agents.
package main

import (
	"ars/internal/cli"
	"context"
	"os"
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

	cancel()
	os.Exit(code)
}
