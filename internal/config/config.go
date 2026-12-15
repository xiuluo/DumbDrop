package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Config holds all runtime settings for DumbDrop, preserving full
// environment variable compatibility with the original Node.js service.
type Config struct {
	Port              int
	SiteTitle         string
	MaxFileSizeMB     int64
	MaxFileSizeBytes  int64
	PIN               string
	AutoUpload        bool
	ShowFileList      bool
	AllowedExtensions map[string]struct{}
	UploadDir         string
	BaseURL           string
	AppriseURL        string
	AppriseMessage    string
	AppriseSizeUnit   string
	MaxRetries        int
	TrustProxy        bool
	TrustedProxyCIDRs []*net.IPNet
	CookieSecure      bool
	ChunkMaxBytes     int64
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

	return &Config{
		Port:              port,
		SiteTitle:         getEnv("DUMBDROP_TITLE", "DumbDrop"),
		MaxFileSizeMB:     maxFileSizeMB,
		MaxFileSizeBytes:  maxFileSizeMB * 1024 * 1024,
		PIN:               strings.TrimSpace(os.Getenv("DUMBDROP_PIN")),
		AutoUpload:        strings.EqualFold(strings.TrimSpace(os.Getenv("AUTO_UPLOAD")), "true"),
		ShowFileList:      strings.EqualFold(strings.TrimSpace(os.Getenv("SHOW_FILE_LIST")), "true"),
		AllowedExtensions: allowed,
		UploadDir:         uploadDir,
		BaseURL:           baseURL,
		AppriseURL:        strings.TrimSpace(os.Getenv("APPRISE_URL")),
		AppriseMessage:    getEnv("APPRISE_MESSAGE", "New file uploaded - {filename} ({size}), {storage}"),
		AppriseSizeUnit:   strings.ToUpper(strings.TrimSpace(os.Getenv("APPRISE_SIZE_UNIT"))),
		MaxRetries:        maxRetries,
		TrustProxy:        strings.EqualFold(strings.TrimSpace(os.Getenv("TRUST_PROXY")), "true"),
		TrustedProxyCIDRs: trustedCIDRs,
		CookieSecure:      cookieSecure,
		ChunkMaxBytes:     chunkMaxMB * 1024 * 1024,
	}, nil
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
