package queue

import (
	"path/filepath"
	"testing"
	"time"
)

func TestQueueOrderLimitsAndLeaseRecovery(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, created, err := s.Enqueue("a/one", "run-a", "branch-a", 0); err != nil || !created {
		t.Fatalf("enqueue a: created=%v err=%v", created, err)
	}
	if _, created, err := s.Enqueue("a/one", "run-a", "branch-a", 0); err != nil || created {
		t.Fatalf("duplicate enqueue: created=%v err=%v", created, err)
	}
	if _, _, err := s.Enqueue("a/one", "run-b", "branch-b", 10); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Enqueue("b/two", "run-c", "branch-c", 0); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	e, ok, err := s.Claim("owner-1", now, time.Second, 2, 1)
	if err != nil || !ok || e.RunID != "run-b" {
		t.Fatalf("first claim=%+v ok=%v err=%v", e, ok, err)
	}
	e2, ok, err := s.Claim("owner-2", now, time.Second, 2, 1)
	if err != nil || !ok {
		t.Fatalf("second repo claim ok=%v err=%v", ok, err)
	}
	if _, ok, err := s.Claim("owner-3", now, time.Second, 2, 1); err != nil || ok {
		t.Fatalf("global concurrency limit ok=%v err=%v", ok, err)
	}
	if err := s.Finish(e.ID, "owner-1", Done, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(e2.ID, "owner-2", Done, nil); err != nil {
		t.Fatal(err)
	}
	e, ok, err = s.Claim("owner-3", now.Add(2*time.Second), time.Second, 2, 1)
	if err != nil || !ok || e.RunID != "run-a" {
		t.Fatalf("next claim=%+v ok=%v err=%v", e, ok, err)
	}
}

func TestPauseStopsClaimsAndFinishRequiresLeaseOwner(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, _, _ = s.Enqueue("a/one", "run-a", "branch-a", 0)
	if err := s.SetPaused(true); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Claim("owner", time.Now(), time.Minute, 1, 1); err != nil || ok {
		t.Fatalf("paused claim ok=%v err=%v", ok, err)
	}
	if err := s.SetPaused(false); err != nil {
		t.Fatal(err)
	}
	e, ok, err := s.Claim("owner", time.Now(), time.Minute, 1, 1)
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	if err := s.Finish(e.ID, "wrong-owner", Done, nil); err == nil {
		t.Fatal("finish by a different owner succeeded")
	}
	if err := s.Finish(e.ID, "owner", Done, nil); err != nil {
		t.Fatal(err)
	}
}
