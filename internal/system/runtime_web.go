package system

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"music-dashboard/internal/platform"
)

const webEnvFilename = "web.env"

// WriteWebEnvPort atomically saves APP_PORT=<port> into <configDir>/web.env (0600).
// The OpenRC user init script sources this file directly on start/restart.
func WriteWebEnvPort(configDir string, port int) (string, error) {
	if port < 1024 || port > 65535 {
		return "", fmt.Errorf("invalid port %d: must be between 1024 and 65535", port)
	}
	if strings.TrimSpace(configDir) == "" {
		return "", errors.New("config directory is empty")
	}
	envPath := filepath.Join(configDir, webEnvFilename)
	content := fmt.Sprintf("APP_PORT=%d\n", port)
	if err := platform.WriteFileAtomic(envPath, []byte(content), 0o600); err != nil {
		return "", err
	}
	return envPath, nil
}
