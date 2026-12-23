package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/savitharaghunathan/shuttle/internal/config"
)

type ShellWorker struct {
	preset config.WorkerPreset
}

// MaxWorkerSummaryBytes caps the in-memory result summary while full output remains in logs.
const MaxWorkerSummaryBytes = 128 * 1024

const workerSummaryTruncationMarker = "\n[worker output truncated; full output is in the stage log]\n"

func NewShellWorker(preset config.WorkerPreset) *ShellWorker {
	return &ShellWorker{preset: preset}
}

func (w *ShellWorker) Name() string {
	return "shell"
}

func (w *ShellWorker) Execute(ctx context.Context, req Request) (Result, error) {
	return runArgv(ctx, req, fallbackCommand(req.Command, w.preset))
}

func fallbackCommand(command []string, preset config.WorkerPreset) []string {
	if len(command) > 0 {
		return command
	}
	if preset.Bin == "" {
		return nil
	}

	argv := make([]string, 0, 1+len(preset.Args))
	argv = append(argv, preset.Bin)
	argv = append(argv, preset.Args...)
	return argv
}

func runArgv(ctx context.Context, req Request, argv []string) (Result, error) {
	if len(argv) == 0 {
		return Result{Status: StatusFailed}, fmt.Errorf("worker command is empty")
	}

	if req.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}
	var gitCtx *sandboxGitContext
	if req.Sandbox {
		var err error
		var sandboxEnv map[string]string
		argv, sandboxEnv, gitCtx, err = sandboxArgv(argv, req.WorkDir, req.RepoPath, req.RunDir, req.StageID, req.ReadOnly, req.Network)
		if err != nil {
			return Result{Status: StatusFailed}, err
		}
		env := make(map[string]string, len(req.Env)+len(sandboxEnv))
		for key, value := range req.Env {
			env[key] = value
		}
		for key, value := range sandboxEnv {
			env[key] = value
		}
		req.Env = env
	}

	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	configureProcessTree(cmd)
	cmd.Dir = req.WorkDir
	if req.Sandbox {
		cmd.Env = sandboxProcessEnv(req.Env)
	} else {
		cmd.Env = mergeProcessEnv(req.Env)
	}

	buf := &boundedSummary{limit: MaxWorkerSummaryBytes}
	writers := []io.Writer{buf}
	if req.LogPath != "" {
		if f, err := os.Create(req.LogPath); err == nil {
			defer f.Close()
			writers = append(writers, f)
		}
	}
	if req.Output != nil {
		writers = append(writers, req.Output)
	}
	out := io.MultiWriter(writers...)
	cmd.Stdout = out
	cmd.Stderr = out

	err := cmd.Run()
	if gitCtx != nil {
		if restoreErr := restoreSandboxGit(gitCtx); restoreErr != nil {
			return Result{Status: StatusFailed, Summary: buf.String()}, restoreErr
		}
		if err == nil {
			if importErr := importSandboxGit(req.WorkDir, req.RunDir, req.Branch); importErr != nil {
				return Result{Status: StatusFailed, Summary: buf.String()}, importErr
			}
		}
	}
	result := Result{
		Status:  StatusSucceeded,
		Summary: buf.String(),
	}
	if err == nil {
		code := 0
		result.ExitCode = &code
		return result, nil
	}

	result.Status = StatusFailed
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code := exitErr.ExitCode()
		result.ExitCode = &code
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return result, ctxErr
	}
	if _, ok := err.(*exec.ExitError); ok {
		return result, nil
	}
	return result, err
}

type boundedSummary struct {
	buffer  bytes.Buffer
	limit   int
	dropped bool
}

func (s *boundedSummary) Write(data []byte) (int, error) {
	room := s.limit - len(workerSummaryTruncationMarker) - s.buffer.Len()
	if room > len(data) {
		room = len(data)
	}
	if room > 0 {
		_, _ = s.buffer.Write(data[:room])
	}
	if room < len(data) {
		s.dropped = true
	}
	return len(data), nil
}

func (s *boundedSummary) String() string {
	if s.dropped {
		return s.buffer.String() + workerSummaryTruncationMarker
	}
	return s.buffer.String()
}
