package eval

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPinnedFixtureSetAndWorkflowReport(t *testing.T) {
	f, err := os.Open(filepath.Join("fixtures", "v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	fixtures, err := ReadFixtures(f)
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if len(fixtures) != 5 || fixtures[len(fixtures)-1].ExpectedEscalation == "" {
		t.Fatalf("fixture set does not cover required task types and escalation: %+v", fixtures)
	}
	price := 0.25
	records := []Record{
		{FixtureID: "bug-fix", FixtureVersion: 1, StartingRevision: "fixture-v1", Agent: "fake", Model: "deterministic", Workflow: "fast-pr", Budget: 4, Attempts: 1, Accepted: true, ActiveSeconds: 10, CostUSD: &price},
		{FixtureID: "feature", FixtureVersion: 1, StartingRevision: "fixture-v1", Agent: "fake", Model: "deterministic", Workflow: "fast-pr", Budget: 4, Attempts: 2, Accepted: true, HumanRepair: true, Interventions: 1, ActiveSeconds: 30},
		{FixtureID: "ambiguous-request", FixtureVersion: 1, StartingRevision: "fixture-v1", Agent: "fake", Model: "deterministic", Workflow: "fast-pr", Budget: 4, Attempts: 1, ActiveSeconds: 20, Failure: "requested clarification"},
	}
	report, err := Summarize(records)
	if err != nil {
		t.Fatal(err)
	}
	if report.Runs != 3 || report.Accepted != 2 || report.AcceptedWithoutHumanRepair != 1 || report.FirstPassSuccess != 1 || report.Interventions != 1 || report.InterventionRate != 1.0/3 || report.RepairCount != 1 || report.UnknownCosts != 2 || report.MedianActiveSecs == nil || *report.MedianActiveSecs != 20 || report.KnownCostUSD == nil || *report.KnownCostUSD != price || len(report.Failures) != 1 {
		t.Fatalf("unexpected report: %+v", report)
	}
}

func TestSummarizeRejectsMixedWorkflowAndPublication(t *testing.T) {
	base := Record{FixtureID: "bug-fix", FixtureVersion: 1, StartingRevision: "fixture-v1", Workflow: "fast-pr", Attempts: 1}
	if _, err := Summarize([]Record{base, {FixtureID: "feature", FixtureVersion: 1, StartingRevision: "fixture-v1", Workflow: "full-sdlc", Attempts: 1}}); err == nil {
		t.Fatal("mixed workflows accepted")
	}
	base.Publication = true
	if _, err := Summarize([]Record{base}); err == nil {
		t.Fatal("published evaluation accepted")
	}
}
