package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sluicework/internal/repostatus"
	"strings"
	"time"
)

type RepositoryStatusSource struct {
	Client     *Client
	ExpectedID int64
	BackendID  string
	Receipts   bool
}

func (c *Client) statusToken(ctx context.Context, deployments bool) (string, error) {
	c.statusTokenMu.Lock()
	defer c.statusTokenMu.Unlock()
	key := "status-core"
	permissions := map[string]string{"actions": "read", "checks": "read", "contents": "read", "metadata": "read"}
	if deployments {
		key = "status-deployments"
		permissions = map[string]string{"deployments": "read", "metadata": "read"}
	}
	if cached := c.statusTokens[key]; time.Until(cached.Expires) > time.Minute {
		return cached.Value, nil
	}
	jwt, err := c.jwt(time.Now())
	if err != nil {
		return "", err
	}
	var out RegistrationToken
	err = c.request(ctx, "POST", fmt.Sprintf("/app/installations/%d/access_tokens", c.config.InstallationID), jwt, map[string]any{"repositories": []string{strings.Split(c.config.Repository, "/")[1]}, "permissions": permissions}, &out)
	if err != nil {
		return "", err
	}
	if out.Token == "" || time.Until(out.ExpiresAt) < time.Minute {
		return "", errors.New("invalid status token")
	}
	if c.statusTokens == nil {
		c.statusTokens = map[string]cachedManagementToken{}
	}
	c.statusTokens[key] = cachedManagementToken{out.Token, out.ExpiresAt}
	return out.Token, nil
}

func (s RepositoryStatusSource) RepositoryStatus(ctx context.Context) (repostatus.Repository, error) {
	c := s.Client
	out := repostatus.Repository{Name: c.config.Repository, URL: "https://github.com/" + c.config.Repository, CI: "unknown", Checks: []repostatus.Check{}, Runs: []repostatus.Run{}, Deployments: []repostatus.Deployment{}}
	token, err := c.statusToken(ctx, false)
	if err != nil {
		return out, err
	}
	get := func(path string, v any) error {
		return c.request(ctx, "GET", "/repos/"+c.config.Repository+path, token, nil, v)
	}
	var meta struct {
		ID     int64
		Name   string `json:"full_name"`
		Branch string `json:"default_branch"`
	}
	if err = get("", &meta); err != nil {
		return out, err
	}
	if meta.ID <= 0 || (s.ExpectedID > 0 && meta.ID != s.ExpectedID) || !strings.EqualFold(meta.Name, c.config.Repository) || meta.Branch == "" {
		return out, errors.New("repository status identity differs")
	}
	out.ID, out.Branch = meta.ID, meta.Branch
	var tip struct{ SHA string }
	if err = get("/commits/"+url.PathEscape(meta.Branch), &tip); err != nil {
		return out, err
	}
	if !regexp.MustCompile(`^[a-f0-9]{40}$`).MatchString(tip.SHA) {
		return out, errors.New("invalid repository status revision")
	}
	out.SHA = tip.SHA
	backend := s.BackendID
	if s.Receipts && backend == "" {
		integration, e := c.Integration(ctx)
		var retry interface{ RetryAt() time.Time }
		if errors.As(e, &retry) && retry.RetryAt().After(time.Now()) {
			return out, e
		}
		if e == nil && integration.Dispatcher != nil && integration.Dispatcher.AppID == c.config.AppID {
			backend = integration.Dispatcher.BackendID
		}
	}
	completeChecks := true
	checks := func(sha string, current bool) error {
		var data struct {
			Total int `json:"total_count"`
			Rows  []struct {
				ID                       int64
				Name, Status, Conclusion string
				SHA                      string `json:"head_sha"`
				External                 string `json:"external_id"`
				URL                      string `json:"html_url"`
				App                      struct{ ID int64 }
				Output                   struct{ Text string }
			} `json:"check_runs"`
		}
		if e := get("/commits/"+sha+"/check-runs?filter=latest&per_page=100", &data); e != nil {
			return e
		}
		if data.Total > 100 || data.Total != len(data.Rows) {
			out.Partial = true
			if current {
				completeChecks = false
			}
		}
		for _, check := range data.Rows {
			if check.SHA != sha || check.ID <= 0 {
				return errors.New("check status revision differs")
			}
			if current {
				state := check.Status
				if state == "completed" {
					state = check.Conclusion
				}
				out.Checks = append(out.Checks, repostatus.Check{Name: check.Name, State: state, URL: safeStatusURL(check.URL, c.config.Repository)})
			}
			if s.Receipts && backend != "" && check.App.ID == c.config.AppID && check.Name == "Sluicework queue" {
				var receipt struct {
					Version int    `json:"version"`
					Backend string `json:"backendId"`
					Request struct {
						ID            string
						Repository    string
						RepositoryID  int64  `json:"repositoryId"`
						ParentID      int64  `json:"parentId"`
						ParentAttempt int    `json:"parentAttempt"`
						CheckSHA      string `json:"checkSha"`
						Policy        struct {
							Priority string `json:"priority"`
						} `json:"policy"`
					}
				}
				if len(check.Output.Text) > 256<<10 || json.Unmarshal([]byte(check.Output.Text), &receipt) != nil {
					out.Partial = true
					continue
				}
				r := receipt.Request
				if receipt.Version == 3 && receipt.Backend == backend && r.Repository == c.config.Repository && r.RepositoryID == meta.ID && r.CheckSHA == sha && check.External == fmt.Sprintf("sluicework-queue-v3:%d:%d:%s", r.ParentID, r.ParentAttempt, r.ID) {
					out.Receipts = append(out.Receipts, json.RawMessage(check.Output.Text))
					if out.Priority == "" && (r.Policy.Priority == "high" || r.Policy.Priority == "low") {
						out.Priority = r.Policy.Priority
					}
				}
			}
		}
		return nil
	}
	if err = checks(tip.SHA, true); err != nil {
		return out, err
	}
	if completeChecks {
		out.CI = repostatus.CIState(out.Checks)
	} else {
		out.Issue = "Check results are incomplete. CI status remains unknown until a complete snapshot is available."
	}
	var recent struct {
		Total int `json:"total_count"`
		Rows  []struct {
			ID                       int64
			Name, Status, Conclusion string
			Branch                   string                 `json:"head_branch"`
			SHA                      string                 `json:"head_sha"`
			Updated                  time.Time              `json:"updated_at"`
			PRs                      []struct{ Number int } `json:"pull_requests"`
		} `json:"workflow_runs"`
	}
	if err = get("/actions/runs?per_page=12", &recent); err != nil {
		return out, err
	}
	if recent.Total > len(recent.Rows) {
		out.Partial = true
	}
	seen := map[string]bool{tip.SHA: true}
	extra := 0
	for _, run := range recent.Rows {
		if run.ID <= 0 || !regexp.MustCompile(`^[a-f0-9]{40}$`).MatchString(run.SHA) {
			continue
		}
		state := run.Status
		if state == "completed" {
			state = run.Conclusion
		}
		pr := 0
		if len(run.PRs) > 0 {
			pr = run.PRs[0].Number
		}
		out.Runs = append(out.Runs, repostatus.Run{ID: run.ID, Name: run.Name, Branch: run.Branch, SHA: run.SHA, PR: pr, State: state, Updated: run.Updated, URL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", c.config.Repository, run.ID)})
		if s.Receipts && !seen[run.SHA] && extra < 3 {
			seen[run.SHA] = true
			extra++
			if e := checks(run.SHA, false); e != nil {
				return out, e
			}
		}
	}
	if s.Receipts {
		out.Partial = true
	} // Recent GitHub receipts cannot prove a complete durable queue.
	if e := s.deployments(ctx, &out); e != nil {
		var retry interface{ RetryAt() time.Time }
		if errors.As(e, &retry) {
			out.RetryAt = retry.RetryAt()
		}
		out.DeploymentIssue = "Deployment records could not be synced from GitHub."
		if errors.Is(e, HTTPError(403)) || errors.Is(e, HTTPError(422)) {
			out.DeploymentIssue = "Deployment records are unavailable. Check that the App has Deployments: read for GitHub-reported environments."
		}
	}
	return out, nil
}

func (s RepositoryStatusSource) deployments(ctx context.Context, out *repostatus.Repository) error {
	c := s.Client
	token, e := c.statusToken(ctx, true)
	if e != nil {
		return e
	}
	var deployments []struct {
		ID               int64
		Environment, SHA string
		Created          time.Time `json:"created_at"`
	}
	get := func(path string, v any) error {
		return c.request(ctx, "GET", "/repos/"+c.config.Repository+path, token, nil, v)
	}
	if e = get("/deployments?per_page=20", &deployments); e != nil {
		return e
	}
	seen := map[string]bool{}
	for _, d := range deployments {
		if seen[d.Environment] || d.ID <= 0 {
			continue
		}
		seen[d.Environment] = true
		if len(seen) > 5 {
			out.Partial = true
			break
		}
		var states []struct {
			State   string
			Updated time.Time `json:"updated_at"`
			LogURL  string    `json:"log_url"`
		}
		if e = get(fmt.Sprintf("/deployments/%d/statuses?per_page=1", d.ID), &states); e != nil {
			return e
		}
		row := repostatus.Deployment{Environment: d.Environment, SHA: d.SHA, State: "pending", Updated: d.Created}
		if len(states) > 0 {
			row.State = states[0].State
			row.Updated = states[0].Updated
			row.URL = safeStatusURL(states[0].LogURL, c.config.Repository)
		}
		out.Deployments = append(out.Deployments, row)
	}
	if len(deployments) == 20 {
		out.Partial = true
	}
	return nil
}
func safeStatusURL(raw, repo string) string {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.Host != "github.com" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !strings.HasPrefix(u.Path, "/"+repo+"/") {
		return ""
	}
	return u.String()
}

func (b *Broker) RepositoryStatuses(ctx context.Context) repostatus.Report {
	b.statusMu.Lock()
	if b.status == nil {
		sources := map[string]repostatus.Source{}
		if c, ok := b.client.(*Client); ok {
			sources[b.repository] = RepositoryStatusSource{Client: c, Receipts: true}
		}
		for _, child := range b.children {
			if c, ok := child.client.(*Client); ok {
				sources[child.repository] = RepositoryStatusSource{Client: c, Receipts: true}
			}
		}
		b.status = &repostatus.Service{Sources: sources}
	}
	service := b.status
	b.statusMu.Unlock()
	return service.Snapshot(ctx)
}
