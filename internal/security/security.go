package security

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	CookieName     = "DUMBDROP_PIN"
	MaxPINAttempts = 5
	LockoutPeriod  = 15 * time.Minute
)

type attemptRecord struct {
	failures    int
	lockedUntil time.Time
	lastSeen    time.Time
}

// PINManager manages optional PIN authentication with constant-time comparison,
// HMAC-derived session cookies (never storing raw PIN in cookies), and per-IP
// brute-force lockout.
type PINManager struct {
	pin         string
	pinHash     [32]byte
	cookieToken string
	mu          sync.Mutex
	attempts    map[string]*attemptRecord
}

// NewPINManager initializes a PINManager. If pin is empty, auth is disabled.
func NewPINManager(pin string) *PINManager {
	pm := &PINManager{
		pin:      pin,
		attempts: make(map[string]*attemptRecord),
	}
	if pin != "" {
		pm.pinHash = sha256.Sum256([]byte(pin))
		mac := hmac.New(sha256.New, []byte(pin))
		mac.Write([]byte("dumbdrop-session-v2"))
		pm.cookieToken = hex.EncodeToString(mac.Sum(nil))
	}
	return pm
}

func (p *PINManager) Required() bool {
	return p.pin != ""
}

func (p *PINManager) Length() int {
	return len([]rune(p.pin))
}

func (p *PINManager) CookieToken() string {
	return p.cookieToken
}

// Verify checks a submitted PIN for clientIP with brute-force lockout protection.
func (p *PINManager) Verify(clientIP, submitted string) (ok bool, locked bool, retryAfter time.Duration) {
	if !p.Required() {
		return true, false, 0
	}

	now := time.Now()
	p.mu.Lock()
	rec := p.attempts[clientIP]
	if rec != nil && now.Before(rec.lockedUntil) {
		rem := time.Until(rec.lockedUntil)
		p.mu.Unlock()
		return false, true, rem
	}
	p.mu.Unlock()

	subHash := sha256.Sum256([]byte(submitted))
	matched := subtle.ConstantTimeCompare(p.pinHash[:], subHash[:]) == 1

	p.mu.Lock()
	defer p.mu.Unlock()
	if matched {
		delete(p.attempts, clientIP)
		return true, false, 0
	}
	if rec == nil {
		rec = &attemptRecord{}
		p.attempts[clientIP] = rec
	}
	rec.failures++
	rec.lastSeen = now
	if rec.failures >= MaxPINAttempts {
		rec.lockedUntil = now.Add(LockoutPeriod)
		rec.failures = 0
		return false, true, LockoutPeriod
	}
	return false, false, 0
}

// IsAuthenticated validates the request cookie against the expected HMAC token.
func (p *PINManager) IsAuthenticated(r *http.Request) bool {
	if !p.Required() {
		return true
	}
	c, err := r.Cookie(CookieName)
	if err != nil || c.Value == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(c.Value), []byte(p.cookieToken)) == 1
}

// Cleanup removes expired attempt records to bound memory usage.
func (p *PINManager) Cleanup() {
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	for ip, rec := range p.attempts {
		if now.After(rec.lockedUntil) && now.Sub(rec.lastSeen) > LockoutPeriod*2 {
			delete(p.attempts, ip)
		}
	}
}

type bucket struct {
	tokens   float64
	lastTick time.Time
}

// RateLimiter is a lightweight per-IP token-bucket rate limiter.
type RateLimiter struct {
	ratePerSec float64
	burst      float64
	mu         sync.Mutex
	buckets    map[string]*bucket
}

// NewRateLimiter creates a limiter allowing `limit` requests per `window`.
func NewRateLimiter(limit int, window time.Duration) *RateLimiter {
	return &RateLimiter{
		ratePerSec: float64(limit) / window.Seconds(),
		burst:      float64(limit),
		buckets:    make(map[string]*bucket),
	}
}

// Allow consumes one token for key and reports whether the request is permitted.
func (rl *RateLimiter) Allow(key string) bool {
	now := time.Now()
	rl.mu.Lock()
	defer rl.mu.Unlock()

	b, ok := rl.buckets[key]
	if !ok {
		rl.buckets[key] = &bucket{tokens: rl.burst - 1, lastTick: now}
		return true
	}
	elapsed := now.Sub(b.lastTick).Seconds()
	b.lastTick = now
	b.tokens += elapsed * rl.ratePerSec
	if b.tokens > rl.burst {
		b.tokens = rl.burst
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// Cleanup evicts idle IP buckets.
func (rl *RateLimiter) Cleanup(maxIdle time.Duration) {
	now := time.Now()
	rl.mu.Lock()
	defer rl.mu.Unlock()
	for k, b := range rl.buckets {
		if now.Sub(b.lastTick) > maxIdle {
			delete(rl.buckets, k)
		}
	}
}

// ClientIP extracts the client IP address, honoring X-Forwarded-For / X-Real-IP
// only when trustProxy is enabled and the direct peer is trusted.
func ClientIP(r *http.Request, trustProxy bool, trustedCIDRs []*net.IPNet) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if !trustProxy {
		return host
	}
	if len(trustedCIDRs) > 0 {
		peerIP := net.ParseIP(host)
		if peerIP == nil {
			return host
		}
		trusted := false
		for _, cidr := range trustedCIDRs {
			if cidr.Contains(peerIP) {
				trusted = true
				break
			}
		}
		if !trusted {
			return host
		}
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		first := strings.TrimSpace(strings.Split(xff, ",")[0])
		if net.ParseIP(first) != nil {
			return first
		}
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		if net.ParseIP(xri) != nil {
			return xri
		}
	}
	return host
}
