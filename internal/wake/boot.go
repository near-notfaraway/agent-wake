package wake

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
)

func bootID() string {
	// A change proves that every previous process is gone; an unavailable ID proves nothing.
	var out []byte
	var err error
	switch runtime.GOOS {
	case "darwin":
		out, err = exec.Command("/usr/sbin/sysctl", "-n", "kern.bootsessionuuid").Output()
	case "linux":
		out, err = os.ReadFile("/proc/sys/kernel/random/boot_id")
	default:
		return ""
	}
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
