package db_test

import (
	"context"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/db"
)

func TestDefaultConfig_ReturnsNonNil(t *testing.T) {
	t.Parallel()
	c := db.DefaultConfig("postgres://localhost/db")
	if c == nil {
		t.Fatal("DefaultConfig returned nil")
	}
}

func TestDefaultConfig_UsesSuppliedDSN(t *testing.T) {
	t.Parallel()
	dsn := "postgres://host/testdb"
	c := db.DefaultConfig(dsn)
	if c.DSN != dsn {
		t.Errorf("DSN = %q, want %q", c.DSN, dsn)
	}
}

func TestDefaultConfig_SetsDefaults(t *testing.T) {
	t.Parallel()
	c := db.DefaultConfig("postgres://localhost/db")
	if c.MaxOpenConns != 25 {
		t.Errorf("MaxOpenConns = %d, want 25", c.MaxOpenConns)
	}
	if c.MaxIdleConns != 5 {
		t.Errorf("MaxIdleConns = %d, want 5", c.MaxIdleConns)
	}
	if c.ConnMaxLifetime != 5*time.Minute {
		t.Errorf("ConnMaxLifetime = %v, want 5m", c.ConnMaxLifetime)
	}
}

func TestValidate_ValidConfig(t *testing.T) {
	t.Parallel()
	c := db.DefaultConfig("postgres://host/db")
	if err := c.Validate(); err != nil {
		t.Errorf("Validate() should pass on defaults: %v", err)
	}
}

func TestValidate_EmptyDSN(t *testing.T) {
	t.Parallel()
	c := &db.Config{}
	if err := c.Validate(); err == nil {
		t.Error("Validate() should fail with empty DSN")
	}
}

func TestValidate_ZeroMaxOpenConns(t *testing.T) {
	t.Parallel()
	c := db.DefaultConfig("postgres://host/db")
	c.MaxOpenConns = 0
	if err := c.Validate(); err == nil {
		t.Error("Validate() should fail with MaxOpenConns < 1")
	}
}

func TestValidate_NegativeMaxIdleConns(t *testing.T) {
	t.Parallel()
	c := db.DefaultConfig("postgres://host/db")
	c.MaxIdleConns = -1
	if err := c.Validate(); err == nil {
		t.Error("Validate() should fail with negative MaxIdleConns")
	}
}

func TestConnect_ValidateFails(t *testing.T) {
	t.Parallel()
	cfg := &db.Config{DSN: "", MaxOpenConns: 1}
	ctx := context.Background()
	_, err := db.Connect(ctx, cfg)
	if err == nil {
		t.Error("Connect() should fail when Validate fails")
	}
}

func TestConnect_ParseConfigFails(t *testing.T) {
	t.Parallel()
	cfg := db.DefaultConfig("bogus://invalid")
	ctx := context.Background()
	_, err := db.Connect(ctx, cfg)
	if err == nil {
		t.Error("Connect() should fail with non-postgres scheme")
	}
}

func TestConnect_Unreachable(t *testing.T) {
	t.Parallel()
	cfg := db.DefaultConfig("postgres://127.0.0.1:54399/nonexistent?sslmode=disable")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := db.Connect(ctx, cfg)
	if err == nil {
		t.Error("Connect() should fail with unreachable database")
	}
}
