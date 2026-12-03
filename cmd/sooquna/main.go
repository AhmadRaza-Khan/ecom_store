// Command sooquna is the Sooquna CLI (specs-v2/47): theme development from
// a computer (sign in, init, dev, push, pull, check, package).
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"github.com/sooquna/sooquna/internal/cli"
)

func main() { os.Exit(run()) }

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := cli.Run(ctx, cli.DefaultEnv(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "sooquna: "+err.Error())
		return 1
	}
	return 0
}
