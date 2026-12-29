package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestQueuePauseResumeList(t *testing.T) {
	t.Setenv("SHUTTLE_HOME", t.TempDir())
	var out, errOut bytes.Buffer
	for _, args := range [][]string{{"queue", "pause"}, {"queue", "list"}, {"queue", "resume"}} {
		cmd := NewRootCommand(&out, &errOut)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%v: %v (%s)", args, err, errOut.String())
		}
	}
	if got := out.String(); !strings.Contains(got, "queue paused") || !strings.Contains(got, "queue: paused=true") || !strings.Contains(got, "queue resumed") {
		t.Fatalf("output=%q", got)
	}
}
