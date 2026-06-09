package main

import (
	"testing"
)

func TestRun_ReturnsZero(t *testing.T) {
	t.Parallel()
	if got := run(); got != 0 {
		t.Errorf("run() = %d, want 0", got)
	}
}
