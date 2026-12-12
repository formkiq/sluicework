package awsspot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"log"
	"sluicework/internal/githubapp"
	"sluicework/internal/spot"
	"sync"
	"time"
)

type Fleet struct {
	Controller                   *spot.Controller
	Control                      *githubapp.Client
	ControlRepository, BackendID string
	Approved                     []string
	HeartbeatSHA                 string
	AppID                        int64
}

func NewFleet(ctx context.Context, infra spot.Infrastructure, backend string, approved []string, app githubapp.Config, key []byte, awsConfig aws.Config, store spot.Store) (*Fleet, error) {
	if e := infra.Validate(approved); e != nil {
		return nil, e
	}
	// Never treat an organization runner's repository-level 404 as cleanup.
	state, err := store.Load(ctx)
	if err != nil {
		return nil, err
	}
	for _, allocation := range state.Allocations {
		if (allocation.Spec.RegistrationScope == "repository") != (infra.RegistrationScope == "repository") {
			return nil, errors.New("drain existing Spot allocations before changing registration scope")
		}
	}
	if awsConfig.Region != infra.Region {
		return nil, errors.New("AWS identity region differs from the Spot deployment")
	}
	identity, e := sts.NewFromConfig(awsConfig).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if e != nil || identity == nil || aws.ToString(identity.Account) != infra.AccountID {
		return nil, errors.New("AWS execution identity differs from the Spot deployment account")
	}
	app.Repository = infra.ControlRepository
	if app.AccountType == "" {
		app.AccountType = "auto"
	}
	probe, e := githubapp.NewWithPEM(app, key)
	if e != nil {
		return nil, e
	}
	account, e := probe.Account(ctx)
	if e != nil {
		return nil, e
	}
	if account.Type == "personal" && infra.RegistrationScope != "repository" {
		return nil, errors.New("personal accounts require repository-scoped Spot registration")
	}
	registrations := &GitHubRunners{}
	if infra.RegistrationScope == "repository" {
		registrations.Clients = map[string]*githubapp.Client{}
		for _, repository := range approved {
			cfg := app
			cfg.Repository, cfg.OrganizationRunners, cfg.WorkstationGroupID, cfg.WorkstationRepositories = repository, false, 0, nil
			client, err := githubapp.NewWithPEM(cfg, key)
			if err != nil {
				return nil, err
			}
			if account.Type == "personal" {
				if err = client.CheckPersonalRepository(ctx); err != nil {
					return nil, err
				}
			}
			registrations.Clients[repository] = client
		}
	} else {
		app.OrganizationRunners = true
		app.WorkstationGroupID = infra.RunnerGroupID
		app.WorkstationRepositories = append([]string{}, approved...)
		reg, err := githubapp.NewWithPEM(app, key)
		if err != nil {
			return nil, err
		}
		registrations.Client = reg
	}
	// Policy reads use the queue's down-scoped token; registration has its own token.
	readApp := app
	readApp.WorkstationGroupID = 0
	readApp.WorkstationRepositories = nil
	readApp.OrganizationRunners = false
	control, e := githubapp.NewWithPEM(readApp, key)
	if e != nil {
		return nil, e
	}
	c := &spot.Controller{BackendID: backend, Infrastructure: infra, Approved: approved, Store: store, Cloud: &EC2Cloud{Client: ec2.NewFromConfig(awsConfig), BackendID: backend, AccountID: infra.AccountID, HookGrantIssuer: newHookGrantIssuer(awsConfig)}, Runners: registrations, Settings: spot.Defaults(backend)}
	configurePrivateHookLogging(c)
	if e = c.Validate(); e != nil {
		return nil, e
	}
	return &Fleet{Controller: c, Control: control, ControlRepository: infra.ControlRepository, BackendID: backend, Approved: approved, AppID: app.AppID}, nil
}
func utcNow() string { return time.Now().UTC().Format(time.RFC3339) }
func (f *Fleet) Refresh(ctx context.Context) error {
	var value struct {
		Value string `json:"value"`
	}
	e := f.Control.QueueRequest(ctx, "GET", "/repos/"+f.ControlRepository+"/actions/variables/"+spot.Variable, nil, &value)
	settings := spot.Defaults(f.BackendID)
	if errors.Is(e, githubapp.HTTPError(404)) {
		return f.Controller.SetSettings(settings)
	}
	if e != nil {
		settings.Enabled = false
		_ = f.Controller.SetSettings(settings)
		return fmt.Errorf("Spot configuration could not be refreshed; new admissions are paused: %w", e)
	}
	settings, e = spot.ParseSettings(value.Value, f.BackendID, f.Approved)
	if e != nil {
		_ = f.Controller.SetSettings(spot.Defaults(f.BackendID))
		return e
	}
	return f.Controller.SetSettings(settings)
}
func (f *Fleet) Policy(repository string) *spot.Policy { return f.Controller.Policy(repository) }
func (f *Fleet) Reconcile(ctx context.Context) error   { return f.Controller.Reconcile(ctx) }
func (f *Fleet) Ensure(ctx context.Context, j spot.Job) (spot.PublicAllocation, bool, error) {
	return f.Controller.Ensure(ctx, j)
}
func (f *Fleet) Retire(ctx context.Context, id string) (bool, error) {
	return f.Controller.Retire(ctx, id)
}
func (f *Fleet) Allocation(ctx context.Context, id string) (spot.PublicAllocation, bool, error) {
	return f.Controller.Observe(ctx, id)
}
func (f *Fleet) Publish(ctx context.Context, sha string, appID int64) error {
	all, e := f.Controller.Status(ctx)
	if e != nil {
		return e
	}
	maximum := f.Controller.Settings.MaxConcurrent
	health := githubapp.SpotHealth{Version: 1, BackendID: f.BackendID, Provisioned: true, At: utcNow(), Region: f.Controller.Infrastructure.Region, MaxConcurrent: &maximum, AllocationCount: len(all), Profiles: spot.Profiles(), Allocations: all}
	text, e := json.Marshal(health)
	if e != nil {
		return e
	}
	// Health is informational; truncate display rows, never private reservations.
	for len(text) > 59000 && len(health.Allocations) > 0 {
		health.Allocations = health.Allocations[:len(health.Allocations)-1]
		health.Truncated = true
		text, e = json.Marshal(health)
		if e != nil {
			return e
		}
	}
	external := "sluicework-spot:" + f.BackendID
	var list struct {
		Total  int `json:"total_count"`
		Checks []struct {
			ID       int64  `json:"id"`
			SHA      string `json:"head_sha"`
			External string `json:"external_id"`
			App      struct {
				ID int64 `json:"id"`
			} `json:"app"`
		} `json:"check_runs"`
	}
	e = f.Control.QueueRequest(ctx, "GET", "/repos/"+f.ControlRepository+"/commits/"+sha+"/check-runs?check_name=Sluicework%20Spot%20fleet&filter=all&per_page=100", nil, &list)
	if e != nil {
		return e
	}
	if list.Total > 100 {
		return errors.New("Spot health history is ambiguous")
	}
	method, path := "POST", "/repos/"+f.ControlRepository+"/check-runs"
	count := 0
	for _, c := range list.Checks {
		if c.SHA == sha && c.External == external && c.App.ID == appID {
			count++
			method = "PATCH"
			path = fmt.Sprintf("/repos/%s/check-runs/%d", f.ControlRepository, c.ID)
		}
	}
	if count > 1 {
		return errors.New("Spot health identity is ambiguous")
	}
	body := map[string]any{"name": "Sluicework Spot fleet", "head_sha": sha, "external_id": external, "status": "completed", "conclusion": "neutral", "output": map[string]string{"title": "On-demand Linux Spot runners", "summary": fmt.Sprintf("%d reservations; configured maximum %d across all repositories (existing work drains when lowered).", len(all), maximum), "text": string(text)}}
	return f.Control.QueueRequest(ctx, method, path, body, nil)
}

func (f *Fleet) Heartbeat(ctx context.Context) error {
	if f.HeartbeatSHA == "" {
		return errors.New("configure the Spot control heartbeat SHA")
	}
	return f.Publish(ctx, f.HeartbeatSHA, f.AppID)
}

func (f *Fleet) RecordStartupFailure(ctx context.Context, id string) error {
	return f.Controller.RecordStartupFailure(ctx, id)
}

func (f *Fleet) RetireWithReason(ctx context.Context, id, reason string) (bool, error) {
	return f.Controller.RetireWithReason(ctx, id, reason)
}

var lifecycleLogOnce sync.Once
var lifecycleLogQueue = make(chan spot.PrivateLifecycle, 64)

func queueLifecycle(queue chan<- spot.PrivateLifecycle, value spot.PrivateLifecycle) {
	select {
	case queue <- value:
	default: // Private logging backpressure must not block termination or release.
	}
}

func configurePrivateHookLogging(c *spot.Controller) {
	c.PrivateLifecycleLog = func(v spot.PrivateLifecycle) {
		lifecycleLogOnce.Do(func() {
			go func() {
				for value := range lifecycleLogQueue {
					if data, err := json.Marshal(value); err == nil {
						log.Printf("Sluicework private runner lifecycle %s", data)
					}
				}
			}()
		})
		queueLifecycle(lifecycleLogQueue, v)
	}
	c.PrivateHookGrantLog = func(v spot.HookGrantStatus) {
		if data, err := json.Marshal(v); err == nil {
			log.Printf("Sluicework private hook grant %s", data)
		}
	}
	c.PrivateHookDeliveryLog = func(v spot.PrivateHookDelivery) {
		if data, err := json.Marshal(v); err == nil {
			log.Printf("Sluicework private hook delivery %s", data)
		}
	}
	c.PrivateHookSnapshotLog = func(v spot.PrivateHookSnapshot) {
		if data, err := json.Marshal(v); err == nil {
			log.Printf("Sluicework private hook snapshot %s", data)
		}
	}
	c.PrivateHookCaptureLog = func(status spot.PrivateHookCapture) {
		encoded, err := json.Marshal(status)
		if err == nil {
			log.Printf("Sluicework private hook capture %s", encoded)
		}
	}
	c.PrivateHookLog = func(record spot.PrivateHookDiagnostic) {
		encoded, err := json.Marshal(record)
		if err == nil {
			log.Printf("Sluicework private hook diagnostic %s", encoded)
		}
	}
}

func (f *Fleet) CaptureDiagnostics(ctx context.Context) { f.Controller.CaptureDiagnostics(ctx) }
