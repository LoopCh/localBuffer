// Package config parses localBuffer runtime configuration from flags and
// environment variables. Every flag has an LB_* environment equivalent so the
// same binary can be configured identically in a shell, a systemd unit or a
// container.
package config

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Addr       string        // listen address, e.g. ":8080"
	DataDir    string        // where the index and blobs live
	Password   string        // empty means no authentication
	MaxUpload  int64         // per-request upload limit in bytes
	TTL        time.Duration // 0 disables expiry
	MaxItems   int           // per-room item cap, 0 disables
	Quota      int64         // total blob bytes on disk, 0 disables
	BaseURL    string        // public URL used for QR codes and share links
	TrustProxy bool          // honour X-Forwarded-For / X-Forwarded-Proto
	WebDir     string        // serve the UI from disk instead of the embedded copy
}

// Load builds a Config from the given argument list.
func Load(args []string) (*Config, error) {
	fs := flag.NewFlagSet("localbuffer", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), usage)
		fs.PrintDefaults()
	}

	var (
		addr       = fs.String("addr", env("LB_ADDR", ":8080"), "listen address")
		dataDir    = fs.String("data", env("LB_DATA", "./data"), "data directory for the index and stored files")
		password   = fs.String("password", env("LB_PASSWORD", ""), "access password (empty = open access)")
		maxUpload  = fs.String("max-upload", env("LB_MAX_UPLOAD", "1GiB"), "max size of a single upload request")
		ttl        = fs.String("ttl", env("LB_TTL", "24h"), "how long items are kept (0 = forever)")
		maxItems   = fs.Int("max-items", envInt("LB_MAX_ITEMS", 200), "max items kept per room (0 = unlimited)")
		quota      = fs.String("quota", env("LB_QUOTA", "5GiB"), "total disk budget for stored files (0 = unlimited)")
		baseURL    = fs.String("base-url", env("LB_BASE_URL", ""), "public base URL, used for QR codes (auto-detected when empty)")
		trustProxy = fs.Bool("trust-proxy", envBool("LB_TRUST_PROXY", false), "trust X-Forwarded-* headers from a reverse proxy")
		webDir     = fs.String("web", env("LB_WEB", ""), "serve the UI from this directory instead of the embedded copy (development)")
	)

	if err := fs.Parse(args); err != nil {
		return nil, err
	}

	maxUploadBytes, err := ParseBytes(*maxUpload)
	if err != nil {
		return nil, fmt.Errorf("max-upload: %w", err)
	}
	quotaBytes, err := ParseBytes(*quota)
	if err != nil {
		return nil, fmt.Errorf("quota: %w", err)
	}
	ttlDur, err := parseTTL(*ttl)
	if err != nil {
		return nil, fmt.Errorf("ttl: %w", err)
	}
	if *maxItems < 0 {
		return nil, fmt.Errorf("max-items: must not be negative")
	}

	return &Config{
		Addr:       *addr,
		DataDir:    *dataDir,
		Password:   *password,
		MaxUpload:  maxUploadBytes,
		TTL:        ttlDur,
		MaxItems:   *maxItems,
		Quota:      quotaBytes,
		BaseURL:    strings.TrimRight(*baseURL, "/"),
		TrustProxy: *trustProxy,
		WebDir:     *webDir,
	}, nil
}

func parseTTL(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "0" || strings.EqualFold(s, "off") || strings.EqualFold(s, "never") {
		return 0, nil
	}
	// Accept a bare day suffix, which time.ParseDuration does not understand.
	if rest, ok := strings.CutSuffix(strings.ToLower(s), "d"); ok {
		days, err := strconv.ParseFloat(rest, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		return time.Duration(days * float64(24*time.Hour)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	if d < 0 {
		return 0, fmt.Errorf("duration must not be negative")
	}
	return d, nil
}

var byteUnits = []struct {
	suffix string
	factor int64
}{
	{"kib", 1 << 10}, {"mib", 1 << 20}, {"gib", 1 << 30}, {"tib", 1 << 40},
	{"kb", 1000}, {"mb", 1000 * 1000}, {"gb", 1000 * 1000 * 1000}, {"tb", 1000 * 1000 * 1000 * 1000},
	{"k", 1 << 10}, {"m", 1 << 20}, {"g", 1 << 30}, {"t", 1 << 40},
	{"b", 1},
}

// ParseBytes reads sizes like "512", "20MB", "1GiB". "0" means unlimited.
func ParseBytes(s string) (int64, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0, fmt.Errorf("empty size")
	}
	for _, u := range byteUnits {
		rest, ok := strings.CutSuffix(s, u.suffix)
		if !ok {
			continue
		}
		n, err := strconv.ParseFloat(strings.TrimSpace(rest), 64)
		if err != nil {
			return 0, fmt.Errorf("invalid size %q", s)
		}
		if n < 0 {
			return 0, fmt.Errorf("size must not be negative")
		}
		return int64(n * float64(u.factor)), nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	return n, nil
}

// FormatBytes renders a byte count the way the UI does, for log messages.
func FormatBytes(n int64) string {
	if n == 0 {
		return "unlimited"
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGT"[exp])
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func envBool(key string, def bool) bool {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return def
}

const usage = `localBuffer - a shared clipboard for your devices.

Usage: localbuffer [flags]

Every flag can also be set through an environment variable (LB_ADDR, LB_DATA,
LB_PASSWORD, LB_MAX_UPLOAD, LB_TTL, LB_MAX_ITEMS, LB_QUOTA, LB_BASE_URL,
LB_TRUST_PROXY, LB_WEB).

Flags:
`
