//go:build windows

package exec

import (
	"os/exec"
	"strconv"
	"syscall"
)

// killProcessTree makes cancellation (timeout) kill the script's whole
// process tree: taskkill /T walks the children of the interpreter
// (PowerShell, cmd.exe), then the interpreter itself is killed in case
// taskkill failed.
func killProcessTree(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		tk := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
		tk.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		_ = tk.Run()
		return cmd.Process.Kill()
	}
}
