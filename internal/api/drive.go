package api

import (
	"context"
	"errors"
	"log"
	"net/url"
	"strings"

	"github.com/savitharaghunathan/shuttle/internal/pipeline"
)

var ErrRunDriving = errors.New("run is already driving")

func parseWait(q url.Values) bool {
	v := strings.ToLower(strings.TrimSpace(q.Get("wait")))
	return v == "1" || v == "true"
}

func (s *Server) beginDrive(runID string) error {
	s.driveMu.Lock()
	defer s.driveMu.Unlock()
	if s.driving == nil {
		s.driving = make(map[string]struct{})
	}
	if _, ok := s.driving[runID]; ok {
		return ErrRunDriving
	}
	s.driving[runID] = struct{}{}
	return nil
}

func (s *Server) endDrive(runID string) {
	s.driveMu.Lock()
	delete(s.driving, runID)
	s.driveMu.Unlock()
}

func (s *Server) isDriving(runID string) bool {
	s.driveMu.Lock()
	defer s.driveMu.Unlock()
	_, ok := s.driving[runID]
	return ok
}

// scheduleDrive acquires the slot then waits or starts a goroutine. eng is the
// engine of the repo that owns runID. On ErrRunDriving, it returns that error
// without driving.
func (s *Server) scheduleDrive(reqCtx context.Context, eng *pipeline.Engine, runID string, wait bool) error {
	if err := s.beginDrive(runID); err != nil {
		return err
	}
	if wait {
		defer s.endDrive(runID)
		return eng.RunUntilBlockOrDone(reqCtx, runID)
	}
	go func() {
		defer s.endDrive(runID)
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("shuttle: drive panic run %s: %v", runID, rec)
			}
		}()
		_ = eng.RunUntilBlockOrDone(context.Background(), runID)
	}()
	return nil
}
