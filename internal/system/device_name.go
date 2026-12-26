package system

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"music-dashboard/internal/platform"
)

const defaultDeviceNameHelperPath = "/usr/local/sbin/music-dashboard-set-device-name"

// ValidateDeviceName validates a shared-mode device display name (1..63 printable runes, no quotes/shell/control chars).
func ValidateDeviceName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", platform.ErrBadRequest("기기 이름을 입력해주세요.")
	}
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > 63 {
		return "", platform.ErrBadRequest("기기 이름은 1~63자 이내여야 하며, 줄바꿈·제어문자 및 특수문자(\" ' \\ ` $ ; %)는 사용할 수 없습니다.")
	}
	for _, r := range name {
		if unicode.IsControl(r) || !unicode.IsPrint(r) {
			return "", platform.ErrBadRequest("기기 이름은 1~63자 이내여야 하며, 줄바꿈·제어문자 및 특수문자(\" ' \\ ` $ ; %)는 사용할 수 없습니다.")
		}
		switch r {
		case '"', '\'', '\\', '`', '$', ';', '%':
			return "", platform.ErrBadRequest("기기 이름은 1~63자 이내여야 하며, 줄바꿈·제어문자 및 특수문자(\" ' \\ ` $ ; %)는 사용할 수 없습니다.")
		}
	}
	return name, nil
}

// CurrentDeviceName returns the persisted shared-mode device name (or empty string if unset).
func (m *Manager) CurrentDeviceName() string {
	m.mu.Lock()
	name := m.deviceName
	m.mu.Unlock()
	return name
}

// CurrentDisplayName returns the header/service display name for the active mode.
// In dedicated mode (hostname_control=true), it always reflects the OS hostname.
func (m *Manager) CurrentDisplayName(hostname string) string {
	if m.cfg.Capabilities.HostnameControl {
		return hostname
	}
	if name := m.CurrentDeviceName(); name != "" {
		return name
	}
	return hostname
}

// SetDeviceNameConfig validates and persists the shared-mode device name in ui_settings.json.
func (m *Manager) SetDeviceNameConfig(name string) error {
	clean, err := ValidateDeviceName(name)
	if err != nil {
		return err
	}
	m.mu.Lock()
	icon := m.appIcon
	iconVer := m.appIconVersion
	m.mu.Unlock()
	if icon == "" {
		icon = DefaultAppIcon
	}
	if err := m.persistUISettings(icon, iconVer, clean); err != nil {
		return platform.ErrInternal(fmt.Sprintf("기기 이름 설정 저장 실패: %v", err))
	}
	m.mu.Lock()
	m.deviceName = clean
	m.mu.Unlock()
	return nil
}

func (m *Manager) resolveGMediaRenderUnitPath() string {
	if strings.TrimSpace(m.gmediarenderUnitPath) != "" {
		return m.gmediarenderUnitPath
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".config", "rc", "init.d", "gmediarender")
}

// replaceGMediaRenderFriendlyName updates the -f / --friendly-name option in an OpenRC command_args="..." line.
func replaceGMediaRenderFriendlyName(content, newName string) (string, bool) {
	newline := "\n"
	if strings.Contains(content, "\r\n") {
		newline = "\r\n"
	}
	lines := strings.Split(content, "\n")
	changed := false
	for i, rawLine := range lines {
		line := strings.TrimSuffix(rawLine, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if !strings.HasPrefix(trimmed, "command_args=") {
			continue
		}
		eqIdx := strings.IndexByte(line, '=')
		prefix := line[:eqIdx+1]
		val := strings.TrimSpace(line[eqIdx+1:])
		if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
			inner := strings.TrimSpace(val[1 : len(val)-1])
			nextInner := replaceExecStartFriendlyFlag(inner, newName)
			if nextInner != inner {
				escaped := strings.ReplaceAll(nextInner, `"`, `\"`)
				lines[i] = prefix + `"` + escaped + `"`
				changed = true
			}
			continue
		}
		nextVal := replaceExecStartFriendlyFlag(val, newName)
		if nextVal != val {
			lines[i] = prefix + nextVal
			changed = true
		}
	}
	if !changed {
		return content, false
	}
	return strings.Join(lines, newline), true
}

func replaceExecStartFriendlyFlag(cmdPart, newName string) string {
	type span struct {
		start int
		end   int
		text  string
	}
	var tokens []span
	i := 0
	n := len(cmdPart)
	for i < n {
		for i < n && (cmdPart[i] == ' ' || cmdPart[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		start := i
		var quote byte
		for i < n {
			c := cmdPart[i]
			if quote != 0 {
				if c == quote {
					quote = 0
				}
				i++
				continue
			}
			if c == '"' || c == '\'' {
				quote = c
				i++
				continue
			}
			if c == ' ' || c == '\t' {
				break
			}
			i++
		}
		tokens = append(tokens, span{start: start, end: i, text: cmdPart[start:i]})
	}

	if len(tokens) == 0 {
		return cmdPart
	}

	quoted := fmt.Sprintf("%q", newName)
	for idx := 0; idx < len(tokens); idx++ {
		tok := tokens[idx].text
		switch {
		case tok == "-f":
			if idx+1 < len(tokens) {
				return cmdPart[:tokens[idx+1].start] + quoted + cmdPart[tokens[idx+1].end:]
			}
			return cmdPart[:tokens[idx].end] + " " + quoted
		case tok == "--friendly-name":
			if idx+1 < len(tokens) {
				return cmdPart[:tokens[idx+1].start] + quoted + cmdPart[tokens[idx+1].end:]
			}
			return cmdPart[:tokens[idx].end] + " " + quoted
		case strings.HasPrefix(tok, "-f="):
			return cmdPart[:tokens[idx].start] + "-f " + quoted + cmdPart[tokens[idx].end:]
		case strings.HasPrefix(tok, "--friendly-name="):
			return cmdPart[:tokens[idx].start] + "--friendly-name=" + quoted + cmdPart[tokens[idx].end:]
		}
	}

	return cmdPart + " -f " + quoted
}

func (m *Manager) updateGMediaRenderUnit(ctx context.Context, newName string) (updated bool, restarted bool, err error) {
	unitPath := m.resolveGMediaRenderUnitPath()
	if unitPath == "" {
		return false, false, nil
	}
	raw, err := os.ReadFile(unitPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, false, nil
		}
		return false, false, fmt.Errorf("gmediarender 스크립트 읽기 실패: %w", err)
	}
	next, changed := replaceGMediaRenderFriendlyName(string(raw), newName)
	if changed {
		if err := platform.WriteFileAtomic(unitPath, []byte(next), 0o755); err != nil {
			return false, false, fmt.Errorf("gmediarender 스크립트 저장 실패: %w", err)
		}
		updated = true
	}

	rAct := m.runner.Run(ctx, []string{"rc-service", "--user", "gmediarender", "status"}, platform.CmdOptions{Timeout: 3 * time.Second})
	if rAct.Code == 0 {
		rRst := m.runner.Run(ctx, []string{"rc-service", "--user", "gmediarender", "restart"}, platform.CmdOptions{Timeout: 10 * time.Second})
		if rRst.Code == 0 {
			restarted = true
		}
	}
	return updated, restarted, nil
}

func extractUpmpdcliConfigPath(unitContent, homeDir string) string {
	for _, rawLine := range strings.Split(unitContent, "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(rawLine, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.HasPrefix(line, "command_args=") {
			continue
		}
		cmdPart := strings.TrimSpace(strings.TrimPrefix(line, "command_args="))
		if len(cmdPart) >= 2 && ((cmdPart[0] == '"' && cmdPart[len(cmdPart)-1] == '"') || (cmdPart[0] == '\'' && cmdPart[len(cmdPart)-1] == '\'')) {
			cmdPart = strings.TrimSpace(cmdPart[1 : len(cmdPart)-1])
		}
		if cmdPart == "" {
			continue
		}
		var tokens []string
		i, n := 0, len(cmdPart)
		for i < n {
			for i < n && (cmdPart[i] == ' ' || cmdPart[i] == '\t') {
				i++
			}
			if i >= n {
				break
			}
			var b strings.Builder
			var quote byte
			for i < n {
				c := cmdPart[i]
				if quote != 0 {
					if c == quote {
						quote = 0
					} else {
						b.WriteByte(c)
					}
					i++
					continue
				}
				if c == '"' || c == '\'' {
					quote = c
					i++
					continue
				}
				if c == ' ' || c == '\t' {
					break
				}
				b.WriteByte(c)
				i++
			}
			tokens = append(tokens, b.String())
		}
		for idx := 0; idx < len(tokens); idx++ {
			tok := tokens[idx]
			val := ""
			switch {
			case (tok == "-c" || tok == "--config") && idx+1 < len(tokens):
				val = tokens[idx+1]
			case strings.HasPrefix(tok, "-c="):
				val = strings.TrimPrefix(tok, "-c=")
			case strings.HasPrefix(tok, "--config="):
				val = strings.TrimPrefix(tok, "--config=")
			}
			if val != "" {
				if homeDir != "" {
					val = strings.ReplaceAll(val, "${HOME}", homeDir)
					val = strings.ReplaceAll(val, "$HOME", homeDir)
					val = strings.ReplaceAll(val, "%h", homeDir)
				}
				return strings.TrimSpace(val)
			}
		}
	}
	return ""
}

func (m *Manager) resolveUpmpdcliUserConfPath() string {
	if strings.TrimSpace(m.upmpdcliUserConfPath) != "" {
		return m.upmpdcliUserConfPath
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	unitPath := strings.TrimSpace(m.upmpdcliUnitPath)
	if unitPath == "" && home != "" {
		unitPath = filepath.Join(home, ".config", "rc", "init.d", "upmpdcli")
	}
	if unitPath != "" {
		if raw, rErr := os.ReadFile(unitPath); rErr == nil {
			if cfgPath := extractUpmpdcliConfigPath(string(raw), home); cfgPath != "" && cfgPath != m.upmpdcliSystemConfPath {
				return cfgPath
			}
		}
	}
	if home == "" {
		return ""
	}
	candidates := []string{
		filepath.Join(home, ".config", "upmpdcli.conf"),
		filepath.Join(home, ".config", "upmpdcli", "upmpdcli.conf"),
	}
	for _, cand := range candidates {
		if fileExists(cand) {
			return cand
		}
	}
	return ""
}

func replaceUpmpdcliConfNames(content, newName string) (string, bool) {
	newline := "\n"
	if strings.Contains(content, "\r\n") {
		newline = "\r\n"
	}
	hasTrailingNewline := strings.HasSuffix(content, "\n")

	rawLines := strings.Split(content, "\n")
	if hasTrailingNewline && len(rawLines) > 0 {
		rawLines = rawLines[:len(rawLines)-1]
	}
	lines := make([]string, len(rawLines))
	for i, l := range rawLines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}

	targetKeys := []string{"friendlyname", "avfriendlyname", "ohproductroom"}
	activeIdx := make(map[string]int, len(targetKeys))
	commentIdx := make(map[string]int, len(targetKeys))
	skip := make([]bool, len(lines))

	isTarget := func(k string) bool {
		for _, tk := range targetKeys {
			if k == tk {
				return true
			}
		}
		return false
	}

	// Pass 1: locate first active line, mark duplicate active lines, and record first commented template line per key.
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			inner := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			if eq := strings.IndexByte(inner, '='); eq > 0 {
				key := strings.ToLower(strings.TrimSpace(inner[:eq]))
				if isTarget(key) {
					if _, exists := commentIdx[key]; !exists {
						commentIdx[key] = i
					}
				}
			}
			continue
		}
		if eq := strings.IndexByte(trimmed, '='); eq > 0 {
			key := strings.ToLower(strings.TrimSpace(trimmed[:eq]))
			if isTarget(key) {
				if _, exists := activeIdx[key]; !exists {
					activeIdx[key] = i
				} else {
					skip[i] = true
				}
			}
		}
	}

	// Pass 2: replace active line, else commented template line, else append at end.
	var toAppend []string
	for _, key := range targetKeys {
		replacement := fmt.Sprintf("%s = %s", key, newName)
		if idx, ok := activeIdx[key]; ok {
			lines[idx] = replacement
		} else if idx, ok := commentIdx[key]; ok {
			lines[idx] = replacement
		} else {
			toAppend = append(toAppend, replacement)
		}
	}

	out := make([]string, 0, len(lines)+len(toAppend))
	for i, line := range lines {
		if skip[i] {
			continue
		}
		out = append(out, line)
	}
	out = append(out, toAppend...)

	next := strings.Join(out, newline)
	if hasTrailingNewline || len(toAppend) > 0 {
		next += newline
	}
	if next == content {
		return content, false
	}
	return next, true
}

func (m *Manager) updateUserUpmpdcliConfig(ctx context.Context, newName string) (updated bool, restarted bool, err error) {
	confPath := m.resolveUpmpdcliUserConfPath()
	if confPath == "" {
		return false, false, nil
	}
	raw, err := os.ReadFile(confPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, false, nil
		}
		return false, false, fmt.Errorf("upmpdcli 설정 읽기 실패: %w", err)
	}
	next, changed := replaceUpmpdcliConfNames(string(raw), newName)
	if changed {
		if err := platform.WriteFileAtomic(confPath, []byte(next), 0o644); err != nil {
			return false, false, fmt.Errorf("upmpdcli 설정 저장 실패: %w", err)
		}
		updated = true
	}

	rAct := m.runner.Run(ctx, []string{"rc-service", "--user", "upmpdcli", "status"}, platform.CmdOptions{Timeout: 3 * time.Second})
	if rAct.Code == 0 {
		rRst := m.runner.Run(ctx, []string{"rc-service", "--user", "upmpdcli", "restart"}, platform.CmdOptions{Timeout: 10 * time.Second})
		if rRst.Code == 0 {
			restarted = true
		}
	}
	return updated, restarted, nil
}

func fileExists(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func (m *Manager) handleDeviceName(w http.ResponseWriter, r *http.Request) {
	if m.cfg.Capabilities.HostnameControl {
		platform.WriteError(w, platform.ErrBadRequest("단독 모드에서는 호스트 이름 변경을 사용하세요."))
		return
	}

	var req struct {
		Name string `json:"name"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}

	newName, err := ValidateDeviceName(req.Name)
	if err != nil {
		platform.WriteError(w, err)
		return
	}

	oldName := m.CurrentDisplayName(m.currentHostname())
	if newName == oldName {
		platform.WriteError(w, platform.ErrBadRequest("현재 기기 이름과 동일합니다."))
		return
	}

	if m.cfg.MockMode {
		if err := m.SetDeviceNameConfig(newName); err != nil {
			platform.WriteError(w, err)
			return
		}
		m.logger.Info("device display name changed (mock)", "old", oldName, "new", newName)
		platform.WriteJSON(w, http.StatusOK, map[string]any{
			"status":             "ok",
			"device_name":        newName,
			"display_name":       newName,
			"updated_services":   []string{},
			"restarted_services": []string{},
			"message":            fmt.Sprintf("기기 이름이 '%s'(으)로 변경되었습니다. (Windows mock)", newName),
		})
		return
	}

	updatedServices := []string{}
	restartedServices := []string{}

	dlnaUpdated, dlnaRestarted, err := m.updateGMediaRenderUnit(r.Context(), newName)
	if err != nil {
		platform.WriteError(w, platform.ErrInternal(err.Error()))
		return
	}
	if dlnaUpdated {
		updatedServices = append(updatedServices, "gmediarender")
	}
	if dlnaRestarted {
		restartedServices = append(restartedServices, "gmediarender")
	}

	upmpdUpdated, upmpdRestarted, err := m.updateUserUpmpdcliConfig(r.Context(), newName)
	if err != nil {
		platform.WriteError(w, platform.ErrInternal(err.Error()))
		return
	}
	if upmpdUpdated {
		updatedServices = append(updatedServices, "upmpdcli")
	}
	if upmpdRestarted {
		restartedServices = append(restartedServices, "upmpdcli")
	}

	_, helperErr := os.Stat(m.deviceNameHelperPath)
	if helperErr == nil {
		encoded := base64.StdEncoding.EncodeToString([]byte(newName))
		res := m.runner.Run(r.Context(), []string{"sudo", "-n", m.deviceNameHelperPath}, platform.CmdOptions{
			Input:   []byte(encoded + "\n"),
			Timeout: 15 * time.Second,
		})
		if res.Code != 0 {
			detail := strings.TrimSpace(res.Stderr)
			if detail == "" {
				detail = strings.TrimSpace(res.Stdout)
			}
			platform.WriteError(w, platform.ErrInternal(fmt.Sprintf("기기 이름 변경 실패: %s", detail)))
			return
		}
		for _, line := range strings.Split(res.Stdout, "\n") {
			trimmed := strings.TrimSpace(line)
			switch trimmed {
			case "updated:shairport-sync.conf":
				updatedServices = append(updatedServices, "shairport-sync")
			case "updated:bluetooth-main.conf":
				updatedServices = append(updatedServices, "bluetooth")
			case "updated:upmpdcli.conf":
				if !containsString(updatedServices, "upmpdcli") {
					updatedServices = append(updatedServices, "upmpdcli")
				}
			default:
				if strings.HasPrefix(trimmed, "restarted:") {
					svc := strings.TrimPrefix(trimmed, "restarted:")
					if svc != "" && !containsString(restartedServices, svc) {
						restartedServices = append(restartedServices, svc)
					}
				}
			}
		}
	} else if fileExists(m.shairportConfPath) || fileExists(m.bluetoothConfPath) || fileExists(m.upmpdcliSystemConfPath) {
		platform.WriteError(w, platform.ErrInternal(
			"기기 이름 변경 헬퍼(/usr/local/sbin/music-dashboard-set-device-name)가 설치되지 않았습니다. install.sh --mode shared를 다시 실행하세요.",
		))
		return
	}

	if !containsString(restartedServices, "shairport-sync") {
		rUsr := m.runner.Run(r.Context(), []string{"rc-service", "--user", "shairport-sync", "status"}, platform.CmdOptions{Timeout: 3 * time.Second})
		if rUsr.Code == 0 {
			rRst := m.runner.Run(r.Context(), []string{"rc-service", "--user", "shairport-sync", "restart"}, platform.CmdOptions{Timeout: 10 * time.Second})
			if rRst.Code == 0 {
				restartedServices = append(restartedServices, "shairport-sync")
			}
		}
	}
	if !containsString(restartedServices, "upmpdcli") {
		rUsr := m.runner.Run(r.Context(), []string{"rc-service", "--user", "upmpdcli", "status"}, platform.CmdOptions{Timeout: 3 * time.Second})
		if rUsr.Code == 0 {
			rRst := m.runner.Run(r.Context(), []string{"rc-service", "--user", "upmpdcli", "restart"}, platform.CmdOptions{Timeout: 10 * time.Second})
			if rRst.Code == 0 {
				restartedServices = append(restartedServices, "upmpdcli")
			}
		}
	}

	if err := m.SetDeviceNameConfig(newName); err != nil {
		platform.WriteError(w, err)
		return
	}

	m.logger.Info("device display name changed", "old", oldName, "new", newName, "updated", updatedServices, "restarted", restartedServices)
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":             "ok",
		"device_name":        newName,
		"display_name":       newName,
		"updated_services":   updatedServices,
		"restarted_services": restartedServices,
		"message":            fmt.Sprintf("기기 이름이 '%s'(으)로 변경되었습니다.", newName),
	})
}
