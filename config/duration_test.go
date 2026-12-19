package config

import (
	"encoding/json"
	"testing"
	"time"
)

// A bare number in the Redis timeouts is seconds, which is what the README
// describes. Before this change encoding/json read it as nanoseconds.
func TestRedisDurationsReadBareNumbersAsSeconds(t *testing.T) {
	raw := `{"redis":{"addrs":["127.0.0.1:6379"],"publish_vin_topics":true,
		"publish_timeout":5,
		"pool":{"conn_max_lifetime":300,"read_timeout":2,"write_timeout":250,
			"pool_timeout":1,"conn_max_idle_time":60}}}`

	var cfg Config
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	checks := []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"publish_timeout", cfg.Redis.PublishTimeout.Duration(), 5 * time.Second},
		{"conn_max_lifetime", cfg.Redis.Pool.ConnMaxLifetime.Duration(), 300 * time.Second},
		{"read_timeout", cfg.Redis.Pool.ReadTimeout.Duration(), 2 * time.Second},
		{"write_timeout", cfg.Redis.Pool.WriteTimeout.Duration(), 250 * time.Second},
		{"pool_timeout", cfg.Redis.Pool.PoolTimeout.Duration(), 1 * time.Second},
		{"conn_max_idle_time", cfg.Redis.Pool.ConnMaxIdleTime.Duration(), 60 * time.Second},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
}

// The specific regression: 5 used to become 5ns, and every publish then failed
// with a deadline error.
func TestRedisPublishTimeoutIsNotNanoseconds(t *testing.T) {
	var cfg Config
	if err := json.Unmarshal([]byte(`{"redis":{"publish_timeout":5}}`), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if cfg.Redis.PublishTimeout.Duration() == 5*time.Nanosecond {
		t.Fatal("publish_timeout 5 still reads as 5ns")
	}
	if cfg.Redis.PublishTimeout.Duration() != 5*time.Second {
		t.Fatalf("publish_timeout = %v, want 5s", cfg.Redis.PublishTimeout.Duration())
	}
}

// A string is read as a Go duration, so existing configs that already spell out
// a unit keep working.
func TestRedisDurationsAcceptDurationStrings(t *testing.T) {
	raw := `{"redis":{"publish_timeout":"1500ms","pool":{"conn_max_lifetime":"1h"}}}`
	var cfg Config
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if cfg.Redis.PublishTimeout.Duration() != 1500*time.Millisecond {
		t.Errorf("publish_timeout = %v, want 1.5s", cfg.Redis.PublishTimeout.Duration())
	}
	if cfg.Redis.Pool.ConnMaxLifetime.Duration() != time.Hour {
		t.Errorf("conn_max_lifetime = %v, want 1h", cfg.Redis.Pool.ConnMaxLifetime.Duration())
	}
}

func TestRedisDurationsRejectGarbage(t *testing.T) {
	var cfg Config
	if err := json.Unmarshal([]byte(`{"redis":{"publish_timeout":"soon"}}`), &cfg); err == nil {
		t.Fatal("expected an error for a duration string without a unit")
	}
}
