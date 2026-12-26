package platform

import (
	"bytes"
	"context"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"
)

func TestHashPasswordPythonCompatibilityVector(t *testing.T) {
	salt, err := hex.DecodeString("00112233445566778899aabbccddeeff")
	if err != nil {
		t.Fatal(err)
	}
	got, err := HashPassword("MySecret123!", salt, PBKDF2Iterations)
	if err != nil {
		t.Fatal(err)
	}
	const want = "efa4c426dbe21988be4a50fa29d77200858d9a5c70489bb3c850ddb6ee9fb4fe"
	if got != want {
		t.Fatalf("PBKDF2 mismatch with Python hashlib:\n got: %s\nwant: %s", got, want)
	}
}

func TestAuthManagerPasswordAndSessions(t *testing.T) {
	dir := t.TempDir()
	now := time.Unix(1_700_000_000, 0)
	am := NewAuthManagerWithOptions(AuthOptions{
		ConfigDir:           dir,
		DisableFailureDelay: true,
		Now:                 func() time.Time { return now },
	})

	if !am.IsDefaultPassword() {
		t.Fatal("expected default password before admin_auth.json exists")
	}
	if !am.VerifyPassword("0000") || am.VerifyPassword("wrong") || am.VerifyPassword("") {
		t.Fatal("unexpected default password verification result")
	}

	if err := am.SetPassword("abc"); err == nil {
		t.Fatal("expected short password error")
	}
	if err := am.SetPassword("newpass123"); err != nil {
		t.Fatalf("SetPassword failed: %v", err)
	}
	if am.IsDefaultPassword() {
		t.Fatal("expected IsDefaultPassword false after SetPassword")
	}
	if _, err := os.Stat(am.AuthFilePath()); err != nil {
		t.Fatalf("expected admin_auth.json to exist: %v", err)
	}
	if am.VerifyPassword("0000") || !am.VerifyPassword("newpass123") {
		t.Fatal("password verification failed after SetPassword")
	}

	tok, err := am.CreateSession()
	if err != nil || tok == "" {
		t.Fatalf("CreateSession failed: %v", err)
	}
	if !am.ValidateToken(tok) {
		t.Fatal("expected newly created token to be valid")
	}

	// Sliding expiration: advance 20 minutes (<30m), validate refreshes TTL
	now = now.Add(20 * time.Minute)
	if !am.ValidateToken(tok) {
		t.Fatal("expected token to remain valid within 30m")
	}
	now = now.Add(20 * time.Minute)
	if !am.ValidateToken(tok) {
		t.Fatal("expected sliding expiration to keep token valid")
	}
	now = now.Add(31 * time.Minute)
	if am.ValidateToken(tok) {
		t.Fatal("expected expired token to be rejected")
	}

	tok2, err := am.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	am.RevokeToken(tok2)
	if am.ValidateToken(tok2) {
		t.Fatal("expected revoked token to be invalid")
	}

	tok3, _ := am.CreateSession()
	am.RevokeAllSessions()
	if am.ValidateToken(tok3) {
		t.Fatal("expected all sessions revoked")
	}
}

func TestAuthManagerRateLimitAndLockoutExpiry(t *testing.T) {
	dir := t.TempDir()
	now := time.Unix(1_700_000_000, 0)
	var mu sync.Mutex
	am := NewAuthManagerWithOptions(AuthOptions{
		ConfigDir:           dir,
		DisableFailureDelay: true,
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
	})

	ctx := context.Background()
	for i := 0; i < MaxAuthFailures; i++ {
		if err := am.CheckRateLimit("admin", "192.0.2.50"); err != nil {
			t.Fatalf("unexpected lockout on attempt %d: %v", i, err)
		}
		am.RecordAuthFailure(ctx, "admin", "192.0.2.50")
	}

	if err := am.CheckRateLimit("admin", "192.0.2.50"); err == nil || err.Status != http.StatusTooManyRequests {
		t.Fatalf("expected HTTP 429 lockout, got %v", err)
	}
	// Different IP is unaffected
	if err := am.CheckRateLimit("admin", "192.0.2.51"); err != nil {
		t.Fatalf("expected separate IP to remain unlocked, got %v", err)
	}

	mu.Lock()
	now = now.Add(LockoutDuration + time.Second)
	mu.Unlock()

	if err := am.CheckRateLimit("admin", "192.0.2.50"); err != nil {
		t.Fatalf("expected lockout to expire after 300s, got %v", err)
	}
}

func TestAuthManagerConcurrentRace(t *testing.T) {
	dir := t.TempDir()
	am := NewAuthManagerWithOptions(AuthOptions{
		ConfigDir:           dir,
		DisableFailureDelay: true,
	})
	if err := am.SetPassword("concurrent-pass"); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if !am.VerifyPassword("concurrent-pass") {
				t.Errorf("worker %d failed password check", idx)
			}
			tok, err := am.CreateSession()
			if err != nil {
				t.Errorf("worker %d CreateSession failed: %v", idx, err)
				return
			}
			if !am.ValidateToken(tok) {
				t.Errorf("worker %d ValidateToken failed", idx)
			}
			am.CheckRateLimit("admin", "127.0.0.1")
			am.RecordAuthFailure(context.Background(), "admin", "127.0.0.1")
			am.ClearAuthFailures("admin", "127.0.0.1")
			am.RevokeToken(tok)
		}(i)
	}
	wg.Wait()
}

func TestClientIPExtraction(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "192.0.2.25:54321"
	if got := ClientIP(req); got != "192.0.2.25" {
		t.Fatalf("expected 192.0.2.25, got %q", got)
	}
	req.RemoteAddr = ""
	if got := ClientIP(req); got != "unknown" {
		t.Fatalf("expected unknown, got %q", got)
	}
	_ = bytes.Buffer{}
}
