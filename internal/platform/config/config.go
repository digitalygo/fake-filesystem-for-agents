// Package config provides application configuration loaded from environment
// variables. Plan 1 bootstrap: fails closed — no embedded secrets, full
// env loading via FromEnv(), validation of all known required fields.
// Frozen env names from the Plan 1 contract: HTTP_PORT, POSTGRES_DSN,
// S3_ENDPOINT, S3_ACCESS_KEY_ID, S3_SECRET_ACCESS_KEY, S3_BUCKET,
// S3_REGION, S3_USE_PATH_STYLE.
// Plan 3: adds CONVERTER_URL for the file-conversion sidecar.
// S3_KEY_PREFIX is a mandatory physical blob key namespace validated against
// the canonical s3prefix grammar; startup fails when absent or invalid.
package config

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/s3prefix"
)

// Config holds the application configuration. All fields are zero-valued
// until populated by FromEnv() or an explicit loader.
type Config struct {
	HTTPPort           string
	PostgresDSN        string
	S3Endpoint         string
	S3AccessKeyID      string
	S3SecretKey        string
	S3Bucket           string
	S3KeyPrefix        string
	S3Region           string
	S3UsePathStyle     bool
	ConverterEndpoint  string
	ArchiveJobsEnabled bool
}

// New returns a zero-valued Config. Callers must populate fields via
// FromEnv() or an equivalent loader before use. There are no embedded
// defaults — a Config validated without loading will fail.
func New() *Config {
	return &Config{}
}

// FromEnv populates fields from environment variables using the frozen
// Plan 1 env names plus ConverterURL. Returns the same Config for chaining.
func (c *Config) FromEnv() *Config {
	c.HTTPPort = os.Getenv("HTTP_PORT")
	c.PostgresDSN = os.Getenv("POSTGRES_DSN")
	c.S3Endpoint = os.Getenv("S3_ENDPOINT")
	c.S3AccessKeyID = os.Getenv("S3_ACCESS_KEY_ID")
	c.S3SecretKey = os.Getenv("S3_SECRET_ACCESS_KEY")
	c.S3Bucket = os.Getenv("S3_BUCKET")
	c.S3KeyPrefix = os.Getenv("S3_KEY_PREFIX")
	c.S3Region = os.Getenv("S3_REGION")
	if v := strings.ToLower(os.Getenv("S3_USE_PATH_STYLE")); v == "true" || v == "1" {
		c.S3UsePathStyle = true
	}
	c.ConverterEndpoint = os.Getenv("CONVERTER_URL")
	if v := strings.ToLower(os.Getenv("ARCHIVE_JOBS_ENABLED")); v == "true" || v == "1" {
		c.ArchiveJobsEnabled = true
	}
	return c
}

// Validate returns an error if any required field is missing or invalid.
// ConverterEndpoint is optional — when empty, conversion commands will fail.
func (c *Config) Validate() error {
	var errs []error

	empty := func(field, val string) {
		if val == "" {
			errs = append(errs, fmt.Errorf("missing required config: %s", field))
		}
	}

	empty("HTTP_PORT", c.HTTPPort)
	empty("POSTGRES_DSN", c.PostgresDSN)
	empty("S3_ENDPOINT", c.S3Endpoint)
	empty("S3_ACCESS_KEY_ID", c.S3AccessKeyID)
	empty("S3_SECRET_ACCESS_KEY", c.S3SecretKey)
	empty("S3_BUCKET", c.S3Bucket)
	empty("S3_KEY_PREFIX", c.S3KeyPrefix)
	empty("S3_REGION", c.S3Region)

	if c.S3KeyPrefix != "" {
		if err := s3prefix.Validate(c.S3KeyPrefix); err != nil {
			errs = append(errs, fmt.Errorf("invalid config: S3_KEY_PREFIX: %w", err))
		}
	}

	return errors.Join(errs...)
}
