package mcp

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"music-dashboard/internal/audio"
	"music-dashboard/internal/bluetooth"
	"music-dashboard/internal/config"
	"music-dashboard/internal/local"
	"music-dashboard/internal/platform"
	"music-dashboard/internal/radio"
	"music-dashboard/internal/services"
	"music-dashboard/internal/system"
	"music-dashboard/internal/youtube"
)

const (
	ProtocolVersion = "2025-03-26"
	DefaultMCPPort  = 8100
)

var SupportedVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// ServerInfo identifies this MCP server in initialize and /api/mcp/info responses.
var ServerInfo = map[string]string{
	"name":    "musicbox-mcp-server",
	"version": config.AppVersion,
}

// ConfigData represents ~/.config/music-dashboard/mcp_config.json.
type ConfigData struct {
	Enabled     bool   `json:"enabled"`
	Port        int    `json:"port"`
	AuthEnabled bool   `json:"auth_enabled"`
	AuthToken   string `json:"auth_token"`
}

// Deps holds all domain managers invoked by MCP tools and resources.
type Deps struct {
	Audio     *audio.Engine
	YouTube   *youtube.Manager
	Radio     *radio.Manager
	Local     *local.Manager
	Bluetooth *bluetooth.Manager
	Services  *services.Manager
	System    *system.Manager
}

type sseSession struct {
	ch     chan []byte
	closed bool
}

// Manager provides MCP configuration, dedicated port server lifecycle, Streamable HTTP, and JSON-RPC 2.0 dispatch.
type Manager struct {
	cfg      config.Config
	auth     *platform.AuthManager
	deps     Deps
	logger   *slog.Logger
	cfgFile  string
	cfgCache *platform.JSONCache[ConfigData]

	cfgMu sync.Mutex

	sessMu   sync.Mutex
	sessions map[string]*sseSession

	srvMu       sync.Mutex
	srv         *http.Server
	serveDone   chan struct{}
	runningPort *int

	pingInterval time.Duration
}

// NewManager constructs an MCP Manager.
func NewManager(cfg config.Config, auth *platform.AuthManager, deps Deps, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	cfgFile := filepath.Join(cfg.ConfigDir, "mcp_config.json")
	return &Manager{
		cfg:          cfg,
		auth:         auth,
		deps:         deps,
		logger:       logger,
		cfgFile:      cfgFile,
		cfgCache:     platform.NewJSONCache[ConfigData](cfgFile),
		sessions:     make(map[string]*sseSession),
		pingInterval: 15 * time.Second,
	}
}

// RegisterRoutes mounts the 7 /api/mcp management routes and /mcp Streamable HTTP onto mux.
func (m *Manager) RegisterRoutes(mux *http.ServeMux) {
	requireAdmin := platform.RequireAdmin(m.auth)

	mux.HandleFunc("GET /api/mcp/info", m.handleInfo)
	mux.HandleFunc("GET /api/mcp/status", m.handleStatus)
	mux.Handle("GET /api/mcp/token", requireAdmin(http.HandlerFunc(m.handleGetToken)))
	mux.Handle("POST /api/mcp/toggle", requireAdmin(http.HandlerFunc(m.handleToggle)))
	mux.Handle("POST /api/mcp/port", requireAdmin(http.HandlerFunc(m.handlePort)))
	mux.Handle("POST /api/mcp/auth", requireAdmin(http.HandlerFunc(m.handleAuth)))
	mux.Handle("POST /api/mcp/token/regenerate", requireAdmin(http.HandlerFunc(m.handleRegenerateToken)))

	mux.HandleFunc("GET /mcp", m.handleMCPGet)
	mux.HandleFunc("POST /mcp", m.handleMCPPost)
	mux.HandleFunc("DELETE /mcp", m.handleMCPDelete)
}

func (m *Manager) loadConfig() ConfigData {
	m.cfgMu.Lock()
	defer m.cfgMu.Unlock()
	return m.loadConfigLocked()
}

func (m *Manager) loadConfigLocked() ConfigData {
	def := ConfigData{
		Enabled:     false,
		Port:        DefaultMCPPort,
		AuthEnabled: false,
		AuthToken:   "",
	}
	loaded, exists, err := m.cfgCache.Load()
	if err != nil {
		m.logger.Warn("failed to load mcp_config.json", "error", err)
		return def
	}
	if !exists {
		return def
	}
	if loaded.Port < 1024 || loaded.Port > 65535 {
		loaded.Port = DefaultMCPPort
	}
	loaded.AuthToken = strings.TrimSpace(loaded.AuthToken)
	return loaded
}

func (m *Manager) saveConfigLocked(cfg ConfigData) error {
	if cfg.Port < 1024 || cfg.Port > 65535 {
		cfg.Port = DefaultMCPPort
	}
	if err := platform.WriteJSONAtomic(m.cfgFile, cfg, 0o600); err != nil {
		return err
	}
	m.cfgCache.Invalidate()
	return nil
}

// IsEnabled reports whether MCP endpoints are enabled.
func (m *Manager) IsEnabled() bool {
	return m.loadConfig().Enabled
}

// Port returns the configured MCP dedicated port (default 8100).
func (m *Manager) Port() int {
	return m.loadConfig().Port
}

// IsAuthEnabled reports whether optional Bearer token authentication is enabled.
func (m *Manager) IsAuthEnabled() bool {
	return m.loadConfig().AuthEnabled
}

func (m *Manager) authToken() string {
	return m.loadConfig().AuthToken
}

func (m *Manager) setEnabled(enabled bool) error {
	m.cfgMu.Lock()
	cfg := m.loadConfigLocked()
	cfg.Enabled = enabled
	err := m.saveConfigLocked(cfg)
	m.cfgMu.Unlock()

	if !enabled {
		m.clearSessions()
	}
	return err
}

func (m *Manager) setPort(port int) error {
	if port < 1024 || port > 65535 {
		return platform.ErrBadRequest("포트 번호는 1024~65535 사이여야 합니다.")
	}
	m.cfgMu.Lock()
	defer m.cfgMu.Unlock()
	cfg := m.loadConfigLocked()
	cfg.Port = port
	return m.saveConfigLocked(cfg)
}

func generateBearerToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (m *Manager) setAuthEnabled(enabled bool) (ConfigData, error) {
	m.cfgMu.Lock()
	defer m.cfgMu.Unlock()
	cfg := m.loadConfigLocked()
	cfg.AuthEnabled = enabled
	if enabled && cfg.AuthToken == "" {
		tok, err := generateBearerToken()
		if err != nil {
			return ConfigData{}, err
		}
		cfg.AuthToken = tok
	}
	if err := m.saveConfigLocked(cfg); err != nil {
		return ConfigData{}, err
	}
	return cfg, nil
}

func (m *Manager) regenerateToken() (ConfigData, error) {
	m.cfgMu.Lock()
	defer m.cfgMu.Unlock()
	cfg := m.loadConfigLocked()
	tok, err := generateBearerToken()
	if err != nil {
		return ConfigData{}, err
	}
	cfg.AuthToken = tok
	if err := m.saveConfigLocked(cfg); err != nil {
		return ConfigData{}, err
	}
	return cfg, nil
}

func (m *Manager) getRunningPort() *int {
	m.srvMu.Lock()
	defer m.srvMu.Unlock()
	if m.runningPort == nil {
		return nil
	}
	p := *m.runningPort
	return &p
}

func isPortAvailable(port int) bool {
	ln, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

func (m *Manager) createSubMux() http.Handler {
	sub := http.NewServeMux()
	sub.HandleFunc("GET /mcp", m.handleMCPGet)
	sub.HandleFunc("POST /mcp", m.handleMCPPost)
	sub.HandleFunc("DELETE /mcp", m.handleMCPDelete)
	return platform.Recover(m.logger)(sub)
}

func (m *Manager) stopDedicatedLocked(ctx context.Context) {
	srv := m.srv
	done := m.serveDone
	m.srv = nil
	m.serveDone = nil
	m.runningPort = nil
	if srv != nil {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		_ = srv.Shutdown(shutdownCtx)
		cancel()
	}
	if done != nil {
		<-done
	}
}

// StartDedicatedServer starts (or restarts on port) the dedicated MCP HTTP server.
func (m *Manager) StartDedicatedServer(ctx context.Context, port int) (int, error) {
	m.srvMu.Lock()
	defer m.srvMu.Unlock()

	targetPort := port
	if targetPort <= 0 {
		targetPort = m.Port()
	}
	if m.srv != nil && m.runningPort != nil && *m.runningPort == targetPort {
		return targetPort, nil
	}
	if m.srv != nil {
		m.stopDedicatedLocked(ctx)
	}

	ln, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", targetPort))
	if err != nil {
		return 0, fmt.Errorf("포트 %d이(가) 이미 사용 중입니다: %w", targetPort, err)
	}

	srv := &http.Server{
		Handler:           m.createSubMux(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	done := make(chan struct{})
	p := targetPort
	m.srv = srv
	m.serveDone = done
	m.runningPort = &p

	go func() {
		defer close(done)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			m.logger.Warn("dedicated MCP HTTP server stopped with error", "port", targetPort, "error", err)
		}
	}()

	return targetPort, nil
}

// StopDedicatedServer gracefully shuts down the dedicated MCP HTTP server.
func (m *Manager) StopDedicatedServer(ctx context.Context) {
	m.srvMu.Lock()
	defer m.srvMu.Unlock()
	m.stopDedicatedLocked(ctx)
}

func allowedOriginHosts(r *http.Request) map[string]struct{} {
	allowed := map[string]struct{}{
		"localhost": {},
		"127.0.0.1": {},
		"::1":       {},
	}
	if hn, err := os.Hostname(); err == nil {
		hn = strings.ToLower(strings.TrimSpace(hn))
		if hn != "" {
			allowed[hn] = struct{}{}
			if !strings.HasSuffix(hn, ".local") {
				allowed[hn+".local"] = struct{}{}
			}
		}
	}
	hostHdr := strings.ToLower(strings.TrimSpace(r.Host))
	if hostHdr != "" {
		hostOnly := hostHdr
		if strings.HasPrefix(hostHdr, "[") {
			if idx := strings.Index(hostHdr, "]"); idx > 1 {
				hostOnly = hostHdr[1:idx]
			}
		} else if h, _, err := net.SplitHostPort(hostHdr); err == nil {
			hostOnly = h
		} else if idx := strings.Index(hostHdr, ":"); idx >= 0 {
			hostOnly = hostHdr[:idx]
		}
		if hostOnly != "" {
			allowed[hostOnly] = struct{}{}
		}
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if ipNet, ok := a.(*net.IPNet); ok && ipNet.IP != nil {
				if ip4 := ipNet.IP.To4(); ip4 != nil {
					allowed[strings.ToLower(ip4.String())] = struct{}{}
				}
			}
		}
	}
	return allowed
}

func (m *Manager) checkOrigin(w http.ResponseWriter, r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	if err == nil {
		host := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
		if host != "" {
			if _, ok := allowedOriginHosts(r)[host]; ok {
				return true
			}
		}
	}
	m.logger.Warn("blocked MCP request from disallowed Origin", "origin", origin)
	platform.WriteJSON(w, http.StatusForbidden, map[string]string{"detail": "허용되지 않은 Origin입니다."})
	return false
}

func (m *Manager) checkAuth(w http.ResponseWriter, r *http.Request) bool {
	if !m.IsAuthEnabled() {
		return true
	}
	expected := m.authToken()
	authHdr := strings.TrimSpace(r.Header.Get("Authorization"))
	parts := strings.Fields(authHdr)
	if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") && expected != "" &&
		subtle.ConstantTimeCompare([]byte(parts[1]), []byte(expected)) == 1 {
		return true
	}
	w.Header().Set("WWW-Authenticate", "Bearer")
	platform.WriteJSON(w, http.StatusUnauthorized, map[string]string{"detail": "유효한 MCP Bearer 토큰이 필요합니다."})
	return false
}

func (m *Manager) ensureSession(sessionID string) *sseSession {
	m.sessMu.Lock()
	defer m.sessMu.Unlock()
	if s, ok := m.sessions[sessionID]; ok {
		return s
	}
	s := &sseSession{ch: make(chan []byte, 16)}
	m.sessions[sessionID] = s
	return s
}

func (m *Manager) removeSession(sessionID string) {
	if sessionID == "" {
		return
	}
	m.sessMu.Lock()
	s, ok := m.sessions[sessionID]
	if ok {
		delete(m.sessions, sessionID)
		if !s.closed {
			s.closed = true
			close(s.ch)
		}
	}
	m.sessMu.Unlock()
}

func (m *Manager) clearSessions() {
	m.sessMu.Lock()
	for id, s := range m.sessions {
		if !s.closed {
			s.closed = true
			close(s.ch)
		}
		delete(m.sessions, id)
	}
	m.sessMu.Unlock()
}

func (m *Manager) infoPayload() map[string]any {
	cfg := m.loadConfig()
	toolsSummary := make([]map[string]any, 0, len(m.toolDefs()))
	for _, t := range m.toolDefs() {
		toolsSummary = append(toolsSummary, map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"annotations": t.Annotations,
		})
	}
	return map[string]any{
		"enabled":          cfg.Enabled,
		"port":             cfg.Port,
		"running_port":     m.getRunningPort(),
		"auth_enabled":     cfg.AuthEnabled,
		"server":           ServerInfo,
		"protocol_version": ProtocolVersion,
		"transports": map[string]string{
			"streamable_http": "/mcp",
		},
		"tools_count": len(toolsSummary),
		"tools":       toolsSummary,
	}
}

func (m *Manager) handleInfo(w http.ResponseWriter, _ *http.Request) {
	platform.WriteJSON(w, http.StatusOK, m.infoPayload())
}

func (m *Manager) handleStatus(w http.ResponseWriter, _ *http.Request) {
	cfg := m.loadConfig()
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"enabled":      cfg.Enabled,
		"port":         cfg.Port,
		"running_port": m.getRunningPort(),
		"auth_enabled": cfg.AuthEnabled,
	})
}

func (m *Manager) handleGetToken(w http.ResponseWriter, _ *http.Request) {
	cfg := m.loadConfig()
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"auth_enabled": cfg.AuthEnabled,
		"auth_token":   cfg.AuthToken,
	})
}

func (m *Manager) handleToggle(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}

	target := !m.IsEnabled()
	if req.Enabled != nil {
		target = *req.Enabled
	}
	port := m.Port()

	if target {
		if err := m.setEnabled(true); err != nil {
			platform.WriteError(w, platform.ErrInternal(err.Error()))
			return
		}
		if _, err := m.StartDedicatedServer(r.Context(), port); err != nil {
			_ = m.setEnabled(false)
			platform.WriteError(w, platform.ErrInternal(fmt.Sprintf("MCP 서버 시작 실패: %v", err)))
			return
		}
	} else {
		m.StopDedicatedServer(r.Context())
		if err := m.setEnabled(false); err != nil {
			platform.WriteError(w, platform.ErrInternal(err.Error()))
			return
		}
	}

	msg := "MCP 서버가 비활성화되었습니다."
	if target {
		msg = "MCP 서버가 활성화되었습니다."
	}
	m.logger.Info("MCP server toggled", "enabled", target, "port", port)
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":       "ok",
		"enabled":      target,
		"port":         port,
		"running_port": m.getRunningPort(),
		"message":      msg,
	})
}

func (m *Manager) handlePort(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Port int `json:"port"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	newPort := req.Port
	if newPort < 1024 || newPort > 65535 {
		platform.WriteError(w, platform.ErrBadRequest("포트 번호는 1024~65535 사이여야 합니다."))
		return
	}

	oldPort := m.Port()
	enabled := m.IsEnabled()
	if newPort == oldPort {
		platform.WriteJSON(w, http.StatusOK, map[string]any{
			"status":       "ok",
			"port":         newPort,
			"enabled":      enabled,
			"running_port": m.getRunningPort(),
			"message":      fmt.Sprintf("MCP 서버 포트가 %d로 유지됩니다.", newPort),
		})
		return
	}

	runningPort := m.getRunningPort()
	if (runningPort == nil || *runningPort != newPort) && !isPortAvailable(newPort) {
		platform.WriteError(w, platform.ErrBadRequest(fmt.Sprintf("포트 %d은(는) 이미 다른 서비스에서 사용 중입니다.", newPort)))
		return
	}

	if err := m.setPort(newPort); err != nil {
		platform.WriteError(w, err)
		return
	}
	if enabled {
		if _, err := m.StartDedicatedServer(r.Context(), newPort); err != nil {
			_ = m.setPort(oldPort)
			_, _ = m.StartDedicatedServer(r.Context(), oldPort)
			platform.WriteError(w, platform.ErrInternal(fmt.Sprintf("새 포트(%d)로 MCP 서버 재시작 실패: %v", newPort, err)))
			return
		}
	}

	m.logger.Info("MCP port changed", "old", oldPort, "new", newPort)
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":       "ok",
		"port":         newPort,
		"enabled":      enabled,
		"running_port": m.getRunningPort(),
		"message":      fmt.Sprintf("MCP 서버 포트가 %d(으)로 변경되었습니다.", newPort),
	})
}

func (m *Manager) handleAuth(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	cfg, err := m.setAuthEnabled(req.Enabled)
	if err != nil {
		platform.WriteError(w, platform.ErrInternal(err.Error()))
		return
	}
	msg := "MCP 토큰 인증이 비활성화되었습니다."
	if cfg.AuthEnabled {
		msg = "MCP 토큰 인증이 활성화되었습니다."
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":       "ok",
		"auth_enabled": cfg.AuthEnabled,
		"auth_token":   cfg.AuthToken,
		"message":      msg,
	})
}

func (m *Manager) handleRegenerateToken(w http.ResponseWriter, _ *http.Request) {
	cfg, err := m.regenerateToken()
	if err != nil {
		platform.WriteError(w, platform.ErrInternal(err.Error()))
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":       "ok",
		"auth_enabled": cfg.AuthEnabled,
		"auth_token":   cfg.AuthToken,
		"message":      "새 MCP Bearer 토큰이 발급되었습니다.",
	})
}

func (m *Manager) handleMCPGet(w http.ResponseWriter, r *http.Request) {
	if !m.checkOrigin(w, r) {
		return
	}
	if !m.IsEnabled() {
		platform.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{
			"enabled": false,
			"detail":  "MCP 서버가 비활성화되어 있습니다.",
		})
		return
	}
	if !m.checkAuth(w, r) {
		return
	}

	if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		sessionID := strings.TrimSpace(r.Header.Get("Mcp-Session-Id"))
		if sessionID == "" {
			sessionID = uuid.NewString()
		}
		sess := m.ensureSession(sessionID)
		defer m.removeSession(sessionID)

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.Header().Set("Mcp-Session-Id", sessionID)
		w.WriteHeader(http.StatusOK)

		flusher, _ := w.(http.Flusher)
		if flusher != nil {
			flusher.Flush()
		}

		ticker := time.NewTicker(m.pingInterval)
		defer ticker.Stop()

		for m.IsEnabled() {
			select {
			case <-r.Context().Done():
				return
			case payload, ok := <-sess.ch:
				if !ok {
					return
				}
				_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", string(payload))
				if flusher != nil {
					flusher.Flush()
				}
			case <-ticker.C:
				_, _ = fmt.Fprint(w, ": ping\n\n")
				if flusher != nil {
					flusher.Flush()
				}
			}
		}
		return
	}

	platform.WriteJSON(w, http.StatusOK, m.infoPayload())
}

func (m *Manager) handleMCPPost(w http.ResponseWriter, r *http.Request) {
	if !m.checkOrigin(w, r) {
		return
	}
	if !m.IsEnabled() {
		platform.WriteJSON(w, http.StatusServiceUnavailable, jsonRPCError(nil, -32000, "MCP server is currently disabled by administrator.", nil))
		return
	}
	if !m.checkAuth(w, r) {
		return
	}

	var body any
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 2<<20)).Decode(&body); err != nil {
		platform.WriteJSON(w, http.StatusBadRequest, jsonRPCError(nil, -32700, "Parse error: Invalid JSON", nil))
		return
	}

	sessionID := strings.TrimSpace(r.Header.Get("Mcp-Session-Id"))
	if sessionID == "" {
		sessionID = uuid.NewString()
	}
	m.ensureSession(sessionID)

	if batch, isBatch := body.([]any); isBatch {
		if len(batch) == 0 {
			platform.WriteJSON(w, http.StatusBadRequest, jsonRPCError(nil, -32600, "Invalid Request: empty batch", nil))
			return
		}
		var responses []any
		for _, item := range batch {
			itemMap, _ := item.(map[string]any)
			if res := m.handleJSONRPCMessage(r.Context(), itemMap); res != nil {
				responses = append(responses, res)
			}
		}
		w.Header().Set("Mcp-Session-Id", sessionID)
		if len(responses) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		platform.WriteJSON(w, http.StatusOK, responses)
		return
	}

	msgMap, _ := body.(map[string]any)
	res := m.handleJSONRPCMessage(r.Context(), msgMap)
	w.Header().Set("Mcp-Session-Id", sessionID)
	if res == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	platform.WriteJSON(w, http.StatusOK, res)
}

func (m *Manager) handleMCPDelete(w http.ResponseWriter, r *http.Request) {
	if !m.checkOrigin(w, r) {
		return
	}
	if !m.IsEnabled() {
		platform.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{
			"enabled": false,
			"detail":  "MCP 서버가 비활성화되어 있습니다.",
		})
		return
	}
	if !m.checkAuth(w, r) {
		return
	}
	if sid := strings.TrimSpace(r.Header.Get("Mcp-Session-Id")); sid != "" {
		m.removeSession(sid)
	}
	w.WriteHeader(http.StatusOK)
}
