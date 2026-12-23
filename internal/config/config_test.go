package config_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/savitharaghunathan/shuttle/internal/config"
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
