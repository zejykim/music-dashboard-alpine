package services

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

// LineInHook notifies the audio engine when pipewire_patchbay is manually controlled.
type LineInHook interface {
	NotifyLineInManualControl(action string)
}

// ServiceInfo matches the JSON response of GET /api/services.
type ServiceInfo struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	Scope        string `json:"scope"`
	ActiveState  string `json:"active_state"`
	SubState     string `json:"sub_state"`
	EnabledState string `json:"enabled_state"`
}

// ServiceSpec defines a managed OpenRC service.
type ServiceSpec struct {
	ID            string
	Name          string
	Description   string
	Scope         string // "user" | "system"
	FallbackScope string // optional fallback scope when primary Scope is not-found
	Optional      bool
}

// ManagedServices lists all OpenRC services managed by the dashboard.
var ManagedServices = []ServiceSpec{
	{
		ID:            "shairport-sync",
		Name:          "AirPlay (Shairport-Sync)",
		Description:   "Apple AirPlay 오디오 스트리밍 리시버",
		Scope:         "user",
		FallbackScope: "system",
	},
	{
		ID:            "gmediarender",
		Name:          "DLNA / UPnP (GMediaRender)",
		Description:   "UPnP / DLNA 오디오 렌더러",
		Scope:         "user",
		FallbackScope: "system",
		Optional:      true,
	},
	{
		ID:            "upmpdcli",
		Name:          "DLNA / OpenHome (upmpdcli)",
		Description:   "UPnP / OpenHome 오디오 렌더러 (MPD 프론트엔드)",
		Scope:         "user",
		FallbackScope: "system",
		Optional:      true,
	},
	{
		ID:            "mpd",
		Name:          "Music Player Daemon (MPD)",
		Description:   "upmpdcli 연동 오디오 재생 엔진",
		Scope:         "user",
		FallbackScope: "system",
		Optional:      true,
	},
	{
		ID:          "bluealsa-pipewire",
		Name:        "Bluetooth Loopback (BlueALSA to PipeWire)",
		Description: "블루투스 오디오를 PipeWire로 전달",
		Scope:       "user",
		Optional:    true,
	},
	{
		ID:          "bluealsa",
		Name:        "BlueALSA (A2DP Sink)",
		Description: "블루투스 오디오 ALSA 백엔드",
		Scope:       "system",
		Optional:    true,
	},
	{
		ID:          "bt-agent",
		Name:        "Bluetooth Auth Agent (bt-agent)",
		Description: "블루투스 무인 페어링 자동 승인 에이전트",
		Scope:       "system",
		Optional:    true,
	},
	{
		ID:          "bluetooth",
		Name:        "Bluetooth Daemon (BlueZ)",
		Description: "리눅스 블루투스 코어 서비스",
		Scope:       "system",
		Optional:    true,
	},
	{
		ID:          "pipewire",
		Name:        "PipeWire Audio Server",
		Description: "오디오 엔진 핵심 코어",
		Scope:       "user",
	},
	{
		ID:          "pipewire-pulse",
		Name:        "PipeWire PulseAudio Compatibility",
		Description: "PulseAudio 호환 레이어 (pactl 연동)",
		Scope:       "user",
		Optional:    true,
	},
	{
		ID:          "wireplumber",
		Name:        "WirePlumber Session Manager",
		Description: "오디오 라우팅 및 세션 관리자",
		Scope:       "user",
	},
	{
		ID:          "mono-audio",
		Name:        "Mono Downmix Audio",
		Description: "PipeWire 모노 다운믹스 가상 싱크",
		Scope:       "user",
		Optional:    true,
	},
	{
		ID:          "pipewire_patchbay",
		Name:        "PipeWire Loopback (Line-In)",
		Description: "외부 오디오 입력을 출력으로 직접 연결",
		Scope:       "user",
		Optional:    true,
	},
}

// Manager handles OpenRC service listing and lifecycle control.
type Manager struct {
	cfg        config.Config
	auth       *platform.AuthManager
	runner     platform.CmdRunner
	mu         sync.Mutex
	lineInHook LineInHook
}

// NewManager constructs a services Manager.
func NewManager(cfg config.Config, auth *platform.AuthManager, runner platform.CmdRunner, lineInHook LineInHook) *Manager {
	return &Manager{
		cfg:        cfg,
		auth:       auth,
		runner:     runner,
		lineInHook: lineInHook,
	}
}

// SetLineInHook attaches a LineInHook after audio engine initialization.
func (m *Manager) SetLineInHook(hook LineInHook) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lineInHook = hook
}

// RegisterRoutes mounts /api/services routes onto mux.
func (m *Manager) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/services", m.handleList)
	mux.HandleFunc("POST /api/services/{service_id}/{action}", m.handleControl)
}

func parseEnabledServices(stdout string) map[string]struct{} {
	enabled := make(map[string]struct{})
	for _, line := range strings.Split(stdout, "\n") {
		if !strings.Contains(line, "|") {
			continue
		}
		parts := strings.SplitN(line, "|", 2)
		name := strings.TrimSpace(parts[0])
		if name != "" {
			enabled[name] = struct{}{}
		}
	}
	return enabled
}

func (m *Manager) listEnabledServices(ctx context.Context, scope string) map[string]struct{} {
	var args []string
	if scope == "user" {
		args = []string{"rc-update", "--user", "show"}
	} else {
		args = []string{"rc-update", "show"}
	}
	res := m.runner.Run(ctx, args, platform.CmdOptions{Timeout: 5 * time.Second})
	if res.Code != 0 || res.Stdout == "" {
		return map[string]struct{}{}
	}
	return parseEnabledServices(res.Stdout)
}

func (m *Manager) queryUnitState(ctx context.Context, serviceID, scope string, enabledSet map[string]struct{}) (loadState, activeState, subState, enabledState string) {
	var args []string
	if scope == "user" {
		args = []string{"rc-service", "--user", serviceID, "status"}
	} else {
		args = []string{"rc-service", serviceID, "status"}
	}
	res := m.runner.Run(ctx, args, platform.CmdOptions{Timeout: 5 * time.Second})

	combinedLower := strings.ToLower(res.Stdout + " " + res.Stderr)
	if strings.Contains(combinedLower, "does not exist") || strings.Contains(combinedLower, "not found") {
		return "not-found", "inactive", "dead", "disabled"
	}

	enabledState = "disabled"
	if _, ok := enabledSet[serviceID]; ok {
		enabledState = "enabled"
	}

	stdoutLower := strings.ToLower(res.Stdout)
	switch {
	case res.Code == 0 || strings.Contains(stdoutLower, "status: started"):
		return "loaded", "active", "running", enabledState
	case strings.Contains(stdoutLower, "status: crashed"):
		return "loaded", "failed", "crashed", enabledState
	case strings.Contains(stdoutLower, "status: starting"):
		return "loaded", "activating", "starting", enabledState
	case strings.Contains(stdoutLower, "status: stopping"):
		return "loaded", "deactivating", "stopping", enabledState
	case res.Code == 3 || strings.Contains(stdoutLower, "status: stopped") || strings.Contains(stdoutLower, "status: inactive"):
		return "loaded", "inactive", "dead", enabledState
	case res.Code != 0 && strings.TrimSpace(res.Stdout) == "":
		return "not-found", "inactive", "dead", "unknown"
	default:
		return "loaded", "unknown", "unknown", enabledState
	}
}

func (m *Manager) resolveScope(ctx context.Context, spec ServiceSpec, userEnabled, sysEnabled map[string]struct{}) (scope, loadState, activeState, subState, enabledState string) {
	enabledSet := sysEnabled
	if spec.Scope == "user" {
		enabledSet = userEnabled
	}
	scope = spec.Scope
	loadState, activeState, subState, enabledState = m.queryUnitState(ctx, spec.ID, spec.Scope, enabledSet)
	if (loadState == "not-found" || loadState == "unknown") && spec.FallbackScope != "" {
		fbEnabledSet := sysEnabled
		if spec.FallbackScope == "user" {
			fbEnabledSet = userEnabled
		}
		fbLoad, fbActive, fbSub, fbEnabled := m.queryUnitState(ctx, spec.ID, spec.FallbackScope, fbEnabledSet)
		if fbLoad != "not-found" && fbLoad != "unknown" {
			return spec.FallbackScope, fbLoad, fbActive, fbSub, fbEnabled
		}
	}
	return scope, loadState, activeState, subState, enabledState
}

// List returns status information for all available managed services.
func (m *Manager) List(ctx context.Context) []ServiceInfo {
	if m.cfg.MockMode {
		out := make([]ServiceInfo, 0, len(ManagedServices))
		for _, s := range ManagedServices {
			if s.Optional {
				continue
			}
			out = append(out, ServiceInfo{
				ID:           s.ID,
				Name:         s.Name,
				Description:  s.Description,
				Scope:        s.Scope,
				ActiveState:  "active",
				SubState:     "running",
				EnabledState: "enabled",
			})
		}
		return out
	}

	var userEnabled, sysEnabled map[string]struct{}
	var ewg sync.WaitGroup
	ewg.Add(2)
	go func() { defer ewg.Done(); userEnabled = m.listEnabledServices(ctx, "user") }()
	go func() { defer ewg.Done(); sysEnabled = m.listEnabledServices(ctx, "system") }()
	ewg.Wait()

	results := make([]*ServiceInfo, len(ManagedServices))
	var wg sync.WaitGroup
	for i, spec := range ManagedServices {
		wg.Add(1)
		go func(idx int, s ServiceSpec) {
			defer wg.Done()
			resolvedScope, loadState, activeState, subState, enabledState := m.resolveScope(ctx, s, userEnabled, sysEnabled)

			if s.Optional && loadState == "not-found" {
				return
			}

			results[idx] = &ServiceInfo{
				ID:           s.ID,
				Name:         s.Name,
				Description:  s.Description,
				Scope:        resolvedScope,
				ActiveState:  activeState,
				SubState:     subState,
				EnabledState: enabledState,
			}
		}(i, spec)
	}
	wg.Wait()

	out := make([]ServiceInfo, 0, len(ManagedServices))
	for _, item := range results {
		if item != nil {
			out = append(out, *item)
		}
	}
	return out
}

func findManagedService(serviceID string) (ServiceSpec, bool) {
	for _, s := range ManagedServices {
		if s.ID == serviceID {
			return s, true
		}
	}
	return ServiceSpec{}, false
}

func isValidAction(action string) bool {
	switch action {
	case "start", "stop", "restart", "enable", "disable":
		return true
	default:
		return false
	}
}

func buildOpenRCActionArgs(scope, serviceID, action string) []string {
	switch action {
	case "enable":
		if scope == "user" {
			return []string{"rc-update", "--user", "add", serviceID, "default"}
		}
		return []string{"sudo", "rc-update", "add", serviceID, "default"}
	case "disable":
		if scope == "user" {
			return []string{"rc-update", "--user", "del", serviceID, "default"}
		}
		return []string{"sudo", "rc-update", "del", serviceID, "default"}
	default:
		if scope == "user" {
			return []string{"rc-service", "--user", serviceID, action}
		}
		return []string{"sudo", "rc-service", serviceID, action}
	}
}

// Control performs an OpenRC lifecycle action on serviceID, enforcing shared-mode system-service guards.
func (m *Manager) Control(ctx context.Context, serviceID, action string) (map[string]any, error) {
	if !isValidAction(action) {
		return nil, platform.ErrBadRequest("유효하지 않은 동작입니다.")
	}
	matched, ok := findManagedService(serviceID)
	if !ok {
		return nil, platform.ErrNotFound("관리 대상 서비스가 아닙니다.")
	}
	effectiveScope := matched.Scope
	if !m.cfg.MockMode && matched.FallbackScope != "" {
		effectiveScope, _, _, _, _ = m.resolveScope(ctx, matched, map[string]struct{}{}, map[string]struct{}{})
	}
	if effectiveScope == "system" && !m.cfg.Capabilities.Allowed(config.CapSystemServicesControl) {
		return nil, platform.ErrFeatureDisabled()
	}

	if m.cfg.MockMode {
		m.notifyLineIn(serviceID, action)
		return map[string]any{
			"status":  "ok",
			"service": serviceID,
			"action":  action,
		}, nil
	}

	args := buildOpenRCActionArgs(effectiveScope, serviceID, action)
	res := m.runner.Run(ctx, args, platform.CmdOptions{Timeout: 15 * time.Second})
	if res.Code != 0 {
		detail := strings.TrimSpace(res.Stderr)
		if detail == "" {
			detail = strings.TrimSpace(res.Stdout)
		}
		return nil, platform.ErrInternal(fmt.Sprintf("서비스 제어 실패 (%s %s): %s", action, serviceID, detail))
	}

	m.notifyLineIn(serviceID, action)
	return map[string]any{
		"status":  "ok",
		"service": serviceID,
		"action":  action,
		"output":  res.Stdout,
	}, nil
}

func (m *Manager) notifyLineIn(serviceID, action string) {
	if serviceID != "pipewire_patchbay" {
		return
	}
	m.mu.Lock()
	hook := m.lineInHook
	m.mu.Unlock()
	if hook != nil {
		hook.NotifyLineInManualControl(action)
	}
}

func (m *Manager) handleList(w http.ResponseWriter, r *http.Request) {
	platform.WriteJSON(w, http.StatusOK, m.List(r.Context()))
}

func (m *Manager) handleControl(w http.ResponseWriter, r *http.Request) {
	serviceID := r.PathValue("service_id")
	action := r.PathValue("action")

	if !isValidAction(action) {
		platform.WriteError(w, platform.ErrBadRequest("유효하지 않은 동작입니다."))
		return
	}
	matched, ok := findManagedService(serviceID)
	if !ok {
		platform.WriteError(w, platform.ErrNotFound("관리 대상 서비스가 아닙니다."))
		return
	}
	effectiveScope := matched.Scope
	if !m.cfg.MockMode && matched.FallbackScope != "" {
		effectiveScope, _, _, _, _ = m.resolveScope(r.Context(), matched, map[string]struct{}{}, map[string]struct{}{})
	}
	if effectiveScope == "system" && !m.cfg.Capabilities.Allowed(config.CapSystemServicesControl) {
		platform.WriteError(w, platform.ErrFeatureDisabled())
		return
	}
	if m.auth == nil || !m.auth.ValidateToken(r.Header.Get("X-Admin-Token")) {
		platform.WriteError(w, platform.ErrUnauthorized("관리자 인증이 필요합니다."))
		return
	}

	resp, err := m.Control(r.Context(), serviceID, action)
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, resp)
}
