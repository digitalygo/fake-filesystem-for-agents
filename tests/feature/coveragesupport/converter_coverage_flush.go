//go:build coverageflush

// Test-only coverage helper.
//
// This file is not part of cmd/converter in the repository. The coverage
// image build copies it into package main and enables the coverageflush tag,
// so SIGTERM flushes GOCOVERDIR counters before the converter exits.
// Production converter builds never include it.
package main

import (
	"fmt"
	"os"
	"os/signal"
	"runtime/coverage"
	"syscall"
)

func init() {
	if os.Getenv("COVERAGE_FLUSH_ON_TERM") != "1" {
		return
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)

	go func() {
		<-sigCh

		coverDir := os.Getenv("GOCOVERDIR")
		if coverDir == "" {
			fmt.Fprintln(os.Stderr, "coverage flush: GOCOVERDIR is not set")
		} else if err := coverage.WriteCountersDir(coverDir); err != nil {
			fmt.Fprintf(os.Stderr, "coverage flush failed: %v\n", err)
		}

		// Counters have been written explicitly; exit without running the
		// coverage exit hook a second time.
		syscall.Exit(0)
	}()
}
