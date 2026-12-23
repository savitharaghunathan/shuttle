package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/config"
	"github.com/savitharaghunathan/shuttle/internal/inputlimit"
)

func TestLoadAppliesDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shuttle.yaml")
	if err := os.WriteFile(path, []byte("default_worker: claude\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WorkRoot != ".shuttle" {
		t.Fatalf("WorkRoot=%q want .shuttle", cfg.WorkRoot)
	}
	if cfg.Concurrency != 2 {
		t.Fatalf("Concurrency=%d want 2", cfg.Concurrency)
	}
	if len(cfg.Test.Command) != 0 {
		t.Fatalf("Test.Command=%v", cfg.Test.Command)
	}
	if cfg.DeliveryMode != "pr" {
		t.Fatalf("DeliveryMode=%q want pr", cfg.DeliveryMode)
	}
	wantOpenPR := []string{
		"{{.ShuttleBin}}", "pr", "open",
		"--branch", "{{.Branch}}",
		"--issue", "{{.IssueRef}}",
	}
	if !reflect.DeepEqual(cfg.OpenPR.Command, wantOpenPR) {
		t.Fatalf("OpenPR.Command=%v want %v", cfg.OpenPR.Command, wantOpenPR)
	}
}

func TestLoadRejectsOversizedConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shuttle.yaml")
	if err := os.WriteFile(path, []byte(strings.Repeat("#", int(inputlimit.MaxConfigBytes+1))), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(path); !errors.Is(err, inputlimit.ErrTooLarge) {
		t.Fatalf("Load oversized config error=%v", err)
	}
}

func TestLoadDeliveryModeOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shuttle.yaml")
	if err := os.WriteFile(path, []byte("delivery_mode: patch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DeliveryMode != "patch" {
		t.Fatalf("DeliveryMode=%q want patch", cfg.DeliveryMode)
	}
}

func TestLoadNamedVerificationChecksAndLegacyFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shuttle.yaml")
	data := []byte("test:\n  command: [\"legacy-test\"]\nverification:\n  compare_base: true\n  allow_preexisting_failures: true\n  protected_paths: [\"internal/auth/**\"]\n  max_changed_files: 12\n  max_diff_lines: 900\n  checks:\n    - name: unit\n      command: [\"go\", \"test\", \"./...\"]\n      timeout: 2m\n    - name: lint\n      command: [\"lint\"]\n      policy: optional\n")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	checks := cfg.EffectiveVerificationChecks()
	if len(checks) != 2 {
		t.Fatalf("effective checks=%+v, want named checks only", checks)
	}
	if checks[0].Name != "unit" || checks[0].Policy != config.CheckPolicyRequired || checks[0].Timeout != 2*time.Minute {
		t.Fatalf("unit check=%+v", checks[0])
	}
	if checks[1].Name != "lint" || checks[1].Policy != config.CheckPolicyOptional {
		t.Fatalf("lint check=%+v", checks[1])
	}
	if !cfg.Verification.CompareBase || !cfg.Verification.AllowPreexistingFailures || cfg.Verification.MaxChangedFiles != 12 || cfg.Verification.MaxDiffLines != 900 || !reflect.DeepEqual(cfg.Verification.ProtectedPaths, []string{"internal/auth/**"}) {
		t.Fatalf("verification policy=%+v", cfg.Verification)
	}

	legacyPath := filepath.Join(t.TempDir(), "shuttle.yaml")
	if err := os.WriteFile(legacyPath, []byte("test:\n  command: [\"go\", \"test\", \"./...\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyCfg, err := config.Load(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	legacyChecks := legacyCfg.EffectiveVerificationChecks()
	if len(legacyChecks) != 1 || legacyChecks[0].Name != "test" || legacyChecks[0].Policy != config.CheckPolicyRequired || !reflect.DeepEqual(legacyChecks[0].Command, legacyCfg.Test.Command) {
		t.Fatalf("legacy checks=%+v", legacyChecks)
	}
}

func TestLoadRunBudgets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shuttle.yaml")
	data := []byte("budgets:\n  max_active: 45m\n  max_invocations: 12\n  max_repairs: 2\n  max_estimated_cost_usd_micros: 9000000\n")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := config.BudgetConfig{MaxActive: 45 * time.Minute, MaxInvocations: 12, MaxRepairs: 2, MaxEstimatedCostUSDMicros: 9_000_000}
	if cfg.Budgets != want {
		t.Fatalf("budgets=%+v want %+v", cfg.Budgets, want)
	}
}

func TestLoadRejectsInvalidVerificationConfig(t *testing.T) {
	for _, tc := range []struct {
		name string
		yaml string
		want string
	}{
		{name: "empty command", yaml: "verification:\n  checks:\n    - name: unit\n", want: "command is required"},
		{name: "invalid policy", yaml: "verification:\n  checks:\n    - name: unit\n      command: [\"true\"]\n      policy: maybe\n", want: "invalid policy"},
		{name: "duplicate name", yaml: "verification:\n  checks:\n    - name: unit\n      command: [\"true\"]\n    - name: unit\n      command: [\"true\"]\n", want: "duplicate verification check name"},
		{name: "invalid protected glob", yaml: "verification:\n  protected_paths: [\"[\"]\n", want: "invalid protected path pattern"},
		{name: "negative budget", yaml: "budgets:\n  max_invocations: -1\n", want: "budget limits must be non-negative"},
		{name: "sub-millisecond active limit", yaml: "budgets:\n  max_active: 1ns\n", want: "at least 1ms"},
		{name: "too many review repairs", yaml: "review_repair:\n  enabled: true\n  max_repairs: 3\n", want: "between 0 and 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "shuttle.yaml")
			if err := os.WriteFile(path, []byte(tc.yaml), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := config.Load(path); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load error=%v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestReviewRepairDefaultsToTwoRepairsWhenEnabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shuttle.yaml")
	if err := os.WriteFile(path, []byte("review_repair:\n  enabled: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ReviewRepair.Enabled || cfg.ReviewRepair.MaxRepairs != 2 {
		t.Fatalf("review repair config=%+v, want enabled with two repairs", cfg.ReviewRepair)
	}
}

func TestLoadDefaultsOpenPRCommand(t *testing.T) {
	cfg := config.LoadDefaults()
	wantOpenPR := []string{
		"{{.ShuttleBin}}", "pr", "open",
		"--branch", "{{.Branch}}",
		"--issue", "{{.IssueRef}}",
	}
	if !reflect.DeepEqual(cfg.OpenPR.Command, wantOpenPR) {
		t.Fatalf("OpenPR.Command=%v want %v", cfg.OpenPR.Command, wantOpenPR)
	}
}

func TestEffectiveReadOnlyWorkerDefaultsToDefaultWorker(t *testing.T) {
	cfg := &config.Config{DefaultWorker: "cursor"}
	if got := cfg.EffectiveReadOnlyWorker(); got != "cursor" {
		t.Fatalf("EffectiveReadOnlyWorker()=%q want cursor", got)
	}
}

func TestEffectiveReadOnlyWorkerUsesConfiguredValue(t *testing.T) {
	cfg := &config.Config{ReadOnlyWorker: "codex"}
	if got := cfg.EffectiveReadOnlyWorker(); got != "codex" {
		t.Fatalf("EffectiveReadOnlyWorker()=%q want codex", got)
	}
}

func TestIsNonProductionShipCommand_LoadDefaultsEcho(t *testing.T) {
	cfg := config.LoadDefaults()
	if !config.IsNonProductionShipCommand(cfg.Ship.Command) {
		t.Fatalf("LoadDefaults Ship.Command=%v expected non-production echo stub", cfg.Ship.Command)
	}
}

func TestIsNonProductionShipCommand_ScaffoldEcho(t *testing.T) {
	cmd := []string{"echo", "ship skipped"}
	if !config.IsNonProductionShipCommand(cmd) {
		t.Fatalf("scaffold legacy echo should be recognized as non-production")
	}
}

func TestIsNonProductionShipCommand_PROpenFalse(t *testing.T) {
	cfg := config.LoadDefaults()
	if config.IsNonProductionShipCommand(cfg.OpenPR.Command) {
		t.Fatalf("OpenPR command should not be considered a non-production ship command")
	}
}

func TestLoadDefaultsShipRemainsEcho(t *testing.T) {
	cfg := config.LoadDefaults()
	want := []string{"echo", "ship skipped: configure ship.command"}
	if !reflect.DeepEqual(cfg.Ship.Command, want) {
		t.Fatalf("LoadDefaults Ship.Command=%v want %v", cfg.Ship.Command, want)
	}
}
