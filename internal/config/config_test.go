package config

import (
	"testing"
	"time"
)

func TestParseBytes(t *testing.T) {
	cases := map[string]int64{
		"0":       0,
		"512":     512,
		"1KiB":    1024,
		"1kb":     1000,
		"20MB":    20 * 1000 * 1000,
		"1GiB":    1 << 30,
		"1.5GiB":  1610612736,
		"2G":      2 << 30,
		" 4 mib ": 4 << 20,
		"900b":    900,
	}
	for in, want := range cases {
		got, err := ParseBytes(in)
		if err != nil {
			t.Errorf("ParseBytes(%q) returned %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("ParseBytes(%q) = %d, want %d", in, got, want)
		}
	}

	for _, bad := range []string{"", "lots", "-5", "-1GiB", "5 apples"} {
		if got, err := ParseBytes(bad); err == nil {
			t.Errorf("ParseBytes(%q) = %d, want an error", bad, got)
		}
	}
}

func TestParseTTL(t *testing.T) {
	cases := map[string]time.Duration{
		"24h":   24 * time.Hour,
		"90m":   90 * time.Minute,
		"7d":    7 * 24 * time.Hour,
		"1.5d":  36 * time.Hour,
		"0":     0,
		"":      0,
		"never": 0,
		"off":   0,
	}
	for in, want := range cases {
		got, err := parseTTL(in)
		if err != nil {
			t.Errorf("parseTTL(%q) returned %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("parseTTL(%q) = %v, want %v", in, got, want)
		}
	}

	for _, bad := range []string{"soon", "-1h", "5x"} {
		if got, err := parseTTL(bad); err == nil {
			t.Errorf("parseTTL(%q) = %v, want an error", bad, got)
		}
	}
}

func TestLoadDefaultsAndFlags(t *testing.T) {
	cfg, err := Load(nil)
	if err != nil {
		t.Fatalf("Load(nil): %v", err)
	}
	if cfg.Addr != ":8080" || cfg.DataDir != "./data" || cfg.TTL != 24*time.Hour {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
	if cfg.MaxUpload != 1<<30 || cfg.Quota != 5<<30 || cfg.MaxItems != 200 {
		t.Errorf("unexpected limit defaults: %+v", cfg)
	}

	cfg, err = Load([]string{"-addr", ":9000", "-ttl", "7d", "-max-upload", "50MB",
		"-quota", "0", "-password", "pw", "-base-url", "https://example.test/"})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != ":9000" || cfg.TTL != 7*24*time.Hour || cfg.MaxUpload != 50*1000*1000 {
		t.Errorf("flags were not applied: %+v", cfg)
	}
	if cfg.Quota != 0 {
		t.Errorf("Quota = %d, want 0 (unlimited)", cfg.Quota)
	}
	if cfg.BaseURL != "https://example.test" {
		t.Errorf("BaseURL = %q, want the trailing slash stripped", cfg.BaseURL)
	}
}

func TestLoadReadsEnvironment(t *testing.T) {
	t.Setenv("LB_ADDR", "127.0.0.1:7777")
	t.Setenv("LB_PASSWORD", "from-env")
	t.Setenv("LB_TTL", "2h")
	t.Setenv("LB_TRUST_PROXY", "true")

	cfg, err := Load(nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != "127.0.0.1:7777" || cfg.Password != "from-env" ||
		cfg.TTL != 2*time.Hour || !cfg.TrustProxy {
		t.Errorf("environment was not honoured: %+v", cfg)
	}

	// An explicit flag still wins over the environment.
	cfg, err = Load([]string{"-addr", ":1234"})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != ":1234" {
		t.Errorf("Addr = %q, want the flag to override LB_ADDR", cfg.Addr)
	}
}

func TestLoadRejectsBadValues(t *testing.T) {
	for _, args := range [][]string{
		{"-max-upload", "huge"},
		{"-ttl", "yesterday"},
		{"-quota", "-1"},
		{"-max-items", "-3"},
	} {
		if _, err := Load(args); err == nil {
			t.Errorf("Load(%v) succeeded, want an error", args)
		}
	}
}

func TestFormatBytes(t *testing.T) {
	cases := map[int64]string{
		0:       "unlimited",
		512:     "512 B",
		1 << 20: "1.0 MiB",
		1 << 30: "1.0 GiB",
	}
	for in, want := range cases {
		if got := FormatBytes(in); got != want {
			t.Errorf("FormatBytes(%d) = %q, want %q", in, got, want)
		}
	}
}
