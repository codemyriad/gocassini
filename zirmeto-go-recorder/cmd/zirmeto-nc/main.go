package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"zirmeto-nc/internal/zirmeto"
)

func main() {
	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	os.Exit(zirmeto.Run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}
