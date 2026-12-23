package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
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
	_, _, _, err := sandboxArgv([]string{"worker"}, "/repo", "/repo", "/run", "implement", false, false)
	if err != nil && !strings.Contains(err.Error(), "required local sandbox is unavailable") {
		t.Fatalf("sandbox error = %v", err)
	}
	if err == nil && LocalSandbox().Backend != "bubblewrap" {
		t.Fatal("sandbox succeeded although capability report says unavailable")
	}
}

func TestBubblewrapArgvMountsOnlyStageWritablePaths(t *testing.T) {
	readOnly := strings.Join(bubblewrapArgv("bwrap", []string{"worker"}, "/usr/bin/worker", "/repo/worktree", "/run/data", "review", "/repo/.git/worktrees/run", "/run/data/git-common", "/repo/.git/objects", true, false), " ")
	if !strings.Contains(readOnly, "--ro-bind /run/data /run/data") || !strings.Contains(readOnly, "--bind /run/data/artifacts/review /run/data/artifacts/review") || !strings.Contains(readOnly, "--ro-bind /repo/worktree /repo/worktree") || strings.Contains(readOnly, "--bind /repo/worktree /repo/worktree") || strings.Contains(readOnly, "--bind /repo/.git/worktrees/run /repo/.git/worktrees/run") {
		t.Fatalf("read-only stage mounts incorrect: %q", readOnly)
	}
	if !strings.Contains(readOnly, "--ro-bind /run/data/git-common /run/data/git-common") {
		t.Fatalf("read-only stage can write private Git refs: %q", readOnly)
	}
	if !strings.Contains(readOnly, "--ro-bind /repo/.git/objects /repo/.git/objects") {
		t.Fatalf("original Git objects should be read-only and available as alternates: %q", readOnly)
	}
	if !strings.Contains(readOnly, "--unshare-net") {
		t.Fatalf("network should be isolated by default: %q", readOnly)
	}

	implement := strings.Join(bubblewrapArgv("bwrap", []string{"worker"}, "/usr/bin/worker", "/repo/worktree", "/run/data", "implement", "/repo/.git/worktrees/run", "/run/data/git-common", "/repo/.git/objects", false, true), " ")
	if !strings.Contains(implement, "--ro-bind /run/data /run/data") || !strings.Contains(implement, "--bind /run/data/artifacts/implement /run/data/artifacts/implement") || !strings.Contains(implement, "--bind /repo/worktree /repo/worktree") || !strings.Contains(implement, "--bind /repo/.git/worktrees/run /repo/.git/worktrees/run") {
		t.Fatalf("implement stage mounts incorrect: %q", implement)
	}
	if strings.Contains(implement, "--unshare-net") {
		t.Fatalf("network opt-in should preserve stage network: %q", implement)
	}
}

func TestPrepareSandboxGitKeepsNewCommitObjectsPrivateAndImportsRefs(t *testing.T) {
	dir := t.TempDir()
	repoDir := filepath.Join(dir, "repo")
	worktree := filepath.Join(dir, "repo-worktree")
	runDir := filepath.Join(dir, "run")
	for _, args := range [][]string{
		{"init", "-b", "main", repoDir},
		{"-C", repoDir, "config", "user.name", "Test"},
		{"-C", repoDir, "config", "user.email", "test@example.com"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(repoDir, "tracked.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-C", repoDir, "add", "tracked.txt"}, {"-C", repoDir, "commit", "-m", "base"}, {"-C", repoDir, "worktree", "add", "--detach", worktree, "HEAD"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitDir, gitCommon, objects, originalCommon, err := prepareSandboxGit(worktree, repoDir, runDir)
	if err != nil {
		t.Fatal(err)
	}
	gitCtx := &sandboxGitContext{adminDir: gitDir, privateCommon: gitCommon, originalCommon: originalCommon}
	if err := os.WriteFile(filepath.Join(gitDir, "commondir"), []byte(gitCommon+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "GIT_DIR="+gitDir, "GIT_COMMON_DIR="+gitCommon)
	commonCmd := exec.Command("git", "-C", worktree, "rev-parse", "--git-common-dir")
	commonCmd.Env = env
	if commonOut, commonErr := commonCmd.CombinedOutput(); commonErr != nil || strings.TrimSpace(string(commonOut)) != gitCommon {
		t.Fatalf("GIT_COMMON_DIR resolved to %q, want %q: %v", strings.TrimSpace(string(commonOut)), gitCommon, commonErr)
	}
	for _, args := range [][]string{{"-C", worktree, "checkout", "-b", "candidate"}, {"-C", worktree, "config", "user.name", "Test"}, {"-C", worktree, "config", "user.email", "test@example.com"}} {
		cmd := exec.Command("git", args...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in private repo: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(worktree, "tracked.txt"), []byte("candidate\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-C", worktree, "add", "tracked.txt"}, {"-C", worktree, "commit", "-m", "candidate"}} {
		cmd := exec.Command("git", args...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in private repo: %v\n%s", args, err, out)
		}
	}
	cmd := exec.Command("git", "-C", worktree, "rev-parse", "HEAD")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) == "" {
		t.Fatalf("read private candidate head: %v %s", err, out)
	}
	if data, err := os.ReadFile(filepath.Join(gitCommon, "objects", "info", "alternates")); err != nil || strings.TrimSpace(string(data)) != objects {
		t.Fatalf("private Git alternate=%q err=%v, want %q", strings.TrimSpace(string(data)), err, objects)
	}
	if out, err := exec.Command("git", "-C", repoDir, "branch", "--list", "candidate").CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "" {
		t.Fatalf("private branch leaked into original refs: %v %s", err, out)
	}
	if err := restoreSandboxGit(gitCtx); err != nil {
		t.Fatal(err)
	}
	if err := importSandboxGit(worktree, runDir, "candidate"); err != nil {
		t.Fatalf("import sandbox branch: %v", err)
	}
	sharedHead, err := exec.Command("git", "-C", repoDir, "rev-parse", "refs/heads/candidate").Output()
	worktreeHead := execGit(t, worktree, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(string(sharedHead)) == "" || strings.TrimSpace(string(sharedHead)) != strings.TrimSpace(string(worktreeHead)) {
		t.Fatalf("sandbox branch did not import candidate commit: shared=%s worktree=%s err=%v", sharedHead, worktreeHead, err)
	}
}

func execGit(t *testing.T, cwd string, args ...string) []byte {
	t.Helper()
	command := append([]string{"-C", cwd}, args...)
	out, err := exec.Command("git", command...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", command, err, out)
	}
	return out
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

func TestLinuxSandboxEnforcesReadonlyAndImportsImplementCommit(t *testing.T) {
	if LocalSandbox().Backend == "unavailable" {
		t.Skip("Bubblewrap is unavailable on this host")
	}
	root := t.TempDir()
	repoDir := filepath.Join(root, "repo")
	worktree := filepath.Join(root, "worktree")
	runDir := filepath.Join(root, "run")
	for _, args := range [][]string{
		{"init", "-b", "main", repoDir},
		{"-C", repoDir, "config", "user.name", "Test"},
		{"-C", repoDir, "config", "user.email", "test@example.com"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(repoDir, "tracked.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-C", repoDir, "add", "tracked.txt"}, {"-C", repoDir, "commit", "-m", "base"}, {"-C", repoDir, "worktree", "add", "--detach", worktree, "HEAD"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	readOnly, err := runArgv(context.Background(), Request{WorkDir: worktree, RepoPath: repoDir, RunDir: runDir, StageID: "readonly", Sandbox: true, ReadOnly: true, Env: map[string]string{"SHUTTLE_RUN_DIR": runDir}}, []string{"/bin/sh", "-c", "printf output > \"$SHUTTLE_RUN_DIR/artifacts/readonly/output.txt\"; if printf changed > tracked.txt; then exit 23; fi"})
	if err != nil || readOnly.Status != StatusSucceeded {
		t.Fatalf("read-only sandbox result=%+v err=%v", readOnly, err)
	}
	if got, err := os.ReadFile(filepath.Join(runDir, "artifacts", "readonly", "output.txt")); err != nil || string(got) != "output" {
		t.Fatalf("run output=%q err=%v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(worktree, "tracked.txt")); err != nil || string(got) != "base\n" {
		t.Fatalf("read-only stage changed tracked file: %q err=%v", got, err)
	}
	implement, err := runArgv(context.Background(), Request{WorkDir: worktree, RepoPath: repoDir, RunDir: runDir, StageID: "implement", Sandbox: true, Branch: "shuttle/test", Env: map[string]string{"SHUTTLE_RUN_DIR": runDir}}, []string{"/bin/sh", "-c", "git checkout -B shuttle/test && printf candidate > tracked.txt && git add tracked.txt && git commit -m candidate"})
	if err != nil || implement.Status != StatusSucceeded {
		t.Fatalf("implement sandbox result=%+v err=%v", implement, err)
	}
	if got := string(execGit(t, repoDir, "rev-parse", "refs/heads/shuttle/test")); strings.TrimSpace(got) == "" {
		t.Fatal("implementation commit was not imported into the original repository")
	}
}
