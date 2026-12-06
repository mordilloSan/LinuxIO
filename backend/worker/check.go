package main

import (
	"context"
	"fmt"
	"io"

	"github.com/mordilloSan/LinuxIO/backend/common/hostcheck"
)

// runHostChecks is swapped by tests.
var runHostChecks = func(ctx context.Context) error {
	return hostcheck.Run(ctx, "/", hostcheck.All())
}

// runCheck runs the watched conditions that are due
// (docs/watched-conditions.md). A check that failed is named and fails the
// run; the others have run all the same.
func runCheck(ctx context.Context, args []string, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, "Usage: linuxio-worker check")
		return 2
	}
	if err := runHostChecks(ctx); err != nil {
		fmt.Fprintf(stderr, "watched conditions: %v\n", err)
		return 1
	}
	return 0
}
