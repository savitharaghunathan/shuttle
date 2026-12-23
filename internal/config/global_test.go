package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/savitharaghunathan/shuttle/internal/inputlimit"
)

func useGlobalHome(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("SHUTTLE_HOME", dir)
	return dir
}

func writeGlobalFile(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadGlobalMissingFileIsDefault(t *testing.T) {
	useGlobalHome(t)
	g, err := LoadGlobal()
	if err != nil {
		t.Fatal(err)
	}
	if g.AutoImport || len(g.AutoImportOwners) != 0 {
		t.Fatalf("got %+v, want zero value", g)
	}
}

func TestLoadGlobalEmptyFileIsDefault(t *testing.T) {
	dir := useGlobalHome(t)
	writeGlobalFile(t, dir, "")
	g, err := LoadGlobal()
	if err != nil {
		t.Fatal(err)
	}
	if g.AutoImport || len(g.AutoImportOwners) != 0 {
		t.Fatalf("got %+v, want zero value", g)
	}
}

func TestLoadGlobalReadsValues(t *testing.T) {
	dir := useGlobalHome(t)
	writeGlobalFile(t, dir, "auto_import: true\nauto_import_owners: [acme, Beta]\n")
	g, err := LoadGlobal()
	if err != nil {
		t.Fatal(err)
	}
	if !g.AutoImport || len(g.AutoImportOwners) != 2 {
		t.Fatalf("got %+v", g)
	}
}

func TestLoadGlobalUnknownKeyNamesPath(t *testing.T) {
	dir := useGlobalHome(t)
	path := writeGlobalFile(t, dir, "auto_imprt: true\n")
	_, err := LoadGlobal()
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("error = %v, want one naming %s", err, path)
	}
}

func TestLoadGlobalMalformedNamesPath(t *testing.T) {
	dir := useGlobalHome(t)
	path := writeGlobalFile(t, dir, "auto_import: [\n")
	_, err := LoadGlobal()
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("error = %v, want one naming %s", err, path)
	}
}

func TestLoadGlobalRejectsOversizedConfig(t *testing.T) {
	dir := useGlobalHome(t)
	writeGlobalFile(t, dir, strings.Repeat("#", int(inputlimit.MaxConfigBytes+1)))
	if _, err := LoadGlobal(); !errors.Is(err, inputlimit.ErrTooLarge) {
		t.Fatalf("LoadGlobal oversized config error=%v", err)
	}
}

func TestGlobalPathUsesShuttleHome(t *testing.T) {
	dir := useGlobalHome(t)
	if got, want := GlobalPath(), filepath.Join(dir, "config.yaml"); got != want {
		t.Fatalf("GlobalPath() = %q, want %q", got, want)
	}
}

func TestOwnerPermitted(t *testing.T) {
	tests := []struct {
		name   string
		owners []string
		owner  string
		want   bool
	}{
		{"empty list denies", nil, "acme", false},
		{"exact", []string{"acme"}, "acme", true},
		{"case-insensitive", []string{"Acme"}, "aCME", true},
		{"other owner", []string{"beta"}, "acme", false},
		{"wildcard", []string{"*"}, "anyone", true},
		{"trims spaces", []string{" acme "}, "acme", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := Global{AutoImport: true, AutoImportOwners: tc.owners}
			if got := g.OwnerPermitted(tc.owner); got != tc.want {
				t.Fatalf("OwnerPermitted(%q) = %v, want %v", tc.owner, got, tc.want)
			}
		})
	}
}
