// Package repostatus contains the read-only repository status contract.
// Reports contain metadata, never credentials, raw queue records or logs.
package repostatus

import (
	"encoding/json"
	"time"
)

type Check struct {
	Name  string `json:"name"`
	State string `json:"state"`
	URL   string `json:"url,omitempty"`
}
type Run struct {
	ID      int64     `json:"id"`
	Name    string    `json:"name"`
	Branch  string    `json:"branch"`
	SHA     string    `json:"sha"`
	PR      int       `json:"pr,omitempty"`
	State   string    `json:"state"`
	URL     string    `json:"url"`
	Updated time.Time `json:"updatedAt"`
}
type Deployment struct {
	Environment string    `json:"environment"`
	SHA         string    `json:"sha"`
	State       string    `json:"state"`
	Updated     time.Time `json:"updatedAt"`
	URL         string    `json:"url,omitempty"`
}
type Repository struct {
	ID      int64     `json:"-"`
	RetryAt time.Time `json:"-"`
	// Authenticated App receipts are consumed internally by the queue adapter.
	// Their complete payload never crosses the console API boundary.
	Receipts        []json.RawMessage `json:"-"`
	Name            string            `json:"name"`
	URL             string            `json:"url"`
	Branch          string            `json:"branch,omitempty"`
	SHA             string            `json:"sha,omitempty"`
	Priority        string            `json:"priority,omitempty"`
	CI              string            `json:"ci"`
	Checks          []Check           `json:"checks"`
	Runs            []Run             `json:"runs"`
	Deployments     []Deployment      `json:"deployments"`
	SyncedAt        *time.Time        `json:"syncedAt,omitempty"`
	Issue           string            `json:"issue,omitempty"`
	DeploymentIssue string            `json:"deploymentIssue,omitempty"`
	Partial         bool              `json:"partial"`
}
type Blocker struct {
	ID         string `json:"id"`
	Repository string `json:"repository"`
	PR         int    `json:"pr,omitempty"`
	URL        string `json:"url"`
}
type QueueItem struct {
	ParentID         int64      `json:"parentId,omitempty"`
	ParentAttempt    int        `json:"parentAttempt,omitempty"`
	Admitted         *time.Time `json:"admittedAt,omitempty"`
	WorkerStart      *time.Time `json:"workerStartedAt,omitempty"`
	ReceiptPending   bool       `json:"receiptPending,omitempty"`
	ID               string     `json:"id"`
	Repository       string     `json:"repository"`
	PR               int        `json:"pr,omitempty"`
	Branch           string     `json:"branch"`
	SHA              string     `json:"sha"`
	Kind             string     `json:"kind"`
	Priority         string     `json:"priority"`
	Created          time.Time  `json:"createdAt"`
	State            string     `json:"state"`
	Conclusion       string     `json:"conclusion,omitempty"`
	Stage            string     `json:"stage"`
	Target           string     `json:"target"`
	Reason           string     `json:"reason"`
	ReasonCode       string     `json:"reasonCode"`
	Deadline         *time.Time `json:"deadline,omitempty"`
	URL              string     `json:"url"`
	WorkerURL        string     `json:"workerUrl,omitempty"`
	DeploymentTarget string     `json:"deploymentTarget,omitempty"`
	DeploymentGate   string     `json:"deploymentGate,omitempty"`
	Order            int        `json:"order,omitempty"`
	Ahead            int        `json:"ahead"`
	Blockers         []Blocker  `json:"blockers"`
	Lane             string     `json:"-"`
}
type Queue struct {
	Source   string      `json:"source"`
	SyncedAt *time.Time  `json:"syncedAt,omitempty"`
	Items    []QueueItem `json:"items"`
	Partial  bool        `json:"partial"`
	Issue    string      `json:"issue,omitempty"`
}
type Report struct {
	Configured   bool         `json:"configured"`
	Repositories []Repository `json:"repositories"`
	Queue        Queue        `json:"queue"`
	GeneratedAt  time.Time    `json:"generatedAt"`
}

func Empty() Report {
	return Report{Repositories: []Repository{}, Queue: Queue{Source: "unavailable", Items: []QueueItem{}}, GeneratedAt: time.Now().UTC()}
}
