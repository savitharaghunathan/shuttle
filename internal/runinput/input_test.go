package runinput

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/savitharaghunathan/shuttle/internal/registry"
)

const issueURL = "https://github.com/acme/widget/issues/42"

func lookupAt(path string) func(string, string) (string, error) {
	return func(owner, name string) (string, error) { return path, nil }
}

func fetchReturning(body string) func(context.Context, string, string, int) (string, error) {
	return func(context.Context, string, string, int) (string, error) { return body, nil }
}

func TestResolveInputSpecOnlyUsesFallbackCWD(t *testing.T) {
	in, err := ResolveInput(context.Background(), "", Options{FallbackCWD: "/served"})
	if err != nil {
		t.Fatal(err)
	}
	if in.CWD != "/served" || in.SpecContent != "" || in.IssueRef != "" {
		t.Fatalf("input = %+v, want CWD /served and no spec/issue", in)
	}
}

func TestResolveInputFetchesSpec(t *testing.T) {
	in, err := ResolveInput(context.Background(), issueURL, Options{
		FallbackCWD: "/other",
		LookupRepo:  lookupAt("/imported"),
		FetchSpec:   fetchReturning("# Title\n\nbody"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if in.CWD != "/imported" {
		t.Fatalf("CWD = %q, want /imported (FallbackCWD ignored on issue path)", in.CWD)
	}
	if in.SpecContent != "# Title\n\nbody" {
		t.Fatalf("SpecContent = %q", in.SpecContent)
	}
	if in.IssueRef != "acme/widget#42" {
		t.Fatalf("IssueRef = %q, want acme/widget#42", in.IssueRef)
	}
}

func TestResolveInputBadIssueURL(t *testing.T) {
	_, err := ResolveInput(context.Background(), "not-a-url", Options{LookupRepo: lookupAt("/x")})
	if err == nil || !strings.Contains(err.Error(), "unsupported issue url") {
		t.Fatalf("error = %v, want unsupported issue url", err)
	}
}

func TestResolveInputRequiresLookup(t *testing.T) {
	_, err := ResolveInput(context.Background(), issueURL, Options{})
	if err == nil {
		t.Fatal("issue url without LookupRepo succeeded, want error")
	}
}

func TestResolveInputRepoNotImported(t *testing.T) {
	_, err := ResolveInput(context.Background(), issueURL, Options{
		LookupRepo: func(string, string) (string, error) { return "", registry.ErrNotFound },
	})
	var notImported *RepoNotImportedError
	if !errors.As(err, &notImported) {
		t.Fatalf("error = %v, want *RepoNotImportedError", err)
	}
	if notImported.Owner != "acme" || notImported.Name != "widget" {
		t.Fatalf("repo = %s/%s, want acme/widget", notImported.Owner, notImported.Name)
	}
}

func TestResolveInputFetchFailure(t *testing.T) {
	cause := errors.New("gh: not logged in")
	_, err := ResolveInput(context.Background(), issueURL, Options{
		LookupRepo: lookupAt("/imported"),
		FetchSpec: func(context.Context, string, string, int) (string, error) {
			return "", cause
		},
	})
	var fetchErr *FetchError
	if !errors.As(err, &fetchErr) {
		t.Fatalf("error = %v, want *FetchError", err)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("error %v does not unwrap to cause", err)
	}
}

func notFoundLookup(string, string) (string, error) { return "", registry.ErrNotFound }

func TestResolveInputAutoImportResolvesMissingRepo(t *testing.T) {
	calls := 0
	in, err := ResolveInput(context.Background(), issueURL, Options{
		LookupRepo: notFoundLookup,
		FetchSpec:  fetchReturning("# T\n\nb"),
		AutoImport: func(_ context.Context, owner, name string) (string, error) {
			calls++
			if owner != "acme" || name != "widget" {
				t.Fatalf("hook got %s/%s, want acme/widget", owner, name)
			}
			return "/auto", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || in.CWD != "/auto" || in.IssueRef != "acme/widget#42" {
		t.Fatalf("calls=%d input=%+v", calls, in)
	}
}

func TestResolveInputAutoImportNotCalledWhenRegistered(t *testing.T) {
	_, err := ResolveInput(context.Background(), issueURL, Options{
		LookupRepo: lookupAt("/imported"),
		FetchSpec:  fetchReturning("body"),
		AutoImport: func(context.Context, string, string) (string, error) {
			t.Fatal("hook must not run for a registered repo")
			return "", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestResolveInputAutoImportNotCalledOnOtherLookupErrors(t *testing.T) {
	boom := errors.New("registry offline")
	_, err := ResolveInput(context.Background(), issueURL, Options{
		LookupRepo: func(string, string) (string, error) { return "", boom },
		AutoImport: func(context.Context, string, string) (string, error) {
			t.Fatal("hook must not run for non-not-found errors")
			return "", nil
		},
	})
	if !errors.Is(err, boom) {
		t.Fatalf("error = %v, want %v", err, boom)
	}
}

func TestResolveInputAutoImportSkippedFallsBackToNotImported(t *testing.T) {
	_, err := ResolveInput(context.Background(), issueURL, Options{
		LookupRepo: notFoundLookup,
		AutoImport: func(context.Context, string, string) (string, error) {
			return "", &AutoImportSkippedError{Hint: "owner not allowlisted"}
		},
	})
	var notImported *RepoNotImportedError
	if !errors.As(err, &notImported) {
		t.Fatalf("error = %v, want *RepoNotImportedError", err)
	}
	if notImported.Hint != "owner not allowlisted" || !strings.Contains(err.Error(), "(owner not allowlisted)") {
		t.Fatalf("hint not carried: %+v / %q", notImported, err.Error())
	}
}

func TestRepoNotImportedErrorWithoutHintIsUnchanged(t *testing.T) {
	err := &RepoNotImportedError{Owner: "acme", Name: "widget"}
	want := "repo acme/widget not imported; run: shuttle import repo https://github.com/acme/widget"
	if err.Error() != want {
		t.Fatalf("Error() = %q, want %q", err.Error(), want)
	}
}

func TestResolveInputAutoImportFailureIsImportError(t *testing.T) {
	cause := errors.New("clone failed")
	_, err := ResolveInput(context.Background(), issueURL, Options{
		LookupRepo: notFoundLookup,
		AutoImport: func(context.Context, string, string) (string, error) { return "", cause },
	})
	var importErr *ImportError
	if !errors.As(err, &importErr) {
		t.Fatalf("error = %v, want *ImportError", err)
	}
	if importErr.Owner != "acme" || importErr.Name != "widget" || !errors.Is(err, cause) {
		t.Fatalf("ImportError = %+v", importErr)
	}
	if strings.Contains(err.Error(), "shuttle import repo") {
		t.Fatalf("message %q must not suggest manual import when no clone was attempted", err.Error())
	}
}

func TestResolveInputAutoImportEmptyPathIsImportError(t *testing.T) {
	_, err := ResolveInput(context.Background(), issueURL, Options{
		LookupRepo: notFoundLookup,
		AutoImport: func(context.Context, string, string) (string, error) { return "", nil },
	})
	var importErr *ImportError
	if !errors.As(err, &importErr) {
		t.Fatalf("error = %v, want *ImportError", err)
	}
	if importErr.Owner != "acme" || importErr.Name != "widget" {
		t.Fatalf("ImportError = %+v", importErr)
	}
}

func TestResolveInputAutoImportKeepsExistingImportError(t *testing.T) {
	want := &ImportError{Owner: "acme", Name: "widget", Tried: []string{"GH_TOKEN", "anonymous"}, Err: errors.New("denied")}
	_, err := ResolveInput(context.Background(), issueURL, Options{
		LookupRepo: notFoundLookup,
		AutoImport: func(context.Context, string, string) (string, error) { return "", want },
	})
	var got *ImportError
	if !errors.As(err, &got) || got != want {
		t.Fatalf("error = %v, want the hook's *ImportError unchanged", err)
	}
	msg := err.Error()
	for _, frag := range []string{"auto-import acme/widget", "denied", "GH_TOKEN, anonymous", "set GH_TOKEN", "shuttle import repo https://github.com/acme/widget"} {
		if !strings.Contains(msg, frag) {
			t.Fatalf("message %q missing %q", msg, frag)
		}
	}
}
