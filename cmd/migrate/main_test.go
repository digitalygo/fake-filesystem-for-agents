package main

import (
	"os"
	"testing"
)

func TestRun_MissingDSN(t *testing.T) {
	t.Setenv("POSTGRES_DSN", "")
	if got := run(); got != 1 {
		t.Errorf("run() = %d, want 1 (missing DSN)", got)
	}
}

func TestRun_InvalidDSN(t *testing.T) {
	t.Setenv("POSTGRES_DSN", "postgres://invalid:5432/nonexistent?sslmode=disable&connect_timeout=1")
	if got := run(); got != 1 {
		t.Errorf("run() = %d, want 1 (invalid DSN)", got)
	}
}

func TestRun_DSNRequired(t *testing.T) {
	prev, ok := os.LookupEnv("POSTGRES_DSN")
	defer func() {
		if ok {
			os.Setenv("POSTGRES_DSN", prev)
		} else {
			os.Unsetenv("POSTGRES_DSN")
		}
	}()
	os.Unsetenv("POSTGRES_DSN")

	if got := run(); got != 1 {
		t.Errorf("run() = %d, want 1 (unset DSN)", got)
	}
}
