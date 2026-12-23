package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/savitharaghunathan/shuttle/internal/home"
	"github.com/savitharaghunathan/shuttle/internal/inputlimit"
	"gopkg.in/yaml.v3"
)

// Global holds user-wide settings from $SHUTTLE_HOME/config.yaml. It is
// unrelated to the per-repo shuttle.yaml.
type Global struct {
	// AutoImport is the master switch for config-driven auto-import.
	AutoImport bool `yaml:"auto_import"`
	// AutoImportOwners lists GitHub owners permitted for config-driven clone.
	// "*" permits any owner.
	AutoImportOwners []string `yaml:"auto_import_owners"`
}

// GlobalPath returns the path of the global settings file.
func GlobalPath() string {
	return filepath.Join(home.Dir(), "config.yaml")
}

// LoadGlobal reads the global settings file. A missing or empty file yields
// the defaults. Unknown keys and malformed YAML are errors that name the path.
func LoadGlobal() (Global, error) {
	path := GlobalPath()
	data, err := inputlimit.ReadFile(path, inputlimit.MaxConfigBytes)
	if errors.Is(err, os.ErrNotExist) {
		return Global{}, nil
	}
	if err != nil {
		return Global{}, fmt.Errorf("read global config %s: %w", path, err)
	}

	var g Global
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&g); err != nil && !errors.Is(err, io.EOF) {
		return Global{}, fmt.Errorf("parse global config %s: %w", path, err)
	}
	return g, nil
}

// OwnerPermitted reports whether owner is on the auto-import allowlist.
func (g Global) OwnerPermitted(owner string) bool {
	for _, o := range g.AutoImportOwners {
		o = strings.TrimSpace(o)
		if o == "*" || strings.EqualFold(o, owner) {
			return true
		}
	}
	return false
}
