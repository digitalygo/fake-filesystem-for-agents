// Package db provides the database connection and pool management.
// Plan 1 bootstrap: connection config only — real pgx pool added in later plans.
package db

import (
	"fmt"
	"time"
)

// Config holds database connection parameters.
type Config struct {
	DSN             string
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
}

// DefaultConfig returns a Config with safe defaults.
func DefaultConfig(dsn string) *Config {
	return &Config{
		DSN:             dsn,
		MaxOpenConns:    25,
		MaxIdleConns:    5,
		ConnMaxLifetime: 5 * time.Minute,
	}
}

// Validate returns an error if the configuration is invalid.
func (c *Config) Validate() error {
	if c.DSN == "" {
		return fmt.Errorf("db: DSN must not be empty")
	}
	if c.MaxOpenConns < 1 {
		return fmt.Errorf("db: MaxOpenConns must be >= 1, got %d", c.MaxOpenConns)
	}
	if c.MaxIdleConns < 0 {
		return fmt.Errorf("db: MaxIdleConns must be >= 0, got %d", c.MaxIdleConns)
	}
	return nil
}
