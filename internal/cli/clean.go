package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/pipeline"
	"github.com/savitharaghunathan/shuttle/internal/store"
	"github.com/spf13/cobra"
)

func newCleanCommand(out io.Writer) *cobra.Command {
	var apply bool
	cmd := &cobra.Command{
		Use:   "clean",
		Short: "Preview or remove expired successful run data",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp()
			if err != nil {
				return err
			}
			defer app.close()
			cutoff := time.Now().UTC().Add(-time.Duration(app.cfg.RetentionDays) * 24 * time.Hour)
			return cleanExpiredRuns(cmd.Context(), app.store, pipeline.NewWorktreeManager(), app.cfg.WorkRoot, cutoff, apply, out)
		},
	}
	cmd.Flags().BoolVar(&apply, "apply", false, "remove the expired data shown by the cleanup preview")
	return cmd
}

func cleanExpiredRuns(ctx context.Context, s *store.Store, worktrees *pipeline.WorktreeManager, workRoot string, cutoff time.Time, apply bool, out io.Writer) error {
	expired, err := s.ListExpiredSuccessfulRuns(cutoff)
	if err != nil {
		return err
	}
	if len(expired) == 0 {
		fmt.Fprintln(out, "no expired successful runs")
		return nil
	}
	mode := "dry run"
	if apply {
		mode = "apply"
	}
	fmt.Fprintf(out, "cleanup (%s): %d expired successful run(s)\n", mode, len(expired))
	for _, run := range expired {
		fmt.Fprintf(out, "run %s (updated %s)\n", run.ID, run.UpdatedAt.UTC().Format(time.RFC3339))
		paths, err := s.RunWorktrees(run.ID)
		if err != nil {
			return err
		}
		for _, path := range paths {
			if err := requireWithin(filepath.Join(workRoot, "worktrees"), path); err != nil {
				return fmt.Errorf("run %s: unsafe worktree path: %w", run.ID, err)
			}
			exists, err := pipeline.WorktreePathExists(path)
			if err != nil {
				return fmt.Errorf("inspect worktree %s: %w", path, err)
			}
			fmt.Fprintf(out, "  worktree: %s", path)
			if !exists {
				fmt.Fprint(out, " (missing)")
			}
			fmt.Fprintln(out)
		}
		if run.RunDir != "" {
			if err := requireWithin(workRoot, run.RunDir); err != nil {
				return fmt.Errorf("run %s: unsafe run directory: %w", run.ID, err)
			}
			fmt.Fprintf(out, "  run data: %s\n", run.RunDir)
		}
		if !apply {
			continue
		}
		blocked := false
		for _, path := range paths {
			if run.RepoPath == "" {
				return fmt.Errorf("run %s has a worktree but no repository path", run.ID)
			}
			if err := worktrees.Remove(ctx, run.RepoPath, path); err != nil {
				fmt.Fprintf(out, "  retained worktree (could not remove safely): %v\n", err)
				blocked = true
			}
		}
		if blocked {
			continue
		}
		if run.RunDir != "" {
			if err := os.RemoveAll(run.RunDir); err != nil {
				return fmt.Errorf("remove run data %s: %w", run.RunDir, err)
			}
		}
		fmt.Fprintf(out, "  removed run data for %s\n", run.ID)
	}
	return nil
}

func requireWithin(root, path string) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("%s is outside %s", path, root)
	}
	return nil
}
