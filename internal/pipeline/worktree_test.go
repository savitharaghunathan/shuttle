package pipeline

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestWorktreeManagerAddVerifyAndRemove(t *testing.T) {
	repoPath, baseSHA := initWorktreeTestRepo(t)
	worktreePath := filepath.Join(t.TempDir(), "worktrees", "run-worktree")
	manager := NewWorktreeManager()

	if err := manager.Add(context.Background(), repoPath, worktreePath, baseSHA); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	if err := manager.Verify(context.Background(), worktreePath, baseSHA); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
	if err := manager.Verify(context.Background(), worktreePath, strings.Repeat("0", len(baseSHA))); err == nil {
		t.Fatal("Verify() accepted a different HEAD")
	}
	exists, err := WorktreePathExists(worktreePath)
	if err != nil || !exists {
		t.Fatalf("WorktreePathExists() = %v, %v; want true, nil", exists, err)
	}
	if err := manager.Remove(context.Background(), repoPath, worktreePath); err != nil {
		t.Fatalf("Remove() error = %v", err)
	}
	exists, err = WorktreePathExists(worktreePath)
	if err != nil || exists {
		t.Fatalf("WorktreePathExists() after remove = %v, %v; want false, nil", exists, err)
	}
}

func TestWorktreeManagerDoesNotForceRemoveDirtyWorktree(t *testing.T) {
	repoPath, baseSHA := initWorktreeTestRepo(t)
	worktreePath := filepath.Join(t.TempDir(), "dirty-worktree")
	manager := NewWorktreeManager()
	if err := manager.Add(context.Background(), repoPath, worktreePath, baseSHA); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktreePath, "dirty.txt"), []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := manager.Remove(context.Background(), repoPath, worktreePath); err == nil {
		t.Fatal("Remove() succeeded for a dirty worktree; want non-forced Git error")
	}
	if exists, err := WorktreePathExists(worktreePath); err != nil || !exists {
		t.Fatalf("dirty worktree path existence = %v, %v; want true, nil", exists, err)
	}
}

func TestWorktreeManagerUsesFixedArgvAndReportsCommandErrors(t *testing.T) {
	var gotCWD string
	var gotArgs []string
	wantErr := fmt.Errorf("git rejected request")
	manager := newWorktreeManager(func(_ context.Context, cwd string, args ...string) ([]byte, error) {
		gotCWD = cwd
		gotArgs = append([]string(nil), args...)
		return []byte("detail"), wantErr
	})
	worktreePath := filepath.Join(t.TempDir(), "run-worktree")
	err := manager.Add(context.Background(), "/repo path", worktreePath, "abc123")
	if err == nil || !strings.Contains(err.Error(), wantErr.Error()) {
		t.Fatalf("Add() error = %v, want wrapped command error", err)
	}
	if gotCWD != "/repo path" {
		t.Fatalf("command cwd = %q, want /repo path", gotCWD)
	}
	wantArgs := []string{"worktree", "add", "--detach", worktreePath, "abc123"}
	if !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Fatalf("command args = %#v, want %#v", gotArgs, wantArgs)
	}
	for _, arg := range gotArgs {
		if strings.Contains(arg, " ") && arg != worktreePath {
			t.Fatalf("argument was shell-split: %q", arg)
		}
	}
}

func TestWorktreeManagerValidatesPathsAndMissingWorktree(t *testing.T) {
	manager := NewWorktreeManager()
	if err := manager.Add(context.Background(), ".", "", "abc"); err == nil {
		t.Fatal("Add() accepted empty worktree path")
	}
	if err := manager.Verify(context.Background(), filepath.Join(t.TempDir(), "missing"), "abc"); err == nil {
		t.Fatal("Verify() accepted missing worktree")
	}
	if err := manager.Remove(context.Background(), ".", filepath.Join(t.TempDir(), "missing")); err != nil {
		t.Fatalf("Remove() missing path error = %v, want nil", err)
	}
}

func TestWorktreeManagerPruneUsesFixedArgv(t *testing.T) {
	var gotCWD string
	var gotArgs []string
	manager := newWorktreeManager(func(_ context.Context, cwd string, args ...string) ([]byte, error) {
		gotCWD = cwd
		gotArgs = append([]string(nil), args...)
		return nil, nil
	})
	if err := manager.Prune(context.Background(), "/repo path"); err != nil {
		t.Fatalf("Prune() error = %v", err)
	}
	if gotCWD != "/repo path" || !reflect.DeepEqual(gotArgs, []string{"worktree", "prune"}) {
		t.Fatalf("Prune() command = cwd %q args %#v", gotCWD, gotArgs)
	}
}

func initWorktreeTestRepo(t *testing.T) (string, string) {
	t.Helper()
	repoPath := t.TempDir()
	runGitTestCommand(t, repoPath, "init")
	runGitTestCommand(t, repoPath, "config", "user.name", "Shuttle Test")
	runGitTestCommand(t, repoPath, "config", "user.email", "shuttle-test@example.invalid")
	if err := os.WriteFile(filepath.Join(repoPath, "README.md"), []byte("test repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTestCommand(t, repoPath, "add", "README.md")
	runGitTestCommand(t, repoPath, "commit", "-m", "test base")
	return repoPath, runGitTestCommand(t, repoPath, "rev-parse", "HEAD")
}

func runGitTestCommand(t *testing.T, cwd string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", cwd}, args...)...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}
