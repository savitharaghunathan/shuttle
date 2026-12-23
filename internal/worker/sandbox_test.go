package worker

import (
	"runtime"
	"strings"
	"testing"
)

func TestSandboxCapabilityReportIsAccurate(t *testing.T) {
	caps := LocalSandbox()
	if runtime.GOOS != "linux" || caps.Backend == "unavailable" {
		if caps.Backend != "unavailable" || caps.FilesystemReadOnly || caps.RunDirWritable || caps.NetworkIsolation {
			t.Fatalf("unsupported platform reported enforceable capabilities: %+v", caps)
		}
		return
	}
	if caps.Backend != "bubblewrap" || !caps.FilesystemReadOnly || !caps.RunDirWritable || !caps.NetworkIsolation {
		t.Fatalf("bubblewrap capability report is incomplete: %+v", caps)
	}
}

func TestSandboxArgvRequiresAvailableBackend(t *testing.T) {
	_, err := sandboxArgv([]string{"worker"}, "/repo", "/run", false, false)
	if err != nil && !strings.Contains(err.Error(), "required local sandbox is unavailable") {
		t.Fatalf("sandbox error = %v", err)
	}
	if err == nil && LocalSandbox().Backend != "bubblewrap" {
		t.Fatal("sandbox succeeded although capability report says unavailable")
	}
}

func TestBubblewrapArgvMountsOnlyStageWritablePaths(t *testing.T) {
	readOnly := strings.Join(bubblewrapArgv("bwrap", []string{"worker"}, "/repo/worktree", "/run/data", true, false), " ")
	if !strings.Contains(readOnly, "--bind /run/data /run/data") || strings.Contains(readOnly, "--bind /repo/worktree /repo/worktree") {
		t.Fatalf("read-only stage mounts incorrect: %q", readOnly)
	}
	if !strings.Contains(readOnly, "--unshare-net") {
		t.Fatalf("network should be isolated by default: %q", readOnly)
	}

	implement := strings.Join(bubblewrapArgv("bwrap", []string{"worker"}, "/repo/worktree", "/run/data", false, true), " ")
	if !strings.Contains(implement, "--bind /run/data /run/data") || !strings.Contains(implement, "--bind /repo/worktree /repo/worktree") {
		t.Fatalf("implement stage mounts incorrect: %q", implement)
	}
	if strings.Contains(implement, "--unshare-net") {
		t.Fatalf("network opt-in should preserve stage network: %q", implement)
	}
}

func TestSandboxProcessEnvExcludesUnapprovedHostValues(t *testing.T) {
	t.Setenv("SHUTTLE_TEST_SECRET", "secret")
	got := strings.Join(sandboxProcessEnv(map[string]string{"SHUTTLE_RUN_DIR": "/run"}), "\n")
	if strings.Contains(got, "SHUTTLE_TEST_SECRET") {
		t.Fatalf("sandbox env leaked host variable: %q", got)
	}
	if !strings.Contains(got, "SHUTTLE_RUN_DIR=/run") {
		t.Fatalf("sandbox env omitted run-scoped variable: %q", got)
	}
}
