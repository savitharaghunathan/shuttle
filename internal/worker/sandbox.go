package worker

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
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

type sandboxGitContext struct {
	adminDir       string
	privateCommon  string
	originalCommon string
}

func sandboxProcessEnv(extra map[string]string) []string {
	allowed := map[string]string{}
	for _, key := range []string{"LANG", "LC_ALL"} {
		if value, ok := os.LookupEnv(key); ok {
			allowed[key] = value
		}
	}
	allowed["PATH"] = "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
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
		if bwrap, err := lookPath("bwrap"); err == nil && probeBubblewrap(bwrap) {
			return SandboxCapabilities{Backend: "bubblewrap", FilesystemReadOnly: true, RunDirWritable: true, NetworkIsolation: true}
		}
	}
	return SandboxCapabilities{Backend: "unavailable"}
}

// sandboxArgv wraps argv in the available backend. Read-only stages may write
// only to runDir; implementation stages may also write to their assigned
// worktree. Network access is disabled unless explicitly requested.
func sandboxArgv(argv []string, workDir, repoPath, runDir, stageID string, readOnly, network bool) ([]string, map[string]string, *sandboxGitContext, error) {
	if len(argv) == 0 {
		return nil, nil, nil, fmt.Errorf("sandbox command is empty")
	}
	if stageID != "" && (stageID == "." || stageID == ".." || filepath.Base(stageID) != stageID) {
		return nil, nil, nil, fmt.Errorf("unsafe sandbox stage id %q", stageID)
	}
	if runtime.GOOS != "linux" {
		return nil, nil, nil, fmt.Errorf("required local sandbox is unavailable on %s", runtime.GOOS)
	}
	bwrap, err := lookPath("bwrap")
	if err != nil {
		return nil, nil, nil, fmt.Errorf("required local sandbox is unavailable: bubblewrap (bwrap) was not found")
	}
	if !probeBubblewrap(bwrap) {
		return nil, nil, nil, fmt.Errorf("required local sandbox is unavailable: bubblewrap cannot create the required namespaces")
	}
	workerPath := argv[0]
	if !filepath.IsAbs(workerPath) {
		if resolved, err := lookPath(workerPath); err == nil {
			workerPath = resolved
		}
	}
	gitDir, gitCommon, originalObjects, originalCommon, err := prepareSandboxGit(workDir, repoPath, runDir)
	if err != nil {
		return nil, nil, nil, err
	}
	var gitCtx *sandboxGitContext
	if !readOnly && gitDir != "" {
		gitCtx = &sandboxGitContext{adminDir: gitDir, privateCommon: gitCommon, originalCommon: originalCommon}
		if err := os.WriteFile(filepath.Join(gitDir, "commondir"), []byte(gitCommon+"\n"), 0o600); err != nil {
			return nil, nil, nil, fmt.Errorf("point run worktree at private Git metadata: %w", err)
		}
	}
	env := map[string]string{}
	if runDir != "" {
		dirs := []string{"tmp", "home"}
		if stageID != "" {
			dirs = append(dirs, filepath.Join("artifacts", stageID))
		}
		for _, dir := range dirs {
			if err := os.MkdirAll(filepath.Join(runDir, dir), 0o700); err != nil {
				_ = restoreSandboxGit(gitCtx)
				return nil, nil, nil, fmt.Errorf("prepare sandbox %s: %w", dir, err)
			}
		}
		env["HOME"] = filepath.Join(runDir, "home")
		env["TMPDIR"] = filepath.Join(runDir, "tmp")
	}
	if gitCommon != "" {
		env["GIT_DIR"] = gitDir
		env["GIT_COMMON_DIR"] = gitCommon
	}
	return bubblewrapArgv(bwrap, argv, workerPath, workDir, runDir, stageID, gitDir, gitCommon, originalObjects, readOnly, network), env, gitCtx, nil
}

func restoreSandboxGit(ctx *sandboxGitContext) error {
	if ctx == nil {
		return nil
	}
	return os.WriteFile(filepath.Join(ctx.adminDir, "commondir"), []byte(ctx.originalCommon+"\n"), 0o600)
}

func bubblewrapArgv(bwrap string, argv []string, workerPath, workDir, runDir, stageID, gitDir, gitCommon, originalObjects string, readOnly, network bool) []string {
	args := []string{"--die-with-parent", "--new-session", "--unshare-pid", "--tmpfs", "/"}
	dirs := map[string]bool{"/": true}
	for _, source := range []string{"/usr", "/lib", "/lib64", "/etc/ssl"} {
		if _, err := os.Stat(source); err == nil {
			args = addSandboxDir(args, dirs, filepath.Dir(source))
			args = addSandboxDir(args, dirs, source)
			args = append(args, "--ro-bind", source, source)
		}
	}
	args = append(args, "--symlink", "usr/bin", "/bin", "--symlink", "usr/sbin", "/sbin", "--proc", "/proc", "--dev", "/dev")
	args = addSandboxDir(args, dirs, "/tmp")
	if !network {
		args = append(args, "--unshare-net")
	} else {
		for _, source := range []string{"/etc/resolv.conf", "/etc/hosts"} {
			if _, err := os.Stat(source); err == nil {
				args = addSandboxDir(args, dirs, filepath.Dir(source))
				args = append(args, "--ro-bind", source, source)
			}
		}
	}
	if runDir != "" {
		args = addSandboxDir(args, dirs, runDir)
		args = append(args, "--ro-bind", runDir, runDir)
		writable := []string{filepath.Join(runDir, "tmp"), filepath.Join(runDir, "home")}
		if stageID != "" {
			writable = append(writable, filepath.Join(runDir, "artifacts", stageID))
		}
		for _, path := range writable {
			args = addSandboxDir(args, dirs, path)
			args = append(args, "--bind", path, path)
		}
	}
	if originalObjects != "" {
		args = addSandboxDir(args, dirs, originalObjects)
		args = append(args, "--ro-bind", originalObjects, originalObjects)
	}
	if workerPath != "" && filepath.IsAbs(workerPath) && !pathWithinAny(workerPath, []string{"/usr", "/bin", "/sbin", runDir, workDir}) {
		args = addSandboxDir(args, dirs, filepath.Dir(workerPath))
		args = append(args, "--ro-bind", workerPath, workerPath)
	}
	if gitCommon != "" {
		args = addSandboxDir(args, dirs, gitCommon)
		if readOnly {
			args = append(args, "--ro-bind", gitCommon, gitCommon)
		} else {
			args = append(args, "--bind", gitCommon, gitCommon)
		}
	}
	if workDir != "" && workDir != runDir {
		args = addSandboxDir(args, dirs, workDir)
		if readOnly {
			args = append(args, "--ro-bind", workDir, workDir)
		} else {
			args = append(args, "--bind", workDir, workDir)
		}
	}
	if gitDir != "" && gitDir != workDir && gitDir != runDir {
		args = addSandboxDir(args, dirs, gitDir)
		if readOnly {
			args = append(args, "--ro-bind", gitDir, gitDir)
		} else {
			args = append(args, "--bind", gitDir, gitDir)
		}
	}
	args = append(args, "--chdir", workDir, "--")
	args = append(args, argv...)
	return append([]string{bwrap}, args...)
}

func addSandboxDir(args []string, known map[string]bool, path string) []string {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) || path == "/" {
		return args
	}
	parent := filepath.Dir(path)
	args = addSandboxDir(args, known, parent)
	if !known[path] {
		args = append(args, "--dir", path)
		known[path] = true
	}
	return args
}

func pathWithinAny(path string, roots []string) bool {
	for _, root := range roots {
		if root == "" {
			continue
		}
		rel, err := filepath.Rel(root, path)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
			return true
		}
	}
	return false
}

var lookPath = exec.LookPath

var (
	bwrapProbeOnce sync.Once
	bwrapProbeOK   bool
)

func probeBubblewrap(binary string) bool {
	bwrapProbeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, "--die-with-parent", "--new-session", "--unshare-pid", "--unshare-net", "--tmpfs", "/", "--dir", "/usr", "--ro-bind", "/usr", "/usr", "--proc", "/proc", "--dev", "/dev", "--", "/usr/bin/true")
		bwrapProbeOK = cmd.Run() == nil
	})
	return bwrapProbeOK
}

func prepareSandboxGit(workDir, repoPath, runDir string) (gitDir, gitCommon, originalObjects, originalCommon string, err error) {
	if workDir == "" || runDir == "" {
		return "", "", "", "", nil
	}
	gitDirBytes, err := exec.Command("git", "-C", workDir, "rev-parse", "--absolute-git-dir").Output()
	if err != nil {
		return "", "", "", "", nil // Non-Git worker directories need no Git metadata mounts.
	}
	gitDir = strings.TrimSpace(string(gitDirBytes))
	if repoPath == "" {
		repoPath = workDir
	}
	commonBytes, err := exec.Command("git", "-C", repoPath, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return "", "", "", "", fmt.Errorf("resolve common Git directory: %w", err)
	}
	originalCommon = strings.TrimSpace(string(commonBytes))
	gitCommon = filepath.Join(runDir, "git-common")
	if err := os.MkdirAll(filepath.Join(gitCommon, "objects", "info"), 0o755); err != nil {
		return "", "", "", "", fmt.Errorf("prepare private Git object directory: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(gitCommon, "refs", "heads"), 0o755); err != nil {
		return "", "", "", "", fmt.Errorf("prepare private Git refs: %w", err)
	}
	baseHead, err := exec.Command("git", "-C", workDir, "rev-parse", "--verify", "HEAD").Output()
	if err != nil {
		return "", "", "", "", fmt.Errorf("read run worktree HEAD: %w", err)
	}
	if err := os.WriteFile(filepath.Join(gitCommon, "HEAD"), append(bytes.TrimSpace(baseHead), '\n'), 0o600); err != nil {
		return "", "", "", "", fmt.Errorf("write private Git HEAD: %w", err)
	}
	config := "[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = false\n"
	if err := os.WriteFile(filepath.Join(gitCommon, "config"), []byte(config), 0o600); err != nil {
		return "", "", "", "", fmt.Errorf("write private Git config: %w", err)
	}
	for _, key := range []string{"user.name", "user.email"} {
		value, err := exec.Command("git", "-C", workDir, "config", "--get", key).Output()
		if err == nil && strings.TrimSpace(string(value)) != "" {
			if err := exec.Command("git", "config", "--file", filepath.Join(gitCommon, "config"), key, strings.TrimSpace(string(value))).Run(); err != nil {
				return "", "", "", "", fmt.Errorf("copy Git identity setting %s into sandbox: %w", key, err)
			}
		}
	}
	originalObjects = filepath.Join(originalCommon, "objects")
	if err := os.WriteFile(filepath.Join(gitCommon, "objects", "info", "alternates"), []byte(originalObjects+"\n"), 0o600); err != nil {
		return "", "", "", "", fmt.Errorf("write private Git alternates: %w", err)
	}
	return gitDir, gitCommon, originalObjects, originalCommon, nil
}

func importSandboxGit(workDir, runDir, branch string) error {
	if workDir == "" || runDir == "" || branch == "" {
		return nil
	}
	privateGit := filepath.Join(runDir, "git-common")
	ref := "refs/heads/" + branch
	if output, err := exec.Command("git", "check-ref-format", ref).CombinedOutput(); err != nil {
		return fmt.Errorf("invalid sandbox branch %q: %w: %s", branch, err, strings.TrimSpace(string(output)))
	}
	head, err := exec.Command("git", "--git-dir", privateGit, "rev-parse", "--verify", ref).Output()
	if err != nil {
		refs, _ := exec.Command("git", "--git-dir", privateGit, "show-ref").CombinedOutput()
		return fmt.Errorf("read sandbox branch %s: %w (private refs: %s)", branch, err, strings.TrimSpace(string(refs)))
	}
	candidate := strings.TrimSpace(string(head))
	cmd := exec.Command("git", "-C", workDir, "fetch", "--no-tags", privateGit, ref)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("import sandbox branch %s: %w: %s", branch, err, strings.TrimSpace(string(output)))
	}
	if output, err := exec.Command("git", "-C", workDir, "update-ref", ref, candidate).CombinedOutput(); err != nil {
		return fmt.Errorf("update imported sandbox branch %s: %w: %s", branch, err, strings.TrimSpace(string(output)))
	}
	return nil
}

func SandboxCapabilitySummary(c SandboxCapabilities) string {
	if c.Backend == "unavailable" {
		return "local sandbox unavailable (worker would run with invoking user's permissions)"
	}
	parts := []string{c.Backend, "filesystem read-only by default", "stage artifacts and temporary directories writable", "implement worktree and private Git metadata writable", "read-only stages cannot change the worktree or prior artifacts"}
	if c.NetworkIsolation {
		parts = append(parts, "network isolation available")
	}
	return strings.Join(parts, ", ")
}
