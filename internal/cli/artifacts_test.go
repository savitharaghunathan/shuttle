package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/savitharaghunathan/shuttle/internal/artifact"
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

func TestListArtifactsMissingDirIsEmpty(t *testing.T) {
	if hasArtifacts(t.TempDir()) {
		t.Fatal("hasArtifacts = true for run without artifacts")
	}
}

func TestPrintArtifactByStageID(t *testing.T) {
	entries, err := artifact.List(runDirWithArtifacts(t))
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := printArtifact(&out, entries, "plan"); err != nil {
		t.Fatal(err)
	}
	if out.String() != "the plan\n" {
		t.Fatalf("printArtifact(plan) = %q, want %q", out.String(), "the plan\n")
	}

	out.Reset()
	if err := printArtifact(&out, entries, "plan/summary"); err != nil {
		t.Fatal(err)
	}
	if out.String() != "the plan\n" {
		t.Fatalf("printArtifact(plan/summary) = %q, want %q", out.String(), "the plan\n")
	}
}

func TestPrintArtifactUnknownNameListsAvailable(t *testing.T) {
	entries, err := artifact.List(runDirWithArtifacts(t))
	if err != nil {
		t.Fatal(err)
	}
	err = printArtifact(&bytes.Buffer{}, entries, "review")
	if err == nil {
		t.Fatal("printArtifact for unknown name succeeded, want error")
	}
	for _, want := range []string{`no artifact "review"`, "plan/summary", "spec"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %v missing %q", err, want)
		}
	}
}

func TestWriteArtifactTableIncludesPaths(t *testing.T) {
	runDir := runDirWithArtifacts(t)
	entries, err := artifact.List(runDir)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := writeArtifactTable(&out, entries); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"ARTIFACT", "BYTES", "PATH", "plan/summary", filepath.Join(runDir, "artifacts", "spec")} {
		if !strings.Contains(got, want) {
			t.Fatalf("artifact table %q missing %q", got, want)
		}
	}
}
