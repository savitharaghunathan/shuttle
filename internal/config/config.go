package config

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/ate"
	"github.com/savitharaghunathan/shuttle/internal/inputlimit"
	"gopkg.in/yaml.v3"
)

// WorkerPreset describes a config-driven worker argv template.
type WorkerPreset struct {
	Bin  string   `yaml:"bin,omitempty"`
	Args []string `yaml:"args,omitempty"`
}

// StageConfig holds a stage-level command override.
type StageConfig struct {
	Command         []string `yaml:"command,omitempty"`
	AllowUnverified bool     `yaml:"allow_unverified,omitempty"`
}

const (
	CheckPolicyRequired = "required"
	CheckPolicyOptional = "optional"
)

type VerificationCheck struct {
	Name    string        `yaml:"name"`
	Command []string      `yaml:"command"`
	Policy  string        `yaml:"policy,omitempty"`
	Timeout time.Duration `yaml:"timeout,omitempty"`
}

type VerificationConfig struct {
	Checks                   []VerificationCheck `yaml:"checks,omitempty"`
	CompareBase              bool                `yaml:"compare_base,omitempty"`
	AllowPreexistingFailures bool                `yaml:"allow_preexisting_failures,omitempty"`
	ProtectedPaths           []string            `yaml:"protected_paths,omitempty"`
	MaxChangedFiles          int                 `yaml:"max_changed_files,omitempty"`
	MaxDiffLines             int                 `yaml:"max_diff_lines,omitempty"`
}

// BudgetConfig bounds cumulative work performed by one run and its child retries.
type BudgetConfig struct {
	MaxActive                 time.Duration `yaml:"max_active,omitempty"`
	MaxInvocations            int           `yaml:"max_invocations,omitempty"`
	MaxRepairs                int           `yaml:"max_repairs,omitempty"`
	MaxEstimatedCostUSDMicros int64         `yaml:"max_estimated_cost_usd_micros,omitempty"`
}

// ReviewRepairConfig opts SDLC runs into a bounded implementation repair loop.
type ReviewRepairConfig struct {
	Enabled    bool `yaml:"enabled,omitempty"`
	MaxRepairs int  `yaml:"max_repairs,omitempty"`
}

// Config is the top-level shuttle.yaml configuration.
type Config struct {
	DefaultWorker     string                  `yaml:"default_worker,omitempty"`
	ReadOnlyWorker    string                  `yaml:"readonly_worker,omitempty"`
	WorkRoot          string                  `yaml:"work_root,omitempty"`
	RetentionDays     int                     `yaml:"retention_days,omitempty"`
	LocalSandbox      bool                    `yaml:"local_sandbox,omitempty"`
	AllowUnrestricted bool                    `yaml:"allow_unrestricted,omitempty"`
	DeliveryMode      string                  `yaml:"delivery_mode,omitempty"`
	Concurrency       int                     `yaml:"concurrency,omitempty"`
	DefaultTimeout    time.Duration           `yaml:"default_timeout,omitempty"`
	Budgets           BudgetConfig            `yaml:"budgets,omitempty"`
	ReviewRepair      ReviewRepairConfig      `yaml:"review_repair,omitempty"`
	Verification      VerificationConfig      `yaml:"verification,omitempty"`
	Test              StageConfig             `yaml:"test,omitempty"`
	OpenPR            StageConfig             `yaml:"open_pr,omitempty"`
	Ship              StageConfig             `yaml:"ship,omitempty"`
	Workers           map[string]WorkerPreset `yaml:"workers,omitempty"`
	Ate               ate.Config              `yaml:"ate,omitempty"`
}

type fileConfig struct {
	DefaultWorker     string                      `yaml:"default_worker"`
	ReadOnlyWorker    string                      `yaml:"readonly_worker"`
	WorkRoot          string                      `yaml:"work_root"`
	RetentionDays     int                         `yaml:"retention_days"`
	LocalSandbox      bool                        `yaml:"local_sandbox"`
	AllowUnrestricted bool                        `yaml:"allow_unrestricted"`
	DeliveryMode      string                      `yaml:"delivery_mode"`
	Concurrency       int                         `yaml:"concurrency"`
	DefaultTimeout    time.Duration               `yaml:"default_timeout"`
	Budgets           BudgetConfig                `yaml:"budgets"`
	ReviewRepair      ReviewRepairConfig          `yaml:"review_repair"`
	Verification      VerificationConfig          `yaml:"verification"`
	Test              StageConfig                 `yaml:"test"`
	OpenPR            StageConfig                 `yaml:"open_pr"`
	Ship              StageConfig                 `yaml:"ship"`
	Workers           map[string]workerPresetYAML `yaml:"workers"`
	Ate               ate.Config                  `yaml:"ate"`
}

type workerPresetYAML struct {
	Bin   string   `yaml:"bin"`
	Shell string   `yaml:"shell"`
	Args  []string `yaml:"args"`
}

// Load reads shuttle.yaml from path and applies design defaults for unset fields.
func Load(path string) (*Config, error) {
	data, err := inputlimit.ReadFile(path, inputlimit.MaxConfigBytes)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}

	var raw fileConfig
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}

	cfg := applyDefaults(&raw)
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate config %s: %w", path, err)
	}
	return cfg, nil
}

// LoadDefaults returns the design defaults without reading a shuttle.yaml file.
func LoadDefaults() *Config {
	return applyDefaults(&fileConfig{})
}

func applyDefaults(raw *fileConfig) *Config {
	cfg := &Config{
		DefaultWorker:     raw.DefaultWorker,
		ReadOnlyWorker:    raw.ReadOnlyWorker,
		WorkRoot:          raw.WorkRoot,
		RetentionDays:     raw.RetentionDays,
		LocalSandbox:      raw.LocalSandbox,
		AllowUnrestricted: raw.AllowUnrestricted,
		DeliveryMode:      raw.DeliveryMode,
		Concurrency:       raw.Concurrency,
		DefaultTimeout:    raw.DefaultTimeout,
		Budgets:           raw.Budgets,
		ReviewRepair:      raw.ReviewRepair,
		Verification:      raw.Verification,
		Test:              raw.Test,
		OpenPR:            raw.OpenPR,
		Ship:              raw.Ship,
		Ate:               raw.Ate,
	}

	if cfg.DefaultWorker == "" {
		cfg.DefaultWorker = "claude"
	}
	if cfg.WorkRoot == "" {
		cfg.WorkRoot = ".shuttle"
	}
	if cfg.RetentionDays <= 0 {
		cfg.RetentionDays = 30
	}
	if cfg.Concurrency == 0 {
		cfg.Concurrency = 2
	}
	if cfg.DeliveryMode == "" {
		cfg.DeliveryMode = "pr"
	}
	if cfg.DefaultTimeout == 0 {
		cfg.DefaultTimeout = 30 * time.Minute
	}
	if len(cfg.OpenPR.Command) == 0 {
		cfg.OpenPR.Command = []string{
			"{{.ShuttleBin}}", "pr", "open",
			"--branch", "{{.Branch}}",
			"--issue", "{{.IssueRef}}",
		}
	}
	if len(cfg.Ship.Command) == 0 {
		cfg.Ship.Command = []string{"echo", "ship skipped: configure ship.command"}
	}

	cfg.Workers = DefaultWorkerPresets()
	for name, preset := range raw.Workers {
		wp := WorkerPreset{Bin: preset.Bin, Args: preset.Args}
		if wp.Bin == "" && preset.Shell != "" {
			wp.Bin = preset.Shell
		}
		if wp.Bin != "" {
			cfg.Workers[name] = wp
		} else if len(wp.Args) > 0 {
			existing := cfg.Workers[name]
			existing.Args = wp.Args
			cfg.Workers[name] = existing
		}
	}

	return cfg
}

func (c *Config) Validate() error {
	if c.ReviewRepair.MaxRepairs < 0 || c.ReviewRepair.MaxRepairs > 2 {
		return fmt.Errorf("review_repair.max_repairs must be between 0 and 2")
	}
	if c.ReviewRepair.Enabled && c.ReviewRepair.MaxRepairs == 0 {
		c.ReviewRepair.MaxRepairs = 2
	}
	if c.Budgets.MaxActive > 0 && c.Budgets.MaxActive < time.Millisecond {
		return fmt.Errorf("budget max_active must be at least 1ms")
	}
	if c.Budgets.MaxActive < 0 || c.Budgets.MaxInvocations < 0 || c.Budgets.MaxRepairs < 0 || c.Budgets.MaxEstimatedCostUSDMicros < 0 {
		return fmt.Errorf("budget limits must be non-negative")
	}
	seen := make(map[string]bool, len(c.Verification.Checks))
	for i, check := range c.Verification.Checks {
		if strings.TrimSpace(check.Name) == "" {
			return fmt.Errorf("verification.checks[%d].name is required", i)
		}
		for _, r := range check.Name {
			if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.", r) {
				return fmt.Errorf("verification check name %q may contain only letters, digits, dot, underscore, and hyphen", check.Name)
			}
		}
		if seen[check.Name] {
			return fmt.Errorf("duplicate verification check name %q", check.Name)
		}
		seen[check.Name] = true
		if len(check.Command) == 0 || strings.TrimSpace(check.Command[0]) == "" {
			return fmt.Errorf("verification check %q command is required", check.Name)
		}
		if check.Policy != "" && check.Policy != CheckPolicyRequired && check.Policy != CheckPolicyOptional {
			return fmt.Errorf("verification check %q has invalid policy %q (want required or optional)", check.Name, check.Policy)
		}
		if check.Timeout < 0 {
			return fmt.Errorf("verification check %q timeout must be positive", check.Name)
		}
	}
	if c.Verification.MaxChangedFiles < 0 || c.Verification.MaxDiffLines < 0 {
		return fmt.Errorf("verification diff limits must be non-negative")
	}
	for _, pattern := range c.Verification.ProtectedPaths {
		if strings.TrimSpace(pattern) == "" || strings.HasPrefix(pattern, "/") || strings.Contains(pattern, `\`) {
			return fmt.Errorf("invalid protected path pattern %q", pattern)
		}
		if _, err := path.Match(pattern, ""); err != nil {
			return fmt.Errorf("invalid protected path pattern %q: %w", pattern, err)
		}
	}
	return nil
}

// EffectiveVerificationChecks maps legacy test.command to one required check
// when no named verification checks are configured.
func (c *Config) EffectiveVerificationChecks() []VerificationCheck {
	if len(c.Verification.Checks) > 0 {
		checks := append([]VerificationCheck(nil), c.Verification.Checks...)
		for i := range checks {
			if checks[i].Policy == "" {
				checks[i].Policy = CheckPolicyRequired
			}
		}
		return checks
	}
	if len(c.Test.Command) == 0 {
		return nil
	}
	return []VerificationCheck{{Name: "test", Command: append([]string(nil), c.Test.Command...), Policy: CheckPolicyRequired, Timeout: c.DefaultTimeout}}
}

var nonProductionShipCommands = [][]string{
	{"echo", "ship skipped: configure ship.command"}, // LoadDefaults
	{"echo", "ship skipped"},                         // legacy scaffold
}

// IsNonProductionShipCommand reports whether the provided command matches
// known non-production (echo) ship command stubs used in defaults/scaffolds.
func IsNonProductionShipCommand(cmd []string) bool {
	for _, stub := range nonProductionShipCommands {
		if slices.Equal(cmd, stub) {
			return true
		}
	}
	return false
}

func (c *Config) EffectiveReadOnlyWorker() string {
	if c.ReadOnlyWorker != "" {
		return c.ReadOnlyWorker
	}
	return c.DefaultWorker
}

func DefaultWorkerPresets() map[string]WorkerPreset {
	return map[string]WorkerPreset{
		"shell": {
			Bin: "/bin/bash",
		},
		"claude": {
			Bin: "claude",
			Args: []string{
				"{{if .Model}}--model{{end}}", "{{.Model}}",
				"-p", "{{.Prompt}}",
			},
		},
		"codex": {
			Bin: "codex",
			Args: []string{
				"{{if .Model}}--model{{end}}", "{{.Model}}",
				"exec", "{{.Prompt}}",
			},
		},
		"opencode": {
			Bin: "opencode",
			Args: []string{
				"{{if .Model}}--model{{end}}", "{{.Model}}",
				"run", "{{.Prompt}}",
			},
		},
		"cursor": {
			Bin: "cursor-agent",
			Args: []string{
				"--trust", "--yolo",
				"{{if .Model}}--model{{end}}", "{{.Model}}",
				"--print", "{{.Prompt}}",
			},
		},
	}
}
