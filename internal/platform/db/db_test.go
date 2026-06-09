package db_test

import (
	"testing"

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
