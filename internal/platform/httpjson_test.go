package platform

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"music-dashboard/internal/config"
)

func TestWriteJSONAndError(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteError(rec, ErrFeatureDisabled())
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
	var body map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body["detail"], "공용 서버 모드") {
		t.Fatalf("unexpected detail: %q", body["detail"])
	}
}

func TestDecodeJSONAndLimit(t *testing.T) {
	type req struct {
		Name string `json:"name"`
	}
	var dst req
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"ok"}`))
	if err := DecodeJSON(r, &dst); err != nil || dst.Name != "ok" {
		t.Fatalf("expected valid decode, got dst=%+v err=%v", dst, err)
	}

	rBad := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{bad`))
	if err := DecodeJSON(rBad, &dst); err == nil {
		t.Fatal("expected error on invalid JSON")
	}
}

func TestMiddlewaresRecoverAdminCap(t *testing.T) {
	am := NewAuthManagerWithOptions(AuthOptions{
		ConfigDir:           t.TempDir(),
		DisableFailureDelay: true,
	})
	tok, err := am.CreateSession()
	if err != nil {
		t.Fatal(err)
	}

	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// RequireAdmin
	adminProtected := RequireAdmin(am)(okHandler)
	recUnauth := httptest.NewRecorder()
	adminProtected.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodPost, "/", nil))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", recUnauth.Code)
	}

	reqAuth := httptest.NewRequest(http.MethodPost, "/", nil)
	reqAuth.Header.Set("X-Admin-Token", tok)
	recAuth := httptest.NewRecorder()
	adminProtected.ServeHTTP(recAuth, reqAuth)
	if recAuth.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid token, got %d", recAuth.Code)
	}

	// RequireCap
	sharedCaps := config.DefaultCapabilities(config.ModeShared)
	capProtected := RequireCap(sharedCaps, config.CapPowerControl)(okHandler)
	recCap := httptest.NewRecorder()
	capProtected.ServeHTTP(recCap, httptest.NewRequest(http.MethodPost, "/", nil))
	if recCap.Code != http.StatusForbidden {
		t.Fatalf("expected 403 in shared mode, got %d", recCap.Code)
	}

	// Recover
	var logBuf bytes.Buffer
	panicHandler := Recover(config.SetupLogger("ERROR", &logBuf))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))
	recPanic := httptest.NewRecorder()
	panicHandler.ServeHTTP(recPanic, httptest.NewRequest(http.MethodGet, "/boom", nil))
	if recPanic.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on panic, got %d", recPanic.Code)
	}
	_ = slog.Default()
}
