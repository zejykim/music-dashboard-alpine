package system

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"music-dashboard/internal/platform"
)

const (
	// DefaultAppIcon is the default Lucide icon ID used in the header and browser favicon.
	DefaultAppIcon = "music"
	// CustomAppIcon identifies a user-uploaded custom PNG icon.
	CustomAppIcon = "custom"
	// DefaultFaviconBg is the fallback flat accent background color used for preset SVG favicons.
	DefaultFaviconBg = "#D92638"

	uiSettingsFilename = "ui_settings.json"
	customIconFilename = "custom_icon.png"
	maxCustomIconBytes = 512 * 1024
)

var faviconHexColorRegex = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

type uiSettingsFile struct {
	AppIcon     string `json:"app_icon"`
	IconVersion string `json:"icon_version,omitempty"`
	DeviceName  string `json:"device_name,omitempty"`
}

var appIconSVGPaths = map[string]string{
	"music":      `<path d="M9 18V5l12-2v13" /><circle cx="6" cy="18" r="3" /><circle cx="18" cy="16" r="3" />`,
	"headphones": `<path d="M3 14h3a2 2 0 0 1 2 2v3a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-7a9 9 0 0 1 18 0v7a2 2 0 0 1-2 2h-1a2 2 0 0 1-2-2v-3a2 2 0 0 1 2-2h3" />`,
	"speaker":    `<rect width="16" height="20" x="4" y="2" rx="2" /><path d="M12 6h.01" /><circle cx="12" cy="14" r="4" /><path d="M12 14h.01" />`,
	"radio":      `<path d="M4.9 19.1C1 15.2 1 8.8 4.9 4.9" /><path d="M7.8 16.2c-2.3-2.3-2.3-6.1 0-8.5" /><circle cx="12" cy="12" r="2" /><path d="M16.2 7.8c2.3 2.3 2.3 6.1 0 8.5" /><path d="M19.1 4.9C23 8.8 23 15.1 19.1 19" />`,
	"disc":       `<circle cx="12" cy="12" r="10" /><circle cx="12" cy="12" r="2" />`,
	"mic":        `<path d="M12 2a3 3 0 0 0-3 3v7a3 3 0 0 0 6 0V5a3 3 0 0 0-3-3Z" /><path d="M19 10v2a7 7 0 0 1-14 0v-2" /><line x1="12" x2="12" y1="19" y2="22" />`,
	"volume-2":   `<path d="M11 4.702a.705.705 0 0 0-1.203-.498L6.413 7.587A1.4 1.4 0 0 1 5.416 8H3a1 1 0 0 0-1 1v6a1 1 0 0 0 1 1h2.416a1.4 1.4 0 0 1 .997.413l3.383 3.384A.705.705 0 0 0 11 19.298z" /><path d="M16 9a5 5 0 0 1 0 6" /><path d="M19.364 18.364a9 9 0 0 0 0-12.728" />`,
	"home":       `<path d="M15 21v-8a1 1 0 0 0-1-1h-4a1 1 0 0 0-1 1v8" /><path d="M3 10a2 2 0 0 1 .709-1.528l7-5.999a2 2 0 0 1 2.582 0l7 5.999A2 2 0 0 1 21 10v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z" />`,
	"tv":         `<rect width="20" height="15" x="2" y="7" rx="2" ry="2" /><polyline points="17 2 12 7 7 2" />`,
	"coffee":     `<path d="M10 2v2" /><path d="M14 2v2" /><path d="M16 8a1 1 0 0 1 1 1v8a4 4 0 0 1-4 4H7a4 4 0 0 1-4-4V9a1 1 0 0 1 1-1h14a4 4 0 1 1 0 8h-1" /><path d="M6 2v2" />`,
	"star":       `<path d="M11.525 2.295a.53.53 0 0 1 .95 0l2.31 4.679a2.123 2.123 0 0 0 1.595 1.16l5.166.756a.53.53 0 0 1 .294.904l-3.736 3.638a2.123 2.123 0 0 0-.611 1.878l.882 5.14a.53.53 0 0 1-.771.56l-4.618-2.428a2.122 2.122 0 0 0-1.973 0L6.396 21.01a.53.53 0 0 1-.77-.56l.881-5.139a2.122 2.122 0 0 0-.611-1.879L2.16 9.795a.53.53 0 0 1 .294-.906l5.165-.755a2.122 2.122 0 0 0 1.597-1.16z" />`,
	"heart":      `<path d="M19 14c1.49-1.46 3-3.21 3-5.5A5.5 5.5 0 0 0 16.5 3c-1.76 0-3 .5-4.5 2-1.5-1.5-2.74-2-4.5-2A5.5 5.5 0 0 0 2 8.5c0 2.3 1.5 4.05 3 5.5l7 7Z" />`,
}

// IsValidAppIcon reports whether id is a supported preset app icon.
func IsValidAppIcon(id string) bool {
	_, ok := appIconSVGPaths[strings.TrimSpace(id)]
	return ok
}

// NormalizeFaviconBg validates a #RRGGBB hex color and falls back to DefaultFaviconBg.
func NormalizeFaviconBg(bg string) string {
	clean := strings.TrimSpace(bg)
	if faviconHexColorRegex.MatchString(clean) {
		return clean
	}
	return DefaultFaviconBg
}

// RenderFaviconSVG renders a 64x64 flat SVG favicon using DefaultFaviconBg and the preset icon.
func RenderFaviconSVG(iconID string) string {
	return RenderFaviconSVGWithColor(iconID, DefaultFaviconBg)
}

// RenderFaviconSVGWithColor renders a 64x64 flat SVG favicon with a validated #RRGGBB background color.
func RenderFaviconSVGWithColor(iconID, bgColor string) string {
	clean := strings.TrimSpace(iconID)
	inner, ok := appIconSVGPaths[clean]
	if !ok {
		inner = appIconSVGPaths[DefaultAppIcon]
	}
	fill := NormalizeFaviconBg(bgColor)
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64">
  <rect x="2" y="2" width="60" height="60" rx="16" fill="%s" />
  <g transform="translate(14,14) scale(1.5)" fill="none" stroke="#ffffff" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
    %s
  </g>
</svg>
`, fill, inner)
}

func (m *Manager) uiSettingsPath() string {
	if strings.TrimSpace(m.cfg.ConfigDir) == "" {
		return ""
	}
	return filepath.Join(m.cfg.ConfigDir, uiSettingsFilename)
}

func (m *Manager) customIconPath() string {
	if strings.TrimSpace(m.cfg.ConfigDir) == "" {
		return ""
	}
	return filepath.Join(m.cfg.ConfigDir, customIconFilename)
}

func (m *Manager) loadUISettings() (string, string, string) {
	p := m.uiSettingsPath()
	if p == "" {
		return DefaultAppIcon, "", ""
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return DefaultAppIcon, "", ""
	}
	var parsed uiSettingsFile
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return DefaultAppIcon, "", ""
	}
	deviceName := ""
	if strings.TrimSpace(parsed.DeviceName) != "" {
		if validName, vErr := ValidateDeviceName(parsed.DeviceName); vErr == nil {
			deviceName = validName
		}
	}
	clean := strings.TrimSpace(parsed.AppIcon)
	ver := strings.TrimSpace(parsed.IconVersion)
	if clean == CustomAppIcon {
		cp := m.customIconPath()
		if cp != "" {
			if info, statErr := os.Stat(cp); statErr == nil && info.Size() > 0 {
				if ver == "" {
					ver = fmt.Sprintf("%d", info.ModTime().UnixMilli())
				}
				return CustomAppIcon, ver, deviceName
			}
		}
		return DefaultAppIcon, "", deviceName
	}
	if IsValidAppIcon(clean) {
		return clean, ver, deviceName
	}
	return DefaultAppIcon, "", deviceName
}

func (m *Manager) persistUISettings(appIcon, iconVersion, deviceName string) error {
	p := m.uiSettingsPath()
	if p == "" {
		return nil
	}
	return platform.WriteJSONAtomic(p, uiSettingsFile{
		AppIcon:     appIcon,
		IconVersion: iconVersion,
		DeviceName:  deviceName,
	}, 0o600)
}

// CurrentAppIcon returns the currently configured preset icon ID or CustomAppIcon.
func (m *Manager) CurrentAppIcon() string {
	m.mu.Lock()
	icon := m.appIcon
	m.mu.Unlock()
	if icon == CustomAppIcon || IsValidAppIcon(icon) {
		return icon
	}
	return DefaultAppIcon
}

// CurrentAppIconVersion returns the cache-busting version string of the active icon.
func (m *Manager) CurrentAppIconVersion() string {
	m.mu.Lock()
	ver := m.appIconVersion
	m.mu.Unlock()
	return ver
}

// SetAppIcon validates, persists, and updates the active preset app icon ID.
func (m *Manager) SetAppIcon(iconID string) error {
	clean := strings.TrimSpace(iconID)
	if !IsValidAppIcon(clean) {
		return platform.ErrBadRequest("지원하지 않는 아이콘입니다.")
	}
	ver := fmt.Sprintf("%d", time.Now().UnixMilli())
	m.mu.Lock()
	deviceName := m.deviceName
	m.mu.Unlock()
	if err := m.persistUISettings(clean, ver, deviceName); err != nil {
		return platform.ErrInternal(fmt.Sprintf("아이콘 설정 저장 실패: %v", err))
	}
	if cp := m.customIconPath(); cp != "" {
		_ = os.Remove(cp)
	}
	m.mu.Lock()
	m.appIcon = clean
	m.appIconVersion = ver
	m.customIconBytes = nil
	m.mu.Unlock()
	return nil
}

// SetCustomIcon validates, persists, and activates a custom PNG icon.
func (m *Manager) SetCustomIcon(pngBytes []byte) error {
	if len(pngBytes) == 0 || len(pngBytes) > maxCustomIconBytes {
		return platform.ErrBadRequest("이미지 크기는 512KB 이하여야 합니다.")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(pngBytes))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 1024 || cfg.Height > 1024 {
		return platform.ErrBadRequest("유효한 PNG 이미지 파일만 업로드할 수 있습니다.")
	}
	ver := fmt.Sprintf("%d", time.Now().UnixMilli())
	m.mu.Lock()
	deviceName := m.deviceName
	m.mu.Unlock()
	if cp := m.customIconPath(); cp != "" {
		if err := platform.WriteFileAtomic(cp, pngBytes, 0o600); err != nil {
			return platform.ErrInternal(fmt.Sprintf("커스텀 아이콘 저장 실패: %v", err))
		}
	}
	if err := m.persistUISettings(CustomAppIcon, ver, deviceName); err != nil {
		return platform.ErrInternal(fmt.Sprintf("아이콘 설정 저장 실패: %v", err))
	}
	copied := append([]byte(nil), pngBytes...)
	m.mu.Lock()
	m.appIcon = CustomAppIcon
	m.appIconVersion = ver
	m.customIconBytes = copied
	m.mu.Unlock()
	return nil
}

// CustomIconPNG returns the active custom PNG bytes when CustomAppIcon is active.
func (m *Manager) CustomIconPNG() ([]byte, bool) {
	if m.CurrentAppIcon() != CustomAppIcon {
		return nil, false
	}
	if cp := m.customIconPath(); cp != "" {
		if data, err := os.ReadFile(cp); err == nil && len(data) > 0 {
			return data, true
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.customIconBytes) == 0 {
		return nil, false
	}
	return append([]byte(nil), m.customIconBytes...), true
}

// FaviconSVG returns the SVG favicon markup for overrideIcon (if valid) or the active preset icon.
func (m *Manager) FaviconSVG(overrideIcon string) string {
	return m.FaviconSVGWithColor(overrideIcon, DefaultFaviconBg)
}

// FaviconSVGWithColor returns the SVG favicon markup using a validated #RRGGBB background color.
func (m *Manager) FaviconSVGWithColor(overrideIcon, bgColor string) string {
	clean := strings.TrimSpace(overrideIcon)
	if IsValidAppIcon(clean) {
		return RenderFaviconSVGWithColor(clean, bgColor)
	}
	return RenderFaviconSVGWithColor(m.CurrentAppIcon(), bgColor)
}

func writeNoCacheHeaders(w http.ResponseWriter, contentType string) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Expires", "0")
}

func (m *Manager) handleFaviconSVG(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	svg := m.FaviconSVGWithColor(q.Get("icon"), q.Get("bg"))
	writeNoCacheHeaders(w, "image/svg+xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(svg))
}

func (m *Manager) handleFavicon(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	override := strings.TrimSpace(q.Get("icon"))
	bg := q.Get("bg")
	if IsValidAppIcon(override) {
		writeNoCacheHeaders(w, "image/svg+xml; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(RenderFaviconSVGWithColor(override, bg)))
		return
	}
	if data, ok := m.CustomIconPNG(); ok {
		writeNoCacheHeaders(w, "image/png")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
		return
	}
	writeNoCacheHeaders(w, "image/svg+xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(RenderFaviconSVGWithColor(m.CurrentAppIcon(), bg)))
}

func (m *Manager) handleCustomIconPNG(w http.ResponseWriter, r *http.Request) {
	data, ok := m.CustomIconPNG()
	if !ok {
		platform.WriteError(w, platform.ErrNotFound("커스텀 아이콘이 설정되어 있지 않습니다."))
		return
	}
	writeNoCacheHeaders(w, "image/png")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (m *Manager) handleIcon(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Icon string `json:"icon"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	if err := m.SetAppIcon(req.Icon); err != nil {
		platform.WriteError(w, err)
		return
	}
	clean := m.CurrentAppIcon()
	m.logger.Info("app icon changed", "icon", clean)
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":           "ok",
		"app_icon":         clean,
		"app_icon_version": m.CurrentAppIconVersion(),
		"message":          "아이콘이 변경되었습니다.",
	})
}

func (m *Manager) handleIconUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxCustomIconBytes+64*1024)
	if err := r.ParseMultipartForm(maxCustomIconBytes + 32*1024); err != nil {
		platform.WriteError(w, platform.ErrBadRequest("이미지 크기가 512KB를 초과했거나 요청 형식이 올바르지 않습니다."))
		return
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		platform.WriteError(w, platform.ErrBadRequest("업로드할 이미지 파일(file)이 필요합니다."))
		return
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxCustomIconBytes+1))
	if err != nil {
		platform.WriteError(w, platform.ErrBadRequest("이미지 파일을 읽지 못했습니다."))
		return
	}
	if err := m.SetCustomIcon(data); err != nil {
		platform.WriteError(w, err)
		return
	}
	m.logger.Info("custom app icon uploaded", "bytes", len(data))
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":           "ok",
		"app_icon":         CustomAppIcon,
		"app_icon_version": m.CurrentAppIconVersion(),
		"message":          "커스텀 아이콘이 적용되었습니다.",
	})
}
