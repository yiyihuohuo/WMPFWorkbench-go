//go:build !windows

package dumpclient

import "os/exec"

// detachSidecar is a no-op outside Windows: the CREATE_NO_WINDOW console flag
// does not exist, and the sidecar has no console to hide.
func detachSidecar(cmd *exec.Cmd) {}
