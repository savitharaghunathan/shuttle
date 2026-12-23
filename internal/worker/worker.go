package worker

import (
	"context"
	"io"
	"sort"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/config"
)

type Status string

const (
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed"
)

type Request struct {
	RunID    string
	StageID  string
	WorkDir  string
	RepoPath string
	RunDir   string
	Prompt   string
	SpecPath string
	Command  []string
	Env      map[string]string
	Timeout  time.Duration
	Agent    string
	Model    string
	ReadOnly bool
	Sandbox  bool
	Network  bool
	Output   io.Writer
	LogPath  string
	Branch   string
	RepoURL  string
}

type Result struct {
	Status              Status
	Summary             string
	Outputs             map[string]string
	ExitCode            *int
	InputTokens         *int64
	OutputTokens        *int64
	EstimatedCostMicros *int64
}

type Worker interface {
	Name() string
	Execute(ctx context.Context, req Request) (Result, error)
}

// CostReportingWorker declares whether every successful dispatch reports an estimated USD cost.
type CostReportingWorker interface {
	Worker
	CanReportEstimatedCost() bool
}

type Registry struct {
	workers map[string]Worker
}

var builtinWorkers = map[string]bool{
	"shell":  true,
	"exec":   true,
	"intake": true,
	"manual": true,
}

func NewRegistry(cfg *config.Config) *Registry {
	presets := config.DefaultWorkerPresets()
	if cfg != nil {
		for name, preset := range cfg.Workers {
			presets[name] = preset
		}
	}

	workers := map[string]Worker{
		"shell":  NewShellWorker(presets["shell"]),
		"exec":   NewExecWorker(),
		"intake": NewIntakeWorker(),
	}
	for name, preset := range presets {
		if builtinWorkers[name] || preset.Bin == "" {
			continue
		}
		workers[name] = NewPresetWorker(name, preset)
	}

	return &Registry{workers: workers}
}

func (r *Registry) Get(name string) (Worker, bool) {
	w, ok := r.workers[name]
	return w, ok
}

func (r *Registry) Register(name string, w Worker) {
	r.workers[name] = w
}

func (r *Registry) Names() []string {
	names := make([]string, 0, len(r.workers))
	for name := range r.workers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
