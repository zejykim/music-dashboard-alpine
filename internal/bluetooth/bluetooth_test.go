package bluetooth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

type fakeBTRunner struct {
	mu      sync.Mutex
	calls   []string
	handler func(cmd string) platform.CmdResult
}

func (f *fakeBTRunner) Run(_ context.Context, args []string, _ platform.CmdOptions) platform.CmdResult {
	cmd := strings.Join(args, " ")
	f.mu.Lock()
	f.calls = append(f.calls, cmd)
	f.mu.Unlock()
	if f.handler != nil {
		return f.handler(cmd)
	}
	return platform.CmdResult{Code: 0}
}

func (f *fakeBTRunner) RunShell(context.Context, string, platform.CmdOptions) platform.CmdResult {
	return platform.CmdResult{}
}

func (f *fakeBTRunner) Stream(context.Context, string, platform.CmdOptions, func(string) error) (int, error) {
	return 0, nil
}

func (f *fakeBTRunner) hasCallPrefix(prefix string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func TestBluetoothMockAndMACValidation(t *testing.T) {
	cfg := config.Config{MockMode: true}
	mgr := NewManager(cfg, platform.NewExecRunner(), config.SetupLogger("ERROR", &bytes.Buffer{}))
	mgr.mockScanDelay = 0
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/bluetooth/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var st BluetoothStatus
	if err := json.NewDecoder(rec.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if !st.Available || !st.Powered || len(st.Devices) != 2 {
		t.Fatalf("unexpected mock status: %+v", st)
	}

	// Invalid MAC -> 400
	recBad := httptest.NewRecorder()
	mux.ServeHTTP(recBad, httptest.NewRequest(http.MethodPost, "/api/bluetooth/connect", strings.NewReader(`{"mac":"not-a-mac"}`)))
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid MAC, got %d", recBad.Code)
	}
}

func TestBluetoothLinuxStatusPipeWireFallbackTrustAndScan(t *testing.T) {
	runner := &fakeBTRunner{
		handler: func(cmd string) platform.CmdResult {
			switch {
			case cmd == "bluetoothctl show":
				return platform.CmdResult{
					Code:   0,
					Stdout: "\x1b[0;94mPowered: yes\x1b[0m\nDiscoverable: no\nPairable: yes\nAlias: LivingRoom\n",
				}
			case cmd == "bluealsa-cli list-pcms":
				return platform.CmdResult{Code: 127, Stderr: "not found"}
			case cmd == "pactl list short cards":
				return platform.CmdResult{Code: 0, Stdout: "42\tbluez_card.AA_BB_CC_DD_EE_01\tmodule-bluez5-device.c\n"}
			case cmd == "pactl list short sources" || cmd == "pactl list short sinks":
				return platform.CmdResult{Code: 0}
			case cmd == "bluetoothctl devices":
				return platform.CmdResult{
					Code:   0,
					Stdout: "Device AA:BB:CC:DD:EE:01 iPhone 15\nDevice 11:22:33:44:55:66 Unpaired Phone\n",
				}
			case cmd == "bluetoothctl devices Paired":
				return platform.CmdResult{Code: 0, Stdout: "Device AA:BB:CC:DD:EE:01 iPhone 15\n"}
			case cmd == "bluetoothctl info AA:BB:CC:DD:EE:01":
				return platform.CmdResult{
					Code:   0,
					Stdout: "Alias: iPhone 15\nPaired: yes\nTrusted: no\nConnected: yes\nUUID: Audio Source\n",
				}
			case cmd == "bluetoothctl info 11:22:33:44:55:66":
				return platform.CmdResult{
					Code:   0,
					Stdout: "Name: Unpaired Phone\nPaired: no\nTrusted: no\nConnected: no\n",
				}
			default:
				return platform.CmdResult{Code: 0}
			}
		},
	}

	mgr := NewManager(config.Config{MockMode: false}, runner, config.SetupLogger("ERROR", &bytes.Buffer{}))
	mgr.hasCmd = func(string) bool { return false }
	mgr.settleDelay = 0

	st := mgr.GetStatus(context.Background())
	if !st.Available || !st.Powered || st.Name != "LivingRoom" {
		t.Fatalf("unexpected adapter status: %+v", st)
	}
	if len(st.Devices) != 2 {
		t.Fatalf("expected 2 devices, got %d", len(st.Devices))
	}
	// Devices sorted by MAC: 11:22... then AA:BB...
	if st.Devices[1].MAC != "AA:BB:CC:DD:EE:01" || !st.Devices[1].Connected || !st.Devices[1].Trusted {
		t.Fatalf("expected AA:BB device connected & auto-trusted via PipeWire fallback, got %+v", st.Devices[1])
	}

	// Scan excludes already paired AA:BB:CC:DD:EE:01
	scanResp := mgr.Scan(context.Background())
	scanned := scanResp["devices"].([]ScannedDevice)
	if len(scanned) != 1 || scanned[0].MAC != "11:22:33:44:55:66" {
		t.Fatalf("expected only unpaired device in scan, got %+v", scanned)
	}

	// Discoverable sets PairableTimeout 120 via dbus-send
	discResp, err := mgr.SetDiscoverable(context.Background(), true)
	if err != nil || discResp["timeout"] != DiscoverableTimeoutSeconds {
		t.Fatalf("SetDiscoverable failed: resp=%+v err=%v", discResp, err)
	}
	if !runner.hasCallPrefix("dbus-send --system --print-reply --dest=org.bluez /org/bluez/hci0 org.freedesktop.DBus.Properties.Set string:org.bluez.Adapter1 string:PairableTimeout variant:uint32:120") {
		t.Fatal("expected dbus-send PairableTimeout 120 call")
	}
}

func TestBluetoothLinuxConnectAndPairEdgeCases(t *testing.T) {
	// Protocol not available error mapping
	runnerProto := &fakeBTRunner{
		handler: func(cmd string) platform.CmdResult {
			if cmd == "bluetoothctl show" {
				return platform.CmdResult{Code: 0, Stdout: "Powered: yes\n"}
			}
			if strings.HasPrefix(cmd, "bluetoothctl connect ") {
				return platform.CmdResult{Code: 1, Stdout: "Failed to connect: org.bluez.Error.Failed br-connection-profile-unavailable Protocol not available"}
			}
			return platform.CmdResult{Code: 0}
		},
	}
	mgrProto := NewManager(config.Config{MockMode: false}, runnerProto, config.SetupLogger("ERROR", &bytes.Buffer{}))
	mgrProto.settleDelay = 0
	if _, err := mgrProto.Connect(context.Background(), "aa:bb:cc:dd:ee:01"); err == nil || !strings.Contains(err.Error(), "A2DP") {
		t.Fatalf("expected A2DP Protocol not available error, got %v", err)
	}

	// Pair succeeds, connect does not attach A2DP -> status "paired"
	runnerPair := &fakeBTRunner{
		handler: func(cmd string) platform.CmdResult {
			switch cmd {
			case "bluetoothctl show":
				return platform.CmdResult{Code: 0, Stdout: "Powered: yes\n"}
			case "bluetoothctl info AA:BB:CC:DD:EE:01":
				return platform.CmdResult{Code: 0, Stdout: "Paired: yes\nTrusted: yes\nConnected: no\nUUID: Audio Source\n"}
			default:
				return platform.CmdResult{Code: 0}
			}
		},
	}
	mgrPair := NewManager(config.Config{MockMode: false}, runnerPair, config.SetupLogger("ERROR", &bytes.Buffer{}))
	mgrPair.settleDelay = 0
	pairRes, err := mgrPair.Pair(context.Background(), "AA:BB:CC:DD:EE:01")
	if err != nil {
		t.Fatalf("expected graceful paired result, got err=%v", err)
	}
	if pairRes["status"] != "paired" {
		t.Fatalf("expected status=paired, got %+v", pairRes)
	}
}

func TestBluetoothUnavailableController(t *testing.T) {
	runner := &fakeBTRunner{
		handler: func(cmd string) platform.CmdResult {
			if cmd == "bluetoothctl show" {
				return platform.CmdResult{Code: 0, Stdout: "No default controller available\n"}
			}
			return platform.CmdResult{Code: 0}
		},
	}
	mgr := NewManager(config.Config{MockMode: false}, runner, config.SetupLogger("ERROR", &bytes.Buffer{}))
	mgr.hasCmd = func(string) bool { return true }
	mgr.hasHCI = func() bool { return false }

	st := mgr.GetStatus(context.Background())
	if st.Available {
		t.Fatalf("expected Available=false when no controller exists, got %+v", st)
	}
	if len(st.Devices) != 0 {
		t.Fatalf("expected empty devices slice, got %+v", st.Devices)
	}
	if runner.hasCallPrefix("bluetoothctl devices") {
		t.Fatal("should not query bluetoothctl devices when controller is unavailable")
	}
}
