//go:build windows

package dumpclient

import (
	"os/exec"
	"syscall"
)

// detachSidecar hides the sidecar's console window so starting it from a GUI
// build does not flash a console. CREATE_NO_WINDOW = 0x08000000.
func detachSidecar(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
}
