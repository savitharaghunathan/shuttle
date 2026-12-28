package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/queue"
	"github.com/savitharaghunathan/shuttle/internal/store"
)

const queueLease = 45 * time.Second

var (
	errQueueDisabled  = errors.New("durable queue is not configured")
	errInvalidQueueID = errors.New("queue id must be a positive integer")
)

type queueManager struct {
	store  *queue.Store
	repos  *repoSet
	owner  string
	wake   chan struct{}
	mu     sync.Mutex
	active map[int64]struct{}
	seq    atomic.Uint64
	limits queue.Limits
}

func newQueueManager(ctx context.Context, q *queue.Store, repos *repoSet, limits queue.Limits) *queueManager {
	m := &queueManager{store: q, repos: repos, owner: fmt.Sprintf("shuttle-%d-%d", os.Getpid(), time.Now().UnixNano()), wake: make(chan struct{}, 1), active: map[int64]struct{}{}, limits: limits}
	go m.loop(ctx)
	return m
}

func (m *queueManager) notify() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *queueManager) enqueue(repo *RepoEngine, runID string) error {
	run, err := repo.Store.GetRun(runID)
	if err != nil {
		return err
	}
	if run.Status != store.RunStatusPending && run.Status != store.RunStatusRunning {
		return fmt.Errorf("run status %s cannot be queued", run.Status)
	}
	if _, _, err := m.store.Enqueue(strings.ToLower(repo.ID()), runID, run.ReservedBranch, 0); err != nil {
		return err
	}
	m.notify()
	return nil
}

func (m *queueManager) waitRun(ctx context.Context, repo *RepoEngine, runID string) error {
	for {
		entry, err := m.store.GetByRun(strings.ToLower(repo.ID()), runID)
		if err != nil {
			return err
		}
		switch entry.State {
		case queue.Done, queue.Blocked, queue.Cancelled:
			return nil
		case queue.Failed:
			return errors.New(entry.LastError)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (m *queueManager) loop(ctx context.Context) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		m.dispatch(ctx)
		select {
		case <-ctx.Done():
			return
		case <-m.wake:
		case <-ticker.C:
		}
	}
}

func (m *queueManager) dispatch(ctx context.Context) {
	for {
		m.mu.Lock()
		active := len(m.active)
		m.mu.Unlock()
		if active >= m.limits.Global {
			return
		}
		claimOwner := fmt.Sprintf("%s/%d", m.owner, m.seq.Add(1))
		e, ok, err := m.store.Claim(claimOwner, time.Now().UTC(), queueLease, m.limits.Global, m.limits.Repo, m.limits.Branch)
		if err != nil {
			log.Printf("shuttle: claim queued run: %v", err)
			return
		}
		if !ok {
			return
		}
		repo, found := m.repos.byKey[strings.ToLower(e.Repo)]
		if !found || repo.Store == nil || repo.Engine == nil {
			_ = m.store.Finish(e.ID, e.Owner, queue.Failed, fmt.Errorf("repo %s is unavailable", e.Repo))
			continue
		}
		m.mu.Lock()
		m.active[e.ID] = struct{}{}
		m.mu.Unlock()
		go m.drive(ctx, repo, e)
	}
}

func (m *queueManager) drive(parent context.Context, repo *RepoEngine, e queue.Entry) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if strings.HasPrefix(e.LastError, "execution lease expired") {
		if err := m.recoverExpiredRun(ctx, repo, e.RunID); err != nil {
			_ = m.store.Finish(e.ID, e.Owner, queue.Failed, err)
			m.mu.Lock()
			delete(m.active, e.ID)
			m.mu.Unlock()
			m.notify()
			return
		}
	}
	done := make(chan struct{})
	go func() {
		tick := time.NewTicker(queueLease / 3)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case now := <-tick.C:
				if err := m.store.Heartbeat(e.ID, e.Owner, now, queueLease); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	err := repo.Engine.RunUntilBlockOrDone(ctx, e.RunID)
	close(done)
	state := queue.Failed
	if run, getErr := repo.Store.GetRun(e.RunID); getErr == nil {
		switch run.Status {
		case store.RunStatusSucceeded:
			state = queue.Done
		case store.RunStatusBlocked:
			state = queue.Blocked
		case store.RunStatusCancelled:
			state = queue.Cancelled
		case store.RunStatusFailed:
			state = queue.Failed
		default:
			if err == nil {
				err = fmt.Errorf("driver returned with run status %s", run.Status)
			}
		}
	} else if err == nil {
		err = getErr
	}
	if finishErr := m.store.Finish(e.ID, e.Owner, state, err); finishErr != nil {
		log.Printf("shuttle: finish queue entry %d: %v", e.ID, finishErr)
	}
	m.mu.Lock()
	delete(m.active, e.ID)
	m.mu.Unlock()
	m.notify()
}

func (m *queueManager) recoverExpiredRun(ctx context.Context, repo *RepoEngine, runID string) error {
	run, err := repo.Store.GetRun(runID)
	if err != nil {
		return err
	}
	if run.Status == store.RunStatusRunning {
		// Tick first settles stale worker usage and converts an interrupted worker
		// stage to ready/failed. A non-worker stage interrupted mid-dispatch is
		// then failed so ResumePrepare can archive it and retry through the normal DAG.
		_, _ = repo.Engine.Tick(ctx, runID)
		run, err = repo.Store.GetRun(runID)
		if err != nil {
			return err
		}
		if run.Status == store.RunStatusRunning {
			if err := repo.Engine.FailRun(runID, "execution interrupted after queue lease expired"); err != nil {
				return err
			}
			run, err = repo.Store.GetRun(runID)
			if err != nil {
				return err
			}
		}
	}
	if run.Status == store.RunStatusFailed || run.Status == store.RunStatusCancelled {
		return repo.Engine.ResumePrepare(ctx, runID)
	}
	return nil
}

func (m *queueManager) waitIdle(ctx context.Context) error {
	for {
		entries, err := m.store.List()
		if err != nil {
			return err
		}
		busy := false
		for _, e := range entries {
			if e.State == queue.Claimed {
				busy = true
				break
			}
		}
		if !busy {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
