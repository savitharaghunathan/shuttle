package pipeline

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/store"
)

const maxReviewDiffBytes = 128 * 1024

type reviewFinding struct {
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Details  string `json:"details"`
	Evidence string `json:"evidence"`
}

type structuredReview struct {
	Version      int             `json:"version"`
	Verdict      string          `json:"verdict"`
	Summary      string          `json:"summary"`
	Findings     []reviewFinding `json:"findings"`
	HumanRequest string          `json:"human_request,omitempty"`
}

func parseStructuredReview(raw string) (structuredReview, error) {
	var result structuredReview
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&result); err != nil {
		return result, fmt.Errorf("review output must be versioned JSON: %w", err)
	}
	if err := decoder.Decode(new(any)); err == nil {
		return result, errors.New("review output contains more than one JSON value")
	} else if !errors.Is(err, io.EOF) {
		return result, fmt.Errorf("review output has trailing content: %w", err)
	}
	if result.Version != 1 {
		return result, fmt.Errorf("unsupported review result version %d", result.Version)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &object); err != nil {
		return result, fmt.Errorf("decode review object: %w", err)
	}
	findings, ok := object["findings"]
	if !ok || string(findings) == "null" {
		return result, errors.New("review findings must be an array")
	}
	if strings.TrimSpace(result.Summary) == "" {
		return result, errors.New("review summary is required")
	}
	switch result.Verdict {
	case "pass":
		if result.HumanRequest != "" {
			return result, errors.New("passing review cannot request human input")
		}
	case "request_changes":
		if len(result.Findings) == 0 {
			return result, errors.New("request_changes requires at least one finding")
		}
	case "needs_human":
		if strings.TrimSpace(result.HumanRequest) == "" {
			return result, errors.New("needs_human requires human_request")
		}
	default:
		return result, fmt.Errorf("unknown review verdict %q", result.Verdict)
	}
	for i, finding := range result.Findings {
		if strings.TrimSpace(finding.Title) == "" || strings.TrimSpace(finding.Details) == "" {
			return result, fmt.Errorf("review finding %d requires title and details", i+1)
		}
	}
	return result, nil
}

func (e *Engine) processStructuredReview(ctx context.Context, run store.Run, branch string, stage store.StageRun, raw string) (restart, blocked bool, accepted structuredReview, retErr error) {
	reviews, err := e.Store.ListReviewResults(run.ID)
	if err != nil {
		return false, false, accepted, err
	}
	cycle := len(reviews) + 1
	parsed, parseErr := parseStructuredReview(raw)
	if parseErr != nil {
		parsed = structuredReview{Version: 1, Verdict: "needs_human", Summary: "The automated review result could not be validated.", HumanRequest: parseErr.Error()}
	}

	findingsJSON, err := json.Marshal(parsed.Findings)
	if err != nil {
		return false, false, accepted, err
	}
	fingerprint := ""
	if len(parsed.Findings) > 0 {
		fingerprint = reviewFindingFingerprint(parsed.Findings)
	}
	record := store.ReviewResult{
		RunID: run.ID, Cycle: cycle, BaseSHA: run.BaseSHA, CandidateSHA: run.CandidateSHA,
		Version: parsed.Version, Verdict: parsed.Verdict, Summary: parsed.Summary,
		Findings: findingsJSON, HumanRequest: parsed.HumanRequest, Fingerprint: fingerprint, Raw: raw,
	}
	if parsed.Verdict == "pass" {
		_, completeDiff, diffErr := candidateReviewDiff(ctx, run)
		if diffErr != nil {
			return false, false, accepted, diffErr
		}
		if !completeDiff || run.CandidateSHA == "" || run.CheckedSHA != run.CandidateSHA {
			parsed.Verdict = "needs_human"
			parsed.HumanRequest = "Review cannot pass because the candidate diff is unavailable or incomplete, or test evidence does not match the current candidate."
			record.Verdict = parsed.Verdict
			record.HumanRequest = parsed.HumanRequest
		} else if err := verifyRunCandidate(run, branch); err != nil {
			parsed.Verdict = "needs_human"
			parsed.HumanRequest = "Review cannot pass because candidate verification failed: " + err.Error()
			record.Verdict = parsed.Verdict
			record.HumanRequest = parsed.HumanRequest
		}
	}
	if parsed.Verdict == "request_changes" {
		maxRepairs := e.Cfg.ReviewRepair.MaxRepairs
		if maxRepairs == 0 {
			maxRepairs = 2
		}
		repairs := 0
		repeated := false
		for _, prior := range reviews {
			if prior.Verdict == "request_changes" {
				repairs++
				if prior.Fingerprint == fingerprint {
					repeated = true
				}
			}
		}
		if repeated || repairs >= maxRepairs {
			parsed.Verdict = "needs_human"
			if repeated {
				parsed.HumanRequest = "The reviewer repeated the same findings; human review is required before delivery."
			} else {
				parsed.HumanRequest = fmt.Sprintf("The review repair limit of %d was exhausted; human review is required before delivery.", maxRepairs)
			}
			record.Verdict = parsed.Verdict
			record.HumanRequest = parsed.HumanRequest
		} else {
			if err := e.Store.SaveReviewResult(record); err != nil {
				return false, false, accepted, err
			}
			if err := archiveStageArtifacts(run.RunDir, []string{"implement", "test", "review"}, e.now().Add(time.Duration(cycle)*time.Second)); err != nil {
				return false, false, accepted, fmt.Errorf("preserve review repair evidence: %w", err)
			}
			stages, err := e.Store.GetStageRuns(run.ID)
			if err != nil {
				return false, false, accepted, err
			}
			for _, previous := range stages {
				if previous.StageID != "implement" && previous.StageID != "test" && previous.StageID != "review" {
					continue
				}
				previous.Status = store.StageStatusReady
				previous.Summary = nil
				previous.LogPath = nil
				if err := e.Store.UpdateStage(previous); err != nil {
					return false, false, accepted, err
				}
			}
			run.CheckedSHA = ""
			run.ApprovedSHA = ""
			run.DeliveredSHA = ""
			if err := e.Store.UpdateRunCommits(run.ID, run); err != nil {
				return false, false, accepted, err
			}
			return true, false, parsed, nil
		}
	}
	if err := e.Store.SaveReviewResult(record); err != nil {
		return false, false, accepted, err
	}
	if parsed.Verdict == "needs_human" {
		reason := parsed.HumanRequest
		if reason == "" {
			reason = parsed.Summary
		}
		stage.Status = store.StageStatusWaitingApproval
		stage.Summary = &reason
		started := e.now()
		stage.ApprovalStartedAt = &started
		if err := e.Store.UpdateStage(stage); err != nil {
			return false, false, accepted, err
		}
		if err := e.Store.UpdateRunStatus(run.ID, store.RunStatusBlocked); err != nil {
			return false, false, accepted, err
		}
		return false, true, parsed, nil
	}
	return false, false, parsed, nil
}

func reviewFindingFingerprint(findings []reviewFinding) string {
	canonical, _ := json.Marshal(findings)
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

func reviewMarkdown(result structuredReview) string {
	var out strings.Builder
	fmt.Fprintf(&out, "Verdict: **%s**\n\n%s\n", result.Verdict, strings.TrimSpace(result.Summary))
	for _, finding := range result.Findings {
		fmt.Fprintf(&out, "\n### %s — %s\n\n%s\n", finding.Severity, finding.Title, finding.Details)
		if finding.Evidence != "" {
			fmt.Fprintf(&out, "\nEvidence: %s\n", finding.Evidence)
		}
	}
	if result.HumanRequest != "" {
		fmt.Fprintf(&out, "\nHuman input requested: %s\n", result.HumanRequest)
	}
	return out.String()
}

func candidateReviewDiff(ctx context.Context, run store.Run) (string, bool, error) {
	if run.BaseSHA == "" || run.CandidateSHA == "" || run.RepoPath == "" {
		return "Candidate diff unavailable: pinned base, candidate, or repository path is missing.", false, nil
	}
	stat, statTruncated, err := gitReviewOutput(ctx, maxReviewDiffBytes/8, run.RepoPath, "diff", "--stat", "--no-ext-diff", run.BaseSHA, run.CandidateSHA)
	if err != nil {
		return "Candidate diff unavailable: " + err.Error(), false, nil
	}
	paths, pathsTruncated, err := gitReviewOutput(ctx, maxReviewDiffBytes/4, run.RepoPath, "diff", "--name-only", "--no-ext-diff", run.BaseSHA, run.CandidateSHA)
	if err != nil {
		return "Candidate diff unavailable: " + err.Error(), false, nil
	}
	diff, diffTruncated, err := gitReviewOutput(ctx, maxReviewDiffBytes, run.RepoPath, "diff", "--no-ext-diff", "--unified=3", run.BaseSHA, run.CandidateSHA)
	if err != nil {
		return "Candidate diff unavailable: " + err.Error(), false, nil
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Base: %s\nCandidate: %s\n\nChanged paths:\n%s\nDiff statistics:\n%s\nDiff:\n", run.BaseSHA, run.CandidateSHA, strings.TrimSpace(paths), strings.TrimSpace(stat))
	if statTruncated || pathsTruncated {
		out.WriteString("\n[changed-path list or statistics truncated; candidate cannot pass review with incomplete diff metadata]\n")
	}
	remaining := maxReviewDiffBytes - out.Len()
	if remaining <= 0 {
		return out.String() + "\n[diff truncated; candidate cannot pass review with incomplete diff]", false, nil
	}
	if diffTruncated || len(diff) > remaining {
		take := min(remaining, len(diff))
		out.WriteString(diff[:take])
		out.WriteString("\n[diff truncated at 128 KiB; candidate cannot pass review with incomplete diff]")
		return out.String(), false, nil
	}
	out.WriteString(diff)
	return out.String(), !statTruncated && !pathsTruncated, nil
}

// CandidateDiff returns the bounded diff used by automated review for display
// in the local dashboard. Complete is false when relevant diff metadata or text
// was unavailable or truncated.
func CandidateDiff(ctx context.Context, run store.Run) (text string, complete bool, err error) {
	return candidateReviewDiff(ctx, run)
}

func gitReviewOutput(ctx context.Context, limit int, repo string, args ...string) (string, bool, error) {
	full := append([]string{"-C", repo}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	var stderr bytes.Buffer
	cmd.Stderr = &limitedBuffer{buffer: &stderr, limit: 16 * 1024}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", false, err
	}
	if err := cmd.Start(); err != nil {
		return "", false, err
	}
	out, readErr := io.ReadAll(io.LimitReader(stdout, int64(limit+1)))
	truncated := len(out) > limit
	if truncated && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if readErr != nil {
		return "", false, readErr
	}
	if truncated {
		out = out[:limit]
		return string(out), true, nil
	}
	if waitErr != nil {
		return "", false, fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(stderr.String()))
	}
	return string(out), false, nil
}

type limitedBuffer struct {
	buffer *bytes.Buffer
	limit  int
}

func (w *limitedBuffer) Write(data []byte) (int, error) {
	if room := w.limit - w.buffer.Len(); room > 0 {
		if len(data) > room {
			_, _ = w.buffer.Write(data[:room])
		} else {
			_, _ = w.buffer.Write(data)
		}
	}
	return len(data), nil
}
