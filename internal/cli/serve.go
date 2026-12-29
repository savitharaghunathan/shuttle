package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"

	"github.com/savitharaghunathan/shuttle/internal/api"
	"github.com/savitharaghunathan/shuttle/internal/home"
	"github.com/savitharaghunathan/shuttle/internal/queue"
	"github.com/savitharaghunathan/shuttle/internal/registry"
	"github.com/savitharaghunathan/shuttle/internal/templates"
	"github.com/spf13/cobra"
)

// openServeRegistry opens the global registry under SHUTTLE_HOME, creating the
// directory first so a fresh install can serve an empty registry.
func openServeRegistry() (*registry.Registry, error) {
	if err := os.MkdirAll(home.Dir(), 0o755); err != nil {
		return nil, err
	}
	return registry.Open(home.RegistryDB())
}

// loadServedRepos builds one RepoEngine per registry entry. A repo that cannot
// load is kept as an errored entry, so one bad repo never stops the server.
func loadServedRepos(entries []registry.Repo) []*api.RepoEngine {
	out := make([]*api.RepoEngine, 0, len(entries))
	storeOwner := map[string]string{} // resolved shuttle.db path -> owning repo id
	for _, entry := range entries {
		re := &api.RepoEngine{Owner: entry.Owner, Name: entry.Name, Path: entry.Path}
		out = append(out, re)
		loadServedRepo(re, entry, storeOwner)
		if re.LoadErr != nil {
			log.Printf("shuttle: repo %s not served: %v", re.ID(), re.LoadErr)
		}
	}
	return out
}

func loadServedRepo(re *api.RepoEngine, entry registry.Repo, storeOwner map[string]string) {
	info, err := os.Stat(entry.Path)
	if err != nil || !info.IsDir() {
		// Checked before openAppInDir, which would create the work root and
		// with it the whole path of a moved or deleted repo.
		re.LoadErr = fmt.Errorf("path missing: %s", entry.Path)
		return
	}
	app, err := openAppInDir(entry.Path)
	if err != nil {
		re.LoadErr = err
		return
	}
	db := filepath.Join(app.cfg.WorkRoot, "shuttle.db")
	if other, taken := storeOwner[db]; taken {
		app.close()
		re.LoadErr = fmt.Errorf("shares store with %s", other)
		return
	}
	storeOwner[db] = re.ID()
	re.Config = app.cfg
	re.Engine = app.engine
	re.Store = app.store
	re.EnableRemote = func(ctx context.Context) error {
		return app.enableRemote(ctx, entry.Path)
	}
	re.Close = app.close
}

func newServeCommand(out io.Writer) *cobra.Command {
	limits := queue.DefaultLimits()
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the Shuttle server",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := os.MkdirAll(home.Dir(), 0o755); err != nil {
				return err
			}
			queueStore, err := queue.Open(home.QueueDB())
			if err != nil {
				return err
			}
			defer queueStore.Close()
			reg, err := openServeRegistry()
			if err != nil {
				return err
			}
			entries, err := reg.List()
			_ = reg.Close()
			if err != nil {
				return err
			}
			repos := loadServedRepos(entries)
			defer func() {
				for _, re := range repos {
					if re.Close != nil {
						re.Close()
					}
				}
			}()
			srv := &http.Server{
				Addr: "127.0.0.1:8080",
				Handler: api.NewHandler(repos, api.Options{
					PipelineIDs: templates.IDs(),
					Queue:       queueStore,
					Context:     cmd.Context(),
					QueueLimits: limits,
				}),
			}
			fmt.Fprintln(out, "serving on http://127.0.0.1:8080")
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&limits.Global, "queue-global-limit", limits.Global, "maximum active queued runs across all repos")
	cmd.Flags().IntVar(&limits.Repo, "queue-repo-limit", limits.Repo, "maximum active queued runs per repo")
	cmd.Flags().IntVar(&limits.Branch, "queue-branch-limit", limits.Branch, "maximum active queued runs per target branch")
	return cmd
}
