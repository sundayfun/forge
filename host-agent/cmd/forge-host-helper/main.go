package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sundayfun/forge/host-agent/internal/operation"
)

func main() {
	if len(os.Args) != 2 || os.Args[1] != "execute" {
		fmt.Fprintln(os.Stderr, "usage: forge-host-helper execute")
		os.Exit(2)
	}
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, 2<<20))
	if err != nil {
		os.Exit(1)
	}
	desired, err := operation.DecodeDesired(raw)
	if err != nil || desired.ID == "" || desired.Type == "" {
		fmt.Fprintln(os.Stderr, "invalid operation request")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	operationCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	result := operation.Execute(operationCtx, desired)
	_ = json.NewEncoder(os.Stdout).Encode(result)
	if result.State == "Failed" {
		os.Exit(1)
	}
}
