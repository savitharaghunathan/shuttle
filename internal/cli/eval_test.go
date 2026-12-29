package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/savitharaghunathan/shuttle/internal/eval"
)

func TestEvalFixturesCommandPrintsPinnedSet(t *testing.T) {
	var out, errOut bytes.Buffer
	cmd := NewRootCommand(&out, &errOut)
	cmd.SetArgs([]string{"eval", "fixtures"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var fixtures []eval.Fixture
	if err := json.Unmarshal(out.Bytes(), &fixtures); err != nil {
		t.Fatal(err)
	}
	if len(fixtures) != 5 {
		t.Fatalf("fixtures=%d want 5", len(fixtures))
	}
}

func TestEvalReportCommandSummarizesWorkflowRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "records.jsonl")
	records := []eval.Record{
		{FixtureID: "bug-fix", FixtureVersion: 1, StartingRevision: "fixture-v1", Agent: "fake", Model: "deterministic", Workflow: "fast-pr", Attempts: 1, Accepted: true},
		{FixtureID: "bug-fix", FixtureVersion: 1, StartingRevision: "fixture-v1", Agent: "fake", Model: "deterministic", Workflow: "full-sdlc", Attempts: 2, Failure: "not accepted", HumanRepair: true},
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := eval.WriteRecords(f, records); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	cmd := NewRootCommand(&out, &errOut)
	cmd.SetArgs([]string{"eval", "report", path})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var reports []eval.Report
	if err := json.Unmarshal(out.Bytes(), &reports); err != nil {
		t.Fatal(err)
	}
	if len(reports) != 2 || reports[0].Runs != 1 || reports[0].Accepted != 1 || reports[1].Runs != 1 || reports[1].RepairCount != 1 || reports[1].UnknownCosts != 1 || len(reports[1].Failures) != 1 {
		t.Fatalf("reports=%+v", reports)
	}
}
