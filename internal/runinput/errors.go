package runinput

import (
	"errors"
	"fmt"
	"strings"
)

// ErrSpecAndIssue is returned when a run is given both a spec and an issue.
var ErrSpecAndIssue = errors.New("use either issue_url or spec_path, not both")

// InputRequiredError reports a product template started with no spec or issue.
type InputRequiredError struct{ Product string }

func (e *InputRequiredError) Error() string {
	return "spec_path or issue_url is required for " + e.Product
}

// HeadlessUnsupportedError reports headless requested for a template that has
// no headless variant.
type HeadlessUnsupportedError struct{ TemplateID string }

func (e *HeadlessUnsupportedError) Error() string {
	return "headless is not supported for template " + e.TemplateID + " (no headless variant)"
}

// RepoNotImportedError reports an issue whose repo is missing from the registry.
// Hint, when set, explains why auto-import did not apply.
type RepoNotImportedError struct{ Owner, Name, Hint string }

func (e *RepoNotImportedError) Error() string {
	msg := fmt.Sprintf("repo %s/%s not imported; run: shuttle import repo https://github.com/%s/%s", e.Owner, e.Name, e.Owner, e.Name)
	if e.Hint != "" {
		msg += " (" + e.Hint + ")"
	}
	return msg
}

// AutoImportSkippedError is returned by an AutoImport hook that declines to
// act. ResolveInput reports it as a RepoNotImportedError carrying Hint.
type AutoImportSkippedError struct{ Hint string }

func (e *AutoImportSkippedError) Error() string { return "auto-import skipped" }

// ImportError reports a failed auto-import. Tried lists credential source
// names (never values).
type ImportError struct {
	Owner, Name string
	Tried       []string
	Err         error
}

func (e *ImportError) Error() string {
	msg := fmt.Sprintf("auto-import %s/%s: %v", e.Owner, e.Name, e.Err)
	if len(e.Tried) > 0 {
		msg += " (credentials tried: " + strings.Join(e.Tried, ", ") + ")"
		msg += fmt.Sprintf("; set GH_TOKEN or import it manually with: shuttle import repo https://github.com/%s/%s", e.Owner, e.Name)
	}
	return msg
}

func (e *ImportError) Unwrap() error { return e.Err }

// FetchError wraps a failure to fetch an issue body. It is not a caller error.
type FetchError struct{ Err error }

func (e *FetchError) Error() string { return "fetch issue: " + e.Err.Error() }

func (e *FetchError) Unwrap() error { return e.Err }
