package githubapp

import (
	"fmt"
	"strings"
)

// RequestError exposes fixed operation labels and numeric HTTP status only.
// Its cause remains wrapped for errors.Is/As and RetryAt, but transport URLs,
// JSON excerpts, request inputs and provider response bodies are never rendered.
type RequestError struct {
	Method    string
	Operation string
	Status    int
	detail    string
	err       error
}

func (e *RequestError) Error() string {
	status := ""
	if e.Status != 0 {
		status = fmt.Sprintf(" (HTTP %d)", e.Status)
	}
	return fmt.Sprintf("GitHub %s %s%s: %s", e.Method, e.Operation, status, e.detail)
}
func (e *RequestError) Unwrap() error { return e.err }

func requestOperation(path string) string {
	clean := strings.Split(strings.Split(path, "?")[0], "#")[0]
	// Prefer specific resources over their enclosing revision/workflow path.
	for _, part := range []string{"access_tokens", "check-runs", "artifact-storage", "artifacts", "runner-groups", "runners", "variables", "contents", "runs", "workflows", "commits", "git", "installations"} {
		if !strings.Contains("/"+strings.Trim(clean, "/")+"/", "/"+part+"/") {
			continue
		}
		switch part {
		case "access_tokens":
			return "installation-token"
		case "check-runs":
			return "check-runs"
		case "workflows":
			return "workflows"
		case "runs":
			return "workflow-runs"
		case "artifacts":
			return "artifacts"
		case "artifact-storage":
			return "artifact-storage"
		case "runner-groups":
			return "runner-groups"
		case "runners":
			return "runners"
		case "variables":
			return "variables"
		case "contents":
			return "repository-content"
		case "commits", "git":
			return "source-revision"
		case "installations":
			return "installation"
		}
	}
	return "api-request"
}

func requestFailure(method, path string, status int, detail string, err error) error {
	switch method {
	case "GET", "POST", "PATCH", "PUT", "DELETE", "HEAD":
	default:
		method = "request"
	}
	return &RequestError{Method: method, Operation: requestOperation(path), Status: status, detail: detail, err: err}
}
