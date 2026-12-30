package config

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// AppVersion is the single source of truth for internal application versioning (without leading "v").
var AppVersion = "2.4.1"

// ServerMode defines whether the host allows appliance-wide controls or runs in multi-service shared mode.
type ServerMode string

const (
	ModeDedicated ServerMode = "dedicated"
	ModeShared    ServerMode = "shared"
)

// CapabilityKey identifies host-level capabilities guarded in shared server mode.
type CapabilityKey string

const (
	CapPowerControl          CapabilityKey = "power_control"
	CapHostnameControl       CapabilityKey = "hostname_control"
	CapSSHControl            CapabilityKey = "ssh_control"
	CapAPKUpdates            CapabilityKey = "apk_updates"
	CapUSBMountControl       CapabilityKey = "usb_mount_control"
	CapSystemServicesControl CapabilityKey = "system_services_control"
)

// Capabilities describes which host-level operations are enabled under the active server mode.
type Capabilities struct {
	PowerControl          bool `json:"power_control"`
	HostnameControl       bool `json:"hostname_control"`
	SSHControl            bool `json:"ssh_control"`
	APKUpdates            bool `json:"apk_updates"`
	USBMountControl       bool `json:"usb_mount_control"`
	SystemServicesControl bool `json:"system_services_control"`
}

// DefaultCapabilities returns the default capability set for the given server mode.
func DefaultCapabilities(mode ServerMode) Capabilities {
	if mode == ModeShared {
		return Capabilities{}
	}
	return Capabilities{
		PowerControl:          true,
		HostnameControl:       true,
		SSHControl:            true,
		APKUpdates:            true,
		USBMountControl:       true,
		SystemServicesControl: true,
	}
}

// Allowed reports whether the specified capability key is enabled.
func (c Capabilities) Allowed(key CapabilityKey) bool {
	switch key {
	case CapPowerControl:
		return c.PowerControl
	case CapHostnameControl:
		return c.HostnameControl
	case CapSSHControl:
		return c.SSHControl
	case CapAPKUpdates:
		return c.APKUpdates
	case CapUSBMountControl:
		return c.USBMountControl
	case CapSystemServicesControl:
		return c.SystemServicesControl
	default:
		return false
	}
}

// Config holds runtime configuration for the music-dashboard server.
type Config struct {
	Host         string
	Port         int
	BaseDir      string
	ConfigDir    string
	DataDir      string
	StaticDir    string
	ModeFilePath string
	MockMode     bool
	Mode         ServerMode
	Capabilities Capabilities
	LogLevel     string
}

// LoadOptions specifies optional overrides when constructing a Config.
type LoadOptions struct {
	Host         string
	Port         int
	BaseDir      string
	ConfigDir    string
	DataDir      string
	StaticDir    string
	ModeFilePath string
	MockFlag     bool
	Logger       *slog.Logger
}

type rawCapabilities struct {
	PowerControl          *bool `json:"power_control"`
	HostnameControl       *bool `json:"hostname_control"`
	SSHControl            *bool `json:"ssh_control"`
	APKUpdates            *bool `json:"apk_updates"`
	USBMountControl       *bool `json:"usb_mount_control"`
	SystemServicesControl *bool `json:"system_services_control"`
}

type rawServerModeFile struct {
	Mode         string           `json:"mode"`
	Capabilities *rawCapabilities `json:"capabilities"`
}

// Load resolves paths, logging level, mock mode, and server mode capabilities.
// Priority order for server mode and capabilities: environment variables > server_mode.json > dedicated default.
func Load(opts LoadOptions) Config {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	host := strings.TrimSpace(opts.Host)
	if host == "" {
		host = "0.0.0.0"
	}

	baseDir := strings.TrimSpace(opts.BaseDir)
	if baseDir == "" {
		if wd, err := os.Getwd(); err == nil {
			baseDir = wd
		} else {
			baseDir = "."
		}
	}

	configDir := strings.TrimSpace(opts.ConfigDir)
	if configDir == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			configDir = filepath.Join(home, ".config", "music-dashboard")
		} else {
			configDir = filepath.Join(baseDir, ".config", "music-dashboard")
		}
	}

	port := resolvePort(opts.Port, configDir)

	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir == "" {
		dataDir = filepath.Join(baseDir, "data")
	}

	staticDir := strings.TrimSpace(opts.StaticDir)
	if staticDir == "" {
		staticDir = filepath.Join(baseDir, "static")
	}

	modeFilePath := strings.TrimSpace(opts.ModeFilePath)
	if modeFilePath == "" {
		modeFilePath = filepath.Join(configDir, "server_mode.json")
	}

	logLevel := strings.ToUpper(strings.TrimSpace(os.Getenv("MUSIC_DASHBOARD_LOG_LEVEL")))
	if logLevel == "" {
		logLevel = "INFO"
	}

	mockMode := runtime.GOOS == "windows" || opts.MockFlag
	if !mockMode {
		if envMock, ok := parseBoolEnv("MUSIC_DASHBOARD_MOCK"); ok {
			mockMode = envMock
		}
	}

	mode := ModeDedicated
	caps := DefaultCapabilities(mode)

	if data, err := os.ReadFile(modeFilePath); err == nil {
		var raw rawServerModeFile
		if uErr := json.Unmarshal(data, &raw); uErr != nil {
			logger.Warn("failed to parse server_mode.json, using dedicated defaults", "path", modeFilePath, "error", uErr)
		} else {
			if raw.Mode != "" {
				parsedMode, valid := parseServerMode(raw.Mode)
				if valid {
					mode = parsedMode
					caps = DefaultCapabilities(mode)
				} else {
					logger.Warn("unknown mode in server_mode.json, using dedicated defaults", "mode", raw.Mode)
				}
			}
			if raw.Capabilities != nil {
				applyRawCapabilities(&caps, raw.Capabilities)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		logger.Warn("failed to read server_mode.json, using dedicated defaults", "path", modeFilePath, "error", err)
	}

	if envModeRaw := strings.TrimSpace(os.Getenv("MUSIC_DASHBOARD_MODE")); envModeRaw != "" {
		if envMode, valid := parseServerMode(envModeRaw); valid {
			mode = envMode
			caps = DefaultCapabilities(mode)
		} else {
			logger.Warn("invalid MUSIC_DASHBOARD_MODE, ignoring", "value", envModeRaw)
		}
	}

	applyEnvCapability("MUSIC_DASHBOARD_ALLOW_POWER", &caps.PowerControl)
	applyEnvCapability("MUSIC_DASHBOARD_ALLOW_HOSTNAME", &caps.HostnameControl)
	applyEnvCapability("MUSIC_DASHBOARD_ALLOW_SSH", &caps.SSHControl)
	applyEnvCapability("MUSIC_DASHBOARD_ALLOW_APK_UPDATES", &caps.APKUpdates)
	applyEnvCapability("MUSIC_DASHBOARD_ALLOW_USB_MOUNT", &caps.USBMountControl)
	applyEnvCapability("MUSIC_DASHBOARD_ALLOW_SYSTEM_SERVICES", &caps.SystemServicesControl)

	return Config{
		Host:         host,
		Port:         port,
		BaseDir:      baseDir,
		ConfigDir:    configDir,
		DataDir:      dataDir,
		StaticDir:    staticDir,
		ModeFilePath: modeFilePath,
		MockMode:     mockMode,
		Mode:         mode,
		Capabilities: caps,
		LogLevel:     logLevel,
	}
}

// SetupLogger creates a structured slog.Logger writing to stderr (or out when provided).
func SetupLogger(levelStr string, out ...io.Writer) *slog.Logger {
	w := io.Writer(os.Stderr)
	if len(out) > 0 && out[0] != nil {
		w = out[0]
	}
	lvl := slog.LevelInfo
	switch strings.ToUpper(strings.TrimSpace(levelStr)) {
	case "DEBUG":
		lvl = slog.LevelDebug
	case "WARN", "WARNING":
		lvl = slog.LevelWarn
	case "ERROR":
		lvl = slog.LevelError
	}
	handler := slog.NewTextHandler(w, &slog.HandlerOptions{Level: lvl})
	return slog.New(handler)
}

func parseServerMode(raw string) (ServerMode, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(ModeDedicated):
		return ModeDedicated, true
	case string(ModeShared):
		return ModeShared, true
	default:
		return ModeDedicated, false
	}
}

func applyRawCapabilities(dst *Capabilities, raw *rawCapabilities) {
	if raw.PowerControl != nil {
		dst.PowerControl = *raw.PowerControl
	}
	if raw.HostnameControl != nil {
		dst.HostnameControl = *raw.HostnameControl
	}
	if raw.SSHControl != nil {
		dst.SSHControl = *raw.SSHControl
	}
	if raw.APKUpdates != nil {
		dst.APKUpdates = *raw.APKUpdates
	}
	if raw.USBMountControl != nil {
		dst.USBMountControl = *raw.USBMountControl
	}
	if raw.SystemServicesControl != nil {
		dst.SystemServicesControl = *raw.SystemServicesControl
	}
}

func applyEnvCapability(envKey string, target *bool) {
	if v, ok := parseBoolEnv(envKey); ok {
		*target = v
	}
}

func parseBoolEnv(key string) (bool, bool) {
	raw, exists := os.LookupEnv(key)
	if !exists {
		return false, false
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	default:
		return false, false
	}
}

// ReadWebEnvPort parses APP_PORT from <configDir>/web.env.
// It returns (port, true) only when a valid unprivileged TCP port (1024..65535) is configured.
func ReadWebEnvPort(configDir string) (int, bool) {
	if strings.TrimSpace(configDir) == "" {
		return 0, false
	}
	raw, err := os.ReadFile(filepath.Join(configDir, "web.env"))
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "export ") {
			trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "export "))
		}
		if !strings.HasPrefix(trimmed, "APP_PORT=") {
			continue
		}
		val := strings.TrimSpace(strings.TrimPrefix(trimmed, "APP_PORT="))
		val = strings.Trim(val, `"'`)
		if p, ok := parseValidPort(val); ok {
			return p, true
		}
	}
	return 0, false
}

func resolvePort(explicitPort int, configDir string) int {
	if explicitPort > 0 {
		return explicitPort
	}
	if envPort, ok := parseValidPort(strings.TrimSpace(os.Getenv("APP_PORT"))); ok {
		return envPort
	}
	if filePort, ok := ReadWebEnvPort(configDir); ok {
		return filePort
	}
	return 8000
}

func parseValidPort(raw string) (int, bool) {
	if raw == "" {
		return 0, false
	}
	p, err := strconv.Atoi(raw)
	if err != nil || p < 1024 || p > 65535 {
		return 0, false
	}
	return p, true
}
