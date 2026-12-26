package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AliRizaAynaci/gorl/v2/core"
)

func TestLoadResourceConfig_JSON(t *testing.T) {
	path := writeTempConfig(t, "resource-config.json", `{
  "strategy": "sliding_window",
  "redis_url": "redis://localhost:6379/0",
  "fail_open": true,
  "default": {
    "limit": 100,
    "window": "1m"
  },
  "resources": {
    "login": {
      "limit": 5,
      "window": "1m"
    },
    "search": {
      "limit": 50,
      "window": "1s"
    }
  }
}`)

	cfg, err := LoadResourceConfig(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if cfg.Strategy != core.SlidingWindow {
		t.Fatalf("expected sliding_window, got %q", cfg.Strategy)
	}
	if cfg.RedisURL != "redis://localhost:6379/0" {
		t.Fatalf("unexpected redis url: %q", cfg.RedisURL)
	}
	if !cfg.FailOpen {
		t.Fatal("expected fail_open=true")
	}
	if cfg.DefaultPolicy.Limit != 100 || cfg.DefaultPolicy.Window != time.Minute {
		t.Fatalf("unexpected default policy: %+v", cfg.DefaultPolicy)
	}
	if cfg.Resources["login"].Limit != 5 {
		t.Fatalf("unexpected login limit: %+v", cfg.Resources["login"])
	}
	if cfg.Resources["search"].Window != time.Second {
		t.Fatalf("unexpected search window: %+v", cfg.Resources["search"])
	}
}

func TestLoadResourceConfig_YAML(t *testing.T) {
	path := writeTempConfig(t, "resource-config.yaml", `
gorl:
  strategy: token_bucket
  local_fallback: true
  local_deny_cache: true
  default:
    limit: 20
    window: 30s
  resources:
    outbound-api:
      limit: 10
      window: 1s
`)

	cfg, err := LoadResourceConfig(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg.LocalFallback || !cfg.LocalDenyCache {
		t.Fatal("expected local_fallback=true and local_deny_cache=true")
	}

	if cfg.Strategy != core.TokenBucket {
		t.Fatalf("expected token_bucket, got %q", cfg.Strategy)
	}
	if cfg.DefaultPolicy.Window != 30*time.Second {
		t.Fatalf("unexpected default window: %v", cfg.DefaultPolicy.Window)
	}
	if cfg.Resources["outbound-api"].Limit != 10 {
		t.Fatalf("unexpected named resource policy: %+v", cfg.Resources["outbound-api"])
	}
}

func TestLoadResourceConfig_JSONEnvelope(t *testing.T) {
	path := writeTempConfig(t, "resource-config.json", `{
  "gorl": {
    "strategy": "fixed_window",
    "default": {
      "limit": 10,
      "window": "1m"
    },
    "resources": {
      "login": {
        "limit": 2,
        "window": "10s"
      }
    }
  }
}`)

	cfg, err := LoadResourceConfig(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if cfg.Strategy != core.FixedWindow {
		t.Fatalf("expected fixed_window, got %q", cfg.Strategy)
	}
	if cfg.DefaultPolicy.Limit != 10 {
		t.Fatalf("unexpected default policy: %+v", cfg.DefaultPolicy)
	}
	if cfg.Resources["login"].Window != 10*time.Second {
		t.Fatalf("unexpected login policy: %+v", cfg.Resources["login"])
	}
}

func TestLoadResourceConfig_InvalidDuration(t *testing.T) {
	path := writeTempConfig(t, "resource-config.yaml", `
strategy: fixed_window
default:
  limit: 10
  window: nope
`)

	if _, err := LoadResourceConfig(path); err == nil {
		t.Fatal("expected invalid duration error")
	}
}

func TestLoadResourceConfig_UnsupportedExtension(t *testing.T) {
	path := writeTempConfig(t, "resource-config.txt", "hello")

	if _, err := LoadResourceConfig(path); err == nil {
		t.Fatal("expected unsupported format error")
	}
}

func TestLoadResourceConfig_MissingDefaultPolicy(t *testing.T) {
	path := writeTempConfig(t, "resource-config.json", `{
  "strategy": "fixed_window",
  "resources": {
    "login": {
      "limit": 5,
      "window": "1s"
    }
  }
}`)

	if _, err := LoadResourceConfig(path); err == nil {
		t.Fatal("expected missing default policy error")
	}
}

func writeTempConfig(t *testing.T, name, content string) string {
	t.Helper()

	dir := t.TempDir()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	return path
}

func TestLoadResourceConfig_Errors(t *testing.T) {
	cases := []struct {
		name, file, content, want string
	}{
		{"malformed json", "c.json", `{"strategy":`, "parse json config"},
		{"malformed json envelope", "c.json", `{"gorl": []}`, "parse json config envelope"},
		{"malformed yaml", "c.yaml", "strategy: [", "parse yaml config"},
		{"malformed yaml envelope", "c.yml", "gorl: 5\n", "parse yaml config envelope"},
		{"bad resource window", "c.yaml",
			"strategy: fixed_window\ndefault: {limit: 1, window: 1s}\nresources:\n  login: {limit: 1, window: soon}\n",
			`resource "login" window`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadResourceConfig(writeTempConfig(t, tc.file, tc.content))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestLoadResourceConfig_MissingFile(t *testing.T) {
	_, err := LoadResourceConfig(filepath.Join(t.TempDir(), "absent.json"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want os.ErrNotExist", err)
	}
}
