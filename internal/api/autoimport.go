package api

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/savitharaghunathan/shuttle/internal/config"
	"github.com/savitharaghunathan/shuttle/internal/home"
	"github.com/savitharaghunathan/shuttle/internal/registry"
	"github.com/savitharaghunathan/shuttle/internal/repo"
	"github.com/savitharaghunathan/shuttle/internal/runinput"
)

// openHomeRegistry opens the global repo registry under SHUTTLE_HOME.
func openHomeRegistry() (*registry.Registry, error) {
	if err := os.MkdirAll(home.Dir(), 0o755); err != nil {
		return nil, err
	}
	return registry.Open(home.RegistryDB())
}

// registerServedHook returns the runinput AutoImport hook for the API.
//
// The server serves exactly one repo, so it never clones. When auto-import is
// enabled it registers the served directory, but only if that directory's
// origin is the issue's owner/name. A request may pass auto_import:false to
// opt out; it can never turn auto-import on over the global config.
func (s *Server) registerServedHook(override *bool) func(ctx context.Context, owner, name string) (string, error) {
	return func(ctx context.Context, owner, name string) (string, error) {
		if override != nil && !*override {
			return "", &runinput.AutoImportSkippedError{}
		}
		g, err := config.LoadGlobal()
		if err != nil {
			return "", err
		}
		if !g.AutoImport {
			return "", &runinput.AutoImportSkippedError{}
		}

		served := s.cwd
		if served == "" {
			wd, err := os.Getwd()
			if err != nil {
				return "", err
			}
			served = wd
		}

		mismatch := &runinput.AutoImportSkippedError{
			Hint: fmt.Sprintf("auto-import only registers the served directory when its origin is %s/%s", owner, name),
		}
		remote, err := repo.OriginRemoteURL(served)
		if err != nil {
			return "", mismatch
		}
		remoteOwner, remoteName, err := repo.ParseGitHubURL(remote)
		if err != nil || !strings.EqualFold(remoteOwner, owner) || !strings.EqualFold(remoteName, name) {
			return "", mismatch
		}

		reg, err := openHomeRegistry()
		if err != nil {
			return "", err
		}
		defer reg.Close()
		entry, err := repo.Import(ctx, "", reg, repo.ImportOpts{LocalPath: served})
		if err != nil {
			return "", err
		}
		return entry.Path, nil
	}
}
