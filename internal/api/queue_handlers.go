package api

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/savitharaghunathan/shuttle/internal/queue"
)

type queueDependencyRequest struct {
	DependsOn int64 `json:"depends_on"`
}

func (s *Server) listQueue(w http.ResponseWriter, _ *http.Request) {
	if s.queue == nil {
		writeError(w, http.StatusServiceUnavailable, errQueueDisabled)
		return
	}
	entries, err := s.queue.store.List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	paused, err := s.queue.store.Paused()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"paused": paused, "entries": entries})
}

func (s *Server) pauseQueue(w http.ResponseWriter, _ *http.Request)  { s.setQueuePaused(w, true) }
func (s *Server) resumeQueue(w http.ResponseWriter, _ *http.Request) { s.setQueuePaused(w, false) }
func (s *Server) setQueuePaused(w http.ResponseWriter, paused bool) {
	if s.queue == nil {
		writeError(w, http.StatusServiceUnavailable, errQueueDisabled)
		return
	}
	if err := s.queue.store.SetPaused(paused); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if !paused {
		s.queue.notify()
	}
	writeJSON(w, http.StatusOK, map[string]bool{"paused": paused})
}

func (s *Server) drainQueue(w http.ResponseWriter, r *http.Request) {
	if s.queue == nil {
		writeError(w, http.StatusServiceUnavailable, errQueueDisabled)
		return
	}
	if err := s.queue.store.SetPaused(true); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if err := s.queue.waitIdle(r.Context()); err != nil {
		writeError(w, http.StatusGatewayTimeout, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"paused": true, "drained": true})
}

func (s *Server) cancelQueueEntry(w http.ResponseWriter, r *http.Request) {
	if s.queue == nil {
		writeError(w, http.StatusServiceUnavailable, errQueueDisabled)
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, errInvalidQueueID)
		return
	}
	entry, err := s.queue.store.Get(id)
	if err != nil {
		writeError(w, http.StatusNotFound, err)
		return
	}
	if err := s.queue.store.Cancel(id); err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	if entry.State == queue.Queued {
		if repo, ok := s.repos.byKey[entry.Repo]; ok && repo.Engine != nil {
			if err := repo.Engine.Cancel(entry.RunID); err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "state": queue.Cancelled})
}

func (s *Server) addQueueDependency(w http.ResponseWriter, r *http.Request) {
	if s.queue == nil {
		writeError(w, http.StatusServiceUnavailable, errQueueDisabled)
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, errInvalidQueueID)
		return
	}
	var req queueDependencyRequest
	if status, err := decodeJSONRequest(w, r, &req, false); err != nil {
		writeError(w, status, err)
		return
	}
	if req.DependsOn < 1 {
		writeError(w, http.StatusBadRequest, fmt.Errorf("depends_on must be a positive queue id"))
		return
	}
	if err := s.queue.store.AddDependency(id, req.DependsOn); err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]int64{"id": id, "depends_on": req.DependsOn})
}
