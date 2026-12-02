package api

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/savitharaghunathan/shuttle/internal/config"
	"github.com/savitharaghunathan/shuttle/internal/pipeline"
	"github.com/savitharaghunathan/shuttle/internal/store"
)

// RepoEngine is one registered repo served by the API: its engine, store, and
// config. An errored repo has LoadErr set and nil Engine and Store.
type RepoEngine struct {
	Owner, Name string
	Path        string
	Config      *config.Config
	Engine      *pipeline.Engine
	Store       *store.Store
	LoadErr     error

	// EnableRemote builds the ate client for this repo. The API calls it at
	// most once per repo through ensureRemote. Nil when remote mode is not
	// available.
	EnableRemote func(ctx context.Context) error
	// Close releases the engine's resources. May be nil.
	Close func()

	remoteMu    sync.Mutex
	remoteReady bool
}

// ID returns owner/name as registered.
func (r *RepoEngine) ID() string { return r.Owner + "/" + r.Name }

// Key returns the case-folded lookup key.
func (r *RepoEngine) Key() string { return strings.ToLower(r.ID()) }

type repoSet struct {
	byKey map[string]*RepoEngine
}

func newRepoSet(repos []*RepoEngine) *repoSet {
	rs := &repoSet{byKey: make(map[string]*RepoEngine, len(repos))}
	for _, r := range repos {
		rs.byKey[r.Key()] = r
	}
	return rs
}

// get looks up a repo by owner and name, case-insensitively.
func (rs *repoSet) get(owner, name string) (*RepoEngine, bool) {
	r, ok := rs.byKey[strings.ToLower(owner+"/"+name)]
	return r, ok
}

// all returns every repo sorted by key, so output order is stable.
func (rs *repoSet) all() []*RepoEngine {
	keys := make([]string, 0, len(rs.byKey))
	for k := range rs.byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]*RepoEngine, 0, len(keys))
	for _, k := range keys {
		out = append(out, rs.byKey[k])
	}
	return out
}

// defaultRepo returns the only registered repo. It errors when zero or several
// repos are loaded, because the request must then name one.
func (rs *repoSet) defaultRepo() (*RepoEngine, error) {
	if len(rs.byKey) == 1 {
		for _, r := range rs.byKey {
			return r, nil
		}
	}
	return nil, errors.New("repo is required when multiple repos are served")
}

// resolveRun finds the repo that owns a run id or unique id prefix. Errored
// repos have no store and are skipped.
func (rs *repoSet) resolveRun(raw string) (*RepoEngine, string, error) {
	var (
		found   *RepoEngine
		foundID string
		matches int
	)
	for _, r := range rs.all() {
		if r.Store == nil {
			continue
		}
		id, err := r.Store.ResolveRunID(raw)
		switch {
		case err == nil:
			matches++
			found, foundID = r, id
		case errors.Is(err, store.ErrRunIDNotFound):
			continue
		case errors.Is(err, store.ErrRunIDTooShort), errors.Is(err, store.ErrRunIDAmbiguous):
			return nil, "", err
		default:
			return nil, "", fmt.Errorf("resolve run in %s: %w", r.ID(), err)
		}
	}
	switch matches {
	case 0:
		return nil, "", store.ErrRunIDNotFound
	case 1:
		return found, foundID, nil
	default:
		return nil, "", fmt.Errorf("%w: %q matches runs in multiple repos", store.ErrRunIDAmbiguous, raw)
	}
}

// splitRepoID parses owner/name. Both parts must be non-empty and there must
// be exactly one slash.
func splitRepoID(id string) (owner, name string, ok bool) {
	parts := strings.Split(strings.TrimSpace(id), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}
