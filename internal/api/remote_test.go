package api

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/savitharaghunathan/shuttle/internal/ate"
	"github.com/savitharaghunathan/shuttle/internal/config"
)

func validAteConfig() ate.Config {
	return ate.Config{
		Endpoint:      "ate.example:50051",
		Atespace:      "space",
		ActorTemplate: "tmpl",
		TaskURL:       "http://ate.example/tasks",
	}
}

func TestEnsureRemoteDialsOncePerRepo(t *testing.T) {
	var calls int32
	r := &RepoEngine{
		Owner:  "a",
		Name:   "one",
		Config: &config.Config{AllowUnrestricted: true, Ate: validAteConfig()},
		EnableRemote: func(context.Context) error {
			atomic.AddInt32(&calls, 1)
			return nil
		},
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := r.ensureRemote(context.Background()); err != nil {
				t.Errorf("ensureRemote: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("EnableRemote called %d times, want 1", got)
	}
}

func TestEnsureRemoteRetriesAfterFailure(t *testing.T) {
	fails := 1
	r := &RepoEngine{
		Owner:  "a",
		Name:   "one",
		Config: &config.Config{AllowUnrestricted: true, Ate: validAteConfig()},
		EnableRemote: func(context.Context) error {
			if fails > 0 {
				fails--
				return errors.New("dial failed")
			}
			return nil
		},
	}
	if err := r.ensureRemote(context.Background()); err == nil {
		t.Fatal("want first error")
	}
	if err := r.ensureRemote(context.Background()); err != nil {
		t.Fatalf("second call should retry and succeed: %v", err)
	}
}

func TestValidateRemoteRejectsMissingAteConfig(t *testing.T) {
	called := false
	r := &RepoEngine{
		Owner:  "a",
		Name:   "one",
		Config: &config.Config{AllowUnrestricted: true},
		EnableRemote: func(context.Context) error {
			called = true
			return nil
		},
	}
	if err := r.validateRemote(); err == nil {
		t.Fatal("want validation error for empty ate config")
	}
	if err := r.ensureRemote(context.Background()); err == nil {
		t.Fatal("ensureRemote must not dial an invalid config")
	}
	if called {
		t.Fatal("EnableRemote called for invalid config")
	}
}
