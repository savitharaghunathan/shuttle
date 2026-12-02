package api

import (
	"context"
	"errors"
	"fmt"
)

// validateRemote checks that the repo can run remote agent stages. The create
// handler calls it before any run row is written.
func (r *RepoEngine) validateRemote() error {
	if r.EnableRemote == nil {
		return errors.New("remote mode is not configured on this server")
	}
	if r.Config == nil {
		return errors.New("remote mode: repo config is not loaded")
	}
	if err := r.Config.Ate.Validate(); err != nil {
		return fmt.Errorf("remote mode: %w", err)
	}
	return nil
}

// ensureRemote dials the repo's ate client once. A failed attempt is not
// cached, so the next remote run tries again.
func (r *RepoEngine) ensureRemote(ctx context.Context) error {
	r.remoteMu.Lock()
	defer r.remoteMu.Unlock()
	if r.remoteReady {
		return nil
	}
	if err := r.validateRemote(); err != nil {
		return err
	}
	if err := r.EnableRemote(ctx); err != nil {
		return err
	}
	r.remoteReady = true
	return nil
}
