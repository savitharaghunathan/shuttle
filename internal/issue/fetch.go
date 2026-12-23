package issue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/inputlimit"
)

const issueFetchTimeout = 30 * time.Second
const maxIssueJSONBytes = inputlimit.MaxTaskSpecBytes*8 + 64*1024

type ghIssueView struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// FetchSpec fetches an issue via gh and returns markdown suitable for intake.
func FetchSpec(ctx context.Context, owner, repo string, number int) (string, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, issueFetchTimeout)
	defer cancel()
	cmd := exec.CommandContext(fetchCtx, "gh", "issue", "view", fmt.Sprintf("%d", number),
		"-R", fmt.Sprintf("%s/%s", owner, repo),
		"--json", "title,body",
	)
	out := &issueOutputCapture{limit: int(maxIssueJSONBytes), cancel: cancel}
	cmd.Stdout = out
	err := cmd.Run()
	if out.oversized {
		return "", fmt.Errorf("GitHub issue response exceeds %d bytes", maxIssueJSONBytes)
	}
	if err != nil {
		if errors.Is(fetchCtx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("gh issue view timed out after %s", issueFetchTimeout)
		}
		return "", fmt.Errorf("gh issue view: %w", err)
	}

	var view ghIssueView
	if err := json.Unmarshal(out.Bytes(), &view); err != nil {
		return "", fmt.Errorf("parse gh output: %w", err)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", view.Title)
	b.WriteString(strings.TrimSpace(view.Body))
	b.WriteByte('\n')
	result := b.String()
	if err := inputlimit.Check([]byte(result), inputlimit.MaxTaskSpecBytes); err != nil {
		return "", fmt.Errorf("GitHub issue content: %w", err)
	}
	return result, nil
}

type issueOutputCapture struct {
	buffer    bytes.Buffer
	limit     int
	cancel    context.CancelFunc
	oversized bool
}

func (c *issueOutputCapture) Write(data []byte) (int, error) {
	room := c.limit - c.buffer.Len()
	if room > len(data) {
		room = len(data)
	}
	if room > 0 {
		_, _ = c.buffer.Write(data[:room])
	}
	if room < len(data) {
		c.oversized = true
		c.cancel()
	}
	return len(data), nil
}

func (c *issueOutputCapture) Bytes() []byte { return c.buffer.Bytes() }
