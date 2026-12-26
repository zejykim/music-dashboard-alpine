package bluetooth

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

const DiscoverableTimeoutSeconds = 120

var (
	ansiRegex         = regexp.MustCompile(`\x1B(?:[@-Z\\-_]|\[[0-?]*[ -/]*[@-~])`)
	macRegex          = regexp.MustCompile(`^([0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}$`)
	bluezNodeMACRegex = regexp.MustCompile(`(?i)bluez_(?:card|input|output|source)[._]([0-9A-Fa-f]{2}(?:[_:][0-9A-Fa-f]{2}){5})`)
	bluealsaDevRegex  = regexp.MustCompile(`dev_([0-9A-Fa-f_]{17})`)
	deviceLineRegex   = regexp.MustCompile(`Device\s+([0-9A-Fa-f:]{17})(?:\s+(.*))?`)
	pairedRegex       = regexp.MustCompile(`(?i)Paired:\s*yes`)
	trustedRegex      = regexp.MustCompile(`(?i)Trusted:\s*yes`)
	connectedRegex    = regexp.MustCompile(`(?i)Connected:\s*yes`)
	poweredRegex      = regexp.MustCompile(`(?i)Powered:\s*yes`)
	discoverableRegex = regexp.MustCompile(`(?i)Discoverable:\s*yes`)
	pairableRegex     = regexp.MustCompile(`(?i)Pairable:\s*yes`)
	audioUUIDRegex    = regexp.MustCompile(`(?i)UUID:\s*(?:Audio|Advanced Audio|A/V Remote)`)
	aliasNameRegex    = regexp.MustCompile(`(?:Alias|Name):\s*(.+)`)
	aliasOnlyRegex    = regexp.MustCompile(`Alias:\s*(.+)`)
	nameOnlyRegex     = regexp.MustCompile(`Name:\s*(.+)`)
)

// BluetoothDevice represents a paired or known Bluetooth device.
type BluetoothDevice struct {
	MAC       string `json:"mac"`
	Name      string `json:"name"`
	Connected bool   `json:"connected"`
	Paired    bool   `json:"paired"`
	Trusted   bool   `json:"trusted"`
}

// BluetoothStatus matches GET /api/bluetooth/status.
type BluetoothStatus struct {
	Available    bool              `json:"available"`
	Powered      bool              `json:"powered"`
	Discoverable bool              `json:"discoverable"`
	Pairable     bool              `json:"pairable"`
	Name         string            `json:"name"`
	Devices      []BluetoothDevice `json:"devices"`
}

// ScannedDevice represents a discovered Bluetooth device from active scanning.
type ScannedDevice struct {
	MAC  string `json:"mac"`
	Name string `json:"name"`
}

// Manager handles BlueZ/BlueALSA/PipeWire Bluetooth operations.
type Manager struct {
	cfg           config.Config
	runner        platform.CmdRunner
	hasCmd        func(string) bool
	hasHCI        func() bool
	settleDelay   time.Duration
	mockScanDelay time.Duration
	logger        *slog.Logger
}

// NewManager constructs a bluetooth Manager.
func NewManager(cfg config.Config, runner platform.CmdRunner, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{
		cfg:           cfg,
		runner:        runner,
		hasCmd:        defaultHasCmd,
		hasHCI:        defaultHasHCI,
		settleDelay:   800 * time.Millisecond,
		mockScanDelay: 1500 * time.Millisecond,
		logger:        logger,
	}
}

// RegisterRoutes mounts /api/bluetooth endpoints onto mux.
func (m *Manager) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/bluetooth/status", m.handleStatus)
	mux.HandleFunc("POST /api/bluetooth/discoverable", m.handleDiscoverable)
	mux.HandleFunc("POST /api/bluetooth/pairable", m.handlePairable)
	mux.HandleFunc("POST /api/bluetooth/connect", m.handleConnect)
	mux.HandleFunc("POST /api/bluetooth/disconnect", m.handleDisconnect)
	mux.HandleFunc("POST /api/bluetooth/remove", m.handleRemove)
	mux.HandleFunc("POST /api/bluetooth/scan", m.handleScan)
	mux.HandleFunc("POST /api/bluetooth/pair", m.handlePair)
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

func defaultHasHCI() bool {
	entries, err := os.ReadDir("/sys/class/bluetooth")
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "hci") {
			return true
		}
	}
	return false
}

func stripANSI(s string) string {
	return ansiRegex.ReplaceAllString(s, "")
}

func normalizeMAC(raw string) (string, error) {
	clean := strings.ToUpper(strings.TrimSpace(raw))
	if !macRegex.MatchString(clean) {
		return "", platform.ErrBadRequest("유효하지 않은 블루투스 MAC 주소 형식입니다.")
	}
	return clean, nil
}

type deviceFlags struct {
	exists          bool
	cleanInfo       string
	paired          bool
	trusted         bool
	connected       bool
	hasAudioProfile bool
}

func (m *Manager) getActiveBTAudioMACs(ctx context.Context) (bool, map[string]struct{}) {
	active := make(map[string]struct{})
	resPCM := m.runner.Run(ctx, []string{"bluealsa-cli", "list-pcms"}, platform.CmdOptions{Timeout: 2 * time.Second})
	if resPCM.Code == 0 {
		for _, match := range bluealsaDevRegex.FindAllStringSubmatch(resPCM.Stdout, -1) {
			if len(match) >= 2 {
				mac := strings.ToUpper(strings.ReplaceAll(match[1], "_", ":"))
				active[mac] = struct{}{}
			}
		}
		return true, active
	}

	queries := [][]string{
		{"pactl", "list", "short", "cards"},
		{"pactl", "list", "short", "sources"},
		{"pactl", "list", "short", "sinks"},
	}
	results := make([]platform.CmdResult, len(queries))
	var wg sync.WaitGroup
	for i, args := range queries {
		wg.Add(1)
		go func(idx int, cmdArgs []string) {
			defer wg.Done()
			results[idx] = m.runner.Run(ctx, cmdArgs, platform.CmdOptions{Timeout: 2 * time.Second})
		}(i, args)
	}
	wg.Wait()

	hasBackend := false
	for _, res := range results {
		if res.Code == 0 {
			hasBackend = true
			for _, match := range bluezNodeMACRegex.FindAllStringSubmatch(res.Stdout, -1) {
				if len(match) >= 2 {
					mac := strings.ToUpper(strings.ReplaceAll(match[1], "_", ":"))
					active[mac] = struct{}{}
				}
			}
		}
	}
	return hasBackend, active
}

func (m *Manager) getDeviceFlags(ctx context.Context, mac string) deviceFlags {
	res := m.runner.Run(ctx, []string{"bluetoothctl", "info", mac}, platform.CmdOptions{Timeout: 3 * time.Second})
	cleanInfo := stripANSI(res.Stdout)
	exists := res.Code == 0 && cleanInfo != "" && !strings.Contains(strings.ToLower(cleanInfo), "not available")
	return deviceFlags{
		exists:          exists,
		cleanInfo:       cleanInfo,
		paired:          pairedRegex.MatchString(cleanInfo),
		trusted:         trustedRegex.MatchString(cleanInfo),
		connected:       connectedRegex.MatchString(cleanInfo),
		hasAudioProfile: audioUUIDRegex.MatchString(cleanInfo),
	}
}

func (m *Manager) ensureBluetoothPowered(ctx context.Context) {
	if m.cfg.MockMode {
		return
	}
	res := m.runner.Run(ctx, []string{"bluetoothctl", "show"}, platform.CmdOptions{Timeout: 3 * time.Second})
	clean := stripANSI(res.Stdout)
	if res.Code == 0 && poweredRegex.MatchString(clean) {
		return
	}
	m.runner.Run(ctx, []string{"bluetoothctl", "power", "on"}, platform.CmdOptions{Timeout: 5 * time.Second})
}

// GetStatus returns adapter status and paired devices with audio connection cross-checks.
func (m *Manager) GetStatus(ctx context.Context) BluetoothStatus {
	if m.cfg.MockMode {
		return BluetoothStatus{
			Available:    true,
			Powered:      true,
			Discoverable: true,
			Pairable:     true,
			Name:         "MusicBox",
			Devices: []BluetoothDevice{
				{MAC: "AA:BB:CC:DD:EE:01", Name: "iPhone 15 Pro", Connected: true, Paired: true, Trusted: true},
				{MAC: "AA:BB:CC:DD:EE:02", Name: "Galaxy S24", Connected: false, Paired: true, Trusted: true},
			},
		}
	}

	resShow := m.runner.Run(ctx, []string{"bluetoothctl", "show"}, platform.CmdOptions{})
	powered := false
	discoverable := false
	pairable := false
	btName := "MusicBox"
	hasControllerFromShow := false

	if resShow.Code == 0 && resShow.Stdout != "" {
		cleanShow := stripANSI(resShow.Stdout)
		lowerShow := strings.ToLower(cleanShow)
		if !strings.Contains(lowerShow, "no default controller") &&
			(strings.Contains(cleanShow, "Controller ") || strings.Contains(lowerShow, "powered:")) {
			hasControllerFromShow = true
		}
		powered = poweredRegex.MatchString(cleanShow)
		discoverable = discoverableRegex.MatchString(cleanShow)
		pairable = pairableRegex.MatchString(cleanShow)
		if match := aliasNameRegex.FindStringSubmatch(cleanShow); len(match) >= 2 {
			if n := strings.TrimSpace(match[1]); n != "" {
				btName = n
			}
		}
	}

	available := hasControllerFromShow || (m.hasHCI != nil && m.hasHCI() && m.hasCmd != nil && m.hasCmd("bluetoothctl"))
	if !available {
		return BluetoothStatus{
			Available: false,
			Name:      btName,
			Devices:   []BluetoothDevice{},
		}
	}

	hasAudioBackend, activeAudioMACs := m.getActiveBTAudioMACs(ctx)
	hasL2ping := m.hasCmd("l2ping")
	hasHCITool := m.hasCmd("hcitool")

	devicesRaw := make(map[string]string)
	for _, cmdArgs := range [][]string{
		{"bluetoothctl", "devices"},
		{"bluetoothctl", "devices", "Paired"},
		{"bluetoothctl", "paired-devices"},
	} {
		resDev := m.runner.Run(ctx, cmdArgs, platform.CmdOptions{})
		if resDev.Code != 0 || resDev.Stdout == "" {
			continue
		}
		for _, line := range strings.Split(resDev.Stdout, "\n") {
			cleanLine := strings.TrimSpace(stripANSI(line))
			if cleanLine == "" {
				continue
			}
			if match := deviceLineRegex.FindStringSubmatch(cleanLine); len(match) >= 2 {
				mac := strings.ToUpper(match[1])
				name := ""
				if len(match) >= 3 {
					name = strings.TrimSpace(match[2])
				}
				if prev, exists := devicesRaw[mac]; !exists || (prev == "" && name != "") {
					devicesRaw[mac] = name
				}
			}
		}
	}

	macs := make([]string, 0, len(devicesRaw))
	for mac := range devicesRaw {
		macs = append(macs, mac)
	}
	sort.Strings(macs)

	devices := make([]BluetoothDevice, len(macs))
	var wg sync.WaitGroup
	for i, mac := range macs {
		wg.Add(1)
		go func(idx int, devMAC, fallbackName string) {
			defer wg.Done()
			resInfo := m.runner.Run(ctx, []string{"bluetoothctl", "info", devMAC}, platform.CmdOptions{Timeout: 3 * time.Second})
			cleanInfo := ""
			if resInfo.Code == 0 && resInfo.Stdout != "" {
				cleanInfo = stripANSI(resInfo.Stdout)
			}

			rawConnected := connectedRegex.MatchString(cleanInfo)
			isPaired := pairedRegex.MatchString(cleanInfo)
			isTrusted := trustedRegex.MatchString(cleanInfo)

			if isPaired && !isTrusted {
				go func(target string) {
					bgCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					defer cancel()
					m.runner.Run(bgCtx, []string{"bluetoothctl", "trust", target}, platform.CmdOptions{Timeout: 3 * time.Second})
				}(devMAC)
				isTrusted = true
			}

			hasAudioProfile := audioUUIDRegex.MatchString(cleanInfo)
			var isConnected bool
			if hasAudioBackend && hasAudioProfile {
				_, isConnected = activeAudioMACs[devMAC]
				if rawConnected && !isConnected && hasL2ping {
					resPing := m.runner.Run(ctx, []string{"sudo", "l2ping", "-c", "1", "-t", "1", devMAC}, platform.CmdOptions{Timeout: 2 * time.Second})
					if resPing.Code != 0 || !isPaired {
						if hasHCITool {
							go func(target string) {
								bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
								defer cancel()
								m.runner.Run(bgCtx, []string{"sudo", "hcitool", "dc", target}, platform.CmdOptions{Timeout: 2 * time.Second})
							}(devMAC)
						}
						go func(target string) {
							bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
							defer cancel()
							m.runner.Run(bgCtx, []string{"bluetoothctl", "disconnect", target}, platform.CmdOptions{Timeout: 2 * time.Second})
						}(devMAC)
					}
				}
			} else {
				isConnected = rawConnected && isPaired
			}

			devName := ""
			if match := aliasOnlyRegex.FindStringSubmatch(cleanInfo); len(match) >= 2 && strings.TrimSpace(match[1]) != "" {
				devName = strings.TrimSpace(match[1])
			} else if match := nameOnlyRegex.FindStringSubmatch(cleanInfo); len(match) >= 2 && strings.TrimSpace(match[1]) != "" {
				devName = strings.TrimSpace(match[1])
			} else if fallbackName != "" {
				devName = fallbackName
			} else {
				devName = devMAC
			}

			devices[idx] = BluetoothDevice{
				MAC:       devMAC,
				Name:      devName,
				Connected: isConnected,
				Paired:    isPaired,
				Trusted:   isTrusted,
			}
		}(i, mac, devicesRaw[mac])
	}
	wg.Wait()

	return BluetoothStatus{
		Available:    true,
		Powered:      powered,
		Discoverable: discoverable,
		Pairable:     pairable,
		Name:         btName,
		Devices:      devices,
	}
}

// SetDiscoverable toggles synchronized discoverable and pairable modes with a 120s timeout.
func (m *Manager) SetDiscoverable(ctx context.Context, enabled bool) (map[string]any, error) {
	timeout := 0
	if enabled {
		timeout = DiscoverableTimeoutSeconds
	}
	if m.cfg.MockMode {
		return map[string]any{
			"status":       "ok",
			"discoverable": enabled,
			"pairable":     enabled,
			"timeout":      timeout,
		}, nil
	}

	m.ensureBluetoothPowered(ctx)
	if enabled {
		m.runner.Run(ctx, []string{
			"dbus-send", "--system", "--print-reply", "--dest=org.bluez", "/org/bluez/hci0",
			"org.freedesktop.DBus.Properties.Set",
			"string:org.bluez.Adapter1",
			"string:PairableTimeout",
			fmt.Sprintf("variant:uint32:%d", DiscoverableTimeoutSeconds),
		}, platform.CmdOptions{Timeout: 3 * time.Second})
		resP := m.runner.Run(ctx, []string{"bluetoothctl", "pairable", "on"}, platform.CmdOptions{Timeout: 3 * time.Second})
		m.runner.Run(ctx, []string{"bluetoothctl", "discoverable-timeout", fmt.Sprintf("%d", DiscoverableTimeoutSeconds)}, platform.CmdOptions{Timeout: 3 * time.Second})
		resD := m.runner.Run(ctx, []string{"bluetoothctl", "discoverable", "on"}, platform.CmdOptions{Timeout: 3 * time.Second})
		if resD.Code != 0 || resP.Code != 0 {
			errMsg := resD.Stderr
			if errMsg == "" {
				errMsg = resP.Stderr
			}
			return nil, platform.ErrInternal(fmt.Sprintf("페어링 검색 허용 활성화 실패: %s", errMsg))
		}
	} else {
		resD := m.runner.Run(ctx, []string{"bluetoothctl", "discoverable", "off"}, platform.CmdOptions{Timeout: 3 * time.Second})
		m.runner.Run(ctx, []string{"bluetoothctl", "pairable", "off"}, platform.CmdOptions{Timeout: 3 * time.Second})
		if resD.Code != 0 {
			return nil, platform.ErrInternal(fmt.Sprintf("페어링 모드 해제 실패: %s", resD.Stderr))
		}
	}

	return map[string]any{
		"status":       "ok",
		"discoverable": enabled,
		"pairable":     enabled,
		"timeout":      timeout,
	}, nil
}

// SetPairable toggles adapter pairable mode.
func (m *Manager) SetPairable(ctx context.Context, enabled bool) (map[string]any, error) {
	if m.cfg.MockMode {
		return map[string]any{"status": "ok", "pairable": enabled}, nil
	}
	m.ensureBluetoothPowered(ctx)
	arg := "off"
	if enabled {
		arg = "on"
	}
	res := m.runner.Run(ctx, []string{"bluetoothctl", "pairable", arg}, platform.CmdOptions{})
	if res.Code != 0 {
		return nil, platform.ErrInternal(fmt.Sprintf("Pairable 모드 변경 실패: %s", res.Stderr))
	}
	return map[string]any{"status": "ok", "pairable": enabled}, nil
}

// Connect initiates a Bluetooth audio connection to rawMAC.
func (m *Manager) Connect(ctx context.Context, rawMAC string) (map[string]any, error) {
	mac, err := normalizeMAC(rawMAC)
	if err != nil {
		return nil, err
	}
	if m.cfg.MockMode {
		return map[string]any{"status": "ok", "mac": mac}, nil
	}

	m.ensureBluetoothPowered(ctx)
	res := m.runner.Run(ctx, []string{"bluetoothctl", "connect", mac}, platform.CmdOptions{Timeout: 15 * time.Second})
	cleanOut := strings.TrimSpace(stripANSI(res.Stdout))
	cleanErr := strings.TrimSpace(stripANSI(res.Stderr))
	combined := strings.TrimSpace(cleanOut + " " + cleanErr)

	if strings.Contains(combined, "Protocol not available") {
		return nil, platform.ErrInternal("블루투스 오디오 프로필(A2DP Sink)을 사용할 수 없습니다. PipeWire/WirePlumber 블루투스 설정을 확인하세요.")
	}
	if res.Code != 0 || strings.Contains(combined, "Failed to connect") {
		if strings.Contains(combined, "br-connection-page-timeout") {
			return nil, platform.ErrInternal("기기 연결 실패 (응답 시간 초과 — 대상 기기의 전원과 블루투스 상태를 확인하세요)")
		}
		detail := cleanOut
		if detail == "" {
			detail = cleanErr
		}
		return nil, platform.ErrInternal(fmt.Sprintf("기기 연결 실패: %s", detail))
	}

	if m.settleDelay > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(m.settleDelay):
		}
	}

	flags := m.getDeviceFlags(ctx, mac)
	if !flags.connected {
		return nil, platform.ErrInternal("기기 연결이 유지되지 않았습니다. 상대 기기(PC/스마트폰)의 블루투스 설정에서 다시 연결해보세요.")
	}
	hasAudioBackend, activeAudioMACs := m.getActiveBTAudioMACs(ctx)
	if hasAudioBackend && flags.hasAudioProfile {
		if _, ok := activeAudioMACs[mac]; !ok {
			return nil, platform.ErrInternal("블루투스 오디오 프로필(A2DP) 연결이 성립되지 않았습니다. 상대 기기에서 오디오 출력 장치로 연결해주세요.")
		}
	}
	return map[string]any{"status": "ok", "mac": mac}, nil
}

// Disconnect terminates an active Bluetooth connection and clears stale ACL links.
func (m *Manager) Disconnect(ctx context.Context, rawMAC string) (map[string]any, error) {
	mac, err := normalizeMAC(rawMAC)
	if err != nil {
		return nil, err
	}
	if m.cfg.MockMode {
		return map[string]any{"status": "ok", "mac": mac}, nil
	}

	res := m.runner.Run(ctx, []string{"bluetoothctl", "disconnect", mac}, platform.CmdOptions{Timeout: 10 * time.Second})
	if m.hasCmd("hcitool") {
		m.runner.Run(ctx, []string{"sudo", "hcitool", "dc", mac}, platform.CmdOptions{Timeout: 3 * time.Second})
	}
	combinedLower := strings.ToLower(res.Stdout + " " + res.Stderr)
	if res.Code != 0 && !strings.Contains(res.Stdout, "Successful") && !strings.Contains(combinedLower, "not connected") {
		detail := res.Stderr
		if detail == "" {
			detail = res.Stdout
		}
		return nil, platform.ErrInternal(fmt.Sprintf("연결 해제 실패: %s", detail))
	}
	return map[string]any{"status": "ok", "mac": mac}, nil
}

// Remove unpairs and deletes a Bluetooth device.
func (m *Manager) Remove(ctx context.Context, rawMAC string) (map[string]any, error) {
	mac, err := normalizeMAC(rawMAC)
	if err != nil {
		return nil, err
	}
	if m.cfg.MockMode {
		return map[string]any{"status": "ok", "mac": mac}, nil
	}
	if m.hasCmd("hcitool") {
		m.runner.Run(ctx, []string{"sudo", "hcitool", "dc", mac}, platform.CmdOptions{Timeout: 3 * time.Second})
	}
	res := m.runner.Run(ctx, []string{"bluetoothctl", "remove", mac}, platform.CmdOptions{})
	if res.Code != 0 {
		return nil, platform.ErrInternal(fmt.Sprintf("기기 삭제 실패: %s", res.Stderr))
	}
	return map[string]any{"status": "ok", "mac": mac}, nil
}

// Scan discovers nearby unpaired Bluetooth devices.
func (m *Manager) Scan(ctx context.Context) map[string]any {
	if m.cfg.MockMode {
		if m.mockScanDelay > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(m.mockScanDelay):
			}
		}
		return map[string]any{
			"devices": []ScannedDevice{
				{MAC: "12:34:56:78:9A:BC", Name: "Galaxy S24 Ultra"},
				{MAC: "AA:BB:CC:11:22:33", Name: "iPhone 16 Pro"},
				{MAC: "98:76:54:32:10:FE", Name: "iPad Pro 11"},
			},
		}
	}

	m.ensureBluetoothPowered(ctx)
	m.runner.Run(ctx, []string{"bluetoothctl", "--timeout", "7", "scan", "on"}, platform.CmdOptions{Timeout: 12 * time.Second})

	pairedMACs := make(map[string]struct{})
	for _, cmdArgs := range [][]string{
		{"bluetoothctl", "devices", "Paired"},
		{"bluetoothctl", "paired-devices"},
	} {
		resPaired := m.runner.Run(ctx, cmdArgs, platform.CmdOptions{})
		if resPaired.Code == 0 && resPaired.Stdout != "" {
			for _, line := range strings.Split(resPaired.Stdout, "\n") {
				clean := strings.TrimSpace(stripANSI(line))
				if match := deviceLineRegex.FindStringSubmatch(clean); len(match) >= 2 {
					pairedMACs[strings.ToUpper(match[1])] = struct{}{}
				}
			}
			break
		}
	}

	scanned := []ScannedDevice{}
	seen := make(map[string]struct{})
	resDev := m.runner.Run(ctx, []string{"bluetoothctl", "devices"}, platform.CmdOptions{})
	if resDev.Code == 0 && resDev.Stdout != "" {
		for _, line := range strings.Split(resDev.Stdout, "\n") {
			clean := strings.TrimSpace(stripANSI(line))
			if clean == "" {
				continue
			}
			match := deviceLineRegex.FindStringSubmatch(clean)
			if len(match) < 2 {
				continue
			}
			mac := strings.ToUpper(match[1])
			if _, isPaired := pairedMACs[mac]; isPaired {
				continue
			}
			if _, already := seen[mac]; already {
				continue
			}
			seen[mac] = struct{}{}

			name := ""
			if len(match) >= 3 {
				name = strings.TrimSpace(match[2])
			}
			if name == "" || name == mac {
				resInfo := m.runner.Run(ctx, []string{"bluetoothctl", "info", mac}, platform.CmdOptions{Timeout: 2 * time.Second})
				if resInfo.Code == 0 && resInfo.Stdout != "" {
					cleanInfo := stripANSI(resInfo.Stdout)
					if mAlias := aliasNameRegex.FindStringSubmatch(cleanInfo); len(mAlias) >= 2 {
						name = strings.TrimSpace(mAlias[1])
					}
				}
			}
			if name == "" {
				name = mac
			}
			scanned = append(scanned, ScannedDevice{MAC: mac, Name: name})
		}
	}
	return map[string]any{"devices": scanned}
}

// Pair pairs, trusts, and connects to rawMAC.
func (m *Manager) Pair(ctx context.Context, rawMAC string) (map[string]any, error) {
	mac, err := normalizeMAC(rawMAC)
	if err != nil {
		return nil, err
	}
	if m.cfg.MockMode {
		return map[string]any{"status": "connected", "mac": mac}, nil
	}

	m.ensureBluetoothPowered(ctx)
	m.runner.Run(ctx, []string{"bluetoothctl", "pairable", "on"}, platform.CmdOptions{Timeout: 3 * time.Second})

	resPair := m.runner.Run(ctx, []string{"bluetoothctl", "pair", mac}, platform.CmdOptions{Timeout: 25 * time.Second})
	cleanPOut := strings.TrimSpace(stripANSI(resPair.Stdout))
	cleanPErr := strings.TrimSpace(stripANSI(resPair.Stderr))

	flags := m.getDeviceFlags(ctx, mac)
	if !flags.paired {
		errMsg := cleanPOut
		if errMsg == "" {
			errMsg = cleanPErr
		}
		if errMsg == "" {
			errMsg = "Paired 상태 확인 실패"
		}
		return nil, platform.ErrInternal(fmt.Sprintf("페어링 실패 (상대 기기에서 페어링 요청 승인 또는 페어링 대기 상태를 확인하세요): %s", errMsg))
	}

	m.runner.Run(ctx, []string{"bluetoothctl", "trust", mac}, platform.CmdOptions{Timeout: 5 * time.Second})

	resConn := m.runner.Run(ctx, []string{"bluetoothctl", "connect", mac}, platform.CmdOptions{Timeout: 15 * time.Second})
	cleanCOut := strings.TrimSpace(stripANSI(resConn.Stdout))
	cleanCErr := strings.TrimSpace(stripANSI(resConn.Stderr))
	combinedC := strings.TrimSpace(cleanCOut + " " + cleanCErr)

	if m.settleDelay > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(m.settleDelay):
		}
	}

	flags = m.getDeviceFlags(ctx, mac)
	hasAudioBackend, activeAudioMACs := m.getActiveBTAudioMACs(ctx)
	_, hasAudioMAC := activeAudioMACs[mac]
	trulyConnected := flags.connected && (!(hasAudioBackend && flags.hasAudioProfile) || hasAudioMAC)

	if !trulyConnected || resConn.Code != 0 || strings.Contains(combinedC, "Failed to connect") {
		return map[string]any{
			"status":  "paired",
			"mac":     mac,
			"message": "페어링은 완료되었으나 오디오 연결이 완료되지 않았습니다. 상대 기기(PC/스마트폰)의 블루투스 설정에서 이 서버를 선택해 연결해보세요.",
		}, nil
	}

	return map[string]any{"status": "connected", "mac": mac}, nil
}

func (m *Manager) handleStatus(w http.ResponseWriter, r *http.Request) {
	platform.WriteJSON(w, http.StatusOK, m.GetStatus(r.Context()))
}

func (m *Manager) handleDiscoverable(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	resp, err := m.SetDiscoverable(r.Context(), req.Enabled)
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, resp)
}

func (m *Manager) handlePairable(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	resp, err := m.SetPairable(r.Context(), req.Enabled)
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, resp)
}

func (m *Manager) handleConnect(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MAC string `json:"mac"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	resp, err := m.Connect(r.Context(), req.MAC)
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, resp)
}

func (m *Manager) handleDisconnect(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MAC string `json:"mac"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	resp, err := m.Disconnect(r.Context(), req.MAC)
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, resp)
}

func (m *Manager) handleRemove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MAC string `json:"mac"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	resp, err := m.Remove(r.Context(), req.MAC)
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, resp)
}

func (m *Manager) handleScan(w http.ResponseWriter, r *http.Request) {
	platform.WriteJSON(w, http.StatusOK, m.Scan(r.Context()))
}

func (m *Manager) handlePair(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MAC string `json:"mac"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	resp, err := m.Pair(r.Context(), req.MAC)
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, resp)
}
