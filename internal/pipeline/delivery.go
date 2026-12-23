package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/savitharaghunathan/shuttle/internal/store"
)

type deliveryMetadata struct {
	Mode         string `json:"mode"`
	Branch       string `json:"branch"`
	BaseSHA      string `json:"base_sha"`
	CandidateSHA string `json:"candidate_sha"`
	Patch        string `json:"patch,omitempty"`
}

func verifyRunCandidate(run store.Run, branch string) error {
	if run.DeliveryMode == "branch" || run.DeliveryMode == "patch" {
		return verifyLocalCandidate(run.CWD, branch, run.CandidateSHA)
	}
	return ensureCandidateCheckout(run.CWD, branch, run.CandidateSHA)
}

func verifyLocalCandidate(cwd, branch, expected string) error {
	if expected == "" {
		return fmt.Errorf("candidate SHA is empty")
	}
	head, err := currentHeadCommit(cwd)
	if err != nil {
		return err
	}
	if head != expected {
		return fmt.Errorf("local candidate moved from %s to %s", expected, head)
	}
	ref, err := runGitWorktreeCommand(context.Background(), cwd, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return fmt.Errorf("read candidate branch: %w", err)
	}
	if strings.TrimSpace(string(ref)) != branch {
		return fmt.Errorf("candidate is on branch %s, expected %s", strings.TrimSpace(string(ref)), branch)
	}
	status, err := runGitWorktreeCommand(context.Background(), cwd, "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil {
		return fmt.Errorf("inspect candidate worktree: %w", err)
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(status), "\n"), "\n") {
		if line == "" || (strings.HasPrefix(line, "??") && strings.HasPrefix(strings.TrimSpace(line[3:]), ".shuttle/")) {
			continue
		}
		return fmt.Errorf("candidate worktree is dirty at %s", strings.TrimSpace(line[3:]))
	}
	return nil
}

func captureLocalCandidate(run store.Run, branch string) (string, error) {
	head, err := currentHeadCommit(run.CWD)
	if err != nil {
		return "", err
	}
	if err := verifyLocalCandidate(run.CWD, branch, head); err != nil {
		return "", err
	}
	return head, nil
}

func deliverLocal(ctx context.Context, run store.Run, branch string) (string, error) {
	if err := verifyRunCandidate(run, branch); err != nil {
		return "", fmt.Errorf("verify local delivery candidate: %w", err)
	}
	meta := deliveryMetadata{Mode: run.DeliveryMode, Branch: branch, BaseSHA: run.BaseSHA, CandidateSHA: run.CandidateSHA}
	if run.DeliveryMode == "patch" {
		if run.BaseSHA == "" {
			return "", fmt.Errorf("cannot export patch without a base SHA")
		}
		cmd := exec.CommandContext(ctx, "git", "-C", run.CWD, "diff", "--binary", "--no-ext-diff", run.BaseSHA, run.CandidateSHA)
		patch, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("export candidate patch: %w", err)
		}
		patchPath := filepath.Join(run.RunDir, "artifacts", "delivery.patch")
		if err := os.WriteFile(patchPath, patch, 0o644); err != nil {
			return "", fmt.Errorf("write delivery patch: %w", err)
		}
		meta.Patch = "delivery.patch"
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode delivery metadata: %w", err)
	}
	if err := os.WriteFile(filepath.Join(run.RunDir, "artifacts", "delivery.json"), append(data, '\n'), 0o644); err != nil {
		return "", fmt.Errorf("write delivery metadata: %w", err)
	}
	return "verified-head: " + run.CandidateSHA + "\nlocal-delivery: " + run.DeliveryMode + "\nbranch: " + branch, nil
}
