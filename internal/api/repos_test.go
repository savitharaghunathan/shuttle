package api

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/savitharaghunathan/shuttle/internal/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestRepoSetLookupIsCaseInsensitive(t *testing.T) {
	rs := newRepoSet([]*RepoEngine{{Owner: "Acme", Name: "Demo"}})
	if _, ok := rs.get("acme", "DEMO"); !ok {
		t.Fatal("expected case-insensitive hit")
	}
	if _, ok := rs.get("acme", "other"); ok {
		t.Fatal("unexpected hit")
	}
}

func TestRepoSetDefaultRepo(t *testing.T) {
	one := newRepoSet([]*RepoEngine{{Owner: "a", Name: "one"}})
	r, err := one.defaultRepo()
	if err != nil || r.ID() != "a/one" {
		t.Fatalf("single repo default: %v %v", r, err)
	}
	many := newRepoSet([]*RepoEngine{{Owner: "a", Name: "one"}, {Owner: "a", Name: "two"}})
	if _, err := many.defaultRepo(); err == nil {
		t.Fatal("want error with multiple repos")
	}
}

func TestResolveRunAcrossStores(t *testing.T) {
	s1, s2 := openTestStore(t), openTestStore(t)
	const id = "abcdef12-0000-4000-8000-000000000000"
	if err := s2.CreateRun(store.Run{ID: id, TemplateID: "demo", Status: store.RunStatusSucceeded}); err != nil {
		t.Fatal(err)
	}
	rs := newRepoSet([]*RepoEngine{
		{Owner: "a", Name: "one", Store: s1},
		{Owner: "a", Name: "two", Store: s2},
	})
	repo, got, err := rs.resolveRun("abcdef12")
	if err != nil {
		t.Fatal(err)
	}
	if repo.ID() != "a/two" || got != id {
		t.Fatalf("got %s %s", repo.ID(), got)
	}
}

func TestResolveRunShortPrefixReturnsTooShort(t *testing.T) {
	rs := newRepoSet([]*RepoEngine{{Owner: "a", Name: "one", Store: openTestStore(t)}})
	_, _, err := rs.resolveRun("abc")
	if !errors.Is(err, store.ErrRunIDTooShort) {
		t.Fatalf("err=%v want ErrRunIDTooShort", err)
	}
}

func TestResolveRunAmbiguousAcrossStoresReturnsAmbiguous(t *testing.T) {
	s1, s2 := openTestStore(t), openTestStore(t)
	if err := s1.CreateRun(store.Run{ID: "abcdef12-1111-4111-8111-000000000000", TemplateID: "demo", Status: store.RunStatusSucceeded}); err != nil {
		t.Fatal(err)
	}
	if err := s2.CreateRun(store.Run{ID: "abcdef12-2222-4222-8222-000000000000", TemplateID: "demo", Status: store.RunStatusSucceeded}); err != nil {
		t.Fatal(err)
	}
	rs := newRepoSet([]*RepoEngine{{Owner: "a", Name: "one", Store: s1}, {Owner: "a", Name: "two", Store: s2}})
	_, _, err := rs.resolveRun("abcdef12")
	if !errors.Is(err, store.ErrRunIDAmbiguous) {
		t.Fatalf("err=%v want ErrRunIDAmbiguous", err)
	}
}

func TestResolveRunNotFoundReturnsNotFound(t *testing.T) {
	rs := newRepoSet([]*RepoEngine{{Owner: "a", Name: "one", Store: openTestStore(t)}})
	_, _, err := rs.resolveRun("deadbeef00")
	if !errors.Is(err, store.ErrRunIDNotFound) {
		t.Fatalf("err=%v want ErrRunIDNotFound", err)
	}
}

func TestResolveRunSkipsErroredRepo(t *testing.T) {
	s := openTestStore(t)
	const id = "abcdef12-0000-4000-8000-000000000000"
	if err := s.CreateRun(store.Run{ID: id, TemplateID: "demo", Status: store.RunStatusSucceeded}); err != nil {
		t.Fatal(err)
	}
	rs := newRepoSet([]*RepoEngine{
		{Owner: "a", Name: "broken", LoadErr: errors.New("path missing")},
		{Owner: "a", Name: "ok", Store: s},
	})
	repo, _, err := rs.resolveRun("abcdef12")
	if err != nil || repo.ID() != "a/ok" {
		t.Fatalf("repo=%v err=%v", repo, err)
	}
}

func TestSplitRepoID(t *testing.T) {
	cases := map[string]bool{
		"acme/widget": true,
		"acme":        false,
		"/widget":     false,
		"a/b/c":       false,
		"":            false,
	}
	for in, want := range cases {
		if _, _, ok := splitRepoID(in); ok != want {
			t.Errorf("splitRepoID(%q) ok=%v want %v", in, ok, want)
		}
	}
}
