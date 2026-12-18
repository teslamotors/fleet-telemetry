package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/beefsack/go-rate"
)

func loadConfigFromJSON(t *testing.T, contents string) *Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("writing config: %s", err)
	}
	config, err := loadApplicationConfig(path)
	if err != nil {
		t.Fatalf("loading config: %s", err)
	}
	return config
}

// server/streaming/socket.go builds its rate limiter from
// RateLimit.MessageIntervalTimeSecond. If that field is never derived from the
// documented message_interval_time key, the limiter is created with a zero interval
// and accepts every message, so "enabled": true has no effect.
func TestRateLimitIntervalDerivedFromConfig(t *testing.T) {
	config := loadConfigFromJSON(t, `{
		"rate_limit": {"enabled": true, "message_interval_time": 30, "message_limit": 1000}
	}`)
	if config.RateLimit == nil {
		t.Fatal("expected rate_limit to be configured")
	}
	want := 30 * time.Second
	if got := config.RateLimit.MessageIntervalTimeSecond; got != want {
		t.Fatalf("message_interval_time: 30 must produce a %s window, got %s", want, got)
	}

	// A limiter built the way the telemetry server builds it must reject a message
	// once the configured limit is used up inside the configured window.
	limiter := rate.New(config.RateLimit.MessageLimit, config.RateLimit.MessageIntervalTimeSecond)
	for i := 0; i < config.RateLimit.MessageLimit; i++ {
		if ok, _ := limiter.Try(); !ok {
			t.Fatalf("message %d rejected before reaching message_limit %d", i+1, config.RateLimit.MessageLimit)
		}
	}
	if ok, _ := limiter.Try(); ok {
		t.Fatalf("message %d accepted although message_limit %d was already reached inside the %s window: rate limiting is inert",
			config.RateLimit.MessageLimit+1, config.RateLimit.MessageLimit, config.RateLimit.MessageIntervalTimeSecond)
	}
}

func TestRateLimitIntervalDefaultsWhenOmitted(t *testing.T) {
	config := loadConfigFromJSON(t, `{"rate_limit": {"enabled": true, "message_limit": 10}}`)
	if config.RateLimit == nil {
		t.Fatal("expected rate_limit to be configured")
	}
	if got := config.RateLimit.MessageIntervalTimeSecond; got != defaultRateLimitInterval {
		t.Fatalf("enabled rate limiting without message_interval_time must use the %s default, got %s", defaultRateLimitInterval, got)
	}
}
