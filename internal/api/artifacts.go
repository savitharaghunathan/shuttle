package api

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/savitharaghunathan/shuttle/internal/artifact"
)

type artifactListItem struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

func (s *Server) listArtifacts(w http.ResponseWriter, r *http.Request) {
	runID, err := s.engine.Store.ResolveRunID(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, httpStatusForError(err), err)
		return
	}
	run, err := s.engine.Store.GetRun(runID)
	if err != nil {
		writeError(w, httpStatusForError(err), err)
		return
	}
	entries, err := artifact.List(run.RunDir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	items := make([]artifactListItem, 0, len(entries))
	for _, e := range entries {
		items = append(items, artifactListItem{Name: e.Name, Size: e.Size})
	}
	writeJSON(w, http.StatusOK, map[string]any{"artifacts": items})
}

func (s *Server) getArtifact(w http.ResponseWriter, r *http.Request) {
	runID, err := s.engine.Store.ResolveRunID(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, httpStatusForError(err), err)
		return
	}
	run, err := s.engine.Store.GetRun(runID)
	if err != nil {
		writeError(w, httpStatusForError(err), err)
		return
	}

	name := strings.TrimPrefix(chi.URLParam(r, "*"), "/")
	name = strings.Trim(strings.TrimSpace(name), "/")
	if name == "" {
		writeError(w, http.StatusBadRequest, fmt.Errorf("artifact name is required"))
		return
	}
	if pathEscapes(name) {
		writeError(w, http.StatusBadRequest, fmt.Errorf("artifact path escapes artifacts dir"))
		return
	}

	entries, err := artifact.List(run.RunDir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	matches := artifact.Find(entries, name)
	if len(matches) == 0 {
		writeError(w, http.StatusNotFound, fmt.Errorf("artifact not found"))
		return
	}
	entry := matches[0]
	if len(matches) > 1 {
		exact := false
		for _, m := range matches {
			if m.Name == name {
				entry = m
				exact = true
				break
			}
		}
		if !exact {
			writeError(w, http.StatusBadRequest, fmt.Errorf("ambiguous artifact name %q; specify a full path", name))
			return
		}
	}

	body, truncated, err := readArtifactFile(run.RunDir, entry.Name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, fmt.Errorf("artifact not found"))
			return
		}
		writeError(w, http.StatusBadRequest, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if truncated {
		w.Header().Set("X-Shuttle-Truncated", "true")
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func pathEscapes(name string) bool {
	// Reject any ".." (including still-encoded forms like ..%2F..) before joining.
	if strings.Contains(name, "..") {
		return true
	}
	cleaned := filepath.Clean(filepath.FromSlash(name))
	return cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(os.PathSeparator))
}

// readArtifactFile reads name under <runDir>/artifacts with the same
// abs/clean/Rel + EvalSymlinks sandboxing as stage logs.
func readArtifactFile(runDir, name string) ([]byte, bool, error) {
	if strings.TrimSpace(name) == "" {
		return nil, false, fmt.Errorf("artifact name is required")
	}
	if pathEscapes(name) {
		return nil, false, fmt.Errorf("artifact path escapes artifacts dir")
	}
	root := filepath.Join(runDir, "artifacts")
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, false, err
	}
	absRoot = filepath.Clean(absRoot)
	candidate := filepath.Join(absRoot, filepath.FromSlash(name))
	absFile, err := filepath.Abs(candidate)
	if err != nil {
		return nil, false, err
	}
	absFile = filepath.Clean(absFile)
	rel, err := filepath.Rel(absRoot, absFile)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return nil, false, fmt.Errorf("artifact path escapes artifacts dir")
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return nil, false, err
	}
	realFile, err := filepath.EvalSymlinks(absFile)
	if err != nil {
		return nil, false, err
	}
	rel, err = filepath.Rel(realRoot, realFile)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return nil, false, fmt.Errorf("artifact path escapes artifacts dir")
	}
	data, err := os.ReadFile(realFile)
	if err != nil {
		return nil, false, err
	}
	truncated := false
	if len(data) > MaxLogBytes {
		data = data[len(data)-MaxLogBytes:]
		truncated = true
	}
	return data, truncated, nil
}
