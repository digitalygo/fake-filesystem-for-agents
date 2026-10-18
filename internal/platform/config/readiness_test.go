package config_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/config"
)

func TestReadinessTimeout_DefaultWhenAbsent(t *testing.T) {
	unsetEnv(t, "READINESS_TIMEOUT")
	setCompleteReadinessEnv(t)

	c := config.New().FromEnv()
	if c.ReadinessTimeout != config.DefaultReadinessTimeout {
		t.Errorf("ReadinessTimeout = %v, want %v", c.ReadinessTimeout, config.DefaultReadinessTimeout)
	}
	if got := c.EffectiveReadinessTimeout(); got != config.DefaultReadinessTimeout {
		t.Errorf("EffectiveReadinessTimeout() = %v, want %v", got, config.DefaultReadinessTimeout)
	}
	if err := c.Validate(); err != nil {
		t.Errorf("Validate() with default readiness timeout failed: %v", err)
	}
}

func TestReadinessTimeout_EmptyMeansDefault(t *testing.T) {
	setCompleteReadinessEnv(t)
	t.Setenv("READINESS_TIMEOUT", "")

	c := config.New().FromEnv()
	if c.ReadinessTimeout != config.DefaultReadinessTimeout {
		t.Errorf("empty READINESS_TIMEOUT = %v, want default %v", c.ReadinessTimeout, config.DefaultReadinessTimeout)
	}
	if err := c.Validate(); err != nil {
		t.Errorf("Validate() with empty READINESS_TIMEOUT failed: %v", err)
	}
}

func TestReadinessTimeout_CustomValues(t *testing.T) {
	for _, raw := range []string{"250ms", "15s", "2m30s", "1h", "1ns"} {
		t.Run(raw, func(t *testing.T) {
			setCompleteReadinessEnv(t)
			t.Setenv("READINESS_TIMEOUT", raw)

			c := config.New().FromEnv()
			want, err := time.ParseDuration(raw)
			if err != nil {
				t.Fatalf("test duration %q is invalid: %v", raw, err)
			}
			if c.ReadinessTimeout != want {
				t.Errorf("ReadinessTimeout = %v, want %v", c.ReadinessTimeout, want)
			}
			if got := c.EffectiveReadinessTimeout(); got != want {
				t.Errorf("EffectiveReadinessTimeout() = %v, want %v", got, want)
			}
			if err := c.Validate(); err != nil {
				t.Errorf("Validate() with %q failed: %v", raw, err)
			}
		})
	}
}

func TestReadinessTimeout_RejectsInvalidValuesWithoutEchoingInput(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{name: "malformed", raw: "fifteen-seconds"},
		{name: "missing unit", raw: "15"},
		{name: "zero", raw: "0"},
		{name: "zero duration", raw: "0s"},
		{name: "negative", raw: "-1s"},
		{name: "overflow", raw: strings.Repeat("9", 30) + "h"},
		{name: "whitespace", raw: " 15s"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setCompleteReadinessEnv(t)
			t.Setenv("READINESS_TIMEOUT", tt.raw)

			c := config.New().FromEnv()
			if c.ReadinessTimeout != 0 {
				t.Errorf("invalid READINESS_TIMEOUT should leave zero value, got %v", c.ReadinessTimeout)
			}
			if got := c.EffectiveReadinessTimeout(); got != config.DefaultReadinessTimeout {
				t.Errorf("EffectiveReadinessTimeout() = %v, want safe default %v", got, config.DefaultReadinessTimeout)
			}

			err := c.Validate()
			if err == nil {
				t.Fatal("Validate() should reject invalid READINESS_TIMEOUT")
			}
			msg := err.Error()
			if !strings.Contains(msg, "READINESS_TIMEOUT") {
				t.Errorf("validation error should mention READINESS_TIMEOUT: %s", msg)
			}
			if strings.Contains(msg, tt.raw) {
				t.Errorf("validation error echoes raw input %q: %s", tt.raw, msg)
			}
		})
	}
}

func TestReadinessTimeout_ManualZeroUsesDefault(t *testing.T) {
	c := populatedConfig()
	c.ReadinessTimeout = 0
	if err := c.Validate(); err != nil {
		t.Errorf("zero value should mean absent and validate, got: %v", err)
	}
	if got := c.EffectiveReadinessTimeout(); got != config.DefaultReadinessTimeout {
		t.Errorf("EffectiveReadinessTimeout() = %v, want default %v", got, config.DefaultReadinessTimeout)
	}
}

func TestReadinessTimeout_ManualNegativeRejected(t *testing.T) {
	c := populatedConfig()
	c.ReadinessTimeout = -time.Second
	err := c.Validate()
	if err == nil {
		t.Fatal("Validate() should reject a negative ReadinessTimeout")
	}
	if !strings.Contains(err.Error(), "READINESS_TIMEOUT") {
		t.Errorf("validation error should mention READINESS_TIMEOUT: %v", err)
	}
}

func TestReadinessTimeout_FromEnvReloadClearsValidationState(t *testing.T) {
	setCompleteReadinessEnv(t)

	t.Setenv("READINESS_TIMEOUT", "broken")
	c := config.New().FromEnv()
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "READINESS_TIMEOUT") {
		t.Fatalf("first load should fail on invalid timeout, got: %v", err)
	}

	t.Setenv("READINESS_TIMEOUT", "250ms")
	c.FromEnv()
	if c.ReadinessTimeout != 250*time.Millisecond {
		t.Errorf("reloaded ReadinessTimeout = %v, want 250ms", c.ReadinessTimeout)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("second load should clear the previous parse error, got: %v", err)
	}

	t.Setenv("READINESS_TIMEOUT", "")
	c.FromEnv()
	if c.ReadinessTimeout != config.DefaultReadinessTimeout {
		t.Errorf("empty reload = %v, want default %v", c.ReadinessTimeout, config.DefaultReadinessTimeout)
	}
	if err := c.Validate(); err != nil {
		t.Errorf("empty reload should validate, got: %v", err)
	}

	t.Setenv("READINESS_TIMEOUT", "0s")
	c.FromEnv()
	if err := c.Validate(); err == nil {
		t.Fatal("zero reload should fail validation")
	}

	t.Setenv("READINESS_TIMEOUT", "45s")
	c.FromEnv()
	if c.ReadinessTimeout != 45*time.Second {
		t.Errorf("final reload = %v, want 45s", c.ReadinessTimeout)
	}
	if err := c.Validate(); err != nil {
		t.Errorf("final load should clear the previous parse error, got: %v", err)
	}
}

func setCompleteReadinessEnv(t *testing.T) {
	t.Helper()
	for key, value := range map[string]string{
		"HTTP_PORT":            "8080",
		"POSTGRES_DSN":         "postgres://user:pass@host:5432/db",
		"S3_ENDPOINT":          "http://blob-storage:8333",
		"S3_ACCESS_KEY_ID":     "key",
		"S3_SECRET_ACCESS_KEY": "secret",
		"S3_BUCKET":            "bucket",
		"S3_KEY_PREFIX":        "vfs/alpha",
		"S3_REGION":            "us-east-1",
	} {
		t.Setenv(key, value)
	}
}

func unsetEnv(t *testing.T, key string) {
	t.Helper()
	previous, ok := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("unset %s: %v", key, err)
	}
	t.Cleanup(func() {
		if ok {
			_ = os.Setenv(key, previous)
			return
		}
		_ = os.Unsetenv(key)
	})
}
