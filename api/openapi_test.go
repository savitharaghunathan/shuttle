package api

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// TestOpenAPIDocumentsMultiRepo parses the embedded spec and checks the paths
// and fields added for multi-repo serve. It guards against YAML indentation
// errors that would otherwise only show up in a client.
func TestOpenAPIDocumentsMultiRepo(t *testing.T) {
	var doc struct {
		Paths      map[string]map[string]any `yaml:"paths"`
		Components struct {
			Schemas map[string]struct {
				Properties map[string]any `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(OpenAPI, &doc); err != nil {
		t.Fatalf("openapi.yaml does not parse: %v", err)
	}
	if _, ok := doc.Paths["/v1/repos"]; !ok {
		t.Fatal("/v1/repos missing from openapi.yaml")
	}
	for _, path := range []string{"/v1/queue", "/v1/queue/pause", "/v1/queue/resume", "/v1/queue/drain", "/v1/queue/{id}/cancel", "/v1/queue/{id}/dependencies", "/v1/attention", "/v1/runs/{id}/diff"} {
		if _, ok := doc.Paths[path]; !ok {
			t.Fatalf("%s missing from openapi.yaml", path)
		}
	}
	for _, name := range []string{"CreateRunRequest", "Run", "RunSummary"} {
		schema, ok := doc.Components.Schemas[name]
		if !ok {
			t.Fatalf("schema %s missing", name)
		}
		if _, ok := schema.Properties["repo"]; !ok {
			t.Fatalf("schema %s has no repo property", name)
		}
		if _, ok := schema.Properties["delivery_mode"]; !ok {
			t.Fatalf("schema %s has no delivery_mode property", name)
		}
	}
	run := doc.Components.Schemas["Run"]
	for _, name := range []string{"verification_results", "verification_diff", "budget", "worker_attempts"} {
		if _, ok := run.Properties[name]; !ok {
			t.Fatalf("Run schema has no %s property", name)
		}
	}
	for _, name := range []string{"VerificationResult", "VerificationDiff", "BudgetSnapshot", "WorkerAttempt"} {
		if _, ok := doc.Components.Schemas[name]; !ok {
			t.Fatalf("schema %s missing", name)
		}
	}
}
