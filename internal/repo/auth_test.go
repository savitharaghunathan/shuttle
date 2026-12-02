package repo

import (
	"context"
	"slices"
	"testing"

	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
)

func TestResolveTokenFirstAvailable(t *testing.T) {
	sources := []TokenSource{
		{Name: "A", Get: func(context.Context) string { return "" }},
		{Name: "B", Get: func(context.Context) string { return "tok-b" }},
		{Name: "C", Get: func(context.Context) string {
			t.Fatal("C must not be consulted after B succeeds")
			return ""
		}},
	}
	token, tried := ResolveToken(context.Background(), sources)
	if token != "tok-b" || !slices.Equal(tried, []string{"A", "B"}) {
		t.Fatalf("token=%q tried=%v", token, tried)
	}
}

func TestResolveTokenFallsBackToAnonymous(t *testing.T) {
	sources := []TokenSource{{Name: "A", Get: func(context.Context) string { return "" }}}
	token, tried := ResolveToken(context.Background(), sources)
	if token != "" || !slices.Equal(tried, []string{"A", "anonymous"}) {
		t.Fatalf("token=%q tried=%v", token, tried)
	}
}

func TestResolveTokenNoSources(t *testing.T) {
	token, tried := ResolveToken(context.Background(), nil)
	if token != "" || !slices.Equal(tried, []string{"anonymous"}) {
		t.Fatalf("token=%q tried=%v", token, tried)
	}
}

func TestDefaultTokenSourcesOrderAndNames(t *testing.T) {
	t.Setenv("GH_TOKEN", "from-gh-token")
	t.Setenv("GITHUB_TOKEN", "from-github-token")
	sources := DefaultTokenSources()
	names := []string{sources[0].Name, sources[1].Name, sources[2].Name}
	if !slices.Equal(names, []string{"GH_TOKEN", "GITHUB_TOKEN", "gh auth token"}) {
		t.Fatalf("names = %v", names)
	}
	if got := sources[0].Get(context.Background()); got != "from-gh-token" {
		t.Fatalf("GH_TOKEN source = %q", got)
	}
	t.Setenv("GH_TOKEN", "")
	if got := sources[1].Get(context.Background()); got != "from-github-token" {
		t.Fatalf("GITHUB_TOKEN source = %q", got)
	}
}

func TestCloneAuthOnlyForGitHubHTTPS(t *testing.T) {
	ba, ok := cloneAuth("https://github.com/org/demo.git", "tok").(*githttp.BasicAuth)
	if !ok {
		t.Fatal("github https with token must use basic auth")
	}
	if ba.Username != "x-access-token" || ba.Password != "tok" {
		t.Fatalf("BasicAuth = %+v, want Username=x-access-token Password=tok", ba)
	}
	for _, tc := range []struct{ name, url, token string }{
		{"empty token", "https://github.com/org/demo.git", ""},
		{"ssh url", "git@github.com:org/demo.git", "tok"},
		{"other host", "https://example.com/org/demo.git", "tok"},
		{"plain http", "http://github.com/org/demo.git", "tok"},
		{"bad url", "://nope", "tok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cloneAuth(tc.url, tc.token); got != nil {
				t.Fatalf("cloneAuth(%q) = %v, want nil", tc.url, got)
			}
		})
	}
}
