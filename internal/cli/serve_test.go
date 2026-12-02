package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/savitharaghunathan/shuttle/internal/registry"
)

func TestLoadServedReposLoadsEveryValidRepo(t *testing.T) {
	t.Setenv("SHUTTLE_HOME", t.TempDir())
	a, b := t.TempDir(), t.TempDir()
	repos := loadServedRepos([]registry.Repo{
		{Owner: "acme", Name: "a", Path: a},
		{Owner: "acme", Name: "b", Path: b},
	})
	if len(repos) != 2 {
		t.Fatalf("repos=%d want 2", len(repos))
	}
	for _, r := range repos {
		if r.LoadErr != nil {
			t.Fatalf("%s: unexpected load error: %v", r.ID(), r.LoadErr)
		}
		if r.Engine == nil || r.Store == nil || r.Config == nil {
			t.Fatalf("%s: engine/store/config not set", r.ID())
		}
		if r.EnableRemote == nil {
			t.Fatalf("%s: EnableRemote not wired", r.ID())
		}
		r.Close()
	}
}

func TestLoadServedReposMissingPathIsErroredAndNotCreated(t *testing.T) {
	t.Setenv("SHUTTLE_HOME", t.TempDir())
	missing := filepath.Join(t.TempDir(), "moved-away")
	repos := loadServedRepos([]registry.Repo{{Owner: "acme", Name: "gone", Path: missing}})
	if len(repos) != 1 || repos[0].LoadErr == nil {
		t.Fatalf("want one errored repo, got %+v", repos)
	}
	if !strings.Contains(repos[0].LoadErr.Error(), "path missing") {
		t.Fatalf("err=%v want path missing", repos[0].LoadErr)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("missing repo path was created (stat err=%v)", err)
	}
}

func TestLoadServedReposRejectsSharedStore(t *testing.T) {
	t.Setenv("SHUTTLE_HOME", t.TempDir())
	shared := filepath.Join(t.TempDir(), "shared-work")
	a, b := t.TempDir(), t.TempDir()
	cfg := "work_root: " + shared + "\n"
	if err := os.WriteFile(filepath.Join(a, "shuttle.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b, "shuttle.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	repos := loadServedRepos([]registry.Repo{
		{Owner: "acme", Name: "a", Path: a},
		{Owner: "acme", Name: "b", Path: b},
	})
	if repos[0].LoadErr != nil {
		t.Fatalf("first repo should load: %v", repos[0].LoadErr)
	}
	defer repos[0].Close()
	if repos[1].LoadErr == nil || !strings.Contains(repos[1].LoadErr.Error(), "shares store with acme/a") {
		t.Fatalf("second repo err=%v want shares store with acme/a", repos[1].LoadErr)
	}
}
