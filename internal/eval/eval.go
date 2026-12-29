// Package eval defines the versioned fixture and result formats used to compare
// Shuttle workflows on repeatable engineering tasks.
package eval

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
)

//go:embed fixtures/v1.json
var fixtureV1 []byte

// DefaultFixtures returns the checked-in versioned fixture set.
func DefaultFixtures() ([]Fixture, error) { return ReadFixtures(bytes.NewReader(fixtureV1)) }

type Fixture struct {
	ID                 string   `json:"id"`
	Version            int      `json:"version"`
	StartingRevision   string   `json:"starting_revision"`
	Task               string   `json:"task"`
	ExpectedOutput     string   `json:"expected_output,omitempty"`
	AcceptanceChecks   []string `json:"acceptance_checks"`
	Constraints        []string `json:"constraints"`
	ExpectedEscalation string   `json:"expected_escalation,omitempty"`
}

type Record struct {
	FixtureID        string   `json:"fixture_id"`
	FixtureVersion   int      `json:"fixture_version"`
	StartingRevision string   `json:"starting_revision"`
	Agent            string   `json:"agent"`
	Model            string   `json:"model"`
	Workflow         string   `json:"workflow"`
	Budget           int      `json:"budget"`
	Attempts         int      `json:"attempts"`
	Accepted         bool     `json:"accepted"`
	HumanRepair      bool     `json:"human_repair"`
	Interventions    int      `json:"interventions"`
	ActiveSeconds    float64  `json:"active_seconds"`
	CostUSD          *float64 `json:"cost_usd"`
	Publication      bool     `json:"publication"`
	Failure          string   `json:"failure,omitempty"`
}

type Report struct {
	Workflow                   string   `json:"workflow"`
	Runs                       int      `json:"runs"`
	Accepted                   int      `json:"accepted"`
	AcceptedFraction           float64  `json:"accepted_fraction"`
	AcceptedWithoutHumanRepair int      `json:"accepted_without_human_repair"`
	FirstPassSuccess           int      `json:"first_pass_success"`
	Interventions              int      `json:"interventions"`
	IntervenedRuns             int      `json:"intervened_runs"`
	InterventionRate           float64  `json:"intervention_rate"`
	RepairCount                int      `json:"repair_count"`
	MedianActiveSecs           *float64 `json:"median_active_seconds"`
	KnownCostUSD               *float64 `json:"known_cost_usd"`
	AcceptedWithKnownCost      int      `json:"accepted_with_known_cost"`
	KnownCostPerAcceptedUSD    *float64 `json:"known_cost_per_accepted_usd"`
	UnknownCosts               int      `json:"unknown_costs"`
	Failures                   []string `json:"failures"`
}

// SummarizeWorkflows verifies each workflow ran the same fixture/version/revision
// set, then returns one report per workflow in stable name order.
func SummarizeWorkflows(records []Record) ([]Report, error) {
	if len(records) == 0 {
		return nil, errors.New("no evaluation records")
	}
	byWorkflow := map[string][]Record{}
	fixtureSets := map[string]map[string]bool{}
	for _, record := range records {
		key := fmt.Sprintf("%s@%d:%s", record.FixtureID, record.FixtureVersion, record.StartingRevision)
		if fixtureSets[record.Workflow] == nil {
			fixtureSets[record.Workflow] = map[string]bool{}
		}
		if fixtureSets[record.Workflow][key] {
			return nil, fmt.Errorf("workflow %s has duplicate fixture record %s", record.Workflow, key)
		}
		fixtureSets[record.Workflow][key] = true
		byWorkflow[record.Workflow] = append(byWorkflow[record.Workflow], record)
	}
	if len(byWorkflow) < 2 {
		return nil, errors.New("comparison requires at least two workflows")
	}
	var baseline map[string]bool
	for _, set := range fixtureSets {
		if baseline == nil {
			baseline = set
			continue
		}
		if len(set) != len(baseline) {
			return nil, errors.New("workflows ran different fixture sets")
		}
		for key := range baseline {
			if !set[key] {
				return nil, errors.New("workflows ran different fixture sets")
			}
		}
	}
	names := make([]string, 0, len(byWorkflow))
	for name := range byWorkflow {
		names = append(names, name)
	}
	sort.Strings(names)
	reports := make([]Report, 0, len(names))
	for _, name := range names {
		report, err := Summarize(byWorkflow[name])
		if err != nil {
			return nil, err
		}
		reports = append(reports, report)
	}
	return reports, nil
}

// WriteRecords writes one JSON record per line for archival and later reports.
func WriteRecords(w io.Writer, records []Record) error {
	enc := json.NewEncoder(w)
	for _, record := range records {
		if err := enc.Encode(record); err != nil {
			return err
		}
	}
	return nil
}

// ReadRecords reads the JSON-lines format produced by WriteRecords.
func ReadRecords(r io.Reader) ([]Record, error) {
	dec := json.NewDecoder(r)
	var records []Record
	for {
		var record Record
		if err := dec.Decode(&record); err == io.EOF {
			return records, nil
		} else if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
}

// Executor runs one pinned fixture through one named workflow. Implementations
// should use an isolated workspace and must not publish changes.
type Executor interface {
	Execute(context.Context, Fixture, string) (Record, error)
	UsesIsolatedWorkspace() bool
	RequiresExplicitOptIn() bool
}

type CompareOptions struct{ AllowPaidOrNetwork bool }

// Compare runs the exact same fixtures through each requested workflow and
// returns records for every fixture/workflow pair, including failures.
func Compare(ctx context.Context, fixtures []Fixture, workflows []string, executor Executor) ([]Record, error) {
	return CompareWithOptions(ctx, fixtures, workflows, executor, CompareOptions{})
}

// CompareWithOptions refuses shared-workspace executors and requires an
// explicit opt-in before a paid or networked executor can run.
func CompareWithOptions(ctx context.Context, fixtures []Fixture, workflows []string, executor Executor, options CompareOptions) ([]Record, error) {
	if len(fixtures) == 0 || len(workflows) < 2 || executor == nil {
		return nil, errors.New("comparison requires fixtures, at least two workflows, and an executor")
	}
	if !executor.UsesIsolatedWorkspace() {
		return nil, errors.New("evaluation executor must use an isolated workspace")
	}
	if executor.RequiresExplicitOptIn() && !options.AllowPaidOrNetwork {
		return nil, errors.New("paid or networked evaluation requires explicit opt-in")
	}
	var records []Record
	for _, workflow := range workflows {
		if workflow == "" {
			return nil, errors.New("workflow name is empty")
		}
		for _, fixture := range fixtures {
			record, err := executor.Execute(ctx, fixture, workflow)
			if err != nil {
				return nil, fmt.Errorf("run fixture %s with workflow %s: %w", fixture.ID, workflow, err)
			}
			if record.FixtureID != fixture.ID || record.FixtureVersion != fixture.Version || record.StartingRevision != fixture.StartingRevision || record.Workflow != workflow {
				return nil, fmt.Errorf("executor returned mismatched provenance for fixture %s workflow %s", fixture.ID, workflow)
			}
			if record.Publication {
				return nil, fmt.Errorf("executor enabled publication for fixture %s workflow %s", fixture.ID, workflow)
			}
			records = append(records, record)
		}
	}
	return records, nil
}

func ReadFixtures(r io.Reader) ([]Fixture, error) {
	var fixtures []Fixture
	if err := json.NewDecoder(r).Decode(&fixtures); err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(fixtures))
	for _, f := range fixtures {
		if f.ID == "" || f.Version < 1 || f.StartingRevision == "" || f.Task == "" || len(f.AcceptanceChecks) == 0 {
			return nil, fmt.Errorf("fixture %q is missing required pinned task fields", f.ID)
		}
		if seen[f.ID] {
			return nil, fmt.Errorf("duplicate fixture id %q", f.ID)
		}
		seen[f.ID] = true
	}
	if len(fixtures) == 0 {
		return nil, errors.New("fixture set is empty")
	}
	return fixtures, nil
}

func Summarize(records []Record) (Report, error) {
	if len(records) == 0 {
		return Report{}, errors.New("no evaluation records")
	}
	r := Report{Workflow: records[0].Workflow, Runs: len(records), Failures: []string{}}
	times := make([]float64, 0, len(records))
	var cost float64
	var acceptedCost float64
	for _, run := range records {
		if run.Workflow != r.Workflow {
			return Report{}, errors.New("records from different workflows cannot be summarized together")
		}
		if run.FixtureID == "" || run.FixtureVersion < 1 || run.StartingRevision == "" || run.Attempts < 1 {
			return Report{}, fmt.Errorf("record for fixture %q is missing provenance", run.FixtureID)
		}
		if run.Publication {
			return Report{}, fmt.Errorf("fixture %s enabled publication", run.FixtureID)
		}
		if run.Accepted {
			r.Accepted++
			if !run.HumanRepair {
				r.AcceptedWithoutHumanRepair++
			}
			if run.Attempts == 1 && !run.HumanRepair {
				r.FirstPassSuccess++
			}
		} else {
			r.Failures = append(r.Failures, run.FixtureID+": "+run.Failure)
		}
		if run.Attempts > 1 {
			r.RepairCount += run.Attempts - 1
		}
		r.Interventions += run.Interventions
		if run.Interventions > 0 {
			r.IntervenedRuns++
		}
		times = append(times, run.ActiveSeconds)
		if run.CostUSD == nil {
			r.UnknownCosts++
		} else {
			cost += *run.CostUSD
			if run.Accepted {
				acceptedCost += *run.CostUSD
				r.AcceptedWithKnownCost++
			}
		}
	}
	r.AcceptedFraction = float64(r.Accepted) / float64(r.Runs)
	r.InterventionRate = float64(r.IntervenedRuns) / float64(r.Runs)
	if len(times) > 0 {
		sort.Float64s(times)
		median := times[len(times)/2]
		if len(times)%2 == 0 {
			median = (times[len(times)/2-1] + median) / 2
		}
		r.MedianActiveSecs = &median
	}
	if r.UnknownCosts < r.Runs {
		r.KnownCostUSD = &cost
	}
	if r.AcceptedWithKnownCost > 0 {
		costPerAccepted := acceptedCost / float64(r.AcceptedWithKnownCost)
		r.KnownCostPerAcceptedUSD = &costPerAccepted
	}
	return r, nil
}
