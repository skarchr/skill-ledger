package main

import (
	"context"
	"os"

	"github.com/skarchr/skill-ledger/internal/cli"
	"github.com/skarchr/skill-ledger/internal/tui"
)

func main() {
	launch := func(ctx context.Context, runtime cli.Runtime) error {
		return tui.Run(ctx, tui.Runtime{Host: runtime.Host, ConfigFile: runtime.ConfigFile, Ledger: runtime.Ledger, Publisher: runtime.Publisher, Out: runtime.Out})
	}
	os.Exit(cli.Run(context.Background(), os.Args[1:], os.Stdout, os.Stderr, launch))
}
