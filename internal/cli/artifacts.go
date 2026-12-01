package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/savitharaghunathan/shuttle/internal/artifact"
	"github.com/spf13/cobra"
)

func newArtifactsCommand(out io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:   "artifacts <run-id> [name]",
		Short: "List or print stage artifacts for a run",
		Long: "List the deliverables a run persisted under its artifacts directory, " +
			"or print one by name (a stage id such as 'plan', or 'plan/summary').",
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp()
			if err != nil {
				return err
			}
			defer app.close()
			runID, err := resolveRunArg(app, args[0])
			if err != nil {
				return err
			}
			run, err := app.store.GetRun(runID)
			if err != nil {
				return err
			}

			entries, err := artifact.List(run.RunDir)
			if err != nil {
				return err
			}
			if len(entries) == 0 {
				return fmt.Errorf("no artifacts found for run %s (looked in %s)", runID, filepath.Join(run.RunDir, "artifacts"))
			}
			if len(args) == 1 {
				return writeArtifactTable(out, entries)
			}
			return printArtifact(out, entries, args[1])
		},
	}
}

func hasArtifacts(runDir string) bool {
	entries, err := artifact.List(runDir)
	return err == nil && len(entries) > 0
}

func writeArtifactTable(out io.Writer, entries []artifact.Entry) error {
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ARTIFACT\tBYTES\tPATH")
	for _, entry := range entries {
		fmt.Fprintf(tw, "%s\t%d\t%s\n", entry.Name, entry.Size, entry.Path)
	}
	return tw.Flush()
}

// printArtifact writes the contents of the artifact matching name. A stage id
// matches every file that stage produced.
func printArtifact(out io.Writer, entries []artifact.Entry, name string) error {
	matches := artifact.Find(entries, name)
	if len(matches) == 0 {
		available := make([]string, 0, len(entries))
		for _, entry := range entries {
			available = append(available, entry.Name)
		}
		return fmt.Errorf("no artifact %q; available: %s", name, strings.Join(available, ", "))
	}

	for _, entry := range matches {
		data, err := os.ReadFile(entry.Path)
		if err != nil {
			return fmt.Errorf("read artifact %s: %w", entry.Path, err)
		}
		if len(matches) > 1 {
			fmt.Fprintf(out, "== %s ==\n", entry.Name)
		}
		fmt.Fprint(out, string(data))
		if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
			fmt.Fprintln(out)
		}
	}
	return nil
}
