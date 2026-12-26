package config

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDefaultsDedicated(t *testing.T) {
	tmp := t.TempDir()
	cfg := Load(LoadOptions{
		BaseDir:   tmp,
		ConfigDir: tmp,
		Logger:    SetupLogger("ERROR", &bytes.Buffer{}),
	})

	if cfg.Mode != ModeDedicated {
		t.Fatalf("expected dedicated mode, got %q", cfg.Mode)
	}
	for _, k := range []CapabilityKey{
		CapPowerControl,
		CapHostnameControl,
		CapSSHControl,
		CapAPKUpdates,
		CapUSBMountControl,
		CapSystemServicesControl,
	} {
		if !cfg.Capabilities.Allowed(k) {
			t.Fatalf("expected capability %s to be allowed in dedicated mode", k)
		}
	}
	if cfg.Capabilities.Allowed(CapabilityKey("unknown")) {
		t.Fatal("expected unknown capability to return false")
	}
}

func TestLoadSharedFileAndPartialOverride(t *testing.T) {
	tmp := t.TempDir()
	modeFile := filepath.Join(tmp, "server_mode.json")
	content := `{
		"mode": "shared",
		"capabilities": {
			"usb_mount_control": true
		}
	}`
	if err := os.WriteFile(modeFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := Load(LoadOptions{
		BaseDir:      tmp,
		ConfigDir:    tmp,
		ModeFilePath: modeFile,
		Logger:       SetupLogger("ERROR", &bytes.Buffer{}),
	})

	if cfg.Mode != ModeShared {
		t.Fatalf("expected shared mode, got %q", cfg.Mode)
	}
	if cfg.Capabilities.PowerControl || cfg.Capabilities.HostnameControl || cfg.Capabilities.SSHControl || cfg.Capabilities.APKUpdates || cfg.Capabilities.SystemServicesControl {
		t.Fatalf("expected non-overridden shared capabilities to be false, got %+v", cfg.Capabilities)
	}
	if !cfg.Capabilities.USBMountControl {
		t.Fatal("expected usb_mount_control override from file to be true")
	}
}

func TestLoadEnvOverridesFile(t *testing.T) {
	tmp := t.TempDir()
	modeFile := filepath.Join(tmp, "server_mode.json")
	if err := os.WriteFile(modeFile, []byte(`{"mode":"dedicated"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("MUSIC_DASHBOARD_MODE", "shared")
	t.Setenv("MUSIC_DASHBOARD_ALLOW_POWER", "true")
	t.Setenv("MUSIC_DASHBOARD_ALLOW_APK_UPDATES", "1")
	t.Setenv("MUSIC_DASHBOARD_MOCK", "true")

	cfg := Load(LoadOptions{
		BaseDir:      tmp,
		ConfigDir:    tmp,
		ModeFilePath: modeFile,
		Logger:       SetupLogger("ERROR", &bytes.Buffer{}),
	})

	if cfg.Mode != ModeShared {
		t.Fatalf("expected env MUSIC_DASHBOARD_MODE=shared to override file, got %q", cfg.Mode)
	}
	if !cfg.Capabilities.PowerControl || !cfg.Capabilities.APKUpdates {
		t.Fatalf("expected env capability overrides to be true, got %+v", cfg.Capabilities)
	}
	if cfg.Capabilities.HostnameControl || cfg.Capabilities.SSHControl || cfg.Capabilities.USBMountControl || cfg.Capabilities.SystemServicesControl {
		t.Fatalf("expected remaining shared capabilities to be false, got %+v", cfg.Capabilities)
	}
	if !cfg.MockMode {
		t.Fatal("expected MockMode to be true")
	}
}

func TestLoadCorruptJSONFallsBackToDedicated(t *testing.T) {
	tmp := t.TempDir()
	modeFile := filepath.Join(tmp, "server_mode.json")
	if err := os.WriteFile(modeFile, []byte(`{bad json`), 0o600); err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	cfg := Load(LoadOptions{
		BaseDir:      tmp,
		ConfigDir:    tmp,
		ModeFilePath: modeFile,
		Logger:       SetupLogger("WARN", &logBuf),
	})

	if cfg.Mode != ModeDedicated {
		t.Fatalf("expected fallback to dedicated mode, got %q", cfg.Mode)
	}
	if !cfg.Capabilities.PowerControl {
		t.Fatal("expected fallback capabilities to allow power_control")
	}
	if logBuf.Len() == 0 {
		t.Fatal("expected warning log on corrupt server_mode.json")
	}
}

func TestLoadPortFromWebEnvAndEnvOverride(t *testing.T) {
	logger := SetupLogger("ERROR", &bytes.Buffer{})

	t.Run("default 8000", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("APP_PORT", "")
		cfg := Load(LoadOptions{BaseDir: tmp, ConfigDir: tmp, Logger: logger})
		if cfg.Port != 8000 {
			t.Fatalf("expected default port 8000, got %d", cfg.Port)
		}
	})

	t.Run("reads valid port from web.env", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("APP_PORT", "")
		content := "# comment\nAPP_PORT=\"8088\"\n"
		if err := os.WriteFile(filepath.Join(tmp, "web.env"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := Load(LoadOptions{BaseDir: tmp, ConfigDir: tmp, Logger: logger})
		if cfg.Port != 8088 {
			t.Fatalf("expected port 8088 from web.env, got %d", cfg.Port)
		}
	})

	t.Run("invalid web.env falls back to 8000", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("APP_PORT", "")
		if err := os.WriteFile(filepath.Join(tmp, "web.env"), []byte("APP_PORT=80\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := Load(LoadOptions{BaseDir: tmp, ConfigDir: tmp, Logger: logger})
		if cfg.Port != 8000 {
			t.Fatalf("expected fallback port 8000, got %d", cfg.Port)
		}
	})

	t.Run("env APP_PORT overrides web.env", func(t *testing.T) {
		tmp := t.TempDir()
		if err := os.WriteFile(filepath.Join(tmp, "web.env"), []byte("APP_PORT=8088\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("APP_PORT", "9090")
		cfg := Load(LoadOptions{BaseDir: tmp, ConfigDir: tmp, Logger: logger})
		if cfg.Port != 9090 {
			t.Fatalf("expected env port 9090, got %d", cfg.Port)
		}
	})

	t.Run("explicit opts.Port wins over env and web.env", func(t *testing.T) {
		tmp := t.TempDir()
		if err := os.WriteFile(filepath.Join(tmp, "web.env"), []byte("APP_PORT=8088\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("APP_PORT", "9090")
		cfg := Load(LoadOptions{BaseDir: tmp, ConfigDir: tmp, Port: 7070, Logger: logger})
		if cfg.Port != 7070 {
			t.Fatalf("expected explicit port 7070, got %d", cfg.Port)
		}
	})
}
