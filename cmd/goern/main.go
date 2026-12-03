// Command goern creates base Go CPGs and inspects Goern graph files.
package main

import (
	"context"
	"os"
	"os/signal"

	"goern/internal/cli"
)

var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := cli.Execute(ctx, os.Args[1:], os.Stdout, os.Stderr, version)
	stop()
	os.Exit(code)
}
