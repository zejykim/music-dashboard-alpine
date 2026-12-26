package system

import (
	"context"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/sensors"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

const (
	defaultHostnameHelperPath = "/usr/local/sbin/music-dashboard-set-hostname"
	defaultWifiHelperPath     = "/usr/local/sbin/music-dashboard-wifi"
)

// HostnameRegex validates RFC-1123 single-label hostnames (1-63 lowercase alphanumerics and hyphens).
var HostnameRegex = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

// MCPStatusProvider decouples internal/system from internal/mcp to prevent import cycles.
type MCPStatusProvider interface {
	IsEnabled() bool
	Port() int
	IsAuthEnabled() bool
}

// SystemInfo matches GET /api/system/info with additive server_mode and capabilities fields.
type SystemInfo struct {
	Hostname             string              `json:"hostname"`
	DisplayName          string              `json:"display_name"`
	OSName               string              `json:"os_name"`
	Uptime               string              `json:"uptime"`
	CPUPercent           float64             `json:"cpu_percent"`
	CPUTemp              *float64            `json:"cpu_temp"`
	MemoryTotalMB        float64             `json:"memory_total_mb"`
	MemoryUsedMB         float64             `json:"memory_used_mb"`
	MemoryPercent        float64             `json:"memory_percent"`
	DiskTotalGB          float64             `json:"disk_total_gb"`
	DiskUsedGB           float64             `json:"disk_used_gb"`
	DiskPercent          float64             `json:"disk_percent"`
	IPAddresses          map[string]string   `json:"ip_addresses"`
	SSHActive            bool                `json:"ssh_active"`
	SSHEnabled           bool                `json:"ssh_enabled"`
	MCPEnabled           bool                `json:"mcp_enabled"`
	MCPPort              int                 `json:"mcp_port"`
	MCPAuthEnabled       bool                `json:"mcp_auth_enabled"`
	AdminDefaultPassword bool                `json:"admin_default_password"`
	MDNSActive           bool                `json:"mdns_active"`
	ServiceUser          string              `json:"service_user"`
	AppPort              int                 `json:"app_port"`
	AppVersion           string              `json:"app_version"`
	AppIcon              string              `json:"app_icon"`
	AppIconVersion       string              `json:"app_icon_version"`
	WifiAvailable        bool                `json:"wifi_available"`
	WifiEnabled          bool                `json:"wifi_enabled"`
	WifiManageable       bool                `json:"wifi_manageable"`
	WifiSSID             string              `json:"wifi_ssid"`
	WifiSignal           int                 `json:"wifi_signal"`
	ServerMode           config.ServerMode   `json:"server_mode"`
	Capabilities         config.Capabilities `json:"capabilities"`
}

type LicenseItem struct {
	Name    string  `json:"name"`
	License string  `json:"license"`
	Note    *string `json:"note"`
}

type LicenseGroup struct {
	Category string        `json:"category"`
	Items    []LicenseItem `json:"items"`
}

type LicensesResponse struct {
	Filename string         `json:"filename"`
	Groups   []LicenseGroup `json:"groups"`
	FullText string         `json:"full_text"`
}

// Manager provides system status, admin auth endpoints, SSH, hostname, and power controls.
type Manager struct {
	cfg                    config.Config
	auth                   *platform.AuthManager
	runner                 platform.CmdRunner
	mcp                    MCPStatusProvider
	embeddedLicenses       string
	logger                 *slog.Logger
	hostnameHelperPath     string
	deviceNameHelperPath   string
	wifiHelperPath         string
	gmediarenderUnitPath   string
	upmpdcliUnitPath       string
	upmpdcliUserConfPath   string
	upmpdcliSystemConfPath string
	shairportConfPath      string
	bluetoothConfPath      string
	hasCmd                 func(string) bool
	hasWifiHardware        func() bool
	checkPortAvailable     func(int) error
	restartService         func(context.Context)
	restartDelay           time.Duration

	mu                 sync.Mutex
	currentPort        int
	appIcon            string
	appIconVersion     string
	deviceName         string
	customIconBytes    []byte
	mockHostname       string
	mockSSHActive      bool
	mockSSHEnabled     bool
	mockWifiAvailable  bool
	mockWifiEnabled    bool
	mockWifiManageable bool
	mockWifiSSID       string
	mockWifiSignal     int
	mockWifiNetworks   []WifiNetwork
}

// NewManager constructs a system Manager.
func NewManager(
	cfg config.Config,
	auth *platform.AuthManager,
	runner platform.CmdRunner,
	mcp MCPStatusProvider,
	embeddedLicenses string,
	logger *slog.Logger,
) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	mgr := &Manager{
		cfg:                    cfg,
		auth:                   auth,
		runner:                 runner,
		mcp:                    mcp,
		embeddedLicenses:       embeddedLicenses,
		logger:                 logger,
		hostnameHelperPath:     defaultHostnameHelperPath,
		deviceNameHelperPath:   defaultDeviceNameHelperPath,
		wifiHelperPath:         defaultWifiHelperPath,
		shairportConfPath:      "/etc/shairport-sync.conf",
		bluetoothConfPath:      "/etc/bluetooth/main.conf",
		upmpdcliSystemConfPath: "/etc/upmpdcli.conf",
		hasCmd:                 defaultHasCmd,
		hasWifiHardware:        defaultHasWifiHardware,
		restartDelay:           300 * time.Millisecond,
		mockSSHActive:          true,
		mockSSHEnabled:         true,
		mockWifiAvailable:      true,
		mockWifiEnabled:        true,
		mockWifiManageable:     true,
		mockWifiSSID:           "MusicBox-5G",
		mockWifiSignal:         88,
		mockWifiNetworks: []WifiNetwork{
			{SSID: "MusicBox-5G", Signal: 88, Security: "WPA2 WPA3", InUse: true, Saved: true},
			{SSID: "HomeWiFi", Signal: 72, Security: "WPA2", InUse: false, Saved: true},
			{SSID: "Studio-Guest", Signal: 54, Security: "WPA2", InUse: false, Saved: false},
		},
	}
	if cfg.Port > 0 {
		mgr.currentPort = cfg.Port
	} else {
		mgr.currentPort = 8000
	}
	mgr.checkPortAvailable = mgr.defaultCheckPortAvailable
	mgr.restartService = mgr.defaultRestartDashboardService
	mgr.appIcon, mgr.appIconVersion, mgr.deviceName = mgr.loadUISettings()
	return mgr
}

// SetMCPProvider attaches an MCPStatusProvider after initialization.
func (m *Manager) SetMCPProvider(mcp MCPStatusProvider) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mcp = mcp
}

// RegisterRoutes mounts all /api/system endpoints onto mux.
func (m *Manager) RegisterRoutes(mux *http.ServeMux) {
	requireAdmin := platform.RequireAdmin(m.auth)

	mux.HandleFunc("GET /api/system/info", m.handleInfo)
	mux.HandleFunc("GET /api/system/licenses", m.handleLicenses)
	mux.HandleFunc("GET /api/system/favicon", m.handleFavicon)
	mux.HandleFunc("GET /api/system/favicon.svg", m.handleFaviconSVG)
	mux.HandleFunc("GET /api/system/icon/custom.png", m.handleCustomIconPNG)
	mux.HandleFunc("GET /api/system/admin/status", m.handleAdminStatus)
	mux.HandleFunc("POST /api/system/admin/login", m.handleAdminLogin)
	mux.HandleFunc("POST /api/system/admin/logout", m.handleAdminLogout)
	mux.Handle("POST /api/system/admin/password", requireAdmin(http.HandlerFunc(m.handleAdminPassword)))
	mux.Handle("POST /api/system/icon", requireAdmin(http.HandlerFunc(m.handleIcon)))
	mux.Handle("POST /api/system/icon/upload", requireAdmin(http.HandlerFunc(m.handleIconUpload)))
	mux.Handle("POST /api/system/port", requireAdmin(http.HandlerFunc(m.handleWebPort)))

	mux.Handle("POST /api/system/ssh",
		platform.RequireCap(m.cfg.Capabilities, config.CapSSHControl)(http.HandlerFunc(m.handleSSH)),
	)
	mux.Handle("GET /api/system/wifi/networks", requireAdmin(http.HandlerFunc(m.handleWifiNetworks)))
	mux.Handle("POST /api/system/wifi",
		platform.RequireCap(m.cfg.Capabilities, config.CapSystemServicesControl)(
			requireAdmin(http.HandlerFunc(m.handleWifi)),
		),
	)
	mux.Handle("POST /api/system/wifi/connect",
		platform.RequireCap(m.cfg.Capabilities, config.CapSystemServicesControl)(
			requireAdmin(http.HandlerFunc(m.handleWifiConnect)),
		),
	)
	mux.Handle("POST /api/system/wifi/disconnect",
		platform.RequireCap(m.cfg.Capabilities, config.CapSystemServicesControl)(
			requireAdmin(http.HandlerFunc(m.handleWifiDisconnect)),
		),
	)
	mux.Handle("POST /api/system/wifi/forget",
		platform.RequireCap(m.cfg.Capabilities, config.CapSystemServicesControl)(
			requireAdmin(http.HandlerFunc(m.handleWifiForget)),
		),
	)
	mux.Handle("POST /api/system/hostname",
		platform.RequireCap(m.cfg.Capabilities, config.CapHostnameControl)(
			requireAdmin(http.HandlerFunc(m.handleHostname)),
		),
	)
	mux.Handle("POST /api/system/device-name", requireAdmin(http.HandlerFunc(m.handleDeviceName)))
	mux.Handle("POST /api/system/reboot",
		platform.RequireCap(m.cfg.Capabilities, config.CapPowerControl)(
			requireAdmin(http.HandlerFunc(m.handleReboot)),
		),
	)
	mux.Handle("POST /api/system/shutdown",
		platform.RequireCap(m.cfg.Capabilities, config.CapPowerControl)(
			requireAdmin(http.HandlerFunc(m.handleShutdown)),
		),
	)
}

func (m *Manager) currentHostname() string {
	m.mu.Lock()
	mockHN := m.mockHostname
	m.mu.Unlock()
	if m.cfg.MockMode && mockHN != "" {
		return mockHN
	}
	hn, err := os.Hostname()
	if err != nil || hn == "" {
		return "musicbox"
	}
	return hn
}

func (m *Manager) mcpState() (bool, int, bool) {
	m.mu.Lock()
	provider := m.mcp
	m.mu.Unlock()
	if provider == nil {
		return false, 8100, false
	}
	return provider.IsEnabled(), provider.Port(), provider.IsAuthEnabled()
}

// GetSystemInfo collects host metrics, network addresses, service states, and server mode capabilities.
func (m *Manager) GetSystemInfo(ctx context.Context) SystemInfo {
	hostname := m.currentHostname()
	osName := "Alpine Linux"
	if !m.cfg.MockMode {
		if raw, err := os.ReadFile("/etc/os-release"); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				if strings.HasPrefix(line, "PRETTY_NAME=") {
					val := strings.TrimPrefix(line, "PRETTY_NAME=")
					val = strings.Trim(strings.TrimSpace(val), `"`)
					if val != "" {
						osName = val
					}
					break
				}
			}
		}
	}

	var uptimeSec uint64
	if bootTime, err := host.BootTimeWithContext(ctx); err == nil {
		nowSec := uint64(time.Now().Unix())
		if nowSec > bootTime {
			uptimeSec = nowSec - bootTime
		}
	}

	cpuPct := 0.0
	if pcts, err := cpu.PercentWithContext(ctx, 0, false); err == nil && len(pcts) > 0 {
		cpuPct = round1(pcts[0])
	}

	var memTotalMB, memUsedMB, memPct float64
	if vm, err := mem.VirtualMemoryWithContext(ctx); err == nil {
		memTotalMB = round1(float64(vm.Total) / (1024 * 1024))
		memUsedMB = round1(float64(vm.Used) / (1024 * 1024))
		memPct = round1(vm.UsedPercent)
	}

	var diskTotalGB, diskUsedGB, diskPct float64
	diskPath := "/"
	if d, err := disk.UsageWithContext(ctx, diskPath); err == nil {
		diskTotalGB = round1(float64(d.Total) / (1024 * 1024 * 1024))
		diskUsedGB = round1(float64(d.Used) / (1024 * 1024 * 1024))
		diskPct = round1(d.UsedPercent)
	}

	ips := collectIPv4Addresses()

	var sshActive, sshEnabled, mdnsActive bool
	if m.cfg.MockMode {
		m.mu.Lock()
		sshActive = m.mockSSHActive
		sshEnabled = m.mockSSHEnabled
		m.mu.Unlock()
		mdnsActive = true
	} else {
		rAct := m.runner.Run(ctx, []string{"rc-service", "sshd", "status"}, platform.CmdOptions{Timeout: 3 * time.Second})
		sshActive = rAct.Code == 0

		rEnb := m.runner.Run(ctx, []string{"rc-update", "show"}, platform.CmdOptions{Timeout: 3 * time.Second})
		if rEnb.Code == 0 {
			sshEnabled = isServiceEnabledInRCUpdate(rEnb.Stdout, "sshd")
		}

		rMdns := m.runner.Run(ctx, []string{"rc-service", "avahi-daemon", "status"}, platform.CmdOptions{Timeout: 3 * time.Second})
		mdnsActive = rMdns.Code == 0
	}

	mcpEnabled, mcpPort, mcpAuthEnabled := m.mcpState()
	wifiAvailable, wifiEnabled, wifiManageable, wifiSSID, wifiSignal := m.getWifiSummary(ctx)
	appPort := m.currentAppPort()

	return SystemInfo{
		Hostname:             hostname,
		DisplayName:          m.CurrentDisplayName(hostname),
		OSName:               osName,
		Uptime:               formatUptime(uptimeSec),
		CPUPercent:           cpuPct,
		CPUTemp:              m.getCPUTemp(ctx),
		MemoryTotalMB:        memTotalMB,
		MemoryUsedMB:         memUsedMB,
		MemoryPercent:        memPct,
		DiskTotalGB:          diskTotalGB,
		DiskUsedGB:           diskUsedGB,
		DiskPercent:          diskPct,
		IPAddresses:          ips,
		SSHActive:            sshActive,
		SSHEnabled:           sshEnabled,
		MCPEnabled:           mcpEnabled,
		MCPPort:              mcpPort,
		MCPAuthEnabled:       mcpAuthEnabled,
		AdminDefaultPassword: m.auth.IsDefaultPassword(),
		MDNSActive:           mdnsActive,
		ServiceUser:          getServiceUser(),
		AppPort:              appPort,
		AppVersion:           config.AppVersion,
		AppIcon:              m.CurrentAppIcon(),
		AppIconVersion:       m.CurrentAppIconVersion(),
		WifiAvailable:        wifiAvailable,
		WifiEnabled:          wifiEnabled,
		WifiManageable:       wifiManageable,
		WifiSSID:             wifiSSID,
		WifiSignal:           wifiSignal,
		ServerMode:           m.cfg.Mode,
		Capabilities:         m.cfg.Capabilities,
	}
}

func (m *Manager) getCPUTemp(ctx context.Context) *float64 {
	if m.cfg.MockMode {
		v := 42.5
		return &v
	}
	if raw, err := os.ReadFile("/sys/class/thermal/thermal_zone0/temp"); err == nil {
		if val, pErr := strconv.ParseFloat(strings.TrimSpace(string(raw)), 64); pErr == nil {
			v := round1(val / 1000.0)
			return &v
		}
	}
	if temps, err := sensors.TemperaturesWithContext(ctx); err == nil {
		for _, t := range temps {
			if t.Temperature > 0 {
				v := round1(t.Temperature)
				return &v
			}
		}
	}
	return nil
}

func (m *Manager) handleInfo(w http.ResponseWriter, r *http.Request) {
	platform.WriteJSON(w, http.StatusOK, m.GetSystemInfo(r.Context()))
}

func strPtr(s string) *string { return &s }

func (m *Manager) handleLicenses(w http.ResponseWriter, r *http.Request) {
	fullText := m.embeddedLicenses
	if m.cfg.BaseDir != "" {
		licPath := filepath.Join(m.cfg.BaseDir, "THIRD_PARTY_LICENSES.md")
		if raw, err := os.ReadFile(licPath); err == nil {
			fullText = string(raw)
		}
	}
	if strings.TrimSpace(fullText) == "" {
		fullText = "THIRD_PARTY_LICENSES.md 파일을 찾을 수 없습니다."
	}

	groups := []LicenseGroup{
		{
			Category: "Go 백엔드 모듈 (go.mod)",
			Items: []LicenseItem{
				{Name: "github.com/google/uuid", License: "BSD-3-Clause", Note: strPtr("v1.6.0")},
				{Name: "github.com/gorilla/websocket", License: "BSD-2-Clause", Note: strPtr("v1.5.3")},
				{Name: "github.com/shirou/gopsutil/v4", License: "BSD-3-Clause", Note: strPtr("v4.25.1")},
			},
		},
		{
			Category: "프론트엔드 라이브러리 (CDN)",
			Items: []LicenseItem{
				{Name: "Vue.js", License: "MIT", Note: strPtr("vue@3.5.13")},
				{Name: "Tailwind CSS", License: "MIT", Note: strPtr("cdn.tailwindcss.com")},
				{Name: "Lucide Icons", License: "ISC", Note: strPtr("lucide@0.469.0 · Feather (MIT) 포함")},
			},
		},
		{
			Category: "연계 시스템 도구 (OS 패키지 / 독립 실행 파일)",
			Items: []LicenseItem{
				{Name: "yt-dlp", License: "Unlicense", Note: strPtr("YouTube 오디오 추출 엔진")},
				{Name: "mpv", License: "GPL-2.0-or-later / LGPL-2.1-or-later", Note: strPtr("유튜브·인터넷 라디오·로컬 오디오 재생 엔진 (별도 OS 프로세스 실행)")},
			},
		},
	}

	platform.WriteJSON(w, http.StatusOK, LicensesResponse{
		Filename: "THIRD_PARTY_LICENSES.md",
		Groups:   groups,
		FullText: fullText,
	})
}

func (m *Manager) handleAdminStatus(w http.ResponseWriter, r *http.Request) {
	token := r.Header.Get("X-Admin-Token")
	platform.WriteJSON(w, http.StatusOK, map[string]bool{
		"authenticated":       m.auth.ValidateToken(token),
		"is_default_password": m.auth.IsDefaultPassword(),
	})
}

func (m *Manager) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	if req.Password == "" {
		platform.WriteError(w, platform.ErrBadRequest("관리자 암호를 입력해주세요."))
		return
	}

	clientIP := platform.ClientIP(r)
	if rateErr := m.auth.CheckRateLimit("admin", clientIP); rateErr != nil {
		platform.WriteError(w, rateErr)
		return
	}

	if !m.auth.VerifyPassword(req.Password) {
		m.auth.RecordAuthFailure(r.Context(), "admin", clientIP)
		platform.WriteError(w, platform.ErrUnauthorized("관리자 암호가 일치하지 않습니다."))
		return
	}

	m.auth.ClearAuthFailures("admin", clientIP)
	tok, err := m.auth.CreateSession()
	if err != nil {
		platform.WriteError(w, platform.ErrInternal("세션 토큰 생성 실패"))
		return
	}
	m.logger.Info("admin session unlocked", "ip", clientIP)
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":              "ok",
		"token":               tok,
		"is_default_password": m.auth.IsDefaultPassword(),
		"expires_in":          int(platform.AdminSessionTTL.Seconds()),
	})
}

func (m *Manager) handleAdminLogout(w http.ResponseWriter, r *http.Request) {
	m.auth.RevokeToken(r.Header.Get("X-Admin-Token"))
	platform.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (m *Manager) handleAdminPassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	if req.CurrentPassword == "" {
		platform.WriteError(w, platform.ErrBadRequest("현재 관리자 암호를 입력해주세요."))
		return
	}

	clientIP := platform.ClientIP(r)
	if rateErr := m.auth.CheckRateLimit("admin", clientIP); rateErr != nil {
		platform.WriteError(w, rateErr)
		return
	}

	if !m.auth.VerifyPassword(req.CurrentPassword) {
		m.auth.RecordAuthFailure(r.Context(), "admin", clientIP)
		platform.WriteError(w, platform.ErrUnauthorized("현재 관리자 암호가 일치하지 않습니다."))
		return
	}

	m.auth.ClearAuthFailures("admin", clientIP)
	if err := m.auth.SetPassword(strings.TrimSpace(req.NewPassword)); err != nil {
		platform.WriteError(w, err)
		return
	}

	m.auth.RevokeAllSessions()
	newTok, err := m.auth.CreateSession()
	if err != nil {
		platform.WriteError(w, platform.ErrInternal("세션 토큰 생성 실패"))
		return
	}
	m.logger.Info("admin password changed", "ip", clientIP)
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":              "ok",
		"token":               newTok,
		"is_default_password": false,
		"message":             "관리자 암호가 변경되었습니다.",
	})
}

func (m *Manager) verifySystemPassword(ctx context.Context, password, clientIP string) error {
	if password == "" {
		return platform.ErrBadRequest("비밀번호를 입력해주세요.")
	}
	if rateErr := m.auth.CheckRateLimit("sudo", clientIP); rateErr != nil {
		return rateErr
	}

	if m.cfg.MockMode {
		expected := os.Getenv("MUSIC_DASHBOARD_MOCK_PASSWORD")
		if expected != "" && subtle.ConstantTimeCompare([]byte(password), []byte(expected)) != 1 {
			m.auth.RecordAuthFailure(ctx, "sudo", clientIP)
			return platform.ErrUnauthorized("비밀번호가 일치하지 않습니다.")
		}
		m.auth.ClearAuthFailures("sudo", clientIP)
		return nil
	}

	res := m.runner.Run(ctx, []string{"sudo", "-k", "-S", "true"}, platform.CmdOptions{
		Input: []byte(password + "\n"),
	})
	if res.Code != 0 {
		m.auth.RecordAuthFailure(ctx, "sudo", clientIP)
		return platform.ErrUnauthorized("비밀번호가 일치하지 않습니다.")
	}
	m.auth.ClearAuthFailures("sudo", clientIP)
	return nil
}

func (m *Manager) handleSSH(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled  bool   `json:"enabled"`
		Password string `json:"password"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	if err := m.verifySystemPassword(r.Context(), req.Password, platform.ClientIP(r)); err != nil {
		platform.WriteError(w, err)
		return
	}

	if m.cfg.MockMode {
		m.mu.Lock()
		m.mockSSHActive = req.Enabled
		m.mockSSHEnabled = req.Enabled
		m.mu.Unlock()
		msg := "SSH가 비활성화되었습니다. (Windows mock)"
		if req.Enabled {
			msg = "SSH가 활성화되었습니다. (Windows mock)"
		}
		platform.WriteJSON(w, http.StatusOK, map[string]any{
			"status":      "ok",
			"message":     msg,
			"ssh_active":  req.Enabled,
			"ssh_enabled": req.Enabled,
		})
		return
	}

	if req.Enabled {
		res := m.runner.Run(r.Context(), []string{"sudo", "-S", "rc-update", "add", "sshd", "default"}, platform.CmdOptions{
			Input: []byte(req.Password + "\n"),
		})
		if res.Code != 0 {
			platform.WriteError(w, platform.ErrInternal(fmt.Sprintf("SSH 자동 실행 등록 실패: %s", res.Stderr)))
			return
		}
		res = m.runner.Run(r.Context(), []string{"sudo", "-S", "rc-service", "sshd", "start"}, platform.CmdOptions{
			Input: []byte(req.Password + "\n"),
		})
		if res.Code != 0 {
			platform.WriteError(w, platform.ErrInternal(fmt.Sprintf("SSH 시작 실패: %s", res.Stderr)))
			return
		}
	} else {
		res := m.runner.Run(r.Context(), []string{"sudo", "-S", "rc-service", "sshd", "stop"}, platform.CmdOptions{
			Input: []byte(req.Password + "\n"),
		})
		if res.Code != 0 {
			platform.WriteError(w, platform.ErrInternal(fmt.Sprintf("SSH 중지 실패: %s", res.Stderr)))
			return
		}
		res = m.runner.Run(r.Context(), []string{"sudo", "-S", "rc-update", "del", "sshd", "default"}, platform.CmdOptions{
			Input: []byte(req.Password + "\n"),
		})
		if res.Code != 0 {
			platform.WriteError(w, platform.ErrInternal(fmt.Sprintf("SSH 자동 실행 해제 실패: %s", res.Stderr)))
			return
		}
	}

	rAct := m.runner.Run(r.Context(), []string{"rc-service", "sshd", "status"}, platform.CmdOptions{})
	isActive := rAct.Code == 0
	rEnb := m.runner.Run(r.Context(), []string{"rc-update", "show"}, platform.CmdOptions{})
	isEnabled := rEnb.Code == 0 && isServiceEnabledInRCUpdate(rEnb.Stdout, "sshd")

	msg := "SSH가 비활성화되었습니다."
	if req.Enabled {
		msg = "SSH가 활성화되었습니다."
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":      "ok",
		"message":     msg,
		"ssh_active":  isActive,
		"ssh_enabled": isEnabled,
	})
}

func (m *Manager) handleHostname(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Hostname string `json:"hostname"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}

	newHostname := strings.ToLower(strings.TrimSpace(req.Hostname))
	if newHostname == "" || !HostnameRegex.MatchString(newHostname) {
		platform.WriteError(w, platform.ErrBadRequest(
			"호스트 이름은 영문 소문자, 숫자, 하이픈(-)만 사용할 수 있으며 1~63자 이내(하이픈으로 시작·끝 불가)여야 합니다.",
		))
		return
	}

	oldHostname := m.currentHostname()
	if strings.EqualFold(newHostname, oldHostname) {
		platform.WriteError(w, platform.ErrBadRequest("현재 호스트 이름과 동일합니다."))
		return
	}

	if m.cfg.MockMode {
		m.mu.Lock()
		m.mockHostname = newHostname
		m.mu.Unlock()
		m.logger.Info("hostname changed (mock)", "old", oldHostname, "new", newHostname)
		platform.WriteJSON(w, http.StatusOK, map[string]any{
			"status":             "ok",
			"hostname":           newHostname,
			"restarted_services": []string{},
			"message":            fmt.Sprintf("호스트 이름이 '%s'(으)로 변경되었습니다. (Windows mock)", newHostname),
		})
		return
	}

	if _, err := os.Stat(m.hostnameHelperPath); err != nil {
		platform.WriteError(w, platform.ErrInternal(
			"호스트 이름 변경 헬퍼(/usr/local/sbin/music-dashboard-set-hostname)가 설치되지 않았습니다. install.sh를 다시 실행하세요.",
		))
		return
	}

	res := m.runner.Run(r.Context(), []string{"sudo", "-n", m.hostnameHelperPath, newHostname}, platform.CmdOptions{})
	if res.Code != 0 {
		platform.WriteError(w, platform.ErrInternal(fmt.Sprintf("호스트 이름 변경 실패: %s", res.Stderr)))
		return
	}

	restarted := []string{}
	rAvahi := m.runner.Run(r.Context(), []string{"rc-service", "avahi-daemon", "status"}, platform.CmdOptions{})
	if rAvahi.Code == 0 {
		restarted = append(restarted, "avahi-daemon")
	}
	if fileExists(m.upmpdcliSystemConfPath) {
		rUpSys := m.runner.Run(r.Context(), []string{"rc-service", "upmpdcli", "status"}, platform.CmdOptions{Timeout: 3 * time.Second})
		if rUpSys.Code == 0 {
			restarted = append(restarted, "upmpdcli")
		}
	}
	if _, upUserRestarted, err := m.updateUserUpmpdcliConfig(r.Context(), newHostname); err != nil {
		m.logger.Warn("failed to update user upmpdcli config on hostname change", "error", err)
	} else if upUserRestarted && !containsString(restarted, "upmpdcli") {
		restarted = append(restarted, "upmpdcli")
	}
	for _, svc := range []string{"shairport-sync", "gmediarender", "upmpdcli"} {
		if svc == "upmpdcli" && containsString(restarted, "upmpdcli") {
			continue
		}
		rUsr := m.runner.Run(r.Context(), []string{"rc-service", "--user", svc, "status"}, platform.CmdOptions{})
		if rUsr.Code == 0 {
			rRst := m.runner.Run(r.Context(), []string{"rc-service", "--user", svc, "restart"}, platform.CmdOptions{})
			if rRst.Code == 0 {
				restarted = append(restarted, svc)
			}
		}
	}

	m.logger.Info("hostname changed", "old", oldHostname, "new", newHostname)
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":             "ok",
		"hostname":           newHostname,
		"restarted_services": restarted,
		"message":            fmt.Sprintf("호스트 이름이 '%s'(으)로 변경되었습니다.", newHostname),
	})
}

func (m *Manager) handleReboot(w http.ResponseWriter, r *http.Request) {
	if m.cfg.MockMode {
		platform.WriteJSON(w, http.StatusOK, map[string]string{
			"status":  "ok",
			"message": "Windows mock: reboot triggered",
		})
		return
	}
	m.logger.Info("system reboot requested by authenticated admin session")
	res := m.runner.Run(r.Context(), []string{"sudo", "reboot"}, platform.CmdOptions{})
	if res.Code != 0 {
		platform.WriteError(w, platform.ErrInternal(fmt.Sprintf("재부팅 명령 실패: %s", res.Stderr)))
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"message": "재부팅을 시작합니다.",
	})
}

func (m *Manager) handleShutdown(w http.ResponseWriter, r *http.Request) {
	if m.cfg.MockMode {
		platform.WriteJSON(w, http.StatusOK, map[string]string{
			"status":  "ok",
			"message": "Windows mock: shutdown triggered",
		})
		return
	}
	m.logger.Info("system shutdown requested by authenticated admin session")
	res := m.runner.Run(r.Context(), []string{"sudo", "poweroff"}, platform.CmdOptions{})
	if res.Code != 0 {
		platform.WriteError(w, platform.ErrInternal(fmt.Sprintf("종료 명령 실패: %s", res.Stderr)))
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"message": "시스템을 종료합니다.",
	})
}

func (m *Manager) currentAppPort() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.currentPort > 0 {
		return m.currentPort
	}
	if m.cfg.Port > 0 {
		return m.cfg.Port
	}
	return 8000
}

func (m *Manager) defaultCheckPortAvailable(port int) error {
	host := strings.TrimSpace(m.cfg.Host)
	addr := fmt.Sprintf(":%d", port)
	if host != "" && host != "0.0.0.0" && host != "::" {
		addr = net.JoinHostPort(host, strconv.Itoa(port))
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return ln.Close()
}

func (m *Manager) defaultRestartDashboardService(ctx context.Context) {
	res := m.runner.Run(ctx, []string{"rc-service", "--user", "music-dashboard", "restart"}, platform.CmdOptions{Timeout: 10 * time.Second, Detached: true})
	if res.Code != 0 {
		m.logger.Warn("failed to restart music-dashboard OpenRC user service after port change", "code", res.Code, "stderr", res.Stderr)
	}
}

func isServiceEnabledInRCUpdate(stdout, service string) bool {
	for _, line := range strings.Split(stdout, "\n") {
		if !strings.Contains(line, "|") {
			continue
		}
		parts := strings.SplitN(line, "|", 2)
		if strings.TrimSpace(parts[0]) == service {
			return true
		}
	}
	return false
}

func (m *Manager) handleWebPort(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Port int `json:"port"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	if req.Port < 1024 || req.Port > 65535 {
		platform.WriteError(w, platform.ErrBadRequest("웹 대시보드 포트 번호는 1024 ~ 65535 사이의 숫자를 입력해주세요."))
		return
	}

	prevPort := m.currentAppPort()
	if req.Port == prevPort {
		platform.WriteError(w, platform.ErrBadRequest("현재 사용 중인 포트와 동일합니다."))
		return
	}

	if m.checkPortAvailable != nil {
		if err := m.checkPortAvailable(req.Port); err != nil {
			platform.WriteError(w, platform.ErrConflict(fmt.Sprintf("포트 %d번이 이미 다른 서비스에서 사용 중입니다.", req.Port)))
			return
		}
	}

	if _, err := WriteWebEnvPort(m.cfg.ConfigDir, req.Port); err != nil {
		platform.WriteError(w, platform.ErrInternal(fmt.Sprintf("포트 설정 저장 실패: %v", err)))
		return
	}

	m.mu.Lock()
	m.currentPort = req.Port
	m.mu.Unlock()

	m.logger.Info("web dashboard port changed", "previous_port", prevPort, "new_port", req.Port)

	if m.cfg.MockMode {
		platform.WriteJSON(w, http.StatusOK, map[string]any{
			"status":        "ok",
			"port":          req.Port,
			"previous_port": prevPort,
			"restarting":    false,
			"message":       fmt.Sprintf("웹 대시보드 포트가 %d번으로 변경되었습니다. (mock)", req.Port),
		})
		return
	}

	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":        "ok",
		"port":          req.Port,
		"previous_port": prevPort,
		"restarting":    true,
		"message":       fmt.Sprintf("웹 대시보드 포트가 %d번으로 변경되었습니다. 서비스를 재시작합니다.", req.Port),
	})
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}

	if m.restartService != nil {
		delay := m.restartDelay
		restartFn := m.restartService
		go func() {
			if delay > 0 {
				time.Sleep(delay)
			}
			restartFn(context.Background())
		}()
	}
}

func collectIPv4Addresses() map[string]string {
	ips := make(map[string]string)
	ifaces, err := net.Interfaces()
	if err != nil {
		return ips
	}
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet.IP == nil {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() {
				continue
			}
			if _, exists := ips[iface.Name]; !exists {
				ips[iface.Name] = ip4.String()
			}
		}
	}
	return ips
}

func getServiceUser() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	if u := os.Getenv("USERNAME"); u != "" {
		return u
	}
	return "user"
}

func formatUptime(seconds uint64) string {
	days := seconds / (24 * 3600)
	hours := (seconds % (24 * 3600)) / 3600
	minutes := (seconds % 3600) / 60
	if days > 0 {
		return fmt.Sprintf("%d일 %d시간 %d분", days, hours, minutes)
	}
	return fmt.Sprintf("%d시간 %d분", hours, minutes)
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}
