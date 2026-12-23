package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type RunStatus string

const (
	RunStatusPending   RunStatus = "pending"
	RunStatusRunning   RunStatus = "running"
	RunStatusBlocked   RunStatus = "blocked"
	RunStatusSucceeded RunStatus = "succeeded"
	RunStatusFailed    RunStatus = "failed"
	RunStatusCancelled RunStatus = "cancelled"
)

type StageStatus string

const (
	StageStatusPending         StageStatus = "pending"
	StageStatusReady           StageStatus = "ready"
	StageStatusRunning         StageStatus = "running"
	StageStatusSucceeded       StageStatus = "succeeded"
	StageStatusFailed          StageStatus = "failed"
	StageStatusSkipped         StageStatus = "skipped"
	StageStatusCancelled       StageStatus = "cancelled"
	StageStatusWaitingApproval StageStatus = "waiting_approval"
	StageStatusRejected        StageStatus = "rejected"
)

type Store struct {
	db *sql.DB
}

type Run struct {
	ID                   string
	TemplateID           string
	Status               RunStatus
	CWD                  string
	RepoPath             string
	WorktreePath         string
	ReservedBranch       string
	RunDir               string
	Agent                string
	Model                string
	IssueRef             string
	ParentRunID          string
	BudgetGroupID        string
	BudgetMaxActiveMS    int64
	BudgetMaxInvocations int
	BudgetMaxRepairs     int
	BudgetMaxCostMicros  int64
	Remote               bool
	DeliveryMode         string
	BaseSHA              string
	CandidateSHA         string
	CheckedSHA           string
	ApprovedSHA          string
	DeliveredSHA         string
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

type StageRun struct {
	ID                string
	RunID             string
	StageID           string
	Worker            string
	Status            StageStatus
	Attempt           int
	Retries           int
	TimeoutMS         *int64
	Summary           *string
	LogPath           *string
	ApprovalStartedAt *time.Time
	ApprovalWaitMS    int64
}

type WorkerAttempt struct {
	ID                  string     `json:"id"`
	RunID               string     `json:"run_id"`
	StageID             string     `json:"stage_id"`
	Attempt             int        `json:"attempt"`
	Worker              string     `json:"worker"`
	Agent               string     `json:"agent,omitempty"`
	Model               string     `json:"model,omitempty"`
	EngineID            string     `json:"-"`
	StartedAt           time.Time  `json:"started_at"`
	HeartbeatAt         time.Time  `json:"-"`
	FinishedAt          *time.Time `json:"finished_at,omitempty"`
	Status              string     `json:"status"`
	ActiveMS            int64      `json:"active_ms"`
	ReservedActiveMS    int64      `json:"-"`
	InputTokens         *int64     `json:"input_tokens,omitempty"`
	OutputTokens        *int64     `json:"output_tokens,omitempty"`
	EstimatedCostMicros *int64     `json:"estimated_cost_usd_micros,omitempty"`
	LogPath             string     `json:"log_path"`
	CostTracked         bool       `json:"-"`
}

type BudgetSnapshot struct {
	GroupID              string `json:"group_id"`
	MaxActiveMS          int64  `json:"max_active_ms,omitempty"`
	ActiveMS             int64  `json:"active_ms"`
	ReservedActiveMS     int64  `json:"reserved_active_ms"`
	RemainingActiveMS    *int64 `json:"remaining_active_ms"`
	MaxInvocations       int    `json:"max_invocations,omitempty"`
	Invocations          int    `json:"invocations"`
	RemainingInvocations *int   `json:"remaining_invocations"`
	MaxRepairs           int    `json:"max_repairs,omitempty"`
	Repairs              int    `json:"repairs"`
	RemainingRepairs     *int   `json:"remaining_repairs"`
	MaxCostMicros        int64  `json:"max_cost_micros,omitempty"`
	CostMicros           int64  `json:"cost_micros"`
	RemainingCostMicros  *int64 `json:"remaining_cost_micros"`
	CostKnown            bool   `json:"cost_known"`
	ApprovalWaitMS       int64  `json:"approval_wait_ms"`
	StopReason           string `json:"stop_reason,omitempty"`
}

type VerificationResult struct {
	RunID          string   `json:"run_id"`
	CheckName      string   `json:"check_name"`
	Phase          string   `json:"phase"`
	SHA            string   `json:"sha"`
	Command        []string `json:"command"`
	Outcome        string   `json:"outcome"`
	Classification string   `json:"classification,omitempty"`
	DurationMS     int64    `json:"duration_ms"`
	ExitCode       *int     `json:"exit_code,omitempty"`
	LogPath        string   `json:"log_path"`
	Detail         string   `json:"detail,omitempty"`
}

// ReviewResult is one durable, structured automated review cycle.
type ReviewResult struct {
	RunID        string          `json:"run_id"`
	Cycle        int             `json:"cycle"`
	BaseSHA      string          `json:"base_sha"`
	CandidateSHA string          `json:"candidate_sha"`
	Version      int             `json:"version"`
	Verdict      string          `json:"verdict"`
	Summary      string          `json:"summary"`
	Findings     json.RawMessage `json:"findings"`
	HumanRequest string          `json:"human_request,omitempty"`
	Fingerprint  string          `json:"fingerprint,omitempty"`
	Raw          string          `json:"raw"`
	CreatedAt    time.Time       `json:"created_at"`
}

type VerificationDiff struct {
	RunID              string   `json:"run_id"`
	BaseSHA            string   `json:"base_sha"`
	CandidateSHA       string   `json:"candidate_sha"`
	Available          bool     `json:"available"`
	Detail             string   `json:"detail,omitempty"`
	ChangedPaths       []string `json:"changed_paths"`
	TestPaths          []string `json:"test_paths"`
	ProtectedPaths     []string `json:"protected_paths"`
	ChangedFiles       int      `json:"changed_files"`
	ChangedLines       int      `json:"changed_lines"`
	MaxChangedFiles    int      `json:"max_changed_files,omitempty"`
	MaxDiffLines       int      `json:"max_diff_lines,omitempty"`
	ProtectedViolation bool     `json:"protected_violation"`
	LimitsExceeded     bool     `json:"limits_exceeded"`
}

type ListRunsOpts struct {
	Limit      int
	Statuses   []RunStatus
	Agent      string
	Model      string
	ModelUnset bool
	Template   string
	IssueRef   string
	Since      time.Time
	ParentID   string
}

var (
	ErrRunIDTooShort  = errors.New("run ID prefix too short (min 8 chars)")
	ErrRunIDNotFound  = errors.New("run not found")
	ErrRunIDAmbiguous = errors.New("ambiguous run ID prefix")
)

// BranchReservationConflictError reports the active run that owns a branch.
type BranchReservationConflictError struct {
	Branch string
	RunID  string
	Status RunStatus
}

func (e *BranchReservationConflictError) Error() string {
	return fmt.Sprintf("branch %q is reserved by run %s (status: %s); resolve or finish that run before starting another writer", e.Branch, e.RunID, e.Status)
}

func Open(dbPath string) (*Store, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)

	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("enable sqlite foreign keys %s: %w", dbPath, err)
	}

	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate sqlite %s: %w", dbPath, err)
	}

	st := &Store{db: db}
	if err := st.migrateRuns(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate runs %s: %w", dbPath, err)
	}
	if err := st.cleanupOrphanedBranchReservations(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("clean orphaned branch reservations %s: %w", dbPath, err)
	}
	return st, nil
}

func migrateRuns(db *sql.DB) error {
	for _, col := range []string{"agent", "model", "issue_ref", "parent_run_id", "budget_group_id"} {
		_, err := db.Exec(fmt.Sprintf("ALTER TABLE runs ADD COLUMN %s TEXT NOT NULL DEFAULT ''", col))
		if err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("add column %s: %w", col, err)
		}
	}
	_, err := db.Exec(`ALTER TABLE runs ADD COLUMN remote INTEGER NOT NULL DEFAULT 0`)
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
		return fmt.Errorf("add column remote: %w", err)
	}
	for _, col := range []string{"base_sha", "candidate_sha", "checked_sha", "approved_sha", "delivered_sha", "repo_path", "worktree_path", "reserved_branch"} {
		_, err := db.Exec(fmt.Sprintf("ALTER TABLE runs ADD COLUMN %s TEXT NOT NULL DEFAULT ''", col))
		if err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("add column %s: %w", col, err)
		}
	}
	_, err = db.Exec(`ALTER TABLE runs ADD COLUMN delivery_mode TEXT NOT NULL DEFAULT 'pr'`)
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
		return fmt.Errorf("add column delivery_mode: %w", err)
	}
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS idx_runs_created_at ON runs(created_at DESC)`)
	if err != nil {
		return fmt.Errorf("create runs index: %w", err)
	}
	if _, err := db.Exec(`INSERT OR IGNORE INTO run_worktrees (run_id, path, created_at) SELECT id, worktree_path, updated_at FROM runs WHERE worktree_path != ''`); err != nil {
		return fmt.Errorf("backfill run worktree history: %w", err)
	}
	if _, err := db.Exec(`INSERT OR IGNORE INTO budget_groups (id) SELECT id FROM runs WHERE budget_group_id = ''`); err != nil {
		return fmt.Errorf("backfill run budget groups: %w", err)
	}
	if _, err := db.Exec(`UPDATE runs SET budget_group_id = id WHERE budget_group_id = ''`); err != nil {
		return fmt.Errorf("backfill run budget group ids: %w", err)
	}
	for _, col := range []string{"approval_started_at TEXT", "approval_wait_ms INTEGER NOT NULL DEFAULT 0"} {
		name := strings.Fields(col)[0]
		if _, err := db.Exec(fmt.Sprintf("ALTER TABLE stage_runs ADD COLUMN %s", col)); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("add stage_runs column %s: %w", name, err)
		}
	}
	return nil
}

func (s *Store) migrateRuns() error {
	return migrateRuns(s.db)
}

func (s *Store) Close() error {
	return s.db.Close()
}

func insertBudgetGroup(tx *sql.Tx, run Run) error {
	_, err := tx.Exec(`INSERT OR IGNORE INTO budget_groups (id, max_active_ms, max_invocations, max_repairs, max_cost_micros)
VALUES (?, ?, ?, ?, ?)`, run.BudgetGroupID, run.BudgetMaxActiveMS, run.BudgetMaxInvocations, run.BudgetMaxRepairs, run.BudgetMaxCostMicros)
	return err
}

func (s *Store) CreateRun(run Run) error {
	if run.BudgetGroupID == "" {
		run.BudgetGroupID = run.ID
	}
	if run.DeliveryMode == "" {
		run.DeliveryMode = "pr"
	}
	now := time.Now().UTC()
	if run.CreatedAt.IsZero() {
		run.CreatedAt = now
	}
	if run.UpdatedAt.IsZero() {
		run.UpdatedAt = now
	}

	remote := 0
	if run.Remote {
		remote = 1
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin create run: %w", err)
	}
	defer tx.Rollback()
	if err := insertBudgetGroup(tx, run); err != nil {
		return fmt.Errorf("create budget group for run %s: %w", run.ID, err)
	}
	_, err = tx.Exec(`
	INSERT INTO runs (id, template_id, status, cwd, repo_path, worktree_path, reserved_branch, run_dir, agent, model, issue_ref, parent_run_id, remote, delivery_mode, base_sha, candidate_sha, checked_sha, approved_sha, delivered_sha, budget_group_id, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.ID,
		run.TemplateID,
		string(run.Status),
		run.CWD,
		run.RepoPath,
		run.WorktreePath,
		run.ReservedBranch,
		run.RunDir,
		run.Agent,
		run.Model,
		run.IssueRef,
		run.ParentRunID,
		remote,
		run.DeliveryMode,
		run.BaseSHA,
		run.CandidateSHA,
		run.CheckedSHA,
		run.ApprovedSHA,
		run.DeliveredSHA,
		run.BudgetGroupID,
		formatTime(run.CreatedAt),
		formatTime(run.UpdatedAt),
	)
	if err != nil {
		return fmt.Errorf("create run %s: %w", run.ID, err)
	}
	if err := insertRunWorktree(tx, run.ID, run.WorktreePath, formatTime(run.UpdatedAt)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit run %s: %w", run.ID, err)
	}
	return nil
}

func (s *Store) CreateRunAndStageRuns(run Run, stages []StageRun) error {
	if run.BudgetGroupID == "" {
		run.BudgetGroupID = run.ID
	}
	if run.DeliveryMode == "" {
		run.DeliveryMode = "pr"
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin create run: %w", err)
	}
	defer tx.Rollback()
	if err := insertBudgetGroup(tx, run); err != nil {
		return fmt.Errorf("create budget group for run %s: %w", run.ID, err)
	}
	if run.ParentRunID != "" {
		reserved, err := tx.Exec(`UPDATE budget_groups SET repairs = repairs + 1 WHERE id = ? AND (max_repairs = 0 OR repairs < max_repairs) AND stop_reason = ''`, run.BudgetGroupID)
		if err != nil {
			return fmt.Errorf("reserve child retry budget: %w", err)
		}
		if n, _ := reserved.RowsAffected(); n == 0 {
			return fmt.Errorf("repair budget exhausted")
		}
	}
	now := time.Now().UTC()
	if run.CreatedAt.IsZero() {
		run.CreatedAt = now
	}
	if run.UpdatedAt.IsZero() {
		run.UpdatedAt = now
	}
	remote := 0
	if run.Remote {
		remote = 1
	}
	_, err = tx.Exec(`INSERT INTO runs (id, template_id, status, cwd, repo_path, worktree_path, reserved_branch, run_dir, agent, model, issue_ref, parent_run_id, remote, delivery_mode, base_sha, candidate_sha, checked_sha, approved_sha, delivered_sha, budget_group_id, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.ID, run.TemplateID, string(run.Status), run.CWD, run.RepoPath, run.WorktreePath, run.ReservedBranch, run.RunDir, run.Agent, run.Model, run.IssueRef, run.ParentRunID, remote, run.DeliveryMode,
		run.BaseSHA, run.CandidateSHA, run.CheckedSHA, run.ApprovedSHA, run.DeliveredSHA, run.BudgetGroupID, formatTime(run.CreatedAt), formatTime(run.UpdatedAt))
	if err != nil {
		return fmt.Errorf("create run %s: %w", run.ID, err)
	}
	stmt, err := tx.Prepare(`INSERT INTO stage_runs (id, run_id, stage_id, worker, status, attempt, retries, timeout_ms, summary, log_path) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("prepare create stage runs: %w", err)
	}
	defer stmt.Close()
	for _, stage := range stages {
		if _, err := stmt.Exec(stage.ID, stage.RunID, stage.StageID, stage.Worker, string(stage.Status), stage.Attempt, stage.Retries, stage.TimeoutMS, stage.Summary, stage.LogPath); err != nil {
			return fmt.Errorf("create stage run %s: %w", stage.ID, err)
		}
	}
	if run.ParentRunID != "" {
		var parentBranch string
		err := tx.QueryRow(`SELECT branch FROM branch_reservations WHERE run_id = ?`, run.ParentRunID).Scan(&parentBranch)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read parent branch reservation: %w", err)
		}
		if err == nil {
			if run.ReservedBranch != "" && run.ReservedBranch != parentBranch {
				return fmt.Errorf("retry run %s reserves branch %q but parent run %s owns %q", run.ID, run.ReservedBranch, run.ParentRunID, parentBranch)
			}
			run.ReservedBranch = parentBranch
			if _, err := tx.Exec(`UPDATE runs SET reserved_branch = ? WHERE id = ?`, parentBranch, run.ID); err != nil {
				return fmt.Errorf("persist retry branch reservation: %w", err)
			}
			if _, err := tx.Exec(`UPDATE branch_reservations SET run_id = ?, updated_at = ? WHERE branch = ? AND run_id = ?`, run.ID, formatTime(now), parentBranch, run.ParentRunID); err != nil {
				return fmt.Errorf("transfer branch reservation from run %s to %s: %w", run.ParentRunID, run.ID, err)
			}
		} else if err := reserveBranchTx(tx, run); err != nil {
			return err
		}
	} else if err := reserveBranchTx(tx, run); err != nil {
		return err
	}
	if err := insertRunWorktree(tx, run.ID, run.WorktreePath, formatTime(run.UpdatedAt)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit run creation: %w", err)
	}
	return nil
}

func (s *Store) GetRun(id string) (Run, error) {
	row := s.db.QueryRow(`
SELECT id, template_id, status, cwd, repo_path, worktree_path, reserved_branch, run_dir, agent, model, issue_ref, parent_run_id, remote, delivery_mode, base_sha, candidate_sha, checked_sha, approved_sha, delivered_sha, budget_group_id, created_at, updated_at
FROM runs
WHERE id = ?`, id)

	run, err := scanRun(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Run{}, fmt.Errorf("get run %s: %w", id, err)
		}
		return Run{}, err
	}
	return run, nil
}

// ResolveRunID resolves a possibly-short prefix to a full run ID.
// Behavior:
// - trims and lower-cases input
// - exact match returns immediately
// - prefixes shorter than 8 return ErrRunIDTooShort
// - unique 8+ prefix returns the matching id
// - ambiguous prefix returns ErrRunIDAmbiguous
// - no matches returns ErrRunIDNotFound
func (s *Store) ResolveRunID(prefix string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(prefix))
	if p == "" {
		return "", ErrRunIDNotFound
	}
	// exact match first
	var exact string
	err := s.db.QueryRow(`SELECT id FROM runs WHERE id = ?`, p).Scan(&exact)
	if err == nil {
		return exact, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("resolve run id: %w", err)
	}
	if len(p) < 8 {
		return "", ErrRunIDTooShort
	}
	rows, err := s.db.Query(`SELECT id FROM runs WHERE id LIKE ? || '%' ORDER BY id LIMIT 2`, p)
	if err != nil {
		return "", fmt.Errorf("resolve run id: %w", err)
	}
	defer rows.Close()
	var matches []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return "", err
		}
		matches = append(matches, id)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	switch len(matches) {
	case 0:
		return "", ErrRunIDNotFound
	case 1:
		return matches[0], nil
	default:
		return "", fmt.Errorf("%w: %q matches multiple runs", ErrRunIDAmbiguous, p)
	}
}

// ListRuns returns runs matching the provided filters, ordered newest first.
func (s *Store) ListRuns(opts ListRunsOpts) ([]Run, error) {
	limit := opts.Limit
	if limit <= 0 {
		limit = 20
	}
	var where []string
	var args []any
	if len(opts.Statuses) > 0 {
		ph := make([]string, len(opts.Statuses))
		for i, st := range opts.Statuses {
			ph[i] = "?"
			args = append(args, string(st))
		}
		where = append(where, "status IN ("+strings.Join(ph, ",")+")")
	}
	if opts.Agent != "" {
		where = append(where, "agent = ?")
		args = append(args, opts.Agent)
	}
	if opts.ModelUnset {
		where = append(where, "model = ''")
	} else if opts.Model != "" {
		where = append(where, "model = ?")
		args = append(args, opts.Model)
	}
	if opts.Template != "" {
		where = append(where, "template_id = ?")
		args = append(args, opts.Template)
	}
	if opts.IssueRef != "" {
		where = append(where, "issue_ref = ?")
		args = append(args, opts.IssueRef)
	}
	if opts.ParentID != "" {
		where = append(where, "parent_run_id = ?")
		args = append(args, opts.ParentID)
	}
	if !opts.Since.IsZero() {
		where = append(where, "created_at >= ?")
		args = append(args, formatTime(opts.Since))
	}
	q := `SELECT id, template_id, status, cwd, repo_path, worktree_path, reserved_branch, run_dir, agent, model, issue_ref, parent_run_id, remote, delivery_mode, base_sha, candidate_sha, checked_sha, approved_sha, delivered_sha, budget_group_id, created_at, updated_at FROM runs`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY created_at DESC, id DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	defer rows.Close()
	var runs []Run
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

// ListExpiredSuccessfulRuns returns successful runs completed before the cutoff
// that no longer hold a branch reservation.
func (s *Store) ListExpiredSuccessfulRuns(before time.Time) ([]Run, error) {
	query := `SELECT id, template_id, status, cwd, repo_path, worktree_path, reserved_branch, run_dir, agent, model, issue_ref, parent_run_id, remote, delivery_mode, base_sha, candidate_sha, checked_sha, approved_sha, delivered_sha, budget_group_id, created_at, updated_at
FROM runs
WHERE status = ? AND updated_at < ? AND NOT EXISTS (SELECT 1 FROM branch_reservations WHERE branch_reservations.run_id = runs.id)
ORDER BY updated_at ASC, id ASC`
	rows, err := s.db.Query(query, string(RunStatusSucceeded), formatTime(before))
	if err != nil {
		return nil, fmt.Errorf("list expired successful runs: %w", err)
	}
	defer rows.Close()
	var runs []Run
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, fmt.Errorf("scan expired successful runs: %w", err)
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("scan expired successful runs: %w", err)
	}
	return runs, nil
}

// RunWorktrees returns the current and historical worktree paths for a run.
func (s *Store) RunWorktrees(runID string) ([]string, error) {
	rows, err := s.db.Query(`SELECT path FROM run_worktrees WHERE run_id = ? ORDER BY created_at, path`, runID)
	if err != nil {
		return nil, fmt.Errorf("list worktrees for run %s: %w", runID, err)
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, fmt.Errorf("scan worktree path for run %s: %w", runID, err)
		}
		paths = append(paths, path)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list worktrees for run %s: %w", runID, err)
	}
	return paths, nil
}

func (s *Store) CreateStageRuns(stages []StageRun) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin create stage runs: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	stmt, err := tx.Prepare(`
INSERT INTO stage_runs (id, run_id, stage_id, worker, status, attempt, retries, timeout_ms, summary, log_path)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("prepare create stage runs: %w", err)
	}
	defer stmt.Close()

	for _, stage := range stages {
		if _, err = stmt.Exec(
			stage.ID,
			stage.RunID,
			stage.StageID,
			stage.Worker,
			string(stage.Status),
			stage.Attempt,
			stage.Retries,
			stage.TimeoutMS,
			stage.Summary,
			stage.LogPath,
		); err != nil {
			return fmt.Errorf("create stage run %s: %w", stage.ID, err)
		}
	}

	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit create stage runs: %w", err)
	}
	return nil
}

func (s *Store) GetStageRuns(runID string) ([]StageRun, error) {
	rows, err := s.db.Query(`
SELECT id, run_id, stage_id, worker, status, attempt, retries, timeout_ms, summary, log_path, approval_started_at, approval_wait_ms
FROM stage_runs
WHERE run_id = ?
ORDER BY id`, runID)
	if err != nil {
		return nil, fmt.Errorf("get stage runs for run %s: %w", runID, err)
	}
	defer rows.Close()

	stages, err := scanStageRuns(rows)
	if err != nil {
		return nil, fmt.Errorf("scan stage runs for run %s: %w", runID, err)
	}
	return stages, nil
}

func (s *Store) UpdateRunStatus(id string, status RunStatus) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin update run %s status: %w", id, err)
	}
	defer tx.Rollback()
	_, err = tx.Exec(`
UPDATE runs
SET status = ?, updated_at = ?
WHERE id = ?`, string(status), formatTime(time.Now().UTC()), id)
	if err != nil {
		return fmt.Errorf("update run %s status: %w", id, err)
	}
	if status == RunStatusSucceeded {
		if _, err := tx.Exec(`DELETE FROM branch_reservations WHERE run_id = ?`, id); err != nil {
			return fmt.Errorf("release branch reservation for run %s: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit run %s status: %w", id, err)
	}
	return nil
}

func reserveBranchTx(tx *sql.Tx, run Run) error {
	if run.ReservedBranch == "" {
		return nil
	}
	var ownerID, status string
	err := tx.QueryRow(`SELECT br.run_id, r.status FROM branch_reservations br JOIN runs r ON r.id = br.run_id WHERE br.branch = ?`, run.ReservedBranch).Scan(&ownerID, &status)
	if err == nil {
		if ownerID == run.ID {
			return nil
		}
		return &BranchReservationConflictError{Branch: run.ReservedBranch, RunID: ownerID, Status: RunStatus(status)}
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check branch reservation %q: %w", run.ReservedBranch, err)
	}
	if _, err := tx.Exec(`INSERT INTO branch_reservations (branch, run_id, updated_at) VALUES (?, ?, ?)`, run.ReservedBranch, run.ID, formatTime(time.Now().UTC())); err != nil {
		return fmt.Errorf("reserve branch %q for run %s: %w", run.ReservedBranch, run.ID, err)
	}
	return nil
}

func (s *Store) cleanupOrphanedBranchReservations() error {
	_, err := s.db.Exec(`DELETE FROM branch_reservations WHERE NOT EXISTS (SELECT 1 FROM runs WHERE runs.id = branch_reservations.run_id) OR EXISTS (SELECT 1 FROM runs WHERE runs.id = branch_reservations.run_id AND runs.status = ?)`, string(RunStatusSucceeded))
	if err != nil {
		return fmt.Errorf("delete orphaned branch reservations: %w", err)
	}
	return nil
}

// ReleaseBranchReservation releases the reservation owned by runID, if any.
func (s *Store) ReleaseBranchReservation(runID string) error {
	if _, err := s.db.Exec(`DELETE FROM branch_reservations WHERE run_id = ?`, runID); err != nil {
		return fmt.Errorf("release branch reservation for run %s: %w", runID, err)
	}
	return nil
}

func (s *Store) UpdateRunCommits(id string, run Run) error {
	_, err := s.db.Exec(`UPDATE runs SET base_sha = ?, candidate_sha = ?, checked_sha = ?, approved_sha = ?, delivered_sha = ?, updated_at = ? WHERE id = ?`,
		run.BaseSHA, run.CandidateSHA, run.CheckedSHA, run.ApprovedSHA, run.DeliveredSHA, formatTime(time.Now().UTC()), id)
	if err != nil {
		return fmt.Errorf("update run %s commit state: %w", id, err)
	}
	return nil
}

// UpdateRunWorkspace changes the worker checkout path after workspace recovery.
func (s *Store) UpdateRunWorkspace(id, cwd, worktreePath string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin update run %s workspace: %w", id, err)
	}
	defer tx.Rollback()
	now := formatTime(time.Now().UTC())
	_, err = tx.Exec(`UPDATE runs SET cwd = ?, worktree_path = ?, updated_at = ? WHERE id = ?`, cwd, worktreePath, now, id)
	if err != nil {
		return fmt.Errorf("update run %s workspace: %w", id, err)
	}
	if err := insertRunWorktree(tx, id, worktreePath, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit run %s workspace update: %w", id, err)
	}
	return nil
}

type sqlExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func insertRunWorktree(exec sqlExecer, runID, path, createdAt string) error {
	if path == "" {
		return nil
	}
	if _, err := exec.Exec(`INSERT OR IGNORE INTO run_worktrees (run_id, path, created_at) VALUES (?, ?, ?)`, runID, path, createdAt); err != nil {
		return fmt.Errorf("record worktree %q for run %s: %w", path, runID, err)
	}
	return nil
}

func (s *Store) UpdateStage(stage StageRun) error {
	_, err := s.db.Exec(`
UPDATE stage_runs
SET status = ?, attempt = ?, retries = ?, timeout_ms = ?, summary = ?, log_path = ?, approval_started_at = ?, approval_wait_ms = ?
WHERE id = ?`,
		string(stage.Status),
		stage.Attempt,
		stage.Retries,
		stage.TimeoutMS,
		stage.Summary,
		stage.LogPath,
		nullableTimeString(stage.ApprovalStartedAt),
		stage.ApprovalWaitMS,
		stage.ID,
	)
	if err != nil {
		return fmt.Errorf("update stage run %s: %w", stage.ID, err)
	}
	return nil
}

func (s *Store) SaveVerificationResult(result VerificationResult) error {
	command, err := json.Marshal(result.Command)
	if err != nil {
		return fmt.Errorf("encode verification command for %s/%s: %w", result.RunID, result.CheckName, err)
	}
	_, err = s.db.Exec(`INSERT OR REPLACE INTO verification_results
(run_id, check_name, phase, sha, command_json, outcome, classification, duration_ms, exit_code, log_path, detail)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, result.RunID, result.CheckName, result.Phase, result.SHA, string(command), result.Outcome, result.Classification, result.DurationMS, result.ExitCode, result.LogPath, result.Detail)
	if err != nil {
		return fmt.Errorf("save verification result %s/%s/%s: %w", result.RunID, result.CheckName, result.Phase, err)
	}
	return nil
}

func (s *Store) ListVerificationResults(runID string) ([]VerificationResult, error) {
	rows, err := s.db.Query(`SELECT run_id, check_name, phase, sha, command_json, outcome, classification, duration_ms, exit_code, log_path, detail
FROM verification_results WHERE run_id = ? ORDER BY check_name, phase`, runID)
	if err != nil {
		return nil, fmt.Errorf("list verification results for run %s: %w", runID, err)
	}
	defer rows.Close()
	results := make([]VerificationResult, 0)
	for rows.Next() {
		var result VerificationResult
		var commandJSON string
		var exitCode sql.NullInt64
		if err := rows.Scan(&result.RunID, &result.CheckName, &result.Phase, &result.SHA, &commandJSON, &result.Outcome, &result.Classification, &result.DurationMS, &exitCode, &result.LogPath, &result.Detail); err != nil {
			return nil, fmt.Errorf("scan verification result: %w", err)
		}
		if err := json.Unmarshal([]byte(commandJSON), &result.Command); err != nil {
			return nil, fmt.Errorf("decode verification command for %s/%s: %w", result.RunID, result.CheckName, err)
		}
		if exitCode.Valid {
			code := int(exitCode.Int64)
			result.ExitCode = &code
		}
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate verification results: %w", err)
	}
	return results, nil
}

func (s *Store) SaveReviewResult(result ReviewResult) error {
	if result.CreatedAt.IsZero() {
		result.CreatedAt = time.Now().UTC()
	}
	if len(result.Findings) == 0 || string(result.Findings) == "null" {
		result.Findings = json.RawMessage("[]")
	}
	if !json.Valid(result.Findings) {
		return fmt.Errorf("review findings for run %s cycle %d are invalid JSON", result.RunID, result.Cycle)
	}
	_, err := s.db.Exec(`INSERT OR REPLACE INTO review_results
(run_id, cycle, base_sha, candidate_sha, version, verdict, summary, findings_json, human_request, fingerprint, raw, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, result.RunID, result.Cycle, result.BaseSHA, result.CandidateSHA, result.Version, result.Verdict, result.Summary, string(result.Findings), result.HumanRequest, result.Fingerprint, result.Raw, result.CreatedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("save review result for run %s cycle %d: %w", result.RunID, result.Cycle, err)
	}
	return nil
}

func (s *Store) ListReviewResults(runID string) ([]ReviewResult, error) {
	rows, err := s.db.Query(`SELECT run_id, cycle, base_sha, candidate_sha, version, verdict, summary, findings_json, human_request, fingerprint, raw, created_at
FROM review_results WHERE run_id = ? ORDER BY cycle`, runID)
	if err != nil {
		return nil, fmt.Errorf("list review results for run %s: %w", runID, err)
	}
	defer rows.Close()
	results := make([]ReviewResult, 0)
	for rows.Next() {
		var result ReviewResult
		var created, findings string
		if err := rows.Scan(&result.RunID, &result.Cycle, &result.BaseSHA, &result.CandidateSHA, &result.Version, &result.Verdict, &result.Summary, &findings, &result.HumanRequest, &result.Fingerprint, &result.Raw, &created); err != nil {
			return nil, fmt.Errorf("scan review result: %w", err)
		}
		result.Findings = json.RawMessage(findings)
		result.CreatedAt, err = parseTime(created)
		if err != nil {
			return nil, fmt.Errorf("parse review result timestamp: %w", err)
		}
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate review results: %w", err)
	}
	return results, nil
}

func (s *Store) SaveVerificationDiff(diff VerificationDiff) error {
	changedPaths, err := json.Marshal(diff.ChangedPaths)
	if err != nil {
		return fmt.Errorf("encode changed paths: %w", err)
	}
	testPaths, err := json.Marshal(diff.TestPaths)
	if err != nil {
		return fmt.Errorf("encode test paths: %w", err)
	}
	protectedPaths, err := json.Marshal(diff.ProtectedPaths)
	if err != nil {
		return fmt.Errorf("encode protected paths: %w", err)
	}
	_, err = s.db.Exec(`INSERT OR REPLACE INTO verification_diffs
(run_id, base_sha, candidate_sha, available, detail, changed_paths_json, test_paths_json, protected_paths_json, changed_files, changed_lines, max_changed_files, max_diff_lines, protected_violation, limits_exceeded)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, diff.RunID, diff.BaseSHA, diff.CandidateSHA, boolToInt(diff.Available), diff.Detail, string(changedPaths), string(testPaths), string(protectedPaths), diff.ChangedFiles, diff.ChangedLines, diff.MaxChangedFiles, diff.MaxDiffLines, boolToInt(diff.ProtectedViolation), boolToInt(diff.LimitsExceeded))
	if err != nil {
		return fmt.Errorf("save verification diff for run %s: %w", diff.RunID, err)
	}
	return nil
}

func (s *Store) GetVerificationDiff(runID string) (VerificationDiff, error) {
	var diff VerificationDiff
	var changedPaths, testPaths, protectedPaths string
	var protectedViolation, limitsExceeded int
	var available int
	err := s.db.QueryRow(`SELECT run_id, base_sha, candidate_sha, available, detail, changed_paths_json, test_paths_json, protected_paths_json, changed_files, changed_lines, max_changed_files, max_diff_lines, protected_violation, limits_exceeded
FROM verification_diffs WHERE run_id = ?`, runID).Scan(&diff.RunID, &diff.BaseSHA, &diff.CandidateSHA, &available, &diff.Detail, &changedPaths, &testPaths, &protectedPaths, &diff.ChangedFiles, &diff.ChangedLines, &diff.MaxChangedFiles, &diff.MaxDiffLines, &protectedViolation, &limitsExceeded)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return VerificationDiff{}, ErrVerificationDiffNotFound
		}
		return VerificationDiff{}, fmt.Errorf("get verification diff for run %s: %w", runID, err)
	}
	for _, encoded := range []struct {
		name string
		data string
		dest *[]string
	}{{"changed paths", changedPaths, &diff.ChangedPaths}, {"test paths", testPaths, &diff.TestPaths}, {"protected paths", protectedPaths, &diff.ProtectedPaths}} {
		if err := json.Unmarshal([]byte(encoded.data), encoded.dest); err != nil {
			return VerificationDiff{}, fmt.Errorf("decode %s for run %s: %w", encoded.name, runID, err)
		}
	}
	diff.ProtectedViolation = protectedViolation != 0
	diff.LimitsExceeded = limitsExceeded != 0
	diff.Available = available != 0
	return diff, nil
}

var ErrVerificationDiffNotFound = errors.New("verification diff not found")

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (s *Store) ResetStages(updates []StageRun) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin reset stages: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	stmt, err := tx.Prepare(`
UPDATE stage_runs SET status = ?, attempt = ?, retries = ?, timeout_ms = ?, summary = ?, log_path = ?
WHERE id = ?`)
	if err != nil {
		return fmt.Errorf("prepare reset stages: %w", err)
	}
	defer stmt.Close()
	for _, st := range updates {
		if _, err = stmt.Exec(string(st.Status), st.Attempt, st.Retries, st.TimeoutMS, st.Summary, st.LogPath, st.ID); err != nil {
			return fmt.Errorf("reset stage %s: %w", st.ID, err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit reset stages: %w", err)
	}
	return nil
}

func (s *Store) ListWaitingApproval() ([]StageRun, error) {
	rows, err := s.db.Query(`
SELECT id, run_id, stage_id, worker, status, attempt, retries, timeout_ms, summary, log_path, approval_started_at, approval_wait_ms
FROM stage_runs
WHERE status = ?
ORDER BY run_id, id`, string(StageStatusWaitingApproval))
	if err != nil {
		return nil, fmt.Errorf("list waiting approval: %w", err)
	}
	defer rows.Close()

	stages, err := scanStageRuns(rows)
	if err != nil {
		return nil, fmt.Errorf("scan waiting approval: %w", err)
	}
	return stages, nil
}

func (s *Store) GetBudgetSnapshot(groupID string) (BudgetSnapshot, error) {
	var b BudgetSnapshot
	var costKnown int
	if err := s.db.QueryRow(`SELECT id, max_active_ms, active_ms, reserved_active_ms, max_invocations, invocations, max_repairs, repairs, max_cost_micros, cost_micros, cost_known, approval_wait_ms, stop_reason FROM budget_groups WHERE id = ?`, groupID).Scan(&b.GroupID, &b.MaxActiveMS, &b.ActiveMS, &b.ReservedActiveMS, &b.MaxInvocations, &b.Invocations, &b.MaxRepairs, &b.Repairs, &b.MaxCostMicros, &b.CostMicros, &costKnown, &b.ApprovalWaitMS, &b.StopReason); err != nil {
		return BudgetSnapshot{}, fmt.Errorf("get budget group %s: %w", groupID, err)
	}
	b.CostKnown = costKnown != 0
	if b.MaxActiveMS > 0 {
		remaining := b.MaxActiveMS - b.ActiveMS - b.ReservedActiveMS
		if remaining < 0 {
			remaining = 0
		}
		b.RemainingActiveMS = &remaining
	}
	if b.MaxInvocations > 0 {
		remaining := b.MaxInvocations - b.Invocations
		if remaining < 0 {
			remaining = 0
		}
		b.RemainingInvocations = &remaining
	}
	if b.MaxRepairs > 0 {
		remaining := b.MaxRepairs - b.Repairs
		if remaining < 0 {
			remaining = 0
		}
		b.RemainingRepairs = &remaining
	}
	if b.MaxCostMicros > 0 && b.CostKnown {
		remaining := b.MaxCostMicros - b.CostMicros
		if remaining < 0 {
			remaining = 0
		}
		b.RemainingCostMicros = &remaining
	}
	return b, nil
}

func (s *Store) SetBudgetStopReason(groupID, reason string) error {
	if _, err := s.db.Exec(`UPDATE budget_groups SET stop_reason = ? WHERE id = ? AND stop_reason = ''`, reason, groupID); err != nil {
		return fmt.Errorf("set budget stop reason: %w", err)
	}
	return nil
}

func (s *Store) ReserveActive(groupID string, millis int64) error {
	if millis <= 0 {
		return fmt.Errorf("active-time budget exhausted")
	}
	result, err := s.db.Exec(`UPDATE budget_groups SET reserved_active_ms = reserved_active_ms + ?
WHERE id = ? AND (max_active_ms = 0 OR active_ms + reserved_active_ms + ? <= max_active_ms) AND stop_reason = ''`, millis, groupID, millis)
	if err != nil {
		return fmt.Errorf("reserve active-time budget: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		_, _ = s.db.Exec(`UPDATE budget_groups SET stop_reason = 'active-time budget exhausted' WHERE id = ? AND stop_reason = '' AND max_active_ms > 0 AND active_ms + reserved_active_ms >= max_active_ms`, groupID)
		return fmt.Errorf("active-time budget exhausted")
	}
	return nil
}

func (s *Store) ReserveInvocation(groupID string) error {
	result, err := s.db.Exec(`UPDATE budget_groups SET invocations = invocations + 1
WHERE id = ? AND (max_invocations = 0 OR invocations < max_invocations) AND stop_reason = ''`, groupID)
	if err != nil {
		return fmt.Errorf("reserve agent invocation: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		_, _ = s.db.Exec(`UPDATE budget_groups SET stop_reason = 'agent invocation budget exhausted' WHERE id = ? AND stop_reason = '' AND max_invocations > 0 AND invocations >= max_invocations`, groupID)
		return fmt.Errorf("agent invocation budget exhausted")
	}
	return nil
}

func (s *Store) StartWorkerAttempt(attempt WorkerAttempt) error {
	return insertWorkerAttempt(s.db, attempt)
}

func insertWorkerAttempt(exec sqlExecer, attempt WorkerAttempt) error {
	_, err := exec.Exec(`INSERT INTO worker_attempts (id, run_id, stage_id, attempt, worker, agent, model, engine_id, started_at, heartbeat_at, status, reserved_active_ms, log_path)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'running', ?, ?)`, attempt.ID, attempt.RunID, attempt.StageID, attempt.Attempt, attempt.Worker, attempt.Agent, attempt.Model, attempt.EngineID, formatTime(attempt.StartedAt), formatTime(attempt.StartedAt), attempt.ReservedActiveMS, attempt.LogPath)
	if err != nil {
		return fmt.Errorf("start worker attempt %s/%s/%d: %w", attempt.RunID, attempt.StageID, attempt.Attempt, err)
	}
	return nil
}

func (s *Store) BeginWorkerAttempt(groupID string, attempt WorkerAttempt, countInvocation bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin worker budget reservation: %w", err)
	}
	defer tx.Rollback()
	var maxActive, active, reserved int64
	var maxInvocations, invocations int
	var stopReason string
	if err := tx.QueryRow(`SELECT max_active_ms, active_ms, reserved_active_ms, max_invocations, invocations, stop_reason FROM budget_groups WHERE id = ?`, groupID).Scan(&maxActive, &active, &reserved, &maxInvocations, &invocations, &stopReason); err != nil {
		return fmt.Errorf("read worker budget reservation: %w", err)
	}
	if stopReason != "" {
		return fmt.Errorf("run budget stopped: %s", stopReason)
	}
	if countInvocation && maxInvocations > 0 && invocations >= maxInvocations {
		if _, err := tx.Exec(`UPDATE budget_groups SET stop_reason = 'agent invocation budget exhausted' WHERE id = ?`, groupID); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		return fmt.Errorf("agent invocation budget exhausted")
	}
	if maxActive > 0 && active+reserved+attempt.ReservedActiveMS > maxActive {
		if _, err := tx.Exec(`UPDATE budget_groups SET stop_reason = 'active-time budget exhausted' WHERE id = ?`, groupID); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		return fmt.Errorf("active-time budget exhausted")
	}
	if _, err := tx.Exec(`UPDATE budget_groups SET invocations = invocations + ?, reserved_active_ms = reserved_active_ms + ? WHERE id = ?`, boolToInt(countInvocation), attempt.ReservedActiveMS, groupID); err != nil {
		return fmt.Errorf("reserve worker budget: %w", err)
	}
	if err := insertWorkerAttempt(tx, attempt); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit worker budget reservation: %w", err)
	}
	return nil
}

func (s *Store) UpdateWorkerAttemptHeartbeat(id string, at time.Time) error {
	result, err := s.db.Exec(`UPDATE worker_attempts SET heartbeat_at = ? WHERE id = ? AND finished_at IS NULL`, formatTime(at), id)
	if err != nil {
		return fmt.Errorf("update worker attempt heartbeat: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return fmt.Errorf("worker attempt %s is no longer running", id)
	}
	return nil
}

func (s *Store) ListWorkerAttempts(runID string) ([]WorkerAttempt, error) {
	rows, err := s.db.Query(`SELECT id, run_id, stage_id, attempt, worker, agent, model, engine_id, started_at, heartbeat_at, finished_at, status, active_ms, reserved_active_ms, input_tokens, output_tokens, estimated_cost_micros, log_path FROM worker_attempts WHERE run_id = ? ORDER BY started_at, id`, runID)
	if err != nil {
		return nil, fmt.Errorf("list worker attempts for run %s: %w", runID, err)
	}
	defer rows.Close()
	attempts := make([]WorkerAttempt, 0)
	for rows.Next() {
		var a WorkerAttempt
		var started string
		var heartbeat string
		var finished sql.NullString
		if err := rows.Scan(&a.ID, &a.RunID, &a.StageID, &a.Attempt, &a.Worker, &a.Agent, &a.Model, &a.EngineID, &started, &heartbeat, &finished, &a.Status, &a.ActiveMS, &a.ReservedActiveMS, &a.InputTokens, &a.OutputTokens, &a.EstimatedCostMicros, &a.LogPath); err != nil {
			return nil, fmt.Errorf("scan worker attempt: %w", err)
		}
		a.StartedAt, err = parseTime(started)
		if err != nil {
			return nil, err
		}
		a.HeartbeatAt, err = parseTime(heartbeat)
		if err != nil {
			return nil, err
		}
		if finished.Valid {
			value, err := parseTime(finished.String)
			if err != nil {
				return nil, err
			}
			a.FinishedAt = &value
		}
		attempts = append(attempts, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate worker attempts: %w", err)
	}
	return attempts, nil
}

var ErrWorkerAttemptHeartbeatFresh = errors.New("worker attempt heartbeat is fresh")

func (s *Store) FinishWorkerAttempt(groupID string, attempt WorkerAttempt) error {
	return s.finishWorkerAttempt(groupID, attempt, nil)
}

func (s *Store) FinishStaleWorkerAttempt(groupID string, attempt WorkerAttempt, staleBefore time.Time) error {
	return s.finishWorkerAttempt(groupID, attempt, &staleBefore)
}

func (s *Store) finishWorkerAttempt(groupID string, attempt WorkerAttempt, staleBefore *time.Time) error {
	if attempt.FinishedAt == nil {
		return fmt.Errorf("worker attempt finish time is required")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin finish worker attempt: %w", err)
	}
	defer tx.Rollback()
	query := `UPDATE worker_attempts SET finished_at = ?, status = ?, active_ms = ?, input_tokens = ?, output_tokens = ?, estimated_cost_micros = ? WHERE id = ? AND finished_at IS NULL`
	args := []any{formatTime(*attempt.FinishedAt), attempt.Status, attempt.ActiveMS, attempt.InputTokens, attempt.OutputTokens, attempt.EstimatedCostMicros, attempt.ID}
	if staleBefore != nil {
		query += ` AND heartbeat_at < ?`
		args = append(args, formatTime(*staleBefore))
	}
	result, err := tx.Exec(query, args...)
	if err != nil {
		return fmt.Errorf("finish worker attempt: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		if staleBefore != nil {
			return ErrWorkerAttemptHeartbeatFresh
		}
		return fmt.Errorf("worker attempt %s/%s/%d was not running", attempt.RunID, attempt.StageID, attempt.Attempt)
	}
	if !attempt.CostTracked {
		if _, err := tx.Exec(`UPDATE budget_groups SET active_ms = active_ms + ?, reserved_active_ms = CASE WHEN reserved_active_ms >= ? THEN reserved_active_ms - ? ELSE 0 END, stop_reason = CASE WHEN max_active_ms > 0 AND active_ms + ? >= max_active_ms THEN 'active-time budget exhausted' ELSE stop_reason END WHERE id = ?`, attempt.ActiveMS, attempt.ReservedActiveMS, attempt.ReservedActiveMS, attempt.ActiveMS, groupID); err != nil {
			return fmt.Errorf("record worker active time: %w", err)
		}
	} else if attempt.EstimatedCostMicros == nil {
		if _, err := tx.Exec(`UPDATE budget_groups SET active_ms = active_ms + ?, reserved_active_ms = CASE WHEN reserved_active_ms >= ? THEN reserved_active_ms - ? ELSE 0 END, cost_known = 0, stop_reason = CASE WHEN max_cost_micros > 0 THEN 'worker returned unknown estimated cost' WHEN max_active_ms > 0 AND active_ms + ? >= max_active_ms THEN 'active-time budget exhausted' ELSE stop_reason END WHERE id = ?`, attempt.ActiveMS, attempt.ReservedActiveMS, attempt.ReservedActiveMS, attempt.ActiveMS, groupID); err != nil {
			return fmt.Errorf("record unknown attempt cost: %w", err)
		}
	} else if _, err := tx.Exec(`UPDATE budget_groups SET active_ms = active_ms + ?, reserved_active_ms = CASE WHEN reserved_active_ms >= ? THEN reserved_active_ms - ? ELSE 0 END, cost_micros = cost_micros + ?, stop_reason = CASE WHEN max_cost_micros > 0 AND cost_micros + ? > max_cost_micros THEN 'estimated cost budget exhausted' WHEN max_active_ms > 0 AND active_ms + ? >= max_active_ms THEN 'active-time budget exhausted' ELSE stop_reason END WHERE id = ?`, attempt.ActiveMS, attempt.ReservedActiveMS, attempt.ReservedActiveMS, *attempt.EstimatedCostMicros, *attempt.EstimatedCostMicros, attempt.ActiveMS, groupID); err != nil {
		return fmt.Errorf("record attempt usage: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit worker attempt usage: %w", err)
	}
	return nil
}

const staleWorkerAttemptAfter = 30 * time.Second

func (s *Store) RecoverStaleWorkerAttempts(groupID string, now time.Time) error {
	staleBeforeTime := now.Add(-staleWorkerAttemptAfter)
	staleBefore := formatTime(staleBeforeTime)
	rows, err := s.db.Query(`SELECT a.id, a.run_id, a.stage_id, a.attempt, a.worker, a.agent, a.model, a.engine_id, a.started_at, a.reserved_active_ms, a.log_path FROM worker_attempts a JOIN runs r ON r.id = a.run_id WHERE r.budget_group_id = ? AND a.finished_at IS NULL AND a.heartbeat_at < ?`, groupID, staleBefore)
	if err != nil {
		return fmt.Errorf("list interrupted worker attempts: %w", err)
	}
	var attempts []WorkerAttempt
	for rows.Next() {
		var a WorkerAttempt
		var started string
		if err := rows.Scan(&a.ID, &a.RunID, &a.StageID, &a.Attempt, &a.Worker, &a.Agent, &a.Model, &a.EngineID, &started, &a.ReservedActiveMS, &a.LogPath); err != nil {
			rows.Close()
			return fmt.Errorf("scan interrupted worker attempt: %w", err)
		}
		a.StartedAt, err = parseTime(started)
		if err != nil {
			rows.Close()
			return err
		}
		finished := now
		a.FinishedAt = &finished
		a.Status = "interrupted"
		a.CostTracked = !map[string]bool{"manual": true, "shell": true, "exec": true, "intake": true}[a.Worker]
		a.ActiveMS = now.Sub(a.StartedAt).Milliseconds()
		if a.ActiveMS < 0 {
			a.ActiveMS = 0
		}
		attempts = append(attempts, a)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, attempt := range attempts {
		if err := s.FinishStaleWorkerAttempt(groupID, attempt, staleBeforeTime); errors.Is(err, ErrWorkerAttemptHeartbeatFresh) {
			continue
		} else if err != nil {
			return err
		}
		if _, err := s.db.Exec(`UPDATE stage_runs SET status = CASE WHEN attempt <= retries THEN ? ELSE ? END, summary = ? WHERE run_id = ? AND stage_id = ? AND attempt = ? AND status = ?`, string(StageStatusReady), string(StageStatusFailed), "worker process interrupted; elapsed time charged to run budget", attempt.RunID, attempt.StageID, attempt.Attempt, string(StageStatusRunning)); err != nil {
			return fmt.Errorf("recover stage after interrupted worker %s/%s: %w", attempt.RunID, attempt.StageID, err)
		}
	}
	return nil
}

func (s *Store) CloseApprovalWait(stage StageRun, now time.Time) error {
	if stage.ApprovalStartedAt == nil {
		return nil
	}
	delta := now.Sub(*stage.ApprovalStartedAt).Milliseconds()
	if delta < 0 {
		delta = 0
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin close approval wait: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE stage_runs SET approval_started_at = NULL, approval_wait_ms = approval_wait_ms + ? WHERE id = ?`, delta, stage.ID); err != nil {
		return fmt.Errorf("close approval wait for stage %s: %w", stage.ID, err)
	}
	if _, err := tx.Exec(`UPDATE budget_groups SET approval_wait_ms = approval_wait_ms + ? WHERE id = (SELECT r.budget_group_id FROM runs r JOIN stage_runs s ON s.run_id = r.id WHERE s.id = ?)`, delta, stage.ID); err != nil {
		return fmt.Errorf("record approval wait: %w", err)
	}
	return tx.Commit()
}

func scanRun(row interface {
	Scan(dest ...any) error
}) (Run, error) {
	var run Run
	var status string
	var createdAt string
	var updatedAt string
	var remote int
	if err := row.Scan(
		&run.ID,
		&run.TemplateID,
		&status,
		&run.CWD,
		&run.RepoPath,
		&run.WorktreePath,
		&run.ReservedBranch,
		&run.RunDir,
		&run.Agent,
		&run.Model,
		&run.IssueRef,
		&run.ParentRunID,
		&remote,
		&run.DeliveryMode,
		&run.BaseSHA,
		&run.CandidateSHA,
		&run.CheckedSHA,
		&run.ApprovedSHA,
		&run.DeliveredSHA,
		&run.BudgetGroupID,
		&createdAt,
		&updatedAt,
	); err != nil {
		return Run{}, err
	}

	var err error
	run.CreatedAt, err = parseTime(createdAt)
	if err != nil {
		return Run{}, err
	}
	run.UpdatedAt, err = parseTime(updatedAt)
	if err != nil {
		return Run{}, err
	}
	run.Status = RunStatus(status)
	run.Remote = remote != 0

	return run, nil
}

func scanStageRuns(rows *sql.Rows) ([]StageRun, error) {
	var stages []StageRun
	for rows.Next() {
		stage, err := scanStageRun(rows)
		if err != nil {
			return nil, err
		}
		stages = append(stages, stage)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return stages, nil
}

func scanStageRun(row interface {
	Scan(dest ...any) error
}) (StageRun, error) {
	var stage StageRun
	var status string
	var approvalStarted sql.NullString
	if err := row.Scan(
		&stage.ID,
		&stage.RunID,
		&stage.StageID,
		&stage.Worker,
		&status,
		&stage.Attempt,
		&stage.Retries,
		&stage.TimeoutMS,
		&stage.Summary,
		&stage.LogPath,
		&approvalStarted,
		&stage.ApprovalWaitMS,
	); err != nil {
		return StageRun{}, err
	}
	stage.Status = StageStatus(status)
	if approvalStarted.Valid {
		started, err := parseTime(approvalStarted.String)
		if err != nil {
			return StageRun{}, err
		}
		stage.ApprovalStartedAt = &started
	}
	return stage, nil
}

func nullableTimeString(value *time.Time) any {
	if value == nil {
		return nil
	}
	return formatTime(*value)
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTime(value string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse time %q: %w", value, err)
	}
	return t, nil
}

const schemaSQL = `
CREATE TABLE IF NOT EXISTS runs (
  id TEXT PRIMARY KEY,
  template_id TEXT NOT NULL,
  status TEXT NOT NULL,
  cwd TEXT NOT NULL,
  repo_path TEXT NOT NULL DEFAULT '',
  worktree_path TEXT NOT NULL DEFAULT '',
  reserved_branch TEXT NOT NULL DEFAULT '',
  run_dir TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
  ,base_sha TEXT NOT NULL DEFAULT ''
  ,candidate_sha TEXT NOT NULL DEFAULT ''
  ,checked_sha TEXT NOT NULL DEFAULT ''
  ,approved_sha TEXT NOT NULL DEFAULT ''
  ,delivered_sha TEXT NOT NULL DEFAULT ''
  ,budget_group_id TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS stage_runs (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES runs(id),
  stage_id TEXT NOT NULL,
  worker TEXT NOT NULL,
  status TEXT NOT NULL,
  attempt INTEGER NOT NULL DEFAULT 0,
  retries INTEGER NOT NULL DEFAULT 0,
  timeout_ms INTEGER,
  summary TEXT,
  log_path TEXT,
  approval_started_at TEXT,
  approval_wait_ms INTEGER NOT NULL DEFAULT 0,
  UNIQUE(run_id, stage_id)
);
CREATE TABLE IF NOT EXISTS budget_groups (
  id TEXT PRIMARY KEY,
  max_active_ms INTEGER NOT NULL DEFAULT 0,
  active_ms INTEGER NOT NULL DEFAULT 0,
  reserved_active_ms INTEGER NOT NULL DEFAULT 0,
  max_invocations INTEGER NOT NULL DEFAULT 0,
  invocations INTEGER NOT NULL DEFAULT 0,
  max_repairs INTEGER NOT NULL DEFAULT 0,
  repairs INTEGER NOT NULL DEFAULT 0,
  max_cost_micros INTEGER NOT NULL DEFAULT 0,
  cost_micros INTEGER NOT NULL DEFAULT 0,
  cost_known INTEGER NOT NULL DEFAULT 1,
  approval_wait_ms INTEGER NOT NULL DEFAULT 0,
  stop_reason TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS worker_attempts (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  stage_id TEXT NOT NULL,
  attempt INTEGER NOT NULL,
  worker TEXT NOT NULL,
  agent TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  engine_id TEXT NOT NULL,
  started_at TEXT NOT NULL,
  heartbeat_at TEXT NOT NULL,
  finished_at TEXT,
  status TEXT NOT NULL,
  active_ms INTEGER NOT NULL DEFAULT 0,
  reserved_active_ms INTEGER NOT NULL DEFAULT 0,
  input_tokens INTEGER,
  output_tokens INTEGER,
  estimated_cost_micros INTEGER,
  log_path TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS verification_results (
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  check_name TEXT NOT NULL,
  phase TEXT NOT NULL,
  sha TEXT NOT NULL,
  command_json TEXT NOT NULL,
  outcome TEXT NOT NULL,
  classification TEXT NOT NULL DEFAULT '',
  duration_ms INTEGER NOT NULL DEFAULT 0,
  exit_code INTEGER,
  log_path TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(run_id, check_name, phase)
);
CREATE TABLE IF NOT EXISTS review_results (
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  cycle INTEGER NOT NULL,
  base_sha TEXT NOT NULL DEFAULT '',
  candidate_sha TEXT NOT NULL DEFAULT '',
  version INTEGER NOT NULL,
  verdict TEXT NOT NULL,
  summary TEXT NOT NULL,
  findings_json TEXT NOT NULL,
  human_request TEXT NOT NULL DEFAULT '',
  fingerprint TEXT NOT NULL DEFAULT '',
  raw TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY(run_id, cycle)
);
CREATE TABLE IF NOT EXISTS verification_diffs (
  run_id TEXT PRIMARY KEY REFERENCES runs(id) ON DELETE CASCADE,
  base_sha TEXT NOT NULL,
  candidate_sha TEXT NOT NULL,
  available INTEGER NOT NULL DEFAULT 0,
  detail TEXT NOT NULL DEFAULT '',
  changed_paths_json TEXT NOT NULL,
  test_paths_json TEXT NOT NULL,
  protected_paths_json TEXT NOT NULL,
  changed_files INTEGER NOT NULL DEFAULT 0,
  changed_lines INTEGER NOT NULL DEFAULT 0,
  max_changed_files INTEGER NOT NULL DEFAULT 0,
  max_diff_lines INTEGER NOT NULL DEFAULT 0,
  protected_violation INTEGER NOT NULL DEFAULT 0,
  limits_exceeded INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS branch_reservations (
  branch TEXT PRIMARY KEY,
  run_id TEXT NOT NULL UNIQUE REFERENCES runs(id) ON DELETE CASCADE,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS run_worktrees (
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  path TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY (run_id, path)
);`
