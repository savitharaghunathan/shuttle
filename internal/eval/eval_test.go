package eval

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

type deterministicExecutor struct{ calls [][2]string }

func (*deterministicExecutor) UsesIsolatedWorkspace() bool { return true }
func (*deterministicExecutor) RequiresExplicitOptIn() bool { return false }

func (e *deterministicExecutor) Execute(_ context.Context, fixture Fixture, workflow string) (Record, error) {
	e.calls = append(e.calls, [2]string{fixture.ID, workflow})
	accepted := fixture.ID != "ambiguous-request"
	return Record{FixtureID: fixture.ID, FixtureVersion: fixture.Version, StartingRevision: fixture.StartingRevision, Agent: "fake", Model: "deterministic", Workflow: workflow, Budget: 4, Attempts: 1, Accepted: accepted, ActiveSeconds: 10, Failure: "expected clarification"}, nil
}

func TestCompareRunsSamePinnedInputsThroughBothWorkflows(t *testing.T) {
	fixtures := []Fixture{
		{ID: "bug-fix", Version: 1, StartingRevision: "fixture-v1", Task: "fix", AcceptanceChecks: []string{"check"}},
		{ID: "ambiguous-request", Version: 1, StartingRevision: "fixture-v1", Task: "clarify", AcceptanceChecks: []string{"check"}},
	}
	executor := &deterministicExecutor{}
	records, err := Compare(context.Background(), fixtures, []string{"fast-pr", "full-sdlc"}, executor)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 4 || len(executor.calls) != 4 {
		t.Fatalf("records=%d calls=%v", len(records), executor.calls)
	}
	var stored bytes.Buffer
	if err := WriteRecords(&stored, records); err != nil {
		t.Fatal(err)
	}
	records, err = ReadRecords(&stored)
	if err != nil {
		t.Fatal(err)
	}
	reports, err := SummarizeWorkflows(records)
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 2 || reports[0].Workflow != "fast-pr" || reports[1].Workflow != "full-sdlc" || reports[0].Accepted != reports[1].Accepted || reports[0].Runs != reports[1].Runs || len(reports[0].Failures) != len(reports[1].Failures) {
		t.Fatalf("same fixtures produced incomparable reports: %+v", reports)
	}
}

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
	if report.Runs != 3 || report.Accepted != 2 || report.AcceptedWithoutHumanRepair != 1 || report.FirstPassSuccess != 1 || report.Interventions != 1 || report.IntervenedRuns != 1 || report.InterventionRate != 1.0/3 || report.RepairCount != 1 || report.UnknownCosts != 2 || report.MedianActiveSecs == nil || *report.MedianActiveSecs != 20 || report.KnownCostUSD == nil || *report.KnownCostUSD != price || report.AcceptedWithKnownCost != 1 || report.KnownCostPerAcceptedUSD == nil || *report.KnownCostPerAcceptedUSD != price || len(report.Failures) != 1 {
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

type optInExecutor struct{ deterministicExecutor }

func (*optInExecutor) RequiresExplicitOptIn() bool { return true }

func TestCompareRequiresExplicitOptInForPaidOrNetworkExecutor(t *testing.T) {
	fixtures := []Fixture{{ID: "bug-fix", Version: 1, StartingRevision: "fixture-v1", Task: "fix", AcceptanceChecks: []string{"check"}}}
	executor := &optInExecutor{}
	if _, err := Compare(context.Background(), fixtures, []string{"fast-pr", "full-sdlc"}, executor); err == nil {
		t.Fatal("paid/network executor ran without explicit opt-in")
	}
	if _, err := CompareWithOptions(context.Background(), fixtures, []string{"fast-pr", "full-sdlc"}, executor, CompareOptions{AllowPaidOrNetwork: true}); err != nil {
		t.Fatal(err)
	}
}
