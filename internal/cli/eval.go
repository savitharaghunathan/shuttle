package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/savitharaghunathan/shuttle/internal/eval"
	"github.com/spf13/cobra"
)

func newEvalCommand(out io.Writer) *cobra.Command {
	root := &cobra.Command{Use: "eval", Short: "Inspect fixtures and summarize evaluation records"}
	root.AddCommand(&cobra.Command{
		Use: "fixtures", Short: "Print the pinned evaluation fixture set", Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			fixtures, err := eval.DefaultFixtures()
			if err != nil {
				return err
			}
			return json.NewEncoder(out).Encode(fixtures)
		},
	})
	root.AddCommand(&cobra.Command{
		Use: "report <records.jsonl>", Short: "Summarize comparable workflow records", Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			f, err := os.Open(args[0])
			if err != nil {
				return fmt.Errorf("open evaluation records: %w", err)
			}
			defer f.Close()
			records, err := eval.ReadRecords(f)
			if err != nil {
				return fmt.Errorf("read evaluation records: %w", err)
			}
			reports, err := eval.SummarizeWorkflows(records)
			if err != nil {
				return err
			}
			return json.NewEncoder(out).Encode(reports)
		},
	})
	return root
}
