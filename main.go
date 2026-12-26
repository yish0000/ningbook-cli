package main

import (
	"context"
	"os"
	"os/signal"
)

var version = "0.1.4"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	options := &options{out: os.Stdout, errOut: os.Stderr}
	if err := newCommand(options).ExecuteContext(ctx); err != nil {
		os.Exit(reportError(options.errOut, options.json, err))
	}
}
