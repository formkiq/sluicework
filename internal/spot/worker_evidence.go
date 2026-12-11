package spot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"
)

// WorkerExit is root-observed evidence, not a workflow-authored result. Only a
// dispatcher-authenticated allocation stream can supply it. Raw logs are never
// parsed as evidence. Unknown OOM status cannot authorize a runner-loss retry.
type WorkerExit struct {
	Version   int    `json:"version"`
	Phase     string `json:"phase"`
	At        int64  `json:"at"`
	Category  string `json:"category"`
	KernelOOM *bool  `json:"kernelOom"`
	ExitCode  *int   `json:"exitCode"`
	Signal    *int   `json:"signal"`
}

func (v WorkerExit) Valid() bool {
	return v.Version == 2 && v.Phase == "listener_exit" && v.At > 0 && v.At <= 9999999999999 &&
		oneOf(v.Category, "completed", "runner_lost", "signal", "lifetime", "oom", "unknown") && validExit(v.ExitCode) &&
		(v.Signal == nil || (*v.Signal > 0 && *v.Signal <= 64)) && !(v.Signal != nil && v.ExitCode != nil) &&
		(v.Category != "oom" || v.KernelOOM != nil && *v.KernelOOM) &&
		(v.Category != "runner_lost" || v.KernelOOM != nil && !*v.KernelOOM && (v.ExitCode != nil && *v.ExitCode != 0 && *v.ExitCode != 129 && *v.ExitCode != 130 && *v.ExitCode != 143 || v.Signal != nil && !oneOfSignal(*v.Signal)))
}

func oneOfSignal(v int) bool { return v == 1 || v == 2 || v == 15 }

func ParseWorkerExit(raw []byte) (WorkerExit, error) {
	var v WorkerExit
	if len(raw) > 1024 {
		return v, errors.New("invalid worker evidence")
	}
	// Reject duplicate keys as well as unknown fields.
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return v, errors.New("invalid worker evidence")
	}
	seen := map[string]bool{}
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return v, errors.New("invalid worker evidence")
		}
		key, ok := t.(string)
		if !ok || seen[key] || !oneOf(key, "version", "phase", "at", "category", "kernelOom", "exitCode", "signal") {
			return v, errors.New("invalid worker evidence")
		}
		seen[key] = true
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return v, errors.New("invalid worker evidence")
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&v) != nil || len(seen) != 7 || !v.Valid() {
		return v, errors.New("invalid worker evidence")
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return v, errors.New("invalid worker evidence")
	}
	return v, nil
}

// FailureEvidence never performs retirement or admits capacity. An unavailable
// optional reader cannot be interpreted as either runner loss or absence of OOM.
func (c *Controller) FailureEvidence(ctx context.Context, id string) (*WorkerExit, error) {
	c.mu.Lock()
	s, err := c.Store.Load(ctx)
	a, found := s.Allocations[id]
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if !found || a.InstanceID == "" || a.Spec.HookDelivery == nil {
		return nil, nil
	}
	reader, ok := c.Cloud.(interface {
		WorkerEvidence(context.Context, Allocation) (*WorkerExit, error)
	})
	if !ok {
		return nil, nil
	}
	readCtx, done := context.WithTimeout(ctx, 3*time.Second)
	defer done()
	v, err := reader.WorkerEvidence(readCtx, a)
	if err != nil || v == nil {
		return nil, err
	}
	at := time.UnixMilli(v.At)
	if !v.Valid() || at.Before(a.Created) || at.After(c.now().Add(5*time.Second)) || at.After(a.Spec.Expires.Add(time.Minute)) {
		return nil, errors.New("invalid allocation-bound worker evidence")
	}
	return v, nil
}
