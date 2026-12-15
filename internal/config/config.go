package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config holds all runtime settings for DumbDrop, preserving full
// environment variable compatibility with the original Node.js service.
type Config struct {
	Port                int
	SiteTitle           string
	MaxFileSizeMB       int64
	MaxFileSizeBytes    int64
	PIN                 string
	AutoUpload          bool
	ShowFileList        bool
	AllowedExtensions   map[string]struct{}
	UploadDir           string
	BaseURL             string
	AppriseURL          string
	AppriseMessage      string
	AppriseSizeUnit     string
	MaxRetries          int
	TrustProxy          bool
	TrustedProxyCIDRs   []*net.IPNet
	CookieSecure        bool
	ChunkMaxBytes       int64
	AutoCleanupEnabled  bool
	AutoCleanupAfter    time.Duration
	AutoCleanupAfterRaw string
	AutoCleanupInterval time.Duration
}

// Load reads configuration from environment variables with safe defaults.
func Load() (*Config, error) {
	port := getEnvInt("PORT", 3000)
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid PORT: %d", port)
	}

	maxFileSizeMB := int64(getEnvInt("MAX_FILE_SIZE", 1024))
	if maxFileSizeMB < 1 {
		maxFileSizeMB = 1024
	}

	uploadDirRaw := getEnv("UPLOAD_DIR", "./uploads")
	uploadDir, err := filepath.Abs(uploadDirRaw)
	if err != nil {
		return nil, fmt.Errorf("resolve UPLOAD_DIR: %w", err)
	}

	baseURL := strings.TrimRight(getEnv("BASE_URL", fmt.Sprintf("http://localhost:%d", port)), "/")

	cookieSecure := strings.HasPrefix(strings.ToLower(baseURL), "https://")
	if v, ok := os.LookupEnv("COOKIE_SECURE"); ok && strings.TrimSpace(v) != "" {
		cookieSecure = strings.EqualFold(strings.TrimSpace(v), "true")
	}

	allowed := parseExtensions(os.Getenv("ALLOWED_EXTENSIONS"))
	trustedCIDRs := parseTrustedProxies(os.Getenv("TRUSTED_PROXY_IPS"))

	maxRetries := getEnvInt("MAX_RETRIES", 3)
	if maxRetries < 0 {
		maxRetries = 0
	}

	chunkMaxMB := int64(getEnvInt("MAX_CHUNK_SIZE_MB", 32))
	if chunkMaxMB < 1 {
		chunkMaxMB = 32
	}

	autoCleanupEnabled := strings.EqualFold(strings.TrimSpace(os.Getenv("AUTO_CLEANUP_ENABLED")), "true")
	autoCleanupRaw := getEnv("AUTO_CLEANUP_AFTER", "24h")
	var autoCleanupAfter time.Duration
	var autoCleanupInterval time.Duration
	if autoCleanupEnabled {
		d, err := ParseCleanupDuration(autoCleanupRaw)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("invalid AUTO_CLEANUP_AFTER %q: %w", autoCleanupRaw, err)
		}
		autoCleanupAfter = d
		if rawInt := strings.TrimSpace(os.Getenv("AUTO_CLEANUP_INTERVAL")); rawInt != "" {
			iv, err := ParseCleanupDuration(rawInt)
			if err != nil || iv <= 0 {
				return nil, fmt.Errorf("invalid AUTO_CLEANUP_INTERVAL %q: %w", rawInt, err)
			}
			autoCleanupInterval = iv
		} else {
			iv := autoCleanupAfter / 10
			if iv < 30*time.Second {
				iv = 30 * time.Second
			}
			if iv > 10*time.Minute {
				iv = 10 * time.Minute
			}
			autoCleanupInterval = iv
		}
	}

	return &Config{
		Port:                port,
		SiteTitle:           getEnv("DUMBDROP_TITLE", "DumbDrop"),
		MaxFileSizeMB:       maxFileSizeMB,
		MaxFileSizeBytes:    maxFileSizeMB * 1024 * 1024,
		PIN:                 strings.TrimSpace(os.Getenv("DUMBDROP_PIN")),
		AutoUpload:          strings.EqualFold(strings.TrimSpace(os.Getenv("AUTO_UPLOAD")), "true"),
		ShowFileList:        strings.EqualFold(strings.TrimSpace(os.Getenv("SHOW_FILE_LIST")), "true"),
		AllowedExtensions:   allowed,
		UploadDir:           uploadDir,
		BaseURL:             baseURL,
		AppriseURL:          strings.TrimSpace(os.Getenv("APPRISE_URL")),
		AppriseMessage:      getEnv("APPRISE_MESSAGE", "New file uploaded - {filename} ({size}), {storage}"),
		AppriseSizeUnit:     strings.ToUpper(strings.TrimSpace(os.Getenv("APPRISE_SIZE_UNIT"))),
		MaxRetries:          maxRetries,
		TrustProxy:          strings.EqualFold(strings.TrimSpace(os.Getenv("TRUST_PROXY")), "true"),
		TrustedProxyCIDRs:   trustedCIDRs,
		CookieSecure:        cookieSecure,
		ChunkMaxBytes:       chunkMaxMB * 1024 * 1024,
		AutoCleanupEnabled:  autoCleanupEnabled,
		AutoCleanupAfter:    autoCleanupAfter,
		AutoCleanupAfterRaw: autoCleanupRaw,
		AutoCleanupInterval: autoCleanupInterval,
	}, nil
}

// ParseCleanupDuration parses human-friendly durations such as "30m", "24h",
// "7d", "1d12h", or a plain number treated as hours (e.g. "24" -> 24h).
func ParseCleanupDuration(raw string) (time.Duration, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return 0, fmt.Errorf("empty duration")
	}
	// Plain numeric value defaults to hours
	if h, err := strconv.ParseFloat(s, 64); err == nil {
		if h <= 0 {
			return 0, fmt.Errorf("duration must be positive")
		}
		return time.Duration(h * float64(time.Hour)), nil
	}
	// Support optional leading days component like "7d" or "2d12h"
	var total time.Duration
	if idx := strings.IndexByte(s, 'd'); idx != -1 {
		daysPart := s[:idx]
		days, err := strconv.ParseFloat(daysPart, 64)
		if err != nil || days < 0 {
			return 0, fmt.Errorf("invalid day component %q", daysPart)
		}
		total += time.Duration(days * 24 * float64(time.Hour))
		s = s[idx+1:]
		if s == "" {
			if total <= 0 {
				return 0, fmt.Errorf("duration must be positive")
			}
			return total, nil
		}
	}
	rest, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	total += rest
	if total <= 0 {
		return 0, fmt.Errorf("duration must be positive")
	}
	return total, nil
}

// IsExtensionAllowed checks if a filename's extension is permitted.
func (c *Config) IsExtensionAllowed(filename string) bool {
	if len(c.AllowedExtensions) == 0 {
		return true
	}
	ext := strings.ToLower(filepath.Ext(filename))
	_, ok := c.AllowedExtensions[ext]
	return ok
}

func getEnv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func parseExtensions(raw string) map[string]struct{} {
	res := make(map[string]struct{})
	for _, part := range strings.Split(raw, ",") {
		ext := strings.ToLower(strings.TrimSpace(part))
		if ext == "" {
			continue
		}
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		res[ext] = struct{}{}
	}
	return res
}

func parseTrustedProxies(raw string) []*net.IPNet {
	var cidrs []*net.IPNet
	for _, item := range strings.Split(raw, ",") {
		s := strings.TrimSpace(item)
		if s == "" {
			continue
		}
		if !strings.Contains(s, "/") {
			if ip := net.ParseIP(s); ip != nil {
				if ip.To4() != nil {
					s += "/32"
				} else {
					s += "/128"
				}
			}
		}
		if _, ipNet, err := net.ParseCIDR(s); err == nil {
			cidrs = append(cidrs, ipNet)
		}
	}
	return cidrs
}
