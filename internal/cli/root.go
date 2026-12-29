package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/ate"
	"github.com/savitharaghunathan/shuttle/internal/config"
	"github.com/savitharaghunathan/shuttle/internal/inputlimit"
	"github.com/savitharaghunathan/shuttle/internal/issue"
	"github.com/savitharaghunathan/shuttle/internal/pipeline"
	"github.com/savitharaghunathan/shuttle/internal/registry"
	"github.com/savitharaghunathan/shuttle/internal/repo"
	"github.com/savitharaghunathan/shuttle/internal/runinput"
	"github.com/savitharaghunathan/shuttle/internal/store"
	"github.com/savitharaghunathan/shuttle/internal/templates"
	"github.com/savitharaghunathan/shuttle/internal/worker"
	"github.com/spf13/cobra"
)

func Execute() error {
	cmd := NewRootCommand(os.Stdout, os.Stderr)
	cmd.SetArgs(filterEmptyFlags(os.Args[1:]))
	return cmd.Execute()
}

func NewRootCommand(out, errOut io.Writer) *cobra.Command {
	root := &cobra.Command{
		Use:           "shuttle",
		Short:         "Run Shuttle pipelines",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetOut(out)
	root.SetErr(errOut)

	root.AddCommand(
		newRunCommand(out, errOut),
		newImportCommand(out),
		newPRCommand(out, errOut),
		newReposCommand(out),
		newRunsCommand(out),
		newResumeCommand(out),
		newRetryCommand(out, errOut),
		newStatusCommand(out),
		newLogsCommand(out),
		newArtifactsCommand(out),
		newApproveCommand(out),
		newRejectCommand(out),
		newCancelCommand(out),
		newCleanCommand(out),
		newWorkersCommand(out),
		newQueueCommand(out),
		newEvalCommand(out),
		newServeCommand(out),
	)
	return root
}

func newRunCommand(out, errOut io.Writer) *cobra.Command {
	var templateID string
	var specPath string
	var issueURL string
	var agent string
	var model string
	var headless bool
	var remote bool
	var importFlag bool
	var noImportFlag bool
	var deliveryMode string

	cmd := &cobra.Command{
		Use:   "run",
		Short: "Start a pipeline run",
		RunE: func(cmd *cobra.Command, args []string) error {
			if importFlag && issueURL == "" {
				return errors.New("--import requires --issue")
			}

			resolvedTemplate, err := runinput.ResolveTemplate(templateID, headless, issueURL != "", specPath != "")
			if err != nil {
				return cliRunInputError(err)
			}

			pl, err := loadPipelineTemplate(resolvedTemplate)
			if err != nil {
				return err
			}

			cwd, specContent, issueRef, err := resolveRunInput(cmd.Context(), issueURL, autoImportFlags{Import: importFlag, NoImport: noImportFlag}, errOut)
			if err != nil {
				return err
			}

			app, err := openAppInDir(cwd)
			if err != nil {
				return err
			}
			defer app.close()

			if remote {
				if err := app.enableRemote(cmd.Context(), cwd); err != nil {
					return err
				}
			}

			runID, err := app.engine.StartRun(cmd.Context(), pipeline.StartParams{
				TemplateID:   resolvedTemplate,
				Pipeline:     pl,
				CWD:          cwd,
				SpecPath:     specPath,
				SpecContent:  specContent,
				Agent:        agent,
				Model:        model,
				IssueRef:     issueRef,
				Remote:       remote,
				DeliveryMode: deliveryMode,
			})
			if err != nil {
				return err
			}
			for _, wmsg := range app.engine.StartWarnings(runID) {
				fmt.Fprintf(errOut, "warning: %s\n", wmsg)
			}
			fmt.Fprintf(out, "run: %s\n", runID)
			fmt.Fprintf(out, "template: %s\n", resolvedTemplate)
			if remote {
				fmt.Fprintf(out, "remote: ate\n")
			}
			fmt.Fprintln(out)
			app.engine.Progress = out
			driveErr := app.engine.RunUntilBlockOrDone(cmd.Context(), runID)
			return printExecutionResult(out, app.store, runID, printRunOpts{hints: true}, driveErr)
		},
	}
	cmd.Flags().StringVarP(&templateID, "template", "t", "", "template id (pr-factory, pr-factory-headless, sdlc, sdlc-headless)")
	cmd.Flags().StringVar(&specPath, "spec", "", "path to the task spec")
	cmd.Flags().StringVar(&issueURL, "issue", "", "GitHub issue URL (repo must be imported, or enable auto-import)")
	cmd.Flags().StringVar(&agent, "agent", "", "agent runtime for the implement stage (sdlc read-only stages use readonly_worker)")
	cmd.Flags().StringVar(&model, "model", "", "model for every agent stage (sdlc: plan, design, implement, review)")
	cmd.Flags().BoolVar(&headless, "headless", false, "skip manual gates for pr-factory/sdlc (selects headless template)")
	cmd.Flags().BoolVar(&remote, "remote", false, "run agent stages on Agent Substrate (ate); requires ate: config; claude only")
	cmd.Flags().StringVar(&deliveryMode, "delivery", "", "delivery mode: pr, branch, or patch (defaults to shuttle.yaml delivery_mode)")
	cmd.Flags().BoolVar(&importFlag, "import", false, "clone and register the issue's repo if it is not imported (overrides config.yaml; bypasses auto_import_owners)")
	cmd.Flags().BoolVar(&noImportFlag, "no-import", false, "never auto-import, even if config.yaml enables it")
	cmd.MarkFlagsMutuallyExclusive("import", "no-import")
	return cmd
}

func newStatusCommand(out io.Writer) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status <run-id>",
		Short: "Show run status",
		Args:  cobra.ExactArgs(1),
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
			return printRun(out, app.store, runID, printRunOpts{header: true, hints: true, asJSON: asJSON})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func newLogsCommand(out io.Writer) *cobra.Command {
	var stageFlag string
	var tail int
	cmd := &cobra.Command{
		Use:   "logs <run-id> [stage-id]",
		Short: "Show stage summaries and log files",
		Args:  cobra.RangeArgs(1, 2),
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
			stages, err := app.store.GetStageRuns(runID)
			if err != nil {
				return err
			}
			filter := stageFlag
			if len(args) == 2 {
				filter = args[1]
			}
			wrote := false
			for _, sr := range stages {
				if filter != "" && sr.StageID != filter {
					continue
				}
				wrote = true
				fmt.Fprintf(out, "%s\t%s\n", sr.StageID, sr.Status)
				summary := ""
				if sr.Summary != nil {
					summary = *sr.Summary
				}
				if summary != "" {
					fmt.Fprintln(out, strings.TrimRight(tailLines(summary, tail), "\n"))
				}
				if sr.LogPath != nil && *sr.LogPath != "" {
					data, err := os.ReadFile(*sr.LogPath)
					if err != nil {
						return fmt.Errorf("read log %s: %w", *sr.LogPath, err)
					}
					// Stdout workers persist the same text as the stage summary;
					// printing it twice just doubles the noise.
					if strings.TrimSpace(string(data)) != strings.TrimSpace(summary) {
						fmt.Fprint(out, tailLines(string(data), tail))
					}
				}
			}
			if !wrote {
				if filter != "" {
					return fmt.Errorf("no logs found for stage %s in run %s", filter, runID)
				}
				return fmt.Errorf("no logs found for run %s", runID)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&stageFlag, "stage", "", "limit output to one stage id")
	cmd.Flags().IntVar(&tail, "tail", 0, "show only the last N lines of each stage log (0 = all)")
	return cmd
}

// tailLines returns the last n lines of s, or all of s when n <= 0.
func tailLines(s string, n int) string {
	if n <= 0 || s == "" {
		return s
	}
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[len(lines)-n:], "\n") + "\n"
}

func newApproveCommand(out io.Writer) *cobra.Command {
	var message string
	cmd := &cobra.Command{
		Use:   "approve <run-id> [stage-id]",
		Short: "Approve a manual gate",
		Args:  cobra.RangeArgs(1, 2),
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
			if err := app.ensureRemoteForRun(cmd.Context(), run); err != nil {
				return err
			}
			stageID, err := gateStageID(app, runID, args[1:])
			if err != nil {
				return err
			}
			if err := app.engine.Approve(runID, stageID, message); err != nil {
				return err
			}
			fmt.Fprintf(out, "approved: %s %s\n\n", runID, stageID)
			app.engine.Progress = out
			driveErr := app.engine.RunUntilBlockOrDone(cmd.Context(), runID)
			return printExecutionResult(out, app.store, runID, printRunOpts{hints: true}, driveErr)
		},
	}
	cmd.Flags().StringVarP(&message, "message", "m", "approved", "approval message")
	return cmd
}

func newRejectCommand(out io.Writer) *cobra.Command {
	var message string
	cmd := &cobra.Command{
		Use:   "reject <run-id> [stage-id]",
		Short: "Reject a manual gate",
		Args:  cobra.RangeArgs(1, 2),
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
			stageID, err := gateStageID(app, runID, args[1:])
			if err != nil {
				return err
			}
			if err := app.engine.Reject(runID, stageID, message); err != nil {
				return err
			}
			fmt.Fprintf(out, "rejected: %s %s\n", runID, stageID)
			return nil
		},
	}
	cmd.Flags().StringVarP(&message, "message", "m", "rejected", "rejection message")
	return cmd
}

func newCancelCommand(out io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:   "cancel <run-id>",
		Short: "Cancel a run",
		Args:  cobra.ExactArgs(1),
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
			if err := app.engine.Cancel(runID); err != nil {
				return err
			}
			fmt.Fprintf(out, "cancelled: %s\n", runID)
			return nil
		},
	}
}

func newWorkersCommand(out io.Writer) *cobra.Command {
	var capabilities bool
	cmd := &cobra.Command{
		Use:   "workers",
		Short: "List configured workers",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			if capabilities {
				caps := worker.LocalSandbox()
				fmt.Fprintf(out, "local sandbox: %s\n", worker.SandboxCapabilitySummary(caps))
				if cfg.LocalSandbox {
					fmt.Fprintln(out, "effective policy: enforced local sandbox; stage network access is disabled unless network: true")
				} else {
					fmt.Fprintln(out, "effective policy: unrestricted local workers (set local_sandbox: true to require enforcement)")
				}
				return nil
			}
			reg := worker.NewRegistry(cfg)
			for _, name := range reg.Names() {
				fmt.Fprintln(out, name)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&capabilities, "capabilities", false, "report local worker permission enforcement")
	return cmd
}

type appContext struct {
	cfg       *config.Config
	store     *store.Store
	engine    *pipeline.Engine
	ateClient ate.Control
	cwd       string
}

func openApp() (*appContext, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	return openAppInDir(cwd)
}

func openAppInDir(cwd string) (*appContext, error) {
	cfg, err := loadConfigInDir(cwd)
	if err != nil {
		return nil, err
	}
	workRoot := cfg.WorkRoot
	if !filepath.IsAbs(workRoot) {
		workRoot = filepath.Join(cwd, workRoot)
	}
	cfg.WorkRoot = workRoot
	if err := os.MkdirAll(workRoot, 0o755); err != nil {
		return nil, fmt.Errorf("create work root %s: %w", workRoot, err)
	}
	dbPath := filepath.Join(workRoot, "shuttle.db")
	s, err := store.Open(dbPath)
	if err != nil {
		return nil, err
	}
	reg := worker.NewRegistry(cfg)
	eng := pipeline.NewEngine(s, reg, cfg)
	eng.TemplateLoader = loadPipelineTemplate
	return &appContext{
		cfg:    cfg,
		store:  s,
		engine: eng,
		cwd:    cwd,
	}, nil
}

func (a *appContext) enableRemote(ctx context.Context, cwd string) error {
	if err := a.cfg.Ate.Validate(); err != nil {
		return fmt.Errorf("remote mode: %w", err)
	}
	if err := worker.ValidateRemoteAgent(a.cfg.DefaultWorker); err != nil && a.cfg.DefaultWorker != "" {
		// Default worker check only when agent flag empty; StartRun also validates resolved agent.
		_ = err
	}
	origin, err := repo.OriginRemoteURL(cwd)
	if err != nil {
		return fmt.Errorf("remote mode: resolve origin: %w", err)
	}
	owner, name, err := repo.ParseGitHubURL(origin)
	if err != nil {
		return fmt.Errorf("remote mode: parse origin %s: %w", origin, err)
	}

	token := ""
	if a.cfg.Ate.TokenFile != "" {
		data, err := os.ReadFile(a.cfg.Ate.TokenFile)
		if err != nil {
			return fmt.Errorf("read ate token_file: %w", err)
		}
		token = strings.TrimSpace(string(data))
	}
	client, err := ate.Dial(ctx, ate.DialOptions{
		Endpoint: a.cfg.Ate.Endpoint,
		Token:    token,
		Insecure: a.cfg.Ate.Insecure,
	})
	if err != nil {
		return err
	}
	reg, err := worker.NewRegistryWithOptions(a.cfg, worker.RegistryOptions{
		Remote:   true,
		Ate:      a.cfg.Ate,
		Control:  client,
		Owner:    owner,
		RepoName: name,
	})
	if err != nil {
		_ = client.Close()
		return err
	}
	a.ateClient = client
	a.engine.SetRemoteRegistry(reg)
	return nil
}

func (a *appContext) ensureRemoteForRun(ctx context.Context, run store.Run) error {
	if !run.Remote {
		return nil
	}
	cwd := run.CWD
	if cwd == "" {
		cwd = a.cwd
	}
	return a.enableRemote(ctx, cwd)
}

func (a *appContext) close() {
	if a.ateClient != nil {
		_ = a.ateClient.Close()
	}
	_ = a.store.Close()
}

func loadConfig() (*config.Config, error) {
	return loadConfigInDir("")
}

func loadConfigInDir(cwd string) (*config.Config, error) {
	configPath := "shuttle.yaml"
	if cwd != "" {
		configPath = filepath.Join(cwd, "shuttle.yaml")
	}
	cfg, err := config.Load(configPath)
	if err == nil {
		return cfg, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return config.LoadDefaults(), nil
	}
	return nil, err
}

// cliRunInputError rewrites runinput errors with the CLI's flag names.
func cliRunInputError(err error) error {
	var required *runinput.InputRequiredError
	var unsupported *runinput.HeadlessUnsupportedError
	switch {
	case errors.Is(err, runinput.ErrSpecAndIssue):
		return errors.New("use either --issue or --spec, not both")
	case errors.As(err, &required):
		return fmt.Errorf("--spec is required for %s (or use --issue)", required.Product)
	case errors.As(err, &unsupported):
		return fmt.Errorf("--headless is not supported for template %s (no headless variant)", unsupported.TemplateID)
	default:
		return err
	}
}

func resolveRunInput(ctx context.Context, issueURL string, flags autoImportFlags, errOut io.Writer) (cwd, specContent, issueRef string, err error) {
	var reg *registry.Registry
	defer func() {
		if reg != nil {
			_ = reg.Close()
		}
	}()
	getReg := func() (*registry.Registry, error) {
		if reg == nil {
			opened, err := openRegistry()
			if err != nil {
				return nil, err
			}
			reg = opened
		}
		return reg, nil
	}
	opts := runinput.Options{
		LookupRepo: func(owner, name string) (string, error) {
			r, err := getReg()
			if err != nil {
				return "", err
			}
			entry, err := r.Lookup(owner, name)
			if err != nil {
				return "", err
			}
			return entry.Path, nil
		},
		AutoImport: newAutoImportHook(errOut, flags, getReg),
	}
	in, err := runinput.ResolveInput(ctx, issueURL, opts)
	if err != nil {
		return "", "", "", err
	}
	return in.CWD, in.SpecContent, in.IssueRef, nil
}

func resolveRunArg(app *appContext, arg string) (string, error) {
	if arg == "" {
		return "", fmt.Errorf("empty run id")
	}
	return app.store.ResolveRunID(arg)
}

func loadPipelineTemplate(templateID string) (*pipeline.Pipeline, error) {
	pl, embeddedErr := templates.Get(templateID)
	if embeddedErr == nil {
		return pl, nil
	}

	for _, candidate := range pipelineCandidates(templateID) {
		data, err := inputlimit.ReadFile(candidate, inputlimit.MaxPipelineBytes)
		if err == nil {
			pl, err := pipeline.LoadBytes(data)
			if err != nil {
				return nil, fmt.Errorf("load pipeline %q: %w", candidate, err)
			}
			return pl, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read pipeline %q: %w", candidate, err)
		}
	}

	return nil, embeddedErr
}

func pipelineCandidates(templateID string) []string {
	ext := filepath.Ext(templateID)
	isYAML := ext == ".yaml" || ext == ".yml"
	hasPath := strings.Contains(templateID, string(filepath.Separator))

	var candidates []string
	if isYAML || hasPath || filepath.IsAbs(templateID) {
		candidates = append(candidates, templateID)
	}
	if !hasPath && !filepath.IsAbs(templateID) {
		candidates = append(candidates, filepath.Join("pipelines", templateID+".yaml"))
		candidates = append(candidates, filepath.Join("pipelines", templateID+".yml"))
	}
	return candidates
}

// gateStageID resolves the stage an approve/reject targets. With no explicit
// stage argument it infers the single stage waiting for approval.
func gateStageID(app *appContext, runID string, args []string) (string, error) {
	if len(args) > 0 && strings.TrimSpace(args[0]) != "" {
		return args[0], nil
	}
	stages, err := app.store.GetStageRuns(runID)
	if err != nil {
		return "", err
	}
	var waiting []string
	for _, sr := range stages {
		if sr.Status == store.StageStatusWaitingApproval {
			waiting = append(waiting, sr.StageID)
		}
	}
	switch len(waiting) {
	case 1:
		return waiting[0], nil
	case 0:
		return "", fmt.Errorf("run %s has no stage waiting for approval", runID)
	default:
		return "", fmt.Errorf("run %s has %d stages waiting for approval (%s); name one", runID, len(waiting), strings.Join(waiting, ", "))
	}
}

type printRunOpts struct {
	header bool // print the run/template/metadata block
	hints  bool // print gate hints when the run is blocked
	asJSON bool
}

func printRun(out io.Writer, s *store.Store, runID string, opts printRunOpts) error {
	run, err := s.GetRun(runID)
	if err != nil {
		return err
	}
	stages, err := s.GetStageRuns(runID)
	if err != nil {
		return err
	}
	stages = orderStages(run.TemplateID, stages)
	if opts.asJSON {
		return writeRunDetailJSON(out, s, run, stages)
	}

	if opts.header {
		fmt.Fprintf(out, "run: %s\n", run.ID)
		fmt.Fprintf(out, "template: %s\n", run.TemplateID)
		printRunMetadata(out, s, run)
	} else {
		fmt.Fprintln(out)
	}
	fmt.Fprintf(out, "status: %s\n", run.Status)
	budget, err := s.GetBudgetSnapshot(run.BudgetGroupID)
	if err != nil {
		return err
	}
	costSummary := "unknown"
	if budget.CostKnown {
		costSummary = fmt.Sprintf("$%.6f/%s", float64(budget.CostMicros)/1_000_000, budgetCostLimit(budget.MaxCostMicros))
	}
	fmt.Fprintf(out, "budget: active %s/%s, agent calls %d/%s, repairs %d/%s, cost %s\n",
		time.Duration(budget.ActiveMS)*time.Millisecond, budgetDurationLimit(budget.MaxActiveMS), budget.Invocations, budgetLimit(budget.MaxInvocations), budget.Repairs, budgetLimit(budget.MaxRepairs), costSummary)
	fmt.Fprintf(out, "budget remaining: active %s, agent calls %s, repairs %s, cost %s\n",
		remainingDuration(budget.RemainingActiveMS), remainingCount(budget.RemainingInvocations), remainingCount(budget.RemainingRepairs), remainingCost(budget.RemainingCostMicros, budget.CostKnown, budget.MaxCostMicros))
	if budget.StopReason != "" {
		fmt.Fprintf(out, "budget stop reason: %s\n", budget.StopReason)
	}
	for _, sr := range stages {
		fmt.Fprintf(out, "stage: %s\tstatus: %s\tworker: %s\tattempt: %d\n", sr.StageID, sr.Status, sr.Worker, sr.Attempt)
	}
	attempts, err := s.ListWorkerAttempts(runID)
	if err != nil {
		return err
	}
	for _, attempt := range attempts {
		fmt.Fprintf(out, "attempt: stage %s #%d worker %s status %s active %s", attempt.StageID, attempt.Attempt, attempt.Worker, attempt.Status, time.Duration(attempt.ActiveMS)*time.Millisecond)
		if attempt.EstimatedCostMicros != nil {
			fmt.Fprintf(out, " cost $%.6f", float64(*attempt.EstimatedCostMicros)/1_000_000)
		} else {
			fmt.Fprint(out, " cost unknown")
		}
		fmt.Fprintln(out)
	}
	verificationResults, err := s.ListVerificationResults(runID)
	if err != nil {
		return err
	}
	for _, result := range verificationResults {
		fmt.Fprintf(out, "check: %s\tphase: %s\tstatus: %s\tclassification: %s\tduration: %s\n", result.CheckName, result.Phase, result.Outcome, result.Classification, time.Duration(result.DurationMS)*time.Millisecond)
	}
	if diff, err := s.GetVerificationDiff(runID); err == nil {
		fmt.Fprintf(out, "diff: %d files, %d lines, %d test-like files\n", diff.ChangedFiles, diff.ChangedLines, len(diff.TestPaths))
		if diff.ProtectedViolation {
			fmt.Fprintf(out, "protected paths changed: %s\n", strings.Join(diff.ProtectedPaths, ", "))
		}
		if diff.LimitsExceeded {
			fmt.Fprintln(out, "configured diff limit exceeded")
		}
	} else if !errors.Is(err, store.ErrVerificationDiffNotFound) {
		return err
	}
	if opts.hints && run.Status == store.RunStatusBlocked {
		printGateHints(out, run, stages)
	}
	return nil
}

func printExecutionResult(out io.Writer, s *store.Store, runID string, opts printRunOpts, driveErr error) error {
	if err := printRun(out, s, runID, opts); err != nil {
		return err
	}
	run, err := s.GetRun(runID)
	if err != nil {
		return err
	}
	switch run.Status {
	case store.RunStatusFailed:
		stages, err := s.GetStageRuns(runID)
		if err != nil {
			return err
		}
		for _, stage := range stages {
			if stage.Status == store.StageStatusFailed && stage.Summary != nil && strings.TrimSpace(*stage.Summary) != "" {
				return fmt.Errorf("run %s failed at stage %s: %s", runID, stage.StageID, strings.TrimSpace(*stage.Summary))
			}
		}
		return fmt.Errorf("run %s failed; inspect shuttle status/logs for the recorded cause", runID)
	case store.RunStatusCancelled:
		return fmt.Errorf("run %s was cancelled", runID)
	}
	return driveErr
}

func printRunMetadata(out io.Writer, s *store.Store, run store.Run) {
	if run.DeliveryMode != "" {
		fmt.Fprintf(out, "delivery: %s\n", run.DeliveryMode)
	}
	if mode := outputsMode(run.TemplateID); mode != "" {
		fmt.Fprintf(out, "outputs: %s\n", mode)
	}
	if run.IssueRef != "" {
		fmt.Fprintf(out, "issue: %s\n", run.IssueRef)
	}
	if branch := runBranch(s, run); branch != "" {
		fmt.Fprintf(out, "branch: %s\n", branch)
	}
	agent := run.Agent
	if agent == "" {
		agent = "(unknown)"
	}
	model := run.Model
	if model == "" {
		model = "(default)"
	}
	fmt.Fprintf(out, "agent: %s\tmodel: %s\n", agent, model)
	fmt.Fprintf(out, "run dir: %s\n", run.RunDir)
}

func budgetDurationLimit(milliseconds int64) string {
	if milliseconds <= 0 {
		return "unlimited"
	}
	return (time.Duration(milliseconds) * time.Millisecond).String()
}

func budgetLimit(limit int) string {
	if limit <= 0 {
		return "unlimited"
	}
	return fmt.Sprint(limit)
}

func budgetCostLimit(micros int64) string {
	if micros <= 0 {
		return "unlimited"
	}
	return fmt.Sprintf("$%.6f", float64(micros)/1_000_000)
}

func remainingDuration(value *int64) string {
	if value == nil {
		return "unlimited"
	}
	return (time.Duration(*value) * time.Millisecond).String()
}

func remainingCount(value *int) string {
	if value == nil {
		return "unlimited"
	}
	return fmt.Sprint(*value)
}

func remainingCost(value *int64, known bool, limit int64) string {
	if limit <= 0 {
		return "unlimited"
	}
	if !known || value == nil {
		return "unknown"
	}
	return fmt.Sprintf("$%.6f", float64(*value)/1_000_000)
}

func printGateHints(out io.Writer, run store.Run, stages []store.StageRun) {
	for _, sr := range stages {
		if sr.Status != store.StageStatusWaitingApproval {
			continue
		}
		fmt.Fprintf(out, "approval: shuttle approve %s %s --message \"approved\"\n", run.ID, sr.StageID)
		fmt.Fprintf(out, "rejection: shuttle reject %s %s --message \"reason\"\n", run.ID, sr.StageID)
		if hasArtifacts(run.RunDir) {
			fmt.Fprintf(out, "artifacts: shuttle artifacts %s\n", run.ID)
		}
	}
}

// orderStages sorts stage rows into the order the template declares them, so a
// multi-stage run reads top to bottom. Stages missing from the template (or any
// run whose template no longer loads) keep their stored order.
func orderStages(templateID string, stages []store.StageRun) []store.StageRun {
	pl, err := loadPipelineTemplate(templateID)
	if err != nil {
		return stages
	}
	position := make(map[string]int, len(pl.Stages))
	for i, stage := range pl.Stages {
		position[stage.ID] = i
	}
	ordered := append([]store.StageRun(nil), stages...)
	sort.SliceStable(ordered, func(i, j int) bool {
		left, leftKnown := position[ordered[i].StageID]
		right, rightKnown := position[ordered[j].StageID]
		if leftKnown && rightKnown {
			return left < right
		}
		return leftKnown && !rightKnown
	})
	return ordered
}

// outputsMode reports how declared stage outputs are enforced: "strict" fails a
// stage that produced no artifact, "bridge" falls back to worker stdout. It
// returns "" for templates that declare no outputs.
func outputsMode(templateID string) string {
	pl, err := loadPipelineTemplate(templateID)
	if err != nil {
		return ""
	}
	return pipeline.OutputsMode(templateID, pl)
}

func runBranch(s *store.Store, run store.Run) string {
	branch, err := issue.ResolveBranch(run.IssueRef, run.ID, run.ParentRunID, func(id string) (string, string, string, error) {
		parent, err := s.GetRun(id)
		if err != nil {
			return "", "", "", err
		}
		return parent.IssueRef, parent.ID, parent.ParentRunID, nil
	})
	if err != nil {
		return ""
	}
	return branch
}

func writeRunDetailJSON(out io.Writer, s *store.Store, run store.Run, stages []store.StageRun) error {
	type stageJSON struct {
		ID             string  `json:"id"`
		Worker         string  `json:"worker"`
		Status         string  `json:"status"`
		Attempt        int     `json:"attempt"`
		Retries        int     `json:"retries"`
		Summary        *string `json:"summary,omitempty"`
		LogPath        *string `json:"log_path,omitempty"`
		ApprovalWaitMS int64   `json:"approval_wait_ms"`
	}
	type runJSON struct {
		ID                  string                     `json:"id"`
		ParentRunID         string                     `json:"parent_run_id,omitempty"`
		TemplateID          string                     `json:"template_id"`
		Status              string                     `json:"status"`
		Agent               string                     `json:"agent"`
		Model               string                     `json:"model"`
		IssueRef            string                     `json:"issue_ref,omitempty"`
		Branch              string                     `json:"branch,omitempty"`
		BaseSHA             string                     `json:"base_sha,omitempty"`
		CandidateSHA        string                     `json:"candidate_sha,omitempty"`
		CheckedSHA          string                     `json:"checked_sha,omitempty"`
		ApprovedSHA         string                     `json:"approved_sha,omitempty"`
		DeliveredSHA        string                     `json:"delivered_sha,omitempty"`
		VerificationResults []store.VerificationResult `json:"verification_results,omitempty"`
		VerificationDiff    *store.VerificationDiff    `json:"verification_diff,omitempty"`
		ReviewResults       []store.ReviewResult       `json:"review_results,omitempty"`
		Budget              store.BudgetSnapshot       `json:"budget"`
		WorkerAttempts      []store.WorkerAttempt      `json:"worker_attempts"`
		OutputsMode         string                     `json:"outputs_mode,omitempty"`
		DeliveryMode        string                     `json:"delivery_mode"`
		CWD                 string                     `json:"cwd"`
		RunDir              string                     `json:"run_dir"`
		CreatedAt           string                     `json:"created_at"`
		UpdatedAt           string                     `json:"updated_at"`
		WallDuration        int64                      `json:"wall_duration"`
		CurrentStage        string                     `json:"current_stage"`
		Stages              []stageJSON                `json:"stages"`
	}
	verificationResults, err := s.ListVerificationResults(run.ID)
	if err != nil {
		return err
	}
	var verificationDiff *store.VerificationDiff
	if diff, diffErr := s.GetVerificationDiff(run.ID); diffErr == nil {
		verificationDiff = &diff
	} else if !errors.Is(diffErr, store.ErrVerificationDiffNotFound) {
		return diffErr
	}
	budget, err := s.GetBudgetSnapshot(run.BudgetGroupID)
	if err != nil {
		return err
	}
	workerAttempts, err := s.ListWorkerAttempts(run.ID)
	if err != nil {
		return err
	}
	reviewResults, err := s.ListReviewResults(run.ID)
	if err != nil {
		return err
	}

	currentStage := ""
	if pl, err := loadPipelineTemplate(run.TemplateID); err == nil {
		currentStage = pipeline.CurrentStage(pl, stages)
	}
	detail := runJSON{
		ID:                  run.ID,
		ParentRunID:         run.ParentRunID,
		TemplateID:          run.TemplateID,
		Status:              string(run.Status),
		Agent:               run.Agent,
		Model:               run.Model,
		IssueRef:            run.IssueRef,
		Branch:              runBranch(s, run),
		BaseSHA:             run.BaseSHA,
		CandidateSHA:        run.CandidateSHA,
		CheckedSHA:          run.CheckedSHA,
		ApprovedSHA:         run.ApprovedSHA,
		DeliveredSHA:        run.DeliveredSHA,
		VerificationResults: verificationResults,
		VerificationDiff:    verificationDiff,
		ReviewResults:       reviewResults,
		Budget:              budget,
		WorkerAttempts:      workerAttempts,
		OutputsMode:         outputsMode(run.TemplateID),
		DeliveryMode:        run.DeliveryMode,
		CWD:                 run.CWD,
		RunDir:              run.RunDir,
		CreatedAt:           run.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:           run.UpdatedAt.UTC().Format(time.RFC3339),
		WallDuration:        int64(runDuration(run).Seconds()),
		CurrentStage:        currentStage,
		Stages:              make([]stageJSON, 0, len(stages)),
	}
	for _, sr := range stages {
		detail.Stages = append(detail.Stages, stageJSON{
			ID:             sr.StageID,
			Worker:         sr.Worker,
			Status:         string(sr.Status),
			Attempt:        sr.Attempt,
			Retries:        sr.Retries,
			Summary:        sr.Summary,
			LogPath:        sr.LogPath,
			ApprovalWaitMS: sr.ApprovalWaitMS,
		})
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(detail)
}

func init() {
	cobra.EnableCommandSorting = false
}
