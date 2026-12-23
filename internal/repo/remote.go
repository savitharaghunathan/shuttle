package repo

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// OriginRemoteURL returns the URL configured for the origin remote.
// Git's config command handles both regular repositories and linked worktrees.
func OriginRemoteURL(repoPath string) (string, error) {
	cmd := exec.CommandContext(context.Background(), "git", "-C", repoPath, "config", "--get", "remote.origin.url")
	out, err := cmd.CombinedOutput()
	if err != nil {
		message := strings.TrimSpace(string(out))
		if message == "" {
			return "", fmt.Errorf("read git origin in %s: %w", repoPath, err)
		}
		return "", fmt.Errorf("read git origin in %s: %w: %s", repoPath, err, message)
	}
	url := strings.TrimSpace(string(out))
	if url == "" {
		return "", fmt.Errorf("empty origin remote in %s", repoPath)
	}
	return url, nil
}
