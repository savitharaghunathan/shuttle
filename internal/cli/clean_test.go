package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/pipeline"
	"github.com/savitharaghunathan/shuttle/internal/store"
)

func TestCleanExpiredRunsDryRunAndApply(t *testing.T) {
	workRoot := t.TempDir()
	db, err := store.Open(filepath.Join(workRoot, "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	old := time.Now().UTC().Add(-45 * 24 * time.Hour)
	oldDir := filepath.Join(workRoot, "runs", "old")
	if err := os.MkdirAll(oldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "log.txt"), []byte("old log"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateRun(store.Run{ID: "old", TemplateID: "test", Status: store.RunStatusSucceeded, CWD: workRoot, RunDir: oldDir, CreatedAt: old, UpdatedAt: old}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateRun(store.Run{ID: "failed", TemplateID: "test", Status: store.RunStatusFailed, CWD: workRoot, RunDir: filepath.Join(workRoot, "runs", "failed"), CreatedAt: old, UpdatedAt: old}); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	cutoff := time.Now().UTC().Add(-30 * 24 * time.Hour)
	if err := cleanExpiredRuns(context.Background(), db, pipeline.NewWorktreeManager(), workRoot, cutoff, false, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "dry run") || !strings.Contains(out.String(), "run old") || strings.Contains(out.String(), "run failed") {
		t.Fatalf("unexpected dry-run output:\n%s", out.String())
	}
	if _, err := os.Stat(oldDir); err != nil {
		t.Fatalf("dry run removed run data: %v", err)
	}

	out.Reset()
	if err := cleanExpiredRuns(context.Background(), db, pipeline.NewWorktreeManager(), workRoot, cutoff, true, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatalf("apply did not remove expired run data, stat err=%v", err)
	}
	if _, err := db.GetRun("old"); err != nil {
		t.Fatalf("cleanup should preserve run metadata: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workRoot, "runs", "failed")); !os.IsNotExist(err) {
		t.Fatalf("cleanup touched failed run data, stat err=%v", err)
	}
}

func TestCleanExpiredRunsRejectsPathsOutsideWorkRoot(t *testing.T) {
	workRoot := t.TempDir()
	db, err := store.Open(filepath.Join(workRoot, "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	old := time.Now().UTC().Add(-45 * 24 * time.Hour)
	if err := db.CreateRun(store.Run{ID: "unsafe", TemplateID: "test", Status: store.RunStatusSucceeded, CWD: workRoot, RunDir: filepath.Join(workRoot, "..", "outside"), CreatedAt: old, UpdatedAt: old}); err != nil {
		t.Fatal(err)
	}
	if err := cleanExpiredRuns(context.Background(), db, pipeline.NewWorktreeManager(), workRoot, time.Now().UTC(), false, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "unsafe run directory") {
		t.Fatalf("expected unsafe path error, got %v", err)
	}
}
