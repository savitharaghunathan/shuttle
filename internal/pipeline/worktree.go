package pipeline

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type worktreeCommand func(context.Context, string, ...string) ([]byte, error)

// WorktreeManager manages linked Git worktrees without changing the primary
// repository checkout.
type WorktreeManager struct {
	run worktreeCommand
}

func NewWorktreeManager() *WorktreeManager {
	return &WorktreeManager{run: runGitWorktreeCommand}
}

func newWorktreeManager(run worktreeCommand) *WorktreeManager {
	return &WorktreeManager{run: run}
}

func (m *WorktreeManager) Add(ctx context.Context, repoPath, worktreePath, baseSHA string) error {
	if strings.TrimSpace(repoPath) == "" {
		return fmt.Errorf("add worktree: repository path is empty")
	}
	if strings.TrimSpace(worktreePath) == "" {
		return fmt.Errorf("add worktree: worktree path is empty")
	}
	if strings.TrimSpace(baseSHA) == "" {
		return fmt.Errorf("add worktree: base commit SHA is empty")
	}
	if _, err := os.Stat(worktreePath); err == nil {
		return fmt.Errorf("add worktree: path already exists: %s", worktreePath)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("add worktree: inspect path %s: %w", worktreePath, err)
	}
	if err := os.MkdirAll(filepath.Dir(worktreePath), 0o755); err != nil {
		return fmt.Errorf("add worktree: create parent directory for %s: %w", worktreePath, err)
	}
	if _, err := m.run(ctx, repoPath, "worktree", "add", "--detach", worktreePath, baseSHA); err != nil {
		return fmt.Errorf("add detached worktree at %s from %s: %w", worktreePath, baseSHA, err)
	}
	return nil
}

func (m *WorktreeManager) Remove(ctx context.Context, repoPath, worktreePath string) error {
	if strings.TrimSpace(repoPath) == "" {
		return fmt.Errorf("remove worktree: repository path is empty")
	}
	if strings.TrimSpace(worktreePath) == "" {
		return fmt.Errorf("remove worktree: worktree path is empty")
	}
	exists, err := WorktreePathExists(worktreePath)
	if err != nil {
		return fmt.Errorf("remove worktree: inspect path %s: %w", worktreePath, err)
	}
	if !exists {
		return nil
	}
	if _, err := m.run(ctx, repoPath, "worktree", "remove", worktreePath); err != nil {
		return fmt.Errorf("remove worktree at %s: %w", worktreePath, err)
	}
	return nil
}

func (m *WorktreeManager) Prune(ctx context.Context, repoPath string) error {
	if strings.TrimSpace(repoPath) == "" {
		return fmt.Errorf("prune worktrees: repository path is empty")
	}
	if _, err := m.run(ctx, repoPath, "worktree", "prune"); err != nil {
		return fmt.Errorf("prune stale worktree metadata in %s: %w", repoPath, err)
	}
	return nil
}

func WorktreePathExists(path string) (bool, error) {
	if strings.TrimSpace(path) == "" {
		return false, fmt.Errorf("worktree path is empty")
	}
	_, err := os.Stat(path)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

func (m *WorktreeManager) Verify(ctx context.Context, worktreePath, expectedSHA string) error {
	if strings.TrimSpace(expectedSHA) == "" {
		return fmt.Errorf("verify worktree: expected commit SHA is empty")
	}
	exists, err := WorktreePathExists(worktreePath)
	if err != nil {
		return fmt.Errorf("verify worktree path %s: %w", worktreePath, err)
	}
	if !exists {
		return fmt.Errorf("verify worktree: path does not exist: %s", worktreePath)
	}
	out, err := m.run(ctx, worktreePath, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return fmt.Errorf("verify worktree HEAD at %s: %w", worktreePath, err)
	}
	actualSHA := strings.TrimSpace(string(out))
	if actualSHA != expectedSHA {
		return fmt.Errorf("verify worktree at %s: HEAD is %s, expected %s", worktreePath, actualSHA, expectedSHA)
	}
	return nil
}

func runGitWorktreeCommand(ctx context.Context, cwd string, args ...string) ([]byte, error) {
	argv := append([]string{"-C", cwd}, args...)
	cmd := exec.CommandContext(ctx, "git", argv...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		message := strings.TrimSpace(string(output))
		if message != "" {
			return output, fmt.Errorf("git %s: %w: %s", strings.Join(argv, " "), err, message)
		}
		return output, fmt.Errorf("git %s: %w", strings.Join(argv, " "), err)
	}
	return output, nil
}
