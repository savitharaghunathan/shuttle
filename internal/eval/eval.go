// Package eval defines the versioned fixture and result formats used to compare
// Shuttle workflows on repeatable engineering tasks.
package eval

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
)

type Fixture struct {
	ID                 string   `json:"id"`
	Version            int      `json:"version"`
	StartingRevision   string   `json:"starting_revision"`
	Task               string   `json:"task"`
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
	InterventionRate           float64  `json:"intervention_rate"`
	RepairCount                int      `json:"repair_count"`
	MedianActiveSecs           *float64 `json:"median_active_seconds"`
	KnownCostUSD               *float64 `json:"known_cost_usd"`
	UnknownCosts               int      `json:"unknown_costs"`
	Failures                   []string `json:"failures"`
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
		times = append(times, run.ActiveSeconds)
		if run.CostUSD == nil {
			r.UnknownCosts++
		} else {
			cost += *run.CostUSD
		}
	}
	r.AcceptedFraction = float64(r.Accepted) / float64(r.Runs)
	r.InterventionRate = float64(r.Interventions) / float64(r.Runs)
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
	return r, nil
}
