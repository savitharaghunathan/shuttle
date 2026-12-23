package pipeline

import (
	"fmt"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
)

var (
	isGitRepo = func(cwd string) bool {
		_, err := gogit.PlainOpen(cwd)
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
	r, err := gogit.PlainOpen(cwd)
	if err != nil {
		return "", false, fmt.Errorf("open git repo: %w", err)
	}

	remote, err := r.Remote("origin")
	if err != nil {
		remotes, remotesErr := r.Remotes()
		if remotesErr != nil {
			return "", false, fmt.Errorf("list remotes: %w", remotesErr)
		}
		if len(remotes) == 0 {
			return "", false, fmt.Errorf("no git remotes configured")
		}
		remote = remotes[0]
	}

	refs, err := remote.List(&gogit.ListOptions{})
	if err != nil {
		return "", false, fmt.Errorf("list remote refs for %s: %w", remote.Config().Name, err)
	}

	target := plumbing.NewBranchReferenceName(branch)
	for _, ref := range refs {
		if ref.Name() == target {
			return ref.Hash().String(), true, nil
		}
	}
	return "", false, nil
}

func checkoutVerifiedCandidate(cwd, branch, candidate string) error {
	r, err := gogit.PlainOpen(cwd)
	if err != nil {
		return fmt.Errorf("open candidate checkout: %w", err)
	}
	w, err := r.Worktree()
	if err != nil {
		return fmt.Errorf("open candidate worktree: %w", err)
	}
	status, err := w.Status()
	if err != nil {
		return fmt.Errorf("inspect candidate worktree: %w", err)
	}
	for path, fileStatus := range status {
		clean := fileStatus.Staging == gogit.Unmodified && fileStatus.Worktree == gogit.Unmodified
		if clean {
			continue
		}
		rel := filepath.ToSlash(path)
		if strings.HasPrefix(rel, ".shuttle/") && fileStatus.Staging == gogit.Untracked && fileStatus.Worktree == gogit.Untracked {
			continue
		}
		return fmt.Errorf("candidate worktree is dirty at %s; commit or discard changes before verification", path)
	}
	if err := w.Checkout(&gogit.CheckoutOptions{Hash: plumbing.NewHash(candidate)}); err != nil {
		return fmt.Errorf("checkout candidate %s: %w", candidate, err)
	}
	head, err := r.Head()
	if err != nil {
		return fmt.Errorf("read candidate HEAD: %w", err)
	}
	if head.Hash().String() != candidate {
		return fmt.Errorf("candidate checkout is %s, expected %s for branch %s", head.Hash(), candidate, branch)
	}
	return nil
}

func currentHeadCommit(cwd string) (string, error) {
	r, err := gogit.PlainOpen(cwd)
	if err != nil {
		return "", err
	}
	head, err := r.Head()
	if err != nil {
		return "", err
	}
	return head.Hash().String(), nil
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
