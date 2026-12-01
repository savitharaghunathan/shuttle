package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/savitharaghunathan/shuttle/internal/config"
	"github.com/savitharaghunathan/shuttle/internal/registry"
	"github.com/savitharaghunathan/shuttle/internal/repo"
	"github.com/savitharaghunathan/shuttle/internal/runinput"
)

// autoImportFlags are the per-run overrides from --import / --no-import.
type autoImportFlags struct{ Import, NoImport bool }

// Test seams. A nil autoImportCloneFn means the real go-git clone.
var (
	autoImportCloneFn      func(ctx context.Context, url, dest string) error
	autoImportTokenSources = repo.DefaultTokenSources
)

// newAutoImportHook returns the runinput.Options.AutoImport hook for the CLI.
//
// Precedence: --no-import forces off; --import forces on and bypasses the
// owner allowlist (an explicit act, like `shuttle import repo`); otherwise
// $SHUTTLE_HOME/config.yaml decides (auto_import plus auto_import_owners).
func newAutoImportHook(errOut io.Writer, flags autoImportFlags, getReg func() (*registry.Registry, error)) func(ctx context.Context, owner, name string) (string, error) {
	return func(ctx context.Context, owner, name string) (string, error) {
		if flags.NoImport {
			return "", &runinput.AutoImportSkippedError{}
		}
		if !flags.Import {
			g, err := config.LoadGlobal()
			if err != nil {
				return "", err
			}
			if !g.AutoImport {
				return "", &runinput.AutoImportSkippedError{}
			}
			if !g.OwnerPermitted(owner) {
				return "", &runinput.AutoImportSkippedError{
					Hint: fmt.Sprintf("auto_import is on but %q is not in auto_import_owners in %s", owner, config.GlobalPath()),
				}
			}
		}

		reg, err := getReg()
		if err != nil {
			return "", err
		}
		token, tried := repo.ResolveToken(ctx, autoImportTokenSources())

		fmt.Fprintf(errOut, "auto-import: importing %s/%s\n", owner, name)
		entry, err := repo.Import(ctx, fmt.Sprintf("https://github.com/%s/%s", owner, name), reg, repo.ImportOpts{
			CloneFn:  autoImportCloneFn,
			Progress: errOut,
			Token:    token,
		})
		if err != nil {
			return "", &runinput.ImportError{Owner: owner, Name: name, Tried: tried, Err: err}
		}
		fmt.Fprintf(errOut, "auto-import: registered %s/%s at %s\n", entry.Owner, entry.Name, entry.Path)
		return entry.Path, nil
	}
}
