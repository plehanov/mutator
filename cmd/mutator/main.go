package main

import (
	"fmt"
	"github.com/plehanov/mutator/internal/adapters"
	"os"
)

func main() {
	if err := adapters.CLI(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "mutator:", err)
		os.Exit(adapters.ExitCode(err))
	}
}
