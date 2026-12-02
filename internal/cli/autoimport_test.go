package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/savitharaghunathan/shuttle/internal/registry"
	"github.com/savitharaghunathan/shuttle/internal/repo"
	"github.com/savitharaghunathan/shuttle/internal/runinput"
)

const autoImportIssueURL = "https://github.com/acme/widget/issues/42"

type autoImportEnv struct {
	home       string
	cloneCalls int
	errOut     bytes.Buffer
}

func newAutoImportEnv(t *testing.T) *autoImportEnv {
	t.Helper()
	env := &autoImportEnv{home: t.TempDir()}
	t.Setenv("SHUTTLE_HOME", env.home)
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")

	fakeBin := filepath.Join(t.TempDir(), "bin")
	writeStubGH(t, fakeBin)
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	autoImportCloneFn = func(ctx context.Context, url, dest string) error {
		env.cloneCalls++
		if err := os.MkdirAll(filepath.Join(dest, ".git"), 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dest, "go.mod"), []byte("module widget\n"), 0o644)
	}
	autoImportTokenSources = func() []repo.TokenSource { return nil }
	t.Cleanup(func() {
		autoImportCloneFn = nil
		autoImportTokenSources = repo.DefaultTokenSources
	})
	return env
}

// writeStubGH installs a fake `gh` that answers only `gh issue view`. The
// helpers in integration_test.go are behind //go:build integration, so this
// file defines its own.
func writeStubGH(t *testing.T, binDir string) {
	t.Helper()
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"issue\" ] && [ \"$2\" = \"view\" ]; then\n" +
		"  echo '{\"title\":\"Stub Issue\",\"body\":\"Stub issue body\"}'\n" +
		"  exit 0\n" +
		"fi\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(binDir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (e *autoImportEnv) writeConfig(t *testing.T, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.home, "config.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (e *autoImportEnv) resolve(flags autoImportFlags) (cwd, spec, ref string, err error) {
	return resolveRunInput(context.Background(), autoImportIssueURL, flags, &e.errOut)
}

func (e *autoImportEnv) wantPath() string {
	return filepath.Join(e.home, "repos", "acme", "widget")
}

func (e *autoImportEnv) registryEntry(t *testing.T) (registry.Repo, error) {
	t.Helper()
	reg, err := registry.Open(filepath.Join(e.home, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	return reg.Get("acme", "widget")
}

func TestAutoImportFlagClonesAndRegisters(t *testing.T) {
	env := newAutoImportEnv(t)
	cwd, spec, ref, err := env.resolve(autoImportFlags{Import: true})
	if err != nil {
		t.Fatal(err)
	}
	if cwd != env.wantPath() || ref != "acme/widget#42" || !strings.Contains(spec, "Stub Issue") {
		t.Fatalf("cwd=%q ref=%q spec=%q", cwd, ref, spec)
	}
	if env.cloneCalls != 1 {
		t.Fatalf("clone calls = %d, want 1", env.cloneCalls)
	}
	entry, err := env.registryEntry(t)
	if err != nil || entry.Path != env.wantPath() {
		t.Fatalf("registry entry = %+v, %v", entry, err)
	}
	if !strings.Contains(env.errOut.String(), "auto-import: importing acme/widget") {
		t.Fatalf("stderr %q missing import notice", env.errOut.String())
	}
}

func TestAutoImportConfigAllowlistedOwnerClones(t *testing.T) {
	env := newAutoImportEnv(t)
	env.writeConfig(t, "auto_import: true\nauto_import_owners: [Acme]\n")
	if _, _, _, err := env.resolve(autoImportFlags{}); err != nil {
		t.Fatal(err)
	}
	if env.cloneCalls != 1 {
		t.Fatalf("clone calls = %d, want 1", env.cloneCalls)
	}
}

func TestAutoImportConfigWildcardClones(t *testing.T) {
	env := newAutoImportEnv(t)
	env.writeConfig(t, "auto_import: true\nauto_import_owners: ['*']\n")
	if _, _, _, err := env.resolve(autoImportFlags{}); err != nil {
		t.Fatal(err)
	}
	if env.cloneCalls != 1 {
		t.Fatalf("clone calls = %d, want 1", env.cloneCalls)
	}
}

func TestAutoImportConfigOwnerNotAllowlisted(t *testing.T) {
	env := newAutoImportEnv(t)
	env.writeConfig(t, "auto_import: true\nauto_import_owners: [other]\n")
	_, _, _, err := env.resolve(autoImportFlags{})
	var notImported *runinput.RepoNotImportedError
	if !errors.As(err, &notImported) {
		t.Fatalf("error = %v, want *RepoNotImportedError", err)
	}
	if !strings.Contains(notImported.Hint, "auto_import_owners") {
		t.Fatalf("hint %q should name auto_import_owners", notImported.Hint)
	}
	if env.cloneCalls != 0 {
		t.Fatalf("clone calls = %d, want 0", env.cloneCalls)
	}
}

func TestAutoImportOffByDefault(t *testing.T) {
	env := newAutoImportEnv(t)
	_, _, _, err := env.resolve(autoImportFlags{})
	var notImported *runinput.RepoNotImportedError
	if !errors.As(err, &notImported) || notImported.Hint != "" {
		t.Fatalf("error = %v, want *RepoNotImportedError with no hint", err)
	}
	if env.cloneCalls != 0 {
		t.Fatalf("clone calls = %d, want 0", env.cloneCalls)
	}
}

func TestAutoImportNoImportFlagOverridesConfig(t *testing.T) {
	env := newAutoImportEnv(t)
	env.writeConfig(t, "auto_import: true\nauto_import_owners: ['*']\n")
	_, _, _, err := env.resolve(autoImportFlags{NoImport: true})
	var notImported *runinput.RepoNotImportedError
	if !errors.As(err, &notImported) {
		t.Fatalf("error = %v, want *RepoNotImportedError", err)
	}
	if env.cloneCalls != 0 {
		t.Fatalf("clone calls = %d, want 0", env.cloneCalls)
	}
}

func TestAutoImportFlagBypassesAllowlistAndConfig(t *testing.T) {
	env := newAutoImportEnv(t)
	env.writeConfig(t, "auto_import: false\nauto_import_owners: [other]\n")
	if _, _, _, err := env.resolve(autoImportFlags{Import: true}); err != nil {
		t.Fatal(err)
	}
	if env.cloneCalls != 1 {
		t.Fatalf("clone calls = %d, want 1", env.cloneCalls)
	}
}

func TestAutoImportImportFlagIgnoresMalformedConfig(t *testing.T) {
	env := newAutoImportEnv(t)
	env.writeConfig(t, "auto_import: [\n")
	if _, _, _, err := env.resolve(autoImportFlags{Import: true}); err != nil {
		t.Fatalf("--import must not depend on config.yaml: %v", err)
	}
}

func TestAutoImportMalformedConfigIsError(t *testing.T) {
	env := newAutoImportEnv(t)
	env.writeConfig(t, "auto_import: [\n")
	_, _, _, err := env.resolve(autoImportFlags{})
	if err == nil || !strings.Contains(err.Error(), "config.yaml") {
		t.Fatalf("error = %v, want one naming config.yaml", err)
	}
	if env.cloneCalls != 0 {
		t.Fatalf("clone calls = %d, want 0", env.cloneCalls)
	}
}

func TestAutoImportSkipsRegisteredRepo(t *testing.T) {
	env := newAutoImportEnv(t)
	existing := t.TempDir()
	reg, err := registry.Open(filepath.Join(env.home, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Repo{Owner: "acme", Name: "widget", URL: "https://github.com/acme/widget", Path: existing}); err != nil {
		t.Fatal(err)
	}
	_ = reg.Close()

	cwd, _, _, err := env.resolve(autoImportFlags{Import: true})
	if err != nil {
		t.Fatal(err)
	}
	if cwd != existing || env.cloneCalls != 0 {
		t.Fatalf("cwd=%q clone calls=%d, want %q and 0", cwd, env.cloneCalls, existing)
	}
}

func TestAutoImportCloneFailureLeavesNothingAndHidesToken(t *testing.T) {
	env := newAutoImportEnv(t)
	autoImportTokenSources = func() []repo.TokenSource {
		return []repo.TokenSource{{Name: "GH_TOKEN", Get: func(context.Context) string { return "s3cret-token" }}}
	}
	autoImportCloneFn = func(ctx context.Context, url, dest string) error {
		_ = os.WriteFile(filepath.Join(dest, "partial.txt"), []byte("x"), 0o644)
		return errors.New("authentication required")
	}

	_, _, _, err := env.resolve(autoImportFlags{Import: true})
	var importErr *runinput.ImportError
	if !errors.As(err, &importErr) {
		t.Fatalf("error = %v, want *runinput.ImportError", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "GH_TOKEN") || strings.Contains(msg, "s3cret-token") {
		t.Fatalf("message %q must name the source and never the token value", msg)
	}
	if strings.Contains(env.errOut.String(), "s3cret-token") {
		t.Fatalf("stderr %q must never contain the token value", env.errOut.String())
	}
	if _, statErr := os.Stat(env.wantPath()); !os.IsNotExist(statErr) {
		t.Fatalf("destination exists after failed clone: %v", statErr)
	}
	entries, _ := os.ReadDir(filepath.Join(env.home, "repos", ".tmp"))
	if len(entries) != 0 {
		t.Fatalf("temp clone dirs left behind: %v", entries)
	}
	if _, regErr := env.registryEntry(t); !errors.Is(regErr, registry.ErrNotFound) {
		t.Fatalf("registry entry after failed clone: %v", regErr)
	}
}

func TestRunImportFlagsAreMutuallyExclusive(t *testing.T) {
	var out, errOut bytes.Buffer
	cmd := NewRootCommand(&out, &errOut)
	cmd.SetArgs([]string{"run", "-t", "pr-factory", "--issue", autoImportIssueURL, "--import", "--no-import"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "no-import") {
		t.Fatalf("error = %v, want a mutual-exclusion error naming the flags", err)
	}
}

func TestRunImportRequiresIssue(t *testing.T) {
	var out, errOut bytes.Buffer
	cmd := NewRootCommand(&out, &errOut)
	cmd.SetArgs([]string{"run", "-t", "pr-factory", "--spec", "spec.md", "--import"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "--import requires --issue") {
		t.Fatalf("error = %v, want %q", err, "--import requires --issue")
	}
}
