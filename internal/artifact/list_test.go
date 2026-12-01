package artifact

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeArtifactFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runDirWithArtifacts(t *testing.T) string {
	t.Helper()
	runDir := t.TempDir()
	writeArtifactFile(t, filepath.Join(runDir, "artifacts", "spec"), "the spec\n")
	writeArtifactFile(t, filepath.Join(runDir, "artifacts", "plan", "summary"), "the plan\n")
	writeArtifactFile(t, filepath.Join(runDir, "artifacts", "design", "summary"), "the design\n")
	return runDir
}

func TestListArtifactsFlattensStageDirs(t *testing.T) {
	entries, err := List(runDirWithArtifacts(t))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name)
	}
	want := []string{"design/summary", "plan/summary", "spec"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("artifact names = %v, want %v", names, want)
	}
	for _, entry := range entries {
		if entry.Size == 0 {
			t.Fatalf("artifact %s has zero size", entry.Name)
		}
	}
}

func TestListMissingDirIsEmpty(t *testing.T) {
	entries, err := List(t.TempDir())
	if err != nil {
		t.Fatalf("List on run without artifacts returned error: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("entries = %v, want none", entries)
	}
}

func TestFindByStageIDAndExactName(t *testing.T) {
	entries, err := List(runDirWithArtifacts(t))
	if err != nil {
		t.Fatal(err)
	}
	got := Find(entries, "plan")
	if len(got) != 1 || got[0].Name != "plan/summary" {
		t.Fatalf("Find(plan) = %+v, want plan/summary", got)
	}
	got = Find(entries, "plan/summary")
	if len(got) != 1 || got[0].Name != "plan/summary" {
		t.Fatalf("Find(plan/summary) = %+v, want plan/summary", got)
	}
	if matches := Find(entries, "review"); len(matches) != 0 {
		t.Fatalf("Find(review) = %+v, want none", matches)
	}
}
