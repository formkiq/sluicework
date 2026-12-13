package githubqueue

import (
	"errors"
	"regexp"
	"sluicework/internal/githubapp"
	"sluicework/internal/spot"
	"strings"
	"time"
)

type Coordinator struct {
	StatusWorkflow string           `json:"statusWorkflow,omitempty"`
	WorkerWorkflow string           `json:"workerWorkflow,omitempty"`
	Publication    *PublicationRule `json:"publication,omitempty"`
	Execution      *Execution       `json:"execution,omitempty"`
	File           string           `json:"file"`
	Kind           string           `json:"kind"`
	Check          string           `json:"check"`
	Deploy         bool             `json:"deploy"`
}
type Repository struct {
	DiscoveryMode       string        `json:"discoveryMode,omitempty"`
	CancelSupersededPRs bool          `json:"cancelSupersededPRs,omitempty"`
	AdditionalBranches  []string      `json:"additionalBranches,omitempty"`
	Execution           *Execution    `json:"execution,omitempty"`
	Name                string        `json:"name"`
	ID                  int64         `json:"id"`
	Branch              string        `json:"branch"`
	HeartbeatSHA        string        `json:"heartbeatSha"`
	Priority            Priority      `json:"priority"`
	Coordinators        []Coordinator `json:"coordinators"`
	CloudPlatform       string        `json:"cloudPlatform"`
}

// Additional branches are literal, operator-approved build branches. They do
// not grant deployment eligibility or change the default completion workflow.
func (r Repository) allowsBranch(branch string) bool {
	if branch == r.Branch {
		return true
	}
	for _, allowed := range r.AdditionalBranches {
		if branch == allowed {
			return true
		}
	}
	return false
}

type Config struct {
	ConditionalPublication bool                 `json:"conditionalPublication,omitempty"`
	AccountType            string               `json:"accountType,omitempty"`
	Spot                   *spot.Infrastructure `json:"spot,omitempty"`
	BackendID              string               `json:"backendId"`
	AppID                  int64                `json:"appId"`
	InstallationID         int64                `json:"installationId"`
	StateFile              string               `json:"stateFile,omitempty"`
	PrivateKeyFile         string               `json:"privateKeyFile,omitempty"`
	Repositories           []Repository         `json:"repositories"`
	Primary                Target               `json:"primary"`
	Fallback               Target               `json:"fallback"`
	FallbackMinutes        int                  `json:"fallbackMinutes"`
	Since                  time.Time            `json:"since"`
}

var digestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

var shaPattern = regexp.MustCompile(`^[a-f0-9]{40}$`)
var namePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
var branchPattern = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)
var uuidPattern = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$`)

func (c Config) Validate() error {
	if !githubapp.ValidAccountType(c.AccountType) {
		return errors.New("invalid dispatcher account type")
	}
	if c.AccountType == "personal" && c.Spot != nil && c.Spot.RegistrationScope != "repository" {
		return errors.New("personal accounts require repository-scoped Spot registration")
	}
	if !namePattern.MatchString(c.BackendID) || c.AppID <= 0 || c.InstallationID <= 0 || len(c.Repositories) < 1 || len(c.Repositories) > 10 || c.Since.IsZero() {
		return errors.New("configure a backend ID, GitHub App, start time and 1–10 repositories")
	}
	seen := map[string]bool{}
	owner := strings.Split(c.Repositories[0].Name, "/")[0]
	for _, r := range c.Repositories {
		if r.Execution != nil && r.Execution.NativeQualification != nil {
			return errors.New("native qualification must be scoped to one isolated coordinator")
		}
		if r.DiscoveryMode != "" && r.DiscoveryMode != "observe" && r.DiscoveryMode != "admit" {
			return errors.New("discoveryMode must be observe, admit or omitted")
		}
		parts := strings.Split(r.Name, "/")
		if len(parts) != 2 || !namePattern.MatchString(parts[0]) || !namePattern.MatchString(parts[1]) || r.ID <= 0 || !branchPattern.MatchString(r.Branch) || strings.Contains(r.Branch, "..") || !shaPattern.MatchString(r.HeartbeatSHA) || seen[strings.ToLower(r.Name)] || len(r.Coordinators) == 0 {
			return errors.New("invalid queue repository allowlist")
		}
		if !strings.EqualFold(parts[0], owner) {
			return errors.New("dispatcher repositories must belong to the same installation owner")
		}
		seen[strings.ToLower(r.Name)] = true
		branches := map[string]bool{r.Branch: true}
		if len(r.AdditionalBranches) > 32 {
			return errors.New("at most 32 additional build branches are supported")
		}
		for _, branch := range r.AdditionalBranches {
			if !branchPattern.MatchString(branch) || strings.Contains(branch, "..") || strings.HasPrefix(branch, "/") || branches[branch] {
				return errors.New("additional build branches must be unique literal branch names")
			}
			branches[branch] = true
		}
		for _, coordinator := range r.Coordinators {
			if coordinator.StatusWorkflow != "" && (!namePattern.MatchString(coordinator.StatusWorkflow) || !strings.HasSuffix(coordinator.StatusWorkflow, ".yml") || coordinator.StatusWorkflow == coordinator.File || coordinator.StatusWorkflow == coordinator.WorkerWorkflow || coordinator.StatusWorkflow == "sluicework-complete.yml" || coordinator.Publication == nil) {
				return errors.New("publication status callback requires a separate trusted workflow")
			}
			if coordinator.WorkerWorkflow != "" && (!strings.HasSuffix(coordinator.WorkerWorkflow, ".yml") || !namePattern.MatchString(coordinator.WorkerWorkflow)) {
				return errors.New("invalid trusted worker workflow")
			}
			if coordinator.Publication != nil {
				if coordinator.WorkerWorkflow == "" || coordinator.WorkerWorkflow == "sluicework-build.yml" {
					return errors.New("publication requires a separate reviewed worker workflow")
				}
				if err := coordinator.Publication.Validate(r); err != nil {
					return err
				}
			}
			if execution, err := resolvedExecution(r, coordinator); err != nil {
				return err
			} else if execution != nil && execution.RunnerLossRetry != nil && (coordinator.Deploy || coordinator.Publication != nil) {
				return errors.New("runner loss retry is restricted to build-only coordinators")
			} else if execution != nil && execution.RunnerLossRetry != nil && (c.Spot == nil || !c.Spot.WorkerLifecycleDelivery || c.Spot.HookDiagnosticsDelivery == nil) {
				return errors.New("runner loss retry requires opt-in private worker lifecycle delivery")
			} else if execution != nil && execution.NativeQualification != nil && (len(c.Repositories) != 1 || len(r.Coordinators) != 1 || c.Spot.HookDiagnosticsDelivery.CredentialMode != spot.ScopedSessionDelivery) {
				return errors.New("native qualification requires an isolated single-route scoped-session dispatcher")
			}
			if !strings.HasSuffix(coordinator.File, ".yml") || !namePattern.MatchString(coordinator.File) || !namePattern.MatchString(coordinator.Kind) || coordinator.Check == "" || len(coordinator.Check) > 100 {
				return errors.New("invalid queue workflow integration")
			}
		}
		if err := (Policy{Priority: r.Priority, Primary: c.Primary, Fallback: c.Fallback, Cloud: Target{Platform: r.CloudPlatform, Host: "cloud"}, FallbackMinutes: c.FallbackMinutes}).Validate(); err != nil {
			return err
		}
	}
	if c.Spot != nil {
		repos := []string{}
		for _, r := range c.Repositories {
			repos = append(repos, r.Name)
		}
		if err := c.Spot.Validate(repos); err != nil {
			return err
		}
	}
	return nil
}
