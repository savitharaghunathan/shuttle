package repo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/savitharaghunathan/shuttle/internal/home"
	"github.com/savitharaghunathan/shuttle/internal/registry"
)

func writeFileAll(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func openAtomicRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	return reg
}

func TestImportCloneFailureLeavesNothingBehind(t *testing.T) {
	shuttleHome := t.TempDir()
	t.Setenv("SHUTTLE_HOME", shuttleHome)
	reg := openAtomicRegistry(t)

	boom := errors.New("boom")
	_, err := Import(context.Background(), "org/demo", reg, ImportOpts{
		CloneFn: func(ctx context.Context, url, dest string) error {
			writeFileAll(t, filepath.Join(dest, "partial.txt"), "x")
			return boom
		},
	})
	if !errors.Is(err, boom) {
		t.Fatalf("error = %v, want wrapping %v", err, boom)
	}
	if _, statErr := os.Stat(home.RepoPath("org", "demo")); !os.IsNotExist(statErr) {
		t.Fatalf("destination exists after failed clone: %v", statErr)
	}
	entries, _ := os.ReadDir(filepath.Join(shuttleHome, "repos", ".tmp"))
	if len(entries) != 0 {
		t.Fatalf("temp clone dirs left behind: %v", entries)
	}
	if _, err := reg.Get("org", "demo"); !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("registry entry after failed clone: %v", err)
	}
}

func TestImportRefusesNonGitDestinationAndKeepsIt(t *testing.T) {
	shuttleHome := t.TempDir()
	t.Setenv("SHUTTLE_HOME", shuttleHome)
	reg := openAtomicRegistry(t)

	dest := home.RepoPath("org", "demo")
	writeFileAll(t, filepath.Join(dest, "precious.txt"), "keep me")

	called := false
	_, err := Import(context.Background(), "org/demo", reg, ImportOpts{
		CloneFn: func(context.Context, string, string) error {
			called = true
			return nil
		},
	})
	if err == nil {
		t.Fatal("Import over a non-git directory succeeded, want error")
	}
	if called {
		t.Fatal("clone must not run when the destination is a non-git directory")
	}
	if _, statErr := os.Stat(filepath.Join(dest, "precious.txt")); statErr != nil {
		t.Fatalf("existing destination was modified: %v", statErr)
	}
}

func TestImportConcurrentWinnerIsReused(t *testing.T) {
	shuttleHome := t.TempDir()
	t.Setenv("SHUTTLE_HOME", shuttleHome)
	reg := openAtomicRegistry(t)

	dest := home.RepoPath("org", "demo")
	got, err := Import(context.Background(), "org/demo", reg, ImportOpts{
		CloneFn: func(ctx context.Context, url, tmp string) error {
			writeFileAll(t, filepath.Join(tmp, ".git", "HEAD"), "loser")
			// A concurrent import lands its checkout while ours is cloning.
			writeFileAll(t, filepath.Join(dest, ".git", "HEAD"), "winner")
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != dest {
		t.Fatalf("Path = %q, want %q", got.Path, dest)
	}
	data, _ := os.ReadFile(filepath.Join(dest, ".git", "HEAD"))
	if string(data) != "winner" {
		t.Fatalf("destination HEAD = %q, want the winner's checkout kept", data)
	}
	entries, _ := os.ReadDir(filepath.Join(shuttleHome, "repos", ".tmp"))
	if len(entries) != 0 {
		t.Fatalf("temp clone dirs left behind: %v", entries)
	}
}
