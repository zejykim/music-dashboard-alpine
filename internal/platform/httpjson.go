package platform

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"

	"music-dashboard/internal/config"
)

const maxJSONBodyBytes = 1 << 20 // 1 MiB

// AppError represents a structured domain error shared across REST and MCP responses.
type AppError struct {
	Status  int
	Code    string
	Detail  string
	Hint    string
	Details map[string]any
}

func (e *AppError) Error() string {
	if e == nil {
		return ""
	}
	if e.Detail != "" {
		return e.Detail
	}
	return fmt.Sprintf("error %d (%s)", e.Status, e.Code)
}

func ErrBadRequest(detail string) *AppError {
	return &AppError{Status: http.StatusBadRequest, Code: "invalid_parameter", Detail: detail}
}

func ErrUnauthorized(detail string) *AppError {
	return &AppError{Status: http.StatusUnauthorized, Code: "unauthorized", Detail: detail}
}

func ErrForbidden(detail string) *AppError {
	return &AppError{Status: http.StatusForbidden, Code: "forbidden", Detail: detail}
}

func ErrNotFound(detail string) *AppError {
	return &AppError{Status: http.StatusNotFound, Code: "not_found", Detail: detail}
}

func ErrConflict(detail string) *AppError {
	return &AppError{Status: http.StatusConflict, Code: "conflict", Detail: detail}
}

func ErrTooManyRequests(detail string) *AppError {
	return &AppError{Status: http.StatusTooManyRequests, Code: "rate_limited", Detail: detail}
}

func ErrInternal(detail string) *AppError {
	return &AppError{Status: http.StatusInternalServerError, Code: "internal_error", Detail: detail}
}

func ErrServiceUnavailable(detail string) *AppError {
	return &AppError{Status: http.StatusServiceUnavailable, Code: "service_unavailable", Detail: detail}
}

// ErrFeatureDisabled returns the standardized shared-mode capability denial error.
func ErrFeatureDisabled() *AppError {
	return &AppError{
		Status: http.StatusForbidden,
		Code:   "feature_disabled",
		Detail: "공용 서버 모드에서는 해당 호스트 제어 기능이 비활성화되어 있습니다.",
	}
}

// WriteJSON serializes v with UTF-8 JSON content-type.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v == nil {
		return
	}
	_ = json.NewEncoder(w).Encode(v)
}

// WriteError writes an AppError (or falls back to 500) using FastAPI-compatible {"detail": ...} JSON.
func WriteError(w http.ResponseWriter, err error) {
	var appErr *AppError
	if errors.As(err, &appErr) && appErr != nil {
		status := appErr.Status
		if status <= 0 {
			status = http.StatusInternalServerError
		}
		WriteJSON(w, status, map[string]any{"detail": appErr.Detail})
		return
	}
	WriteJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
}

// DecodeJSON reads up to 1 MiB from r.Body and decodes JSON into dst.
func DecodeJSON(r *http.Request, dst any) error {
	if r == nil || r.Body == nil {
		return ErrBadRequest("요청 본문이 비어 있습니다.")
	}
	limited := http.MaxBytesReader(nil, r.Body, maxJSONBodyBytes)
	dec := json.NewDecoder(limited)
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return ErrBadRequest("요청 본문이 비어 있습니다.")
		}
		return ErrBadRequest(fmt.Sprintf("잘못된 JSON 요청입니다: %v", err))
	}
	return nil
}

// Recover catches panics in HTTP handlers and responds with HTTP 500 JSON.
func Recover(logger *slog.Logger) func(http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if rec := recover(); rec != nil {
					logger.Error("http handler panic recovered",
						"method", r.Method,
						"path", r.URL.Path,
						"panic", rec,
						"stack", string(debug.Stack()),
					)
					WriteError(w, ErrInternal("내부 서버 오류가 발생했습니다."))
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// RequireAdmin enforces an active X-Admin-Token session.
func RequireAdmin(auth *AuthManager) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if auth == nil || !auth.ValidateToken(r.Header.Get("X-Admin-Token")) {
				WriteError(w, ErrUnauthorized("관리자 인증이 필요합니다."))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireCap blocks requests with 403 feature_disabled when key is disabled in Capabilities.
func RequireCap(caps config.Capabilities, key config.CapabilityKey) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !caps.Allowed(key) {
				WriteError(w, ErrFeatureDisabled())
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
