package cli

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/home"
	"github.com/savitharaghunathan/shuttle/internal/queue"
	"github.com/savitharaghunathan/shuttle/internal/registry"
	"github.com/spf13/cobra"
)

func newQueueCommand(out io.Writer) *cobra.Command {
	root := &cobra.Command{Use: "queue", Short: "Manage durable queued runs"}
	root.AddCommand(&cobra.Command{Use: "list", Short: "List queued and completed entries", Args: cobra.NoArgs, RunE: func(_ *cobra.Command, _ []string) error {
		q, err := openQueue()
		if err != nil {
			return err
		}
		defer q.Close()
		entries, err := q.List()
		if err != nil {
			return err
		}
		paused, err := q.Paused()
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "queue: paused=%t\n", paused)
		for _, e := range entries {
			fmt.Fprintf(out, "%d\t%s\t%s\t%s\tpriority=%d\t%s\n", e.ID, e.State, e.Repo, e.RunID, e.Priority, e.LastError)
		}
		return nil
	}})
	root.AddCommand(&cobra.Command{Use: "pause", Short: "Pause new queue claims", Args: cobra.NoArgs, RunE: func(_ *cobra.Command, _ []string) error {
		q, err := openQueue()
		if err != nil {
			return err
		}
		defer q.Close()
		if err := q.SetPaused(true); err != nil {
			return err
		}
		fmt.Fprintln(out, "queue paused")
		return nil
	}})
	root.AddCommand(&cobra.Command{Use: "resume", Short: "Resume queue claims", Args: cobra.NoArgs, RunE: func(_ *cobra.Command, _ []string) error {
		q, err := openQueue()
		if err != nil {
			return err
		}
		defer q.Close()
		if err := q.SetPaused(false); err != nil {
			return err
		}
		fmt.Fprintln(out, "queue resumed")
		return nil
	}})
	root.AddCommand(&cobra.Command{Use: "drain", Short: "Pause claims and wait for active runs to finish", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		q, err := openQueue()
		if err != nil {
			return err
		}
		defer q.Close()
		if err := q.SetPaused(true); err != nil {
			return err
		}
		for {
			entries, err := q.List()
			if err != nil {
				return err
			}
			active := false
			for _, e := range entries {
				if e.State == queue.Claimed {
					active = true
					break
				}
			}
			if !active {
				fmt.Fprintln(out, "queue drained and paused")
				return nil
			}
			select {
			case <-cmd.Context().Done():
				return cmd.Context().Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
	}})
	var priority int
	var deps string
	enqueue := &cobra.Command{Use: "enqueue <owner/name> <run-id>", Short: "Queue an existing run for server execution", Args: cobra.ExactArgs(2), RunE: func(_ *cobra.Command, args []string) error {
		parts := strings.Split(args[0], "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return fmt.Errorf("repo must be owner/name")
		}
		reg, err := registry.Open(home.RegistryDB())
		if err != nil {
			return err
		}
		entry, err := reg.Lookup(parts[0], parts[1])
		_ = reg.Close()
		if err != nil {
			return err
		}
		app, err := openAppInDir(entry.Path)
		if err != nil {
			return err
		}
		defer app.close()
		runID, err := app.store.ResolveRunID(args[1])
		if err != nil {
			return err
		}
		run, err := app.store.GetRun(runID)
		if err != nil {
			return err
		}
		if run.Status != "pending" && run.Status != "running" {
			return fmt.Errorf("run status %s cannot be queued", run.Status)
		}
		q, err := openQueue()
		if err != nil {
			return err
		}
		defer q.Close()
		depIDs := []int64{}
		for _, raw := range strings.Split(deps, ",") {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				continue
			}
			id, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || id < 1 {
				return fmt.Errorf("invalid dependency queue id %q", raw)
			}
			if _, err := q.Get(id); err != nil {
				return fmt.Errorf("dependency queue id %d: %w", id, err)
			}
			depIDs = append(depIDs, id)
		}
		e, _, err := q.Enqueue(strings.ToLower(entry.Owner+"/"+entry.Name), runID, run.ReservedBranch, priority)
		if err != nil {
			return err
		}
		for _, id := range depIDs {
			if err := q.AddDependency(e.ID, id); err != nil {
				return err
			}
		}
		fmt.Fprintf(out, "queued: %d %s/%s %s\n", e.ID, entry.Owner, entry.Name, runID)
		return nil
	}}
	enqueue.Flags().IntVar(&priority, "priority", 0, "queue priority (higher runs first)")
	enqueue.Flags().StringVar(&deps, "depends-on", "", "comma-separated dependency queue entry IDs")
	root.AddCommand(enqueue)
	return root
}

func openQueue() (*queue.Store, error) {
	if err := os.MkdirAll(home.Dir(), 0o755); err != nil {
		return nil, err
	}
	return queue.Open(home.QueueDB())
}
