package platform

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	DefaultAdminPassword    = "0000"
	PBKDF2Iterations        = 200_000
	PBKDF2KeyLen            = 32
	MaxAuthFailures         = 5
	LockoutDuration         = 300 * time.Second
	DefaultAuthFailureDelay = 1 * time.Second
	AdminSessionTTL         = 1800 * time.Second
)

type adminAuthRecord struct {
	KDF        string `json:"kdf"`
	Iterations int    `json:"iterations"`
	Salt       string `json:"salt"`
	Hash       string `json:"hash"`
}

type rateLimitEntry struct {
	count       int
	lockedUntil time.Time
}

// AuthOptions configures an AuthManager instance.
type AuthOptions struct {
	ConfigDir           string
	FailureDelay        time.Duration
	DisableFailureDelay bool
	Now                 func() time.Time
	Logger              *slog.Logger
}

// AuthManager manages dashboard admin PBKDF2 password verification, sessions, and IP rate limiting.
type AuthManager struct {
	authFile     string
	cache        *JSONCache[adminAuthRecord]
	failureDelay time.Duration
	now          func() time.Time
	logger       *slog.Logger

	mu         sync.Mutex
	rateLimits map[string]*rateLimitEntry
	sessions   map[string]time.Time
}

// NewAuthManager creates an AuthManager using default production timings and monotonic clock.
func NewAuthManager(configDir string) *AuthManager {
	return NewAuthManagerWithOptions(AuthOptions{ConfigDir: configDir})
}

// NewAuthManagerWithOptions creates an AuthManager with custom options (primarily for testing).
func NewAuthManagerWithOptions(opts AuthOptions) *AuthManager {
	delay := opts.FailureDelay
	if opts.DisableFailureDelay {
		delay = 0
	} else if delay <= 0 {
		delay = DefaultAuthFailureDelay
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	authFile := filepath.Join(opts.ConfigDir, "admin_auth.json")
	return &AuthManager{
		authFile:     authFile,
		cache:        NewJSONCache[adminAuthRecord](authFile),
		failureDelay: delay,
		now:          nowFn,
		logger:       logger,
		rateLimits:   make(map[string]*rateLimitEntry),
		sessions:     make(map[string]time.Time),
	}
}

// AuthFilePath returns the path to admin_auth.json.
func (a *AuthManager) AuthFilePath() string {
	return a.authFile
}

// ClientIP extracts the remote IP address from r without port, matching FastAPI request.client.host.
func ClientIP(r *http.Request) string {
	if r == nil || strings.TrimSpace(r.RemoteAddr) == "" {
		return "unknown"
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func (a *AuthManager) loadRecord() (adminAuthRecord, bool) {
	rec, exists, err := a.cache.Load()
	if err != nil {
		a.logger.Warn("failed to load admin_auth.json", "path", a.authFile, "error", err)
		return adminAuthRecord{}, false
	}
	if !exists || rec.Salt == "" || rec.Hash == "" {
		return adminAuthRecord{}, false
	}
	return rec, true
}

// IsDefaultPassword reports whether the admin password is still the unconfigured default ("0000").
func (a *AuthManager) IsDefaultPassword() bool {
	_, configured := a.loadRecord()
	return !configured
}

// HashPassword derives a PBKDF2-HMAC-SHA256 hex digest compatible with Python's hashlib.pbkdf2_hmac.
func HashPassword(password string, salt []byte, iterations int) (string, error) {
	if iterations <= 0 {
		iterations = PBKDF2Iterations
	}
	dk, err := pbkdf2.Key(sha256.New, password, salt, iterations, PBKDF2KeyLen)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(dk), nil
}

// VerifyPassword verifies password against admin_auth.json or the default "0000" password.
func (a *AuthManager) VerifyPassword(password string) bool {
	if password == "" {
		return false
	}
	rec, configured := a.loadRecord()
	if !configured {
		return subtle.ConstantTimeCompare([]byte(password), []byte(DefaultAdminPassword)) == 1
	}

	salt, err := hex.DecodeString(rec.Salt)
	if err != nil {
		a.logger.Warn("invalid salt in admin_auth.json", "error", err)
		return false
	}
	expectedBytes, err := hex.DecodeString(rec.Hash)
	if err != nil {
		a.logger.Warn("invalid hash in admin_auth.json", "error", err)
		return false
	}
	iters := rec.Iterations
	if iters <= 0 {
		iters = PBKDF2Iterations
	}
	actualBytes, err := pbkdf2.Key(sha256.New, password, salt, iters, len(expectedBytes))
	if err != nil {
		a.logger.Warn("pbkdf2 verification failed", "error", err)
		return false
	}
	return subtle.ConstantTimeCompare(actualBytes, expectedBytes) == 1
}

// SetPassword validates length (4..128), hashes with a fresh 16-byte salt, and saves admin_auth.json atomically (0600).
func (a *AuthManager) SetPassword(newPassword string) error {
	length := utf8.RuneCountInString(newPassword)
	if length < 4 || length > 128 {
		return ErrBadRequest("관리자 암호는 4~128자 사이여야 합니다.")
	}

	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	hashHex, err := HashPassword(newPassword, salt, PBKDF2Iterations)
	if err != nil {
		return err
	}

	payload := adminAuthRecord{
		KDF:        "pbkdf2_hmac_sha256",
		Iterations: PBKDF2Iterations,
		Salt:       hex.EncodeToString(salt),
		Hash:       hashHex,
	}
	if err := WriteJSONAtomic(a.authFile, payload, 0o600); err != nil {
		return err
	}
	a.cache.Invalidate()
	return nil
}

// CheckRateLimit returns a 429 AppError if clientIP is locked out for scope.
func (a *AuthManager) CheckRateLimit(scope, clientIP string) *AppError {
	key := scope + "|" + clientIP
	now := a.now()

	a.mu.Lock()
	defer a.mu.Unlock()

	entry, ok := a.rateLimits[key]
	if !ok {
		return nil
	}
	if entry.lockedUntil.After(now) {
		remaining := int(entry.lockedUntil.Sub(now).Seconds()) + 1
		return ErrTooManyRequests(fmt.Sprintf("인증 시도가 너무 많습니다. %d초 후 다시 시도하세요.", remaining))
	}
	if !entry.lockedUntil.IsZero() && !entry.lockedUntil.After(now) {
		delete(a.rateLimits, key)
	}
	return nil
}

// RecordAuthFailure increments the failure count, applies lockout on the 5th consecutive failure, and waits FailureDelay.
func (a *AuthManager) RecordAuthFailure(ctx context.Context, scope, clientIP string) {
	key := scope + "|" + clientIP
	now := a.now()

	a.mu.Lock()
	entry, ok := a.rateLimits[key]
	if !ok {
		entry = &rateLimitEntry{}
		a.rateLimits[key] = entry
	}
	entry.count++
	if entry.count >= MaxAuthFailures {
		entry.lockedUntil = now.Add(LockoutDuration)
		a.logger.Warn("auth lockout triggered", "scope", scope, "ip", clientIP)
	} else {
		a.logger.Warn("auth failure", "scope", scope, "ip", clientIP, "count", entry.count)
	}
	delay := a.failureDelay
	a.mu.Unlock()

	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
	}
}

// ClearAuthFailures clears accumulated authentication failure counters for (scope, clientIP).
func (a *AuthManager) ClearAuthFailures(scope, clientIP string) {
	key := scope + "|" + clientIP
	a.mu.Lock()
	delete(a.rateLimits, key)
	a.mu.Unlock()
}

// CreateSession generates a cryptographically random URL-safe admin session token.
func (a *AuthManager) CreateSession() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(buf)
	now := a.now()

	a.mu.Lock()
	a.purgeExpiredSessionsLocked(now)
	a.sessions[token] = now
	a.mu.Unlock()

	return token, nil
}

// ValidateToken validates an X-Admin-Token and extends its sliding expiration TTL.
func (a *AuthManager) ValidateToken(token string) bool {
	if token == "" {
		return false
	}
	now := a.now()

	a.mu.Lock()
	defer a.mu.Unlock()

	a.purgeExpiredSessionsLocked(now)
	ts, exists := a.sessions[token]
	if !exists {
		return false
	}
	if now.Sub(ts) > AdminSessionTTL {
		delete(a.sessions, token)
		return false
	}
	a.sessions[token] = now
	return true
}

// RevokeToken invalidates a single session token.
func (a *AuthManager) RevokeToken(token string) {
	if token == "" {
		return
	}
	a.mu.Lock()
	delete(a.sessions, token)
	a.mu.Unlock()
}

// RevokeAllSessions invalidates all active admin sessions.
func (a *AuthManager) RevokeAllSessions() {
	a.mu.Lock()
	clear(a.sessions)
	a.mu.Unlock()
}

func (a *AuthManager) purgeExpiredSessionsLocked(now time.Time) {
	for tok, ts := range a.sessions {
		if now.Sub(ts) > AdminSessionTTL {
			delete(a.sessions, tok)
		}
	}
}
