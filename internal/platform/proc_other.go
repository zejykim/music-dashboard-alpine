//go:build windows

package platform

import (
	"os"
	"os/exec"
)

func terminateProcess(p *os.Process) error {
	if p == nil {
		return nil
	}
	return p.Kill()
}

func setDetachedProcAttr(_ *exec.Cmd) {}
