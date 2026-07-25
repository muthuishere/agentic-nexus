// Command agentic-nexus is the entry point for the agentic-nexus platform:
// one binary that is the server, the client, and the one-shot CI runner
// (ADR 0001 decisions 8 and 9).
//
// The agent runtime it builds on is the shipped toolnexus Go port
// (github.com/muthuishere/toolnexus/golang); grounding builds on ctx-optimize
// (code) and citenexus (documents).
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/muthuishere/agentic-nexus/internal/cli"
)

// version is set at build time via -ldflags "-X main.version=...".
var version = "0.0.0-dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app := &cli.App{Stdout: os.Stdout, Stderr: os.Stderr, Version: version}
	os.Exit(app.Main(ctx, os.Args[1:]))
}
