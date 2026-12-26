package system

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"music-dashboard/internal/platform"
)

// WifiNetwork represents a visible or active Wi-Fi network returned by nmcli.
type WifiNetwork struct {
	SSID     string `json:"ssid"`
	Signal   int    `json:"signal"`
	Security string `json:"security"`
	InUse    bool   `json:"in_use"`
	Saved    bool   `json:"saved"`
}

// WifiNetworksResponse matches GET /api/system/wifi/networks.
type WifiNetworksResponse struct {
	Available    bool          `json:"available"`
	Enabled      bool          `json:"enabled"`
	Manageable   bool          `json:"manageable"`
	ActiveSSID   string        `json:"active_ssid"`
	ActiveSignal int           `json:"active_signal"`
	Networks     []WifiNetwork `json:"networks"`
}

func defaultHasCmd(name string) bool {
	if _, err := exec.LookPath(name); err == nil {
		return true
	}
	for _, prefix := range []string{"/usr/bin", "/usr/sbin", "/bin", "/sbin"} {
		if _, err := os.Stat(filepath.Join(prefix, name)); err == nil {
			return true
		}
	}
	return false
}

func defaultHasWifiHardware() bool {
	if entries, err := os.ReadDir("/sys/class/ieee80211"); err == nil && len(entries) > 0 {
		return true
	}
	if matches, err := filepath.Glob("/sys/class/net/*/wireless"); err == nil && len(matches) > 0 {
		return true
	}
	return false
}

func (m *Manager) hasWifiHelper() bool {
	if strings.TrimSpace(m.wifiHelperPath) == "" {
		return false
	}
	info, err := os.Stat(m.wifiHelperPath)
	return err == nil && !info.IsDir()
}

// splitNmcliTerse splits a single `nmcli -t` line on unescaped ':' and unescapes '\:' and '\\'.
func splitNmcliTerse(line string) []string {
	var fields []string
	var cur strings.Builder
	escaped := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' {
			escaped = true
			continue
		}
		if ch == ':' {
			fields = append(fields, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if escaped {
		cur.WriteByte('\\')
	}
	fields = append(fields, cur.String())
	return fields
}

func parseRfkillWifi(out string) (present bool, enabled bool) {
	lower := strings.ToLower(out)
	if !strings.Contains(lower, "wireless lan") && !strings.Contains(lower, "soft blocked:") {
		return false, false
	}

	var blocks []string
	var cur strings.Builder
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") && cur.Len() > 0 {
			blocks = append(blocks, cur.String())
			cur.Reset()
		}
		cur.WriteString(line)
		cur.WriteByte('\n')
	}
	if cur.Len() > 0 {
		blocks = append(blocks, cur.String())
	}

	for _, blk := range blocks {
		bLower := strings.ToLower(blk)
		if !strings.Contains(bLower, "wireless lan") && !strings.Contains(bLower, "soft blocked:") {
			continue
		}
		present = true
		softNo := strings.Contains(bLower, "soft blocked: no")
		hardNo := !strings.Contains(bLower, "hard blocked: yes")
		if softNo && hardNo {
			enabled = true
		}
	}
	return present, enabled
}

func isWifiIfaceUp() bool {
	matches, err := filepath.Glob("/sys/class/net/*/wireless")
	if err != nil {
		return false
	}
	for _, m := range matches {
		flagsPath := filepath.Join(filepath.Dir(m), "flags")
		raw, err := os.ReadFile(flagsPath)
		if err != nil {
			continue
		}
		val, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 0, 64)
		if err == nil && (val&0x1) != 0 {
			return true
		}
	}
	return false
}

func isSudoAuthError(res platform.CmdResult) bool {
	combined := strings.ToLower(res.Stderr + " " + res.Stdout)
	return strings.Contains(combined, "password is required") ||
		strings.Contains(combined, "a terminal is required") ||
		strings.Contains(combined, "not allowed")
}

func (m *Manager) getWifiStatus(ctx context.Context) (available bool, enabled bool) {
	avail, enb, _, _, _ := m.getWifiSummary(ctx)
	return avail, enb
}

func (m *Manager) getWifiSummary(ctx context.Context) (available bool, enabled bool, manageable bool, activeSSID string, activeSignal int) {
	if m.cfg.MockMode {
		m.mu.Lock()
		avail := m.mockWifiAvailable
		enb := m.mockWifiEnabled
		mng := m.mockWifiManageable
		ssid := m.mockWifiSSID
		sig := m.mockWifiSignal
		m.mu.Unlock()
		if !avail || !enb {
			return avail, false, mng && avail, "", 0
		}
		return avail, enb, mng, ssid, sig
	}

	hwPresent := false
	if m.hasWifiHardware != nil {
		hwPresent = m.hasWifiHardware()
	}

	nmcliReady := false
	if m.hasCmd != nil && m.hasCmd("nmcli") {
		res := m.runner.Run(ctx, []string{"nmcli", "radio", "wifi"}, platform.CmdOptions{Timeout: 3 * time.Second})
		if res.Code == 0 {
			out := strings.ToLower(strings.TrimSpace(res.Stdout))
			switch out {
			case "enabled":
				nmcliReady = true
				if hwPresent {
					available = true
					enabled = true
					manageable = true
				}
			case "disabled":
				nmcliReady = true
				if hwPresent {
					available = true
					enabled = false
					manageable = true
				}
			}
		}
	}

	if !available && m.hasCmd != nil && m.hasCmd("rfkill") {
		res := m.runner.Run(ctx, []string{"rfkill", "list", "wifi"}, platform.CmdOptions{Timeout: 3 * time.Second})
		if res.Code == 0 {
			if present, rfEnabled := parseRfkillWifi(res.Stdout); present {
				available = true
				enabled = rfEnabled
				manageable = nmcliReady
			}
		}
	}

	if !available {
		if !hwPresent {
			return false, false, false, "", 0
		}
		available = true
		enabled = isWifiIfaceUp()
		manageable = nmcliReady
	}

	if enabled && manageable {
		resList := m.runner.Run(ctx, []string{"nmcli", "-t", "-f", "IN-USE,SSID,SIGNAL", "device", "wifi", "list", "--rescan", "no"}, platform.CmdOptions{Timeout: 3 * time.Second})
		if resList.Code == 0 && resList.Stdout != "" {
			for _, line := range strings.Split(resList.Stdout, "\n") {
				line = strings.TrimRight(line, "\r")
				if line == "" {
					continue
				}
				fields := splitNmcliTerse(line)
				if len(fields) >= 3 && strings.TrimSpace(fields[0]) == "*" {
					activeSSID = fields[1]
					if sig, err := strconv.Atoi(strings.TrimSpace(fields[2])); err == nil {
						activeSignal = sig
					}
					break
				}
			}
		}
	}

	return available, enabled, manageable, activeSSID, activeSignal
}

func sortWifiNetworks(nets []WifiNetwork) {
	sort.Slice(nets, func(i, j int) bool {
		if nets[i].InUse != nets[j].InUse {
			return nets[i].InUse
		}
		if nets[i].Saved != nets[j].Saved {
			return nets[i].Saved
		}
		if nets[i].Signal != nets[j].Signal {
			return nets[i].Signal > nets[j].Signal
		}
		return strings.ToLower(nets[i].SSID) < strings.ToLower(nets[j].SSID)
	})
}

func (m *Manager) listWifiNetworks(ctx context.Context, rescan bool) (WifiNetworksResponse, error) {
	if m.cfg.MockMode {
		m.mu.Lock()
		avail := m.mockWifiAvailable
		enb := m.mockWifiEnabled
		mng := m.mockWifiManageable
		ssid := m.mockWifiSSID
		sig := m.mockWifiSignal
		nets := make([]WifiNetwork, len(m.mockWifiNetworks))
		copy(nets, m.mockWifiNetworks)
		m.mu.Unlock()

		if !avail || !enb || !mng {
			return WifiNetworksResponse{
				Available:  avail,
				Enabled:    enb,
				Manageable: mng && avail,
				Networks:   []WifiNetwork{},
			}, nil
		}
		sortWifiNetworks(nets)
		return WifiNetworksResponse{
			Available:    avail,
			Enabled:      enb,
			Manageable:   mng,
			ActiveSSID:   ssid,
			ActiveSignal: sig,
			Networks:     nets,
		}, nil
	}

	avail, enb, mng, activeSSID, activeSignal := m.getWifiSummary(ctx)
	resp := WifiNetworksResponse{
		Available:    avail,
		Enabled:      enb,
		Manageable:   mng,
		ActiveSSID:   activeSSID,
		ActiveSignal: activeSignal,
		Networks:     []WifiNetwork{},
	}
	if !avail || !enb || !mng {
		return resp, nil
	}

	if rescan {
		if m.hasWifiHelper() {
			m.runner.Run(ctx, []string{"sudo", "-n", m.wifiHelperPath, "rescan"}, platform.CmdOptions{Timeout: 8 * time.Second})
		} else if m.hasCmd != nil && m.hasCmd("nmcli") {
			m.runner.Run(ctx, []string{"nmcli", "device", "wifi", "rescan"}, platform.CmdOptions{Timeout: 8 * time.Second})
		}
	}

	savedSSIDs := make(map[string]struct{})
	resConns := m.runner.Run(ctx, []string{"nmcli", "-t", "-f", "UUID,TYPE", "connection", "show"}, platform.CmdOptions{Timeout: 3 * time.Second})
	if resConns.Code == 0 && resConns.Stdout != "" {
		for _, line := range strings.Split(resConns.Stdout, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			fields := splitNmcliTerse(line)
			if len(fields) >= 2 && fields[1] == "802-11-wireless" && fields[0] != "" {
				resSSID := m.runner.Run(ctx, []string{"nmcli", "-g", "802-11-wireless.ssid", "connection", "show", "uuid", fields[0]}, platform.CmdOptions{Timeout: 2 * time.Second})
				if resSSID.Code == 0 {
					s := strings.TrimSpace(resSSID.Stdout)
					if s != "" {
						savedSSIDs[s] = struct{}{}
					}
				}
			}
		}
	}

	resList := m.runner.Run(ctx, []string{"nmcli", "-t", "-f", "IN-USE,SSID,SIGNAL,SECURITY", "device", "wifi", "list", "--rescan", "no"}, platform.CmdOptions{Timeout: 5 * time.Second})
	if resList.Code != 0 {
		detail := strings.TrimSpace(resList.Stderr)
		if detail == "" {
			detail = strings.TrimSpace(resList.Stdout)
		}
		return resp, platform.ErrInternal(fmt.Sprintf("주변 Wi-Fi 목록 조회 실패: %s", detail))
	}

	bySSID := make(map[string]WifiNetwork)
	for _, line := range strings.Split(resList.Stdout, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		fields := splitNmcliTerse(line)
		if len(fields) < 4 {
			continue
		}
		ssid := fields[1]
		if strings.TrimSpace(ssid) == "" {
			continue
		}
		inUse := strings.TrimSpace(fields[0]) == "*"
		sig, _ := strconv.Atoi(strings.TrimSpace(fields[2]))
		sec := strings.TrimSpace(fields[3])
		if sec == "--" {
			sec = ""
		}
		_, isSaved := savedSSIDs[ssid]

		if existing, exists := bySSID[ssid]; exists {
			existing.InUse = existing.InUse || inUse
			existing.Saved = existing.Saved || isSaved
			if sig > existing.Signal {
				existing.Signal = sig
			}
			if existing.Security == "" && sec != "" {
				existing.Security = sec
			}
			bySSID[ssid] = existing
		} else {
			bySSID[ssid] = WifiNetwork{
				SSID:     ssid,
				Signal:   sig,
				Security: sec,
				InUse:    inUse,
				Saved:    isSaved,
			}
		}
	}

	nets := make([]WifiNetwork, 0, len(bySSID))
	for _, n := range bySSID {
		nets = append(nets, n)
	}
	sortWifiNetworks(nets)
	resp.Networks = nets
	return resp, nil
}

func validateWifiSSID(ssid string) error {
	if strings.TrimSpace(ssid) == "" {
		return platform.ErrBadRequest("Wi-Fi 이름(SSID)을 입력해주세요.")
	}
	if len(ssid) > 64 {
		return platform.ErrBadRequest("Wi-Fi 이름(SSID)이 너무 깁니다.")
	}
	if strings.ContainsAny(ssid, "\r\n\x00") {
		return platform.ErrBadRequest("유효하지 않은 Wi-Fi 이름(SSID)입니다.")
	}
	return nil
}

func (m *Manager) wifiSummaryPayload(ctx context.Context, message string) map[string]any {
	avail, enb, mng, ssid, sig := m.getWifiSummary(ctx)
	return map[string]any{
		"status":          "ok",
		"wifi_available":  avail,
		"wifi_enabled":    enb,
		"wifi_manageable": mng,
		"wifi_ssid":       ssid,
		"wifi_signal":     sig,
		"message":         message,
	}
}

func (m *Manager) handleWifi(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}

	if m.cfg.MockMode {
		m.mu.Lock()
		avail := m.mockWifiAvailable
		if avail {
			m.mockWifiEnabled = req.Enabled
		}
		m.mu.Unlock()
		if !avail {
			platform.WriteError(w, platform.ErrBadRequest("이 시스템에서는 Wi-Fi 장치가 감지되지 않습니다."))
			return
		}
		msg := "Wi-Fi가 꺼졌습니다. (Windows mock)"
		if req.Enabled {
			msg = "Wi-Fi가 켜졌습니다. (Windows mock)"
		}
		platform.WriteJSON(w, http.StatusOK, m.wifiSummaryPayload(r.Context(), msg))
		return
	}

	ctx := r.Context()
	avail, _ := m.getWifiStatus(ctx)
	if !avail {
		platform.WriteError(w, platform.ErrBadRequest("이 시스템에서는 Wi-Fi 장치가 감지되지 않습니다."))
		return
	}

	hasHelper := m.hasWifiHelper()
	hasNmcli := m.hasCmd != nil && m.hasCmd("nmcli")
	hasRfkill := m.hasCmd != nil && m.hasCmd("rfkill")
	if !hasHelper && !hasNmcli && !hasRfkill {
		platform.WriteError(w, platform.ErrInternal("Wi-Fi 제어 도구(nmcli 또는 rfkill)가 설치되어 있지 않습니다."))
		return
	}

	nmcliState := "off"
	rfkillAction := "block"
	if req.Enabled {
		nmcliState = "on"
		rfkillAction = "unblock"
	}

	var lastRes platform.CmdResult
	succeeded := false

	if hasHelper {
		lastRes = m.runner.Run(ctx, []string{"sudo", "-n", m.wifiHelperPath, "radio", nmcliState}, platform.CmdOptions{Timeout: 5 * time.Second})
		if lastRes.Code == 0 {
			succeeded = true
		}
	}

	if !succeeded {
		nmcliReady := false
		if hasNmcli {
			probe := m.runner.Run(ctx, []string{"nmcli", "radio", "wifi"}, platform.CmdOptions{Timeout: 3 * time.Second})
			nmcliReady = probe.Code == 0
		}

		if nmcliReady {
			lastRes = m.runner.Run(ctx, []string{"sudo", "-n", "nmcli", "radio", "wifi", nmcliState}, platform.CmdOptions{Timeout: 5 * time.Second})
			if lastRes.Code == 0 {
				succeeded = true
			} else {
				directRes := m.runner.Run(ctx, []string{"nmcli", "radio", "wifi", nmcliState}, platform.CmdOptions{Timeout: 5 * time.Second})
				if directRes.Code == 0 {
					succeeded = true
				} else {
					lastRes = directRes
				}
			}
		}
	}

	if !succeeded && hasRfkill {
		rfRes := m.runner.Run(ctx, []string{"sudo", "-n", "rfkill", rfkillAction, "wifi"}, platform.CmdOptions{Timeout: 5 * time.Second})
		lastRes = rfRes
		if rfRes.Code == 0 {
			succeeded = true
		}
	}

	if !succeeded {
		if isSudoAuthError(lastRes) {
			platform.WriteError(w, platform.ErrInternal("Wi-Fi 제어 권한(sudoers)이 필요합니다. ./install.sh를 다시 실행해 권한을 갱신하세요."))
			return
		}
		detail := strings.TrimSpace(lastRes.Stderr)
		if detail == "" {
			detail = strings.TrimSpace(lastRes.Stdout)
		}
		platform.WriteError(w, platform.ErrInternal(fmt.Sprintf("Wi-Fi 상태 변경 실패: %s", detail)))
		return
	}

	_, nextEnabled, _, _, _ := m.getWifiSummary(ctx)
	msg := "Wi-Fi가 꺼졌습니다."
	if nextEnabled {
		msg = "Wi-Fi가 켜졌습니다."
	}
	m.logger.Info("wifi state changed", "requested", req.Enabled, "enabled", nextEnabled)
	platform.WriteJSON(w, http.StatusOK, m.wifiSummaryPayload(ctx, msg))
}

func (m *Manager) handleWifiNetworks(w http.ResponseWriter, r *http.Request) {
	rescan := r.URL.Query().Get("rescan") == "1" || strings.EqualFold(r.URL.Query().Get("rescan"), "true")
	resp, err := m.listWifiNetworks(r.Context(), rescan)
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, resp)
}

func (m *Manager) handleWifiConnect(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SSID     string `json:"ssid"`
		Password string `json:"password"`
		Hidden   bool   `json:"hidden"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	if err := validateWifiSSID(req.SSID); err != nil {
		platform.WriteError(w, err)
		return
	}
	if strings.ContainsAny(req.Password, "\r\n\x00") {
		platform.WriteError(w, platform.ErrBadRequest("유효하지 않은 Wi-Fi 비밀번호 형식입니다."))
		return
	}

	if m.cfg.MockMode {
		m.mu.Lock()
		avail := m.mockWifiAvailable
		enb := m.mockWifiEnabled
		if avail && enb {
			m.mockWifiSSID = req.SSID
			m.mockWifiSignal = 82
			found := false
			for i := range m.mockWifiNetworks {
				if m.mockWifiNetworks[i].SSID == req.SSID {
					m.mockWifiNetworks[i].InUse = true
					m.mockWifiNetworks[i].Saved = true
					m.mockWifiSignal = m.mockWifiNetworks[i].Signal
					found = true
				} else {
					m.mockWifiNetworks[i].InUse = false
				}
			}
			if !found {
				sec := ""
				if req.Password != "" {
					sec = "WPA2"
				}
				m.mockWifiNetworks = append(m.mockWifiNetworks, WifiNetwork{
					SSID:     req.SSID,
					Signal:   82,
					Security: sec,
					InUse:    true,
					Saved:    true,
				})
			}
		}
		m.mu.Unlock()

		if !avail {
			platform.WriteError(w, platform.ErrBadRequest("이 시스템에서는 Wi-Fi 장치가 감지되지 않습니다."))
			return
		}
		if !enb {
			platform.WriteError(w, platform.ErrBadRequest("먼저 Wi-Fi를 켜주세요."))
			return
		}
		platform.WriteJSON(w, http.StatusOK, m.wifiSummaryPayload(r.Context(), fmt.Sprintf("'%s'에 연결되었습니다. (Windows mock)", req.SSID)))
		return
	}

	ctx := r.Context()
	avail, enb, mng, _, _ := m.getWifiSummary(ctx)
	if !avail {
		platform.WriteError(w, platform.ErrBadRequest("이 시스템에서는 Wi-Fi 장치가 감지되지 않습니다."))
		return
	}
	if !enb {
		platform.WriteError(w, platform.ErrBadRequest("먼저 Wi-Fi를 켜주세요."))
		return
	}
	if !mng {
		platform.WriteError(w, platform.ErrBadRequest("이 시스템에서는 NetworkManager(nmcli) 기반 Wi-Fi 연결 관리를 지원하지 않습니다."))
		return
	}
	if !m.hasWifiHelper() {
		platform.WriteError(w, platform.ErrInternal("Wi-Fi 제어 헬퍼(/usr/local/sbin/music-dashboard-wifi)가 설치되지 않았습니다. ./install.sh를 다시 실행하세요."))
		return
	}

	hiddenStr := "no"
	if req.Hidden {
		hiddenStr = "yes"
	}
	stdinPayload := fmt.Sprintf(
		"%s\n%s\n%s\n",
		base64.StdEncoding.EncodeToString([]byte(req.SSID)),
		base64.StdEncoding.EncodeToString([]byte(req.Password)),
		hiddenStr,
	)

	res := m.runner.Run(ctx, []string{"sudo", "-n", m.wifiHelperPath, "connect"}, platform.CmdOptions{
		Timeout: 30 * time.Second,
		Input:   []byte(stdinPayload),
	})
	if res.Code != 0 {
		if isSudoAuthError(res) {
			platform.WriteError(w, platform.ErrInternal("Wi-Fi 제어 권한(sudoers)이 필요합니다. ./install.sh를 다시 실행해 권한을 갱신하세요."))
			return
		}
		combined := strings.ToLower(res.Stderr + " " + res.Stdout)
		switch {
		case strings.Contains(combined, "secrets were required") || strings.Contains(combined, "no secrets") || strings.Contains(combined, "802-11-wireless-security"):
			platform.WriteError(w, platform.ErrBadRequest("Wi-Fi 비밀번호가 올바르지 않거나 비밀번호 입력이 필요합니다."))
			return
		case strings.Contains(combined, "no network with ssid") || strings.Contains(combined, "not found"):
			platform.WriteError(w, platform.ErrNotFound(fmt.Sprintf("주변에서 '%s' 네트워크를 찾을 수 없습니다.", req.SSID)))
			return
		}
		detail := strings.TrimSpace(res.Stderr)
		if detail == "" {
			detail = strings.TrimSpace(res.Stdout)
		}
		platform.WriteError(w, platform.ErrInternal(fmt.Sprintf("Wi-Fi 연결 실패: %s", detail)))
		return
	}

	m.logger.Info("wifi connected", "ssid", req.SSID, "hidden", req.Hidden)
	platform.WriteJSON(w, http.StatusOK, m.wifiSummaryPayload(ctx, fmt.Sprintf("'%s'에 연결되었습니다.", req.SSID)))
}

func (m *Manager) handleWifiDisconnect(w http.ResponseWriter, r *http.Request) {
	if m.cfg.MockMode {
		m.mu.Lock()
		m.mockWifiSSID = ""
		m.mockWifiSignal = 0
		for i := range m.mockWifiNetworks {
			m.mockWifiNetworks[i].InUse = false
		}
		m.mu.Unlock()
		platform.WriteJSON(w, http.StatusOK, m.wifiSummaryPayload(r.Context(), "Wi-Fi 연결이 해제되었습니다. (Windows mock)"))
		return
	}

	ctx := r.Context()
	avail, _, mng, _, _ := m.getWifiSummary(ctx)
	if !avail || !mng {
		platform.WriteError(w, platform.ErrBadRequest("Wi-Fi 연결 해제를 지원하지 않는 환경입니다."))
		return
	}
	if !m.hasWifiHelper() {
		platform.WriteError(w, platform.ErrInternal("Wi-Fi 제어 헬퍼(/usr/local/sbin/music-dashboard-wifi)가 설치되지 않았습니다. ./install.sh를 다시 실행하세요."))
		return
	}

	res := m.runner.Run(ctx, []string{"sudo", "-n", m.wifiHelperPath, "disconnect"}, platform.CmdOptions{Timeout: 10 * time.Second})
	if res.Code != 0 {
		if isSudoAuthError(res) {
			platform.WriteError(w, platform.ErrInternal("Wi-Fi 제어 권한(sudoers)이 필요합니다. ./install.sh를 다시 실행해 권한을 갱신하세요."))
			return
		}
		detail := strings.TrimSpace(res.Stderr)
		if detail == "" {
			detail = strings.TrimSpace(res.Stdout)
		}
		platform.WriteError(w, platform.ErrInternal(fmt.Sprintf("Wi-Fi 연결 해제 실패: %s", detail)))
		return
	}

	m.logger.Info("wifi disconnected")
	platform.WriteJSON(w, http.StatusOK, m.wifiSummaryPayload(ctx, "Wi-Fi 연결이 해제되었습니다."))
}

func (m *Manager) handleWifiForget(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SSID string `json:"ssid"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	if err := validateWifiSSID(req.SSID); err != nil {
		platform.WriteError(w, err)
		return
	}

	if m.cfg.MockMode {
		m.mu.Lock()
		if m.mockWifiSSID == req.SSID {
			m.mockWifiSSID = ""
			m.mockWifiSignal = 0
		}
		for i := range m.mockWifiNetworks {
			if m.mockWifiNetworks[i].SSID == req.SSID {
				m.mockWifiNetworks[i].InUse = false
				m.mockWifiNetworks[i].Saved = false
			}
		}
		m.mu.Unlock()
		platform.WriteJSON(w, http.StatusOK, m.wifiSummaryPayload(r.Context(), fmt.Sprintf("'%s' 저장된 네트워크가 삭제되었습니다. (Windows mock)", req.SSID)))
		return
	}

	ctx := r.Context()
	avail, _, mng, _, _ := m.getWifiSummary(ctx)
	if !avail || !mng {
		platform.WriteError(w, platform.ErrBadRequest("저장된 Wi-Fi 삭제를 지원하지 않는 환경입니다."))
		return
	}
	if !m.hasWifiHelper() {
		platform.WriteError(w, platform.ErrInternal("Wi-Fi 제어 헬퍼(/usr/local/sbin/music-dashboard-wifi)가 설치되지 않았습니다. ./install.sh를 다시 실행하세요."))
		return
	}

	stdinPayload := base64.StdEncoding.EncodeToString([]byte(req.SSID)) + "\n"
	res := m.runner.Run(ctx, []string{"sudo", "-n", m.wifiHelperPath, "forget"}, platform.CmdOptions{
		Timeout: 10 * time.Second,
		Input:   []byte(stdinPayload),
	})
	if res.Code != 0 {
		if isSudoAuthError(res) {
			platform.WriteError(w, platform.ErrInternal("Wi-Fi 제어 권한(sudoers)이 필요합니다. ./install.sh를 다시 실행해 권한을 갱신하세요."))
			return
		}
		detail := strings.TrimSpace(res.Stderr)
		if detail == "" {
			detail = strings.TrimSpace(res.Stdout)
		}
		platform.WriteError(w, platform.ErrInternal(fmt.Sprintf("저장된 Wi-Fi 삭제 실패: %s", detail)))
		return
	}

	m.logger.Info("wifi profile forgotten", "ssid", req.SSID)
	platform.WriteJSON(w, http.StatusOK, m.wifiSummaryPayload(ctx, fmt.Sprintf("'%s' 저장된 네트워크가 삭제되었습니다.", req.SSID)))
}
