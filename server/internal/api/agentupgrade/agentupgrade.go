// Package agentupgrade holds the one-time upgrade scripts the server sends
// to agents that can't take signed updates yet (built without trusted
// update keys). They run through the ordinary script channel, which every
// agent version supports.
package agentupgrade

import (
	_ "embed"
	"strings"
)

//go:embed upgrade-linux.sh
var linuxScript string

//go:embed upgrade-windows.cmd
var windowsScript string

// Script returns the job language and body that upgrade an agent on goos,
// or ok=false when there is no remote upgrade for that platform.
func Script(goos string) (language, body string, ok bool) {
	switch goos {
	case "linux":
		return "bash", linuxScript, true
	case "windows":
		// cmd.exe reads batch files most reliably with CRLF line endings.
		body := strings.ReplaceAll(strings.ReplaceAll(windowsScript, "\r\n", "\n"), "\n", "\r\n")
		return "batch", body, true
	}
	return "", "", false
}
