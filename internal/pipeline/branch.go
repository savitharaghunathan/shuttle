package pipeline

import (
	"context"
	"fmt"
	"strings"
)

var (
	isGitRepo = func(cwd string) bool {
		_, err := runGitWorktreeCommand(context.Background(), cwd, "rev-parse", "--git-dir")
		return err == nil
	}
	verifyRemoteBranch      = VerifyRemoteBranch
	getRemoteBranchCommit   = remoteBranchCommit
	ensureCandidateCheckout = verifyCandidateCheckout
	getHeadCommit           = currentHeadCommit
)

// VerifyRemoteBranch checks whether refs/heads/<branch> exists on the remote.
// It prefers origin and falls back to the first configured remote.
// Any returned error means verification was inconclusive (auth/network/etc).
func VerifyRemoteBranch(cwd, branch string) (bool, error) {
	_, found, err := remoteBranchCommit(cwd, branch)
	return found, err
}

func remoteBranchCommit(cwd, branch string) (string, bool, error) {
	remoteOutput, err := runGitWorktreeCommand(context.Background(), cwd, "remote")
	if err != nil {
		return "", false, fmt.Errorf("list git remotes: %w", err)
	}
	remotes := strings.Fields(string(remoteOutput))
	if len(remotes) == 0 {
		return "", false, fmt.Errorf("no git remotes configured")
	}
	remote := remotes[0]
	for _, candidate := range remotes {
		if candidate == "origin" {
			remote = candidate
			break
		}
	}
	refs, err := runGitWorktreeCommand(context.Background(), cwd, "ls-remote", remote, "refs/heads/"+branch)
	if err != nil {
		return "", false, fmt.Errorf("list remote refs for %s: %w", remote, err)
	}
	fields := strings.Fields(string(refs))
	if len(fields) == 0 {
		return "", false, nil
	}
	if len(fields) < 2 || fields[1] != "refs/heads/"+branch {
		return "", false, fmt.Errorf("unexpected remote ref output for %s: %q", branch, string(refs))
	}
	return fields[0], true, nil
}

func checkoutVerifiedCandidate(cwd, branch, candidate string) error {
	status, err := runGitWorktreeCommand(context.Background(), cwd, "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil {
		return fmt.Errorf("inspect candidate worktree: %w", err)
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(status), "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, "  ") {
			continue
		}
		path := strings.TrimSpace(line[3:])
		if strings.HasPrefix(line, "??") && strings.HasPrefix(path, ".shuttle/") {
			continue
		}
		return fmt.Errorf("candidate worktree is dirty at %s; commit or discard changes before verification", path)
	}
	if _, err := runGitWorktreeCommand(context.Background(), cwd, "checkout", "--detach", candidate); err != nil {
		return fmt.Errorf("checkout candidate %s: %w", candidate, err)
	}
	head, err := currentHeadCommit(cwd)
	if err != nil {
		return fmt.Errorf("read candidate HEAD: %w", err)
	}
	if head != candidate {
		return fmt.Errorf("candidate checkout is %s, expected %s for branch %s", head, candidate, branch)
	}
	return nil
}

func currentHeadCommit(cwd string) (string, error) {
	head, err := runGitWorktreeCommand(context.Background(), cwd, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", fmt.Errorf("read git HEAD: %w", err)
	}
	return strings.TrimSpace(string(head)), nil
}

func verifyCandidateCheckout(cwd, branch, expected string) error {
	remoteSHA, found, err := remoteBranchCommit(cwd, branch)
	if err != nil {
		return fmt.Errorf("verify remote candidate %s: %w", branch, err)
	}
	if !found {
		return fmt.Errorf("candidate branch %s is missing from the remote", branch)
	}
	if remoteSHA != expected {
		return fmt.Errorf("candidate branch %s moved from %s to %s", branch, expected, remoteSHA)
	}
	if err := checkoutVerifiedCandidate(cwd, branch, expected); err != nil {
		return err
	}
	return nil
}
