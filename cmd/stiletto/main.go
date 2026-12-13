package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"stiletto"
	"stiletto/internal/cli"
	"syscall"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code, e := cli.Main(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, stiletto.Sources)
	cancel()
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}
