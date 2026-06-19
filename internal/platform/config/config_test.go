package config_test

import (
	"os"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/config"
)

func TestNew_ReturnsNonNil(t *testing.T) {
	t.Parallel()
	c := config.New()
	if c == nil {
		t.Fatal("New() returned nil")
	}
}

func TestNew_ReturnsZeroValues(t *testing.T) {
	t.Parallel()
	c := config.New()
	// Fail-closed: no embedded dev credentials.
	if c.PostgresDSN != "" {
		t.Error("PostgresDSN should be empty — fail-closed, no embedded secrets")
	}
	if c.S3AccessKeyID != "" {
		t.Error("S3AccessKeyID should be empty — fail-closed")
	}
	if c.S3SecretKey != "" {
		t.Error("S3SecretKey should be empty — fail-closed")
	}
	if c.ConverterEndpoint != "" {
		t.Error("ConverterEndpoint should be empty — fail-closed")
	}
}

func TestValidate_FailsOnEmptyConfig(t *testing.T) {
	t.Parallel()
	c := config.New()
	err := c.Validate()
	if err == nil {
		t.Fatal("Validate() on zero-valued config should fail")
	}
	// All required fields should appear in the joined error.
	errStr := err.Error()
	for _, field := range []string{"HTTP_PORT", "POSTGRES_DSN", "S3_ENDPOINT", "S3_ACCESS_KEY_ID", "S3_SECRET_ACCESS_KEY", "S3_BUCKET", "S3_REGION"} {
		if !contains(errStr, field) {
			t.Errorf("error should mention %s, got: %s", field, errStr)
		}
	}
}

func TestValidate_FailsOnPartialConfig(t *testing.T) {
	t.Parallel()
	c := config.New()
	c.HTTPPort = "8080"
	c.PostgresDSN = "postgres://host/db"
	err := c.Validate()
	if err == nil {
		t.Fatal("Validate() with only HTTP + DB should still fail on S3 fields")
	}
}

func TestValidate_PassesOnFullConfig(t *testing.T) {
	t.Parallel()
	c := populatedConfig()
	if err := c.Validate(); err != nil {
		t.Errorf("Validate() on fully populated config should pass, got: %v", err)
	}
}

func TestValidate_ConverterOptional(t *testing.T) {
	t.Parallel()
	// ConverterEndpoint is optional — validation should pass without it.
	c := populatedConfig()
	c.ConverterEndpoint = ""
	if err := c.Validate(); err != nil {
		t.Errorf("Validate() should pass without ConverterEndpoint, got: %v", err)
	}
}

func TestFromEnv_PopulatesFields(t *testing.T) {
	// Not parallel: modifies environment.
	envs := map[string]string{
		"HTTP_PORT":            "9090",
		"POSTGRES_DSN":         "postgres://test:pass@db:5432/test",
		"S3_ENDPOINT":          "http://s3:9000",
		"S3_ACCESS_KEY_ID":     "ak",
		"S3_SECRET_ACCESS_KEY": "sk",
		"S3_BUCKET":            "bkt",
		"S3_REGION":            "eu-west-1",
		"S3_USE_PATH_STYLE":    "true",
		"CONVERTER_URL":        "http://converter:8081",
	}
	for k, v := range envs {
		os.Setenv(k, v)
		defer os.Unsetenv(k)
	}

	c := config.New().FromEnv()
	if c.HTTPPort != "9090" {
		t.Errorf("HTTPPort = %q, want '9090'", c.HTTPPort)
	}
	if c.PostgresDSN != "postgres://test:pass@db:5432/test" {
		t.Errorf("PostgresDSN not populated from env")
	}
	if c.S3Endpoint != "http://s3:9000" {
		t.Errorf("S3Endpoint = %q, want 'http://s3:9000'", c.S3Endpoint)
	}
	if !c.S3UsePathStyle {
		t.Error("S3UsePathStyle should be true")
	}
	if c.ConverterEndpoint != "http://converter:8081" {
		t.Errorf("ConverterEndpoint = %q, want 'http://converter:8081'", c.ConverterEndpoint)
	}
}

func TestFromEnv_ConverterEmpty(t *testing.T) {
	// Not parallel: modifies environment.
	c := config.New().FromEnv()
	if c.ConverterEndpoint != "" {
		t.Errorf("ConverterEndpoint should be empty by default, got %q", c.ConverterEndpoint)
	}
}

func TestFromEnv_ArchiveJobsEnabled(t *testing.T) {
	// Not parallel: modifies environment.
	os.Setenv("ARCHIVE_JOBS_ENABLED", "true")
	defer os.Unsetenv("ARCHIVE_JOBS_ENABLED")

	c := config.New().FromEnv()
	if !c.ArchiveJobsEnabled {
		t.Error("ArchiveJobsEnabled should be true")
	}
}

func TestFromEnv_ArchiveJobsDisabled(t *testing.T) {
	// Not parallel: modifies environment.
	os.Setenv("ARCHIVE_JOBS_ENABLED", "false")
	defer os.Unsetenv("ARCHIVE_JOBS_ENABLED")

	c := config.New().FromEnv()
	if c.ArchiveJobsEnabled {
		t.Error("ArchiveJobsEnabled should be false")
	}
}

func TestFromEnv_ArchiveJobsDefaultsFalse(t *testing.T) {
	// Ensure the default (unset) is false.
	c := config.New().FromEnv()
	if c.ArchiveJobsEnabled {
		t.Error("ArchiveJobsEnabled should default to false")
	}
}

func TestFromEnv_ThenValidate_Passes(t *testing.T) {
	// Not parallel: modifies environment.
	os.Setenv("HTTP_PORT", "8080")
	os.Setenv("POSTGRES_DSN", "postgres://h/d")
	os.Setenv("S3_ENDPOINT", "http://e")
	os.Setenv("S3_ACCESS_KEY_ID", "k")
	os.Setenv("S3_SECRET_ACCESS_KEY", "s")
	os.Setenv("S3_BUCKET", "b")
	os.Setenv("S3_REGION", "r")
	defer func() {
		for _, k := range []string{"HTTP_PORT", "POSTGRES_DSN", "S3_ENDPOINT", "S3_ACCESS_KEY_ID", "S3_SECRET_ACCESS_KEY", "S3_BUCKET", "S3_REGION"} {
			os.Unsetenv(k)
		}
	}()

	c := config.New().FromEnv()
	if err := c.Validate(); err != nil {
		t.Errorf("FromEnv + Validate should pass, got: %v", err)
	}
}

func populatedConfig() *config.Config {
	c := config.New()
	c.HTTPPort = "8080"
	c.PostgresDSN = "postgres://user:pass@host:5432/db"
	c.S3Endpoint = "http://blob-storage:8333"
	c.S3AccessKeyID = "key"
	c.S3SecretKey = "secret"
	c.S3Bucket = "bucket"
	c.S3Region = "us-east-1"
	return c
}

func contains(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
