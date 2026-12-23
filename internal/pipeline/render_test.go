package pipeline_test

import (
	"strings"
	"testing"

	"github.com/savitharaghunathan/shuttle/internal/pipeline"
	"github.com/savitharaghunathan/shuttle/internal/templates"
)

func TestRenderSubstitutes(t *testing.T) {
	ctx := pipeline.RenderContext{
		RunID:      "run-1",
		StageID:    "implement",
		Cwd:        "/project",
		RunDir:     "/project/.shuttle/runs/run-1",
		IssueRef:   "org/repo#42",
		Branch:     "shuttle/issue-42",
		ShuttleBin: "/usr/local/bin/shuttle",
		Artifacts: map[string]string{
			"spec": "/project/.shuttle/runs/run-1/artifacts/spec",
		},
		Inputs: map[string]string{
			"spec": "/project/.shuttle/runs/run-1/inputs/spec.md",
		},
		Env: map[string]string{
			"FOO": "bar",
		},
	}

	got, err := pipeline.Render("spec={{.Artifacts.spec}} cwd={{.Cwd}} issue={{.IssueRef}} branch={{.Branch}} bin={{.ShuttleBin}} env={{.Env.FOO}}", ctx)
	if err != nil {
		t.Fatalf("Render() = %v", err)
	}
	want := "spec=/project/.shuttle/runs/run-1/artifacts/spec cwd=/project issue=org/repo#42 branch=shuttle/issue-42 bin=/usr/local/bin/shuttle env=bar"
	if got != want {
		t.Fatalf("Render() = %q, want %q", got, want)
	}
}

func TestLocalDeliveryPromptsDoNotAskForPush(t *testing.T) {
	for _, id := range []string{"pr-factory", "pr-factory-headless", "sdlc", "sdlc-headless"} {
		pl, err := templates.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		for _, stage := range pl.Stages {
			if stage.ID != "implement" {
				continue
			}
			bodies := map[string]string{"spec": "task", "plan": "plan", "design": "design"}
			local, err := pipeline.Render(stage.Prompt, pipeline.RenderContext{DeliveryMode: "patch", Branch: "shuttle/issue-42", ArtifactBodies: bodies})
			if err != nil {
				t.Fatalf("render %s local prompt: %v", id, err)
			}
			if strings.Contains(local, "push to origin") || strings.Contains(local, "push updates") {
				t.Fatalf("%s local prompt still asks to push: %q", id, local)
			}
			if !strings.Contains(local, "git checkout -B shuttle/issue-42") {
				t.Fatalf("%s local prompt does not create its target branch: %q", id, local)
			}
			pr, err := pipeline.Render(stage.Prompt, pipeline.RenderContext{DeliveryMode: "pr", Branch: "shuttle/issue-42", ArtifactBodies: bodies})
			if err != nil {
				t.Fatalf("render %s PR prompt: %v", id, err)
			}
			if !strings.Contains(pr, "push to origin") {
				t.Fatalf("%s PR prompt lost push instruction", id)
			}
		}
	}
}

func TestRenderMissingKeyErrors(t *testing.T) {
	ctx := pipeline.RenderContext{
		Artifacts: map[string]string{},
	}

	_, err := pipeline.Render("need {{.Artifacts.missing}}", ctx)
	if err == nil {
		t.Fatal("Render() = nil, want missing key error")
	}
	if !strings.Contains(err.Error(), "missing") {
		t.Fatalf("Render() = %v, want missing key error", err)
	}
}
