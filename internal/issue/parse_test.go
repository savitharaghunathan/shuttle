package issue

import (
	"context"
	"strings"
	"testing"
)

func TestParseIssueURL(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		owner string
		repo  string
		num   int
	}{
		{"https://github.com/org/repo/issues/42", "org", "repo", 42},
		{"https://github.com/my-org-1/my_repo.v2-beta/issues/7", "my-org-1", "my_repo.v2-beta", 7},
	} {
		owner, repo, num, err := ParseIssueURL(tc.raw)
		if err != nil {
			t.Fatalf("ParseIssueURL(%q) error = %v", tc.raw, err)
		}
		if owner != tc.owner || repo != tc.repo || num != tc.num {
			t.Fatalf("ParseIssueURL(%q) = %s/%s #%d, want %s/%s #%d", tc.raw, owner, repo, num, tc.owner, tc.repo, tc.num)
		}
	}
}

func TestIssueOutputCaptureStopsOnOversizedResponse(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	capture := &issueOutputCapture{limit: 4, cancel: cancel}
	if _, err := capture.Write([]byte("12345")); err != nil {
		t.Fatal(err)
	}
	if !capture.oversized || string(capture.Bytes()) != "1234" || ctx.Err() == nil {
		t.Fatalf("capture oversized=%t bytes=%q context err=%v", capture.oversized, capture.Bytes(), ctx.Err())
	}
}

func TestParseIssueURLRejectsInvalid(t *testing.T) {
	for _, raw := range []string{
		"",
		"https://github.com/org/repo",
		"https://gitlab.com/org/repo/issues/1",
		"https://github.com/../repo/issues/1",
		"https://github.com/org/../issues/1",
		"https://github.com/./repo/issues/1",
		"https://github.com/org/./issues/1",
		"https://github.com//repo/issues/1",
		"https://github.com/org//issues/1",
		"https://github.com/org%2Fother/repo/issues/1",
		"https://github.com/org/repo%2Fother/issues/1",
		"https://github.com/-org/repo/issues/1",
	} {
		if _, _, _, err := ParseIssueURL(raw); err == nil {
			t.Fatalf("expected error for %q", raw)
		}
	}
}

func TestParseIssueURLRejectsOversizedInput(t *testing.T) {
	if _, _, _, err := ParseIssueURL("https://github.com/" + strings.Repeat("a", 2048)); err == nil || !strings.Contains(err.Error(), "exceeds 2048 bytes") {
		t.Fatalf("oversized URL error=%v", err)
	}
}
