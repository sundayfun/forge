package main

import (
	"fmt"
	"os"

	"github.com/sunday/forge/cli/internal/command"
)

func main() {
	if err := command.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
