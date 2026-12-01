package api_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/savitharaghunathan/shuttle/internal/registry"
)

func stubIssueFetch(context.Context, string, string, int) (string, error) {
	return "# Stub Issue\n\nbody\n", nil
}

func TestCreateRunIssueMatchesRegistryCaseInsensitively(t *testing.T) {
	env := newParityTestEnv(t, nil, stubIssueFetch)
	reg, err := registry.Open(filepath.Join(os.Getenv("SHUTTLE_HOME"), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Repo{Owner: "Acme", Name: "Widget", URL: "https://github.com/Acme/Widget", Path: env.dir}); err != nil {
		t.Fatal(err)
	}
	_ = reg.Close()

	resp := env.post("/v1/runs?wait=1", `{"template_id":"sdlc","issue_url":"https://github.com/acme/widget/issues/7"}`)
	assertStatus(t, resp, http.StatusCreated, `"issue_ref":"acme/widget#7"`)
}
