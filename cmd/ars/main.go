// Command ars is a local-first skill manager for AI coding agents.
package main

import (
	"ars/internal/cli"
	"os"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))
}
