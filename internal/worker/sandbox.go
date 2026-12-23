package worker

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
)

// SandboxCapabilities describes restrictions this binary can enforce locally.
// Capabilities are reported independently from worker prompt flags because
// prompt compliance is not an operating-system security boundary.
type SandboxCapabilities struct {
	Backend            string `json:"backend"`
	FilesystemReadOnly bool   `json:"filesystem_read_only"`
	RunDirWritable     bool   `json:"run_dir_writable"`
	NetworkIsolation   bool   `json:"network_isolation"`
}

func sandboxProcessEnv(extra map[string]string) []string {
	allowed := map[string]string{}
	for _, key := range []string{"PATH", "HOME", "LANG", "LC_ALL", "TMPDIR"} {
		if value, ok := os.LookupEnv(key); ok {
			allowed[key] = value
		}
	}
	for key, value := range extra {
		allowed[key] = value
	}
	keys := make([]string, 0, len(allowed))
	for key := range allowed {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	env := make([]string, 0, len(keys))
	for _, key := range keys {
		env = append(env, key+"="+allowed[key])
	}
	return env
}

// LocalSandbox reports the available local sandbox backend. Shuttle currently
// enables enforcement only on Linux when bubblewrap is installed. Other
// platforms must fail a required policy rather than silently run unrestricted.
func LocalSandbox() SandboxCapabilities {
	if runtime.GOOS == "linux" {
		if _, err := lookPath("bwrap"); err == nil {
			return SandboxCapabilities{Backend: "bubblewrap", FilesystemReadOnly: true, RunDirWritable: true, NetworkIsolation: true}
		}
	}
	return SandboxCapabilities{Backend: "unavailable"}
}

// sandboxArgv wraps argv in the available backend. Read-only stages may write
// only to runDir; implementation stages may also write to their assigned
// worktree. Network access is disabled unless explicitly requested.
func sandboxArgv(argv []string, workDir, runDir string, readOnly, network bool) ([]string, error) {
	if len(argv) == 0 {
		return nil, fmt.Errorf("sandbox command is empty")
	}
	if runtime.GOOS != "linux" {
		return nil, fmt.Errorf("required local sandbox is unavailable on %s", runtime.GOOS)
	}
	bwrap, err := lookPath("bwrap")
	if err != nil {
		return nil, fmt.Errorf("required local sandbox is unavailable: bubblewrap (bwrap) was not found")
	}
	return bubblewrapArgv(bwrap, argv, workDir, runDir, readOnly, network), nil
}

func bubblewrapArgv(bwrap string, argv []string, workDir, runDir string, readOnly, network bool) []string {
	args := []string{"--die-with-parent", "--new-session", "--ro-bind", "/", "/", "--proc", "/proc", "--dev", "/dev"}
	if !network {
		args = append(args, "--unshare-net")
	}
	if runDir != "" {
		args = append(args, "--bind", runDir, runDir)
	}
	if !readOnly && workDir != "" && workDir != runDir {
		args = append(args, "--bind", workDir, workDir)
	}
	args = append(args, "--chdir", workDir, "--")
	args = append(args, argv...)
	return append([]string{bwrap}, args...)
}

var lookPath = exec.LookPath

func SandboxCapabilitySummary(c SandboxCapabilities) string {
	if c.Backend == "unavailable" {
		return "local sandbox unavailable (worker would run with invoking user's permissions)"
	}
	parts := []string{c.Backend, "filesystem read-only except assigned writable mounts", "run directory writable", "implement worktree writable", "read-only stage worktree protected"}
	if c.NetworkIsolation {
		parts = append(parts, "network isolation available")
	}
	return strings.Join(parts, ", ")
}
