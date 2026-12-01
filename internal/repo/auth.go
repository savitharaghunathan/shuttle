package repo

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
)

// TokenSource is one place a GitHub token can come from. Get returns "" when
// the source has no token.
type TokenSource struct {
	Name string
	Get  func(ctx context.Context) string
}

// DefaultTokenSources returns the credential order for auto-import clones:
// GH_TOKEN, GITHUB_TOKEN, then `gh auth token`.
func DefaultTokenSources() []TokenSource {
	return []TokenSource{
		{Name: "GH_TOKEN", Get: func(context.Context) string { return strings.TrimSpace(os.Getenv("GH_TOKEN")) }},
		{Name: "GITHUB_TOKEN", Get: func(context.Context) string { return strings.TrimSpace(os.Getenv("GITHUB_TOKEN")) }},
		{Name: "gh auth token", Get: ghAuthToken},
	}
}

func ghAuthToken(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "auth", "token", "--hostname", "github.com").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// ResolveToken returns the first available token and the names of the sources
// consulted, plus "anonymous" when none produced a token. Names only; token
// values never appear in tried.
func ResolveToken(ctx context.Context, sources []TokenSource) (token string, tried []string) {
	for _, s := range sources {
		tried = append(tried, s.Name)
		if t := s.Get(ctx); t != "" {
			return t, tried
		}
	}
	return "", append(tried, "anonymous")
}

// cloneAuth returns go-git auth for an HTTPS github.com clone URL, or nil.
// The token is held in memory only; go-git does not write it to .git/config.
func cloneAuth(rawURL, token string) transport.AuthMethod {
	if token == "" {
		return nil
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host != "github.com" {
		return nil
	}
	return &githttp.BasicAuth{Username: "x-access-token", Password: token}
}
