package spot

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

type Instance struct {
	ID, State, Reason string
	Owned             bool
	InterruptedAt     time.Time
}

func Interrupted(reason string) bool {
	return reason == "Server.SpotInstanceShutdown" || reason == "Server.SpotInstanceTermination"
}

type Runner struct {
	ID           int64
	Online, Busy bool
	Labels       []string
}
type ManagedInstance struct {
	Instance
	Token string
}
type Registration struct {
	ID      int64
	JIT     string
	Package Package
}
type Cloud interface {
	Launch(context.Context, LaunchSpec) (string, error)
	Inspect(context.Context, string) (Instance, error)
	Terminate(context.Context, string) error
	Inventory(context.Context) ([]ManagedInstance, error)
}
type Registrations interface {
	Create(context.Context, string, string, string, string, string) (Registration, error)
	Find(context.Context, string, string) (Runner, bool, error)
	Get(context.Context, string, int64) (Runner, bool, error)
	Remove(context.Context, string, int64) error
}

// A rejected launch is a definitive response proving no instance was created.
// Only the first response may clear its reservation; an earlier uncertain call
// always requires idempotent reconciliation with the original launch spec.
var ErrLaunchRejected = errors.New("Spot capacity request was rejected")
var ErrRegistrationRejected = errors.New("Spot runner registration was rejected before creation")
var ErrImageCooldown = errors.New("runner image is in startup cooldown")

const ImageStartupCooldown = 5 * time.Minute

var ErrUnavailable = errors.New("Spot runner could not become available")

// ErrStartupFailed is also unavailable, but only reports a confirmed failure of
// a launched VM before readiness. A timeout or infrastructure termination alone
// does not establish instance-side failure.
var ErrStartupFailed = fmt.Errorf("%w: confirmed VM startup failure", ErrUnavailable)
var ErrNoCapacity = errors.New("requested Spot architecture has no capacity")

func observeTermination(a Allocation, instance Instance, now time.Time) Allocation {
	// The reviewed bootstrap powers off from the guest on startup failure.
	// API shutdown, AWS errors, missing/unknown reasons and the independent
	// lifetime shutdown are not evidence of an image/bootstrap failure. Never
	// infer startup failure after the allocation has become ready or is retiring.
	a.StartupFailureConfirmed = instance.Owned && instance.ID == a.InstanceID &&
		a.InstanceID != "" && !a.LaunchUncertain && a.State == "booting" &&
		instance.State == "terminated" && instance.Reason == "Client.InstanceInitiatedShutdown" && now.Before(a.Spec.Expires)
	a.State, a.EndReason = "terminated", instance.Reason
	if Interrupted(instance.Reason) && !instance.InterruptedAt.IsZero() && !instance.InterruptedAt.Before(a.Created) && !instance.InterruptedAt.After(now) {
		a.InterruptedAt = instance.InterruptedAt
	}
	return a
}

func terminatedStartupError(a Allocation) error {
	if a.StartupFailureConfirmed && a.State == "terminated" && a.InstanceID != "" && !a.LaunchUncertain && a.EndReason == "Client.InstanceInitiatedShutdown" {
		return ErrStartupFailed
	}
	return ErrUnavailable
}

type Controller struct {
	PrivateLifecycleLog    func(PrivateLifecycle)
	PrivateHookGrantLog    func(HookGrantStatus)
	PrivateHookLog         func(PrivateHookDiagnostic)
	PrivateHookDeliveryLog func(PrivateHookDelivery)
	PrivateHookSnapshotLog func(PrivateHookSnapshot)
	PrivateHookCaptureLog  func(PrivateHookCapture)
	BackendID              string
	Infrastructure         Infrastructure
	Approved               []string
	Store                  Store
	Cloud                  Cloud
	Runners                Registrations
	Settings               Settings
	Now                    func() time.Time
	mu                     sync.Mutex
	inventoryBlocked       bool
}

func (c *Controller) now() time.Time {
	if c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}
func (c *Controller) Validate() error {
	if !namePattern.MatchString(c.BackendID) || c.Store == nil || c.Cloud == nil || c.Runners == nil {
		return errors.New("incomplete Spot controller")
	}
	if err := c.Infrastructure.Validate(c.Approved); err != nil {
		return err
	}
	return c.Settings.Validate(c.BackendID, c.Approved)
}
func (c *Controller) SetSettings(s Settings) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := s.Validate(c.BackendID, c.Approved); e != nil {
		return e
	}
	c.Settings = s
	return nil
}
func validJob(j Job) bool {
	if q := j.NativeQualification; q != nil && (q.Validate() != nil || q.RequestID != j.ID || q.SourceSHA != j.SourceSHA || q.WorkflowSHA != j.WorkflowSHA || !j.WorkerEvidence || (j.Policy.Profile != "x64-standard" && j.Policy.Profile != "x64-memory")) {
		return false
	}
	file := j.WorkflowFile
	if file == "" {
		file = "sluicework-build.yml"
	}
	if !namePattern.MatchString(file) || !strings.HasSuffix(file, ".yml") {
		return false
	}
	return ValidateContainerModes(j.Policy.Profile, j.ContainerModes, j.ServiceNames) && j.Capability == j.Policy.Capability() && j.CapacityAttempt >= 0 && j.CapacityAttempt <= 1000 && j.ExecutionPlatform() == j.Policy.ExecutionPlatform() && (j.ArtifactTarget == "" || namePattern.MatchString(j.ArtifactTarget)) && namePattern.MatchString(j.Kind) && namePattern.MatchString(j.ID) && repoPattern.MatchString(j.Repository) && regexp.MustCompile(`^[a-f0-9]{40}$`).MatchString(j.WorkflowSHA) && regexp.MustCompile(`^[a-f0-9]{40}$`).MatchString(j.SourceSHA) && regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,180}$`).MatchString(j.RequestID) && strings.HasPrefix(j.WorkflowRef, j.Repository+"/.github/workflows/"+file+"@refs/heads/") && !strings.ContainsAny(j.WorkflowRef, "\r\n\x00") && !strings.Contains(j.WorkflowRef, "..") && j.Policy.Validate() == nil
}
func approvedPackage(p Package) bool { return approvedPackageFor(p, "linux-arm64") }
func approvedPackageFor(p Package, platform string) bool {
	u, e := url.Parse(p.URL)
	return ValidPlatform(platform) && e == nil && u.Scheme == "https" && u.Host == "github.com" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && regexp.MustCompile(`^/actions/runner/releases/download/v[0-9]+\.[0-9]+\.[0-9]+/actions-runner-linux-`+RunnerArch(platform)+`-[0-9]+\.[0-9]+\.[0-9]+\.tar\.gz$`).MatchString(u.Path) && regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(p.SHA256)
}
func (c *Controller) reserve(ctx context.Context, j Job) (Allocation, error) {
	if !validJob(j) {
		return Allocation{}, errors.New("invalid source-bound Spot request")
	}
	allow := false
	for _, r := range c.Approved {
		if r == j.Repository {
			allow = true
		}
	}
	if !allow {
		return Allocation{}, errors.New("Spot repository is not approved")
	}
	for tries := 0; tries < 8; tries++ {
		state, e := c.Store.Load(ctx)
		if e != nil {
			return Allocation{}, e
		}
		if a, ok := state.Allocations[j.ID]; ok {
			// PR #21 trial records predate the explicit evidence selector. Their
			// original payload is immutable; the new selector cannot retrofit it.
			expected := j
			if a.Spec.NativeRuntimeVersion == 1 && !a.Spec.Job.WorkerEvidence {
				expected.WorkerEvidence = false
			}
			if !sameJob(a.Spec.Job, expected) {
				return Allocation{}, errors.New("Spot reservation belongs to another source or policy")
			}
			return a, nil
		}
		if j.WorkerEvidence && (!c.Infrastructure.WorkerLifecycleDelivery || c.Infrastructure.HookDiagnosticsDelivery == nil) {
			return Allocation{}, errors.New("worker evidence requires explicit private lifecycle configuration")
		}
		if c.inventoryBlocked {
			return Allocation{}, ErrUncertain
		}
		if !c.Settings.Enabled || c.Settings.MaxConcurrent == 0 {
			return Allocation{}, ErrDisabled
		}
		if len(state.Allocations) >= c.Settings.MaxConcurrent {
			return Allocation{}, ErrCapacity
		}
		profile, e := LookupProfile(j.Policy.Profile)
		if e != nil {
			return Allocation{}, e
		}
		image, e := c.Infrastructure.ImageForProfile(profile)
		if e != nil {
			return Allocation{}, ErrUnavailable
		}
		profile, e = ProfileForVersion(profile.ID, image.Version)
		if e != nil {
			return Allocation{}, e
		}
		if c.now().Before(state.ImageCooldowns[image.ID]) {
			return Allocation{}, ErrImageCooldown
		}
		token := AllocationToken(c.BackendID, j)
		digest, _ := hex.DecodeString(token)
		now := c.now()
		spec := LaunchSpec{HookDiagnosticsConsole: c.Infrastructure.HookDiagnosticsConsole && profile.ID == ContainerProfile, ImageVersion: image.Version, ClientToken: token, Name: "sluicework-spot-" + token[:24], Label: "sluicework-spot-" + token[:24], BackendID: c.BackendID, Job: j, Profile: profile, ImageID: image.ID, ImageOwnerID: image.OwnerID, RootDeviceName: image.RootDeviceName, SubnetID: c.Infrastructure.SubnetIDs[int(digest[0])%len(c.Infrastructure.SubnetIDs)], SecurityGroupID: c.Infrastructure.SecurityGroupID, VolumeGiB: c.Infrastructure.VolumeGiB, Expires: now.Add(time.Duration(j.Policy.RuntimeMinutes) * time.Minute)}
		if profile.Capability == "" {
			spec.NativeLifecycleVersion = NativeLifecycleVersion
			if j.WorkerEvidence && c.Infrastructure.WorkerLifecycleDelivery {
				spec.NativeLifecycleVersion = NativeWorkerLifecycleVersion
			}
		}
		skipStandardDelivery := false
		if c.Infrastructure.HookDiagnosticsDelivery != nil && (profile.ID == ContainerProfile || (c.Infrastructure.WorkerLifecycleDelivery && (profile.ID == "x64-docker" || j.WorkerEvidence)) || (profile.ID == "x64-standard" && c.Infrastructure.StandardLifecycleDelivery)) {
			if j.Policy.RuntimeMinutes > 55 && c.Infrastructure.HookDiagnosticsDelivery.CredentialMode != ScopedSessionDelivery {
				if profile.ID != "x64-standard" || j.WorkerEvidence {
					return Allocation{}, errors.New("acknowledged hook delivery requires runtime of at most 55 minutes; longer grants need a reviewed refresh protocol")
				}
				// A diagnostic trial must not reject unrelated long-running
				// native routes or silently shorten their configured lifetime.
				skipStandardDelivery = true
			} else {
				config := *c.Infrastructure.HookDiagnosticsDelivery
				spec.HookDelivery = &config
				if config.CredentialMode == ScopedSessionDelivery {
					if profile.Capability == "" {
						if image.Version != NativeScopedImageVersion || image.OwnerID != c.Infrastructure.AccountID {
							return Allocation{}, errors.New("full-lifetime native delivery requires the reviewed account-owned runtime image")
						}
						spec.NativeLifecycleVersion = NativeScopedLifecycleVersion
					}
					if profile.Capability != "" && profile.ImageVersion != DockerImageVersion && profile.ImageVersion != ContainerImageVersion {
						return Allocation{}, errors.New("full-lifetime delivery requires a rebuilt reviewed Docker image")
					}
				}
			}
		}
		a := Allocation{Spec: spec, State: "reserved", Created: now}
		a.Spec.RegistrationScope = c.Infrastructure.RegistrationScope
		if state.Allocations == nil {
			state.Allocations = map[string]Allocation{}
		}
		state.Allocations[j.ID] = a
		if e = c.Store.Save(ctx, &state); errors.Is(e, ErrConflict) {
			continue
		} else if e != nil {
			return Allocation{}, e
		}
		if skipStandardDelivery && c.PrivateHookGrantLog != nil {
			c.PrivateHookGrantLog(HookGrantStatus{AllocationID: a.Spec.ClientToken, Status: "skipped_runtime_limit"})
		}
		return a, nil
	}
	return Allocation{}, ErrConflict
}
func (c *Controller) update(ctx context.Context, a Allocation) error {
	for n := 0; n < 8; n++ {
		s, e := c.Store.Load(ctx)
		if e != nil {
			return e
		}
		old, ok := s.Allocations[a.Spec.Job.ID]
		if !ok || old.Spec.ClientToken != a.Spec.ClientToken {
			return ErrConflict
		}
		s.Allocations[a.Spec.Job.ID] = a
		if a.InstanceID != "" && a.Spec.HookDiagnosticsConsole && (a.State == "booting" || a.State == "ready" || s.DiagnosticPolls[a.InstanceID].AllocationID == a.Spec.Job.ID) {
			if c.prepareDiagnostic(&s, &a) {
				a.DiagnosticsScheduled = true
				s.Allocations[a.Spec.Job.ID] = a
			}
		}
		if e = c.Store.Save(ctx, &s); errors.Is(e, ErrConflict) {
			continue
		}
		return e
	}
	return ErrConflict
}
func (c *Controller) forget(ctx context.Context, a Allocation) error {
	for n := 0; n < 8; n++ {
		s, e := c.Store.Load(ctx)
		if e != nil {
			return e
		}
		old, ok := s.Allocations[a.Spec.Job.ID]
		if !ok {
			return nil
		}
		if old.Spec.ClientToken != a.Spec.ClientToken {
			return ErrConflict
		}
		delete(s.Allocations, a.Spec.Job.ID)
		if e = c.Store.Save(ctx, &s); errors.Is(e, ErrConflict) {
			continue
		}
		return e
	}
	return ErrConflict
}

// Ensure requires the queue's global lease. EC2 retries reuse the immutable
// persisted spec. GitHub worker dispatch remains the queue's separate operation.
func (c *Controller) Ensure(ctx context.Context, j Job) (PublicAllocation, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.Validate(); e != nil {
		return PublicAllocation{}, false, e
	}
	a, e := c.reserve(ctx, j)
	if e != nil {
		return PublicAllocation{}, false, e
	}
	if a.InstanceID == "" && !a.LaunchUncertain && !c.now().Before(a.Created.Add(time.Duration(j.Policy.StartupMinutes)*time.Minute)) {
		return a.Public(), false, ErrUnavailable
	}
	if !c.now().Before(a.Spec.Expires) {
		return a.Public(), false, ErrUnavailable
	}
	if (!c.Settings.Enabled || c.Settings.MaxConcurrent == 0) && (a.State == "reserved" || a.State == "registered") {
		a.State = "rejected"
		a.EndReason = "admission-paused"
		if err := c.update(ctx, a); err != nil {
			return a.Public(), false, err
		}
		return a.Public(), false, ErrDisabled
	}
	if (!c.Settings.Enabled || c.Settings.MaxConcurrent == 0) && a.LaunchUncertain {
		return a.Public(), false, ErrUncertain
	}
	if a.State == "registration-unknown" || a.State == "registering" {
		runner, found, e := c.Runners.Find(ctx, a.Spec.Job.Repository, a.Spec.Name)
		if e != nil {
			return a.Public(), false, e
		}
		if !found {
			return a.Public(), false, ErrUncertain
		}
		if runner.Busy {
			return a.Public(), false, ErrUncertain
		}
		// No launch is possible before JIT has been durably saved.
		if e = c.Runners.Remove(ctx, a.Spec.Job.Repository, runner.ID); e != nil {
			return a.Public(), false, e
		}
		a.State = "reserved"
		a.RunnerID = 0
		if e = c.update(ctx, a); e != nil {
			return a.Public(), false, e
		}
	}
	// Whole-lifetime preflight is mandatory before registration or stream/VM
	// creation. A persisted successful grant is reused after every restart.
	if a.State == "reserved" && a.Spec.HookDelivery != nil && a.Spec.HookDelivery.CredentialMode == ScopedSessionDelivery && !a.HookGrantPrepared {
		issuer, ok := c.Cloud.(interface {
			PrepareHookGrant(context.Context, LaunchSpec) (*HookGrant, error)
		})
		if !ok {
			return a.Public(), false, errors.New("full-lifetime lifecycle credential provider is unavailable")
		}
		setup, cancel := context.WithTimeout(ctx, 2*time.Second)
		grant, err := issuer.PrepareHookGrant(setup, a.Spec)
		cancel()
		if err != nil || grant == nil || !grant.Valid(a.Spec) {
			return a.Public(), false, fmt.Errorf("%w: full-lifetime diagnostics require a temporary AWS session covering the original runtime plus delivery margin", ErrUnavailable)
		}
		a.Spec.HookGrant = grant
		a.HookGrantPrepared = true
		if err := c.update(ctx, a); err != nil {
			return a.Public(), false, err
		}
		if c.PrivateHookGrantLog != nil {
			c.PrivateHookGrantLog(HookGrantStatus{AllocationID: a.Spec.ClientToken, Status: "prepared"})
		}
	}
	if a.State == "reserved" {
		a.State = "registering"
		if e = c.update(ctx, a); e != nil {
			return a.Public(), false, e
		}
		grant, err := c.Runners.Create(ctx, a.Spec.Job.Repository, a.Spec.Name, a.Spec.Label, a.Spec.Job.ExecutionPlatform(), a.Spec.Profile.RunnerVersion)
		if err != nil {
			a.State = "registration-unknown"
			if errors.Is(err, ErrRegistrationRejected) {
				a.State = "rejected"
				a.EndReason = "runner-package-unavailable"
			}
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			_ = c.update(cleanup, a)
			cancel()
			if a.State == "rejected" {
				return a.Public(), false, ErrUnavailable
			}
			return a.Public(), false, errors.New("Spot runner registration could not be confirmed")
		}
		a.RunnerID = grant.ID
		if grant.ID <= 0 || len(grant.JIT) == 0 || len(grant.JIT) > 8192 || !approvedPackageFor(grant.Package, a.Spec.Job.ExecutionPlatform()) || (a.Spec.Profile.RunnerVersion != "" && !strings.HasSuffix(grant.Package.URL, "-"+a.Spec.Profile.RunnerVersion+".tar.gz")) {
			if grant.ID > 0 {
				_ = c.Runners.Remove(ctx, a.Spec.Job.Repository, grant.ID)
			}
			a.State = "rejected"
			a.EndReason = "invalid-runner-package"
			_ = c.update(ctx, a)
			return a.Public(), false, ErrUnavailable
		}
		a.RunnerID = grant.ID
		a.Spec.JIT = grant.JIT
		a.Spec.Package = grant.Package
		a.State = "registered"
		if e = c.update(ctx, a); e != nil {
			return a.Public(), false, e
		}
	}
	// Optional credentials are created and saved before the immutable launch
	// intent. Setup failure disables this delivery attempt, never the worker.
	if a.State == "registered" && a.Spec.HookDelivery != nil && !a.HookGrantPrepared {
		a.HookGrantPrepared = true
		if issuer, ok := c.Cloud.(interface {
			PrepareHookGrant(context.Context, LaunchSpec) (*HookGrant, error)
		}); ok {
			setup, cancel := context.WithTimeout(ctx, 2*time.Second)
			grant, err := issuer.PrepareHookGrant(setup, a.Spec)
			cancel()
			if err == nil && grant != nil && grant.Valid(a.Spec) {
				a.Spec.HookGrant = grant
			}
		}
		if err := c.update(ctx, a); err != nil {
			return a.Public(), false, err
		}
		if c.PrivateHookGrantLog != nil {
			status := "unavailable"
			if a.Spec.HookGrant != nil {
				status = "prepared"
			}
			c.PrivateHookGrantLog(HookGrantStatus{AllocationID: a.Spec.ClientToken, Status: status})
		}
	}
	if c.inventoryBlocked && (a.State == "registered" || a.State == "launching") {
		return a.Public(), false, ErrUncertain
	}
	if a.State == "registered" || a.State == "launching" {
		first := a.State == "registered"
		a.State = "launching"
		a.LaunchUncertain = true
		if e = c.update(ctx, a); e != nil {
			return a.Public(), false, e
		}
		id, err := c.Cloud.Launch(ctx, a.Spec)
		if err != nil {
			if first && errors.Is(err, ErrLaunchRejected) {
				a.State = "rejected"
				a.LaunchUncertain = false
				a.EndReason = "launch-rejected"
				if errors.Is(err, ErrNoCapacity) {
					a.EndReason = "capacity-unavailable"
				}
				_ = c.update(ctx, a)
				c.lifecycle(a, "launch_rejected", launchRejectionReason(err))
				if errors.Is(err, ErrNoCapacity) {
					return a.Public(), false, ErrNoCapacity
				}
				return a.Public(), false, ErrUnavailable
			}
			return a.Public(), false, ErrUncertain
		}
		if !regexp.MustCompile(`^i-[a-f0-9]{8,17}$`).MatchString(id) {
			return a.Public(), false, ErrUncertain
		}
		a.InstanceID = id
		a.LaunchUncertain = false
		a.State = "booting"
		if e = c.update(ctx, a); e != nil {
			return a.Public(), false, e
		}
	}
	if a.State == "terminated" {
		return a.Public(), false, terminatedStartupError(a)
	}
	if a.State == "rejected" || a.State == "terminating" {
		return a.Public(), false, ErrUnavailable
	}
	if a.InstanceID == "" {
		return a.Public(), false, ErrUncertain
	}
	instance, e := c.Cloud.Inspect(ctx, a.InstanceID)
	if e != nil {
		return a.Public(), false, e
	}
	if !instance.Owned || instance.ID != a.InstanceID {
		return a.Public(), false, errors.New("Spot instance ownership could not be authenticated")
	}
	if instance.State == "terminated" {
		a = observeTermination(a, instance, c.now())
		c.terminationObserved(a)
		if e = c.update(ctx, a); e != nil {
			return a.Public(), false, e
		}
		return a.Public(), false, terminatedStartupError(a)
	}
	if c.now().After(a.Created.Add(time.Duration(j.Policy.StartupMinutes)*time.Minute)) && a.State != "ready" {
		// A runner that stays offline may be blocked by infrastructure or network
		// failure. Retire it, but do not blame the AMI without guest-side evidence.
		return a.Public(), false, ErrUnavailable
	}
	if instance.State != "running" {
		return a.Public(), false, nil
	}
	runner, found, e := c.Runners.Get(ctx, a.Spec.Job.Repository, a.RunnerID)
	if e != nil {
		return a.Public(), false, e
	}
	if !found || !runner.Online || runner.Busy {
		return a.Public(), false, nil
	}
	matches := map[string]bool{}
	for _, v := range runner.Labels {
		matches[strings.ToLower(v)] = true
	}
	arch := RunnerArch(a.Spec.Job.ExecutionPlatform())
	if !matches[strings.ToLower(a.Spec.Label)] || !matches["self-hosted"] || !matches["linux"] || !matches[arch] || matches[map[string]string{"x64": "arm64", "arm64": "x64"}[arch]] {
		return a.Public(), false, errors.New("Spot runner does not match its reserved labels")
	}
	a.State = "ready"
	if e = c.update(ctx, a); e != nil {
		return a.Public(), false, e
	}
	return a.Public(), true, nil
}

// Retire only releases a slot after positive termination (or a definitively
// rejected launch), and after its one-job GitHub registration is gone.
func (c *Controller) Retire(ctx context.Context, id string) (bool, error) {
	return c.RetireWithReason(ctx, id, "cleanup")
}

// RetireWithReason adds private evidence without any additional store or network
// operations ahead of termination. It does not authorize or alter retirement.
func (c *Controller) RetireWithReason(ctx context.Context, id, reason string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, e := c.Store.Load(ctx)
	if e != nil {
		return false, e
	}
	a, ok := s.Allocations[id]
	if !ok {
		return true, nil
	}
	if a.LaunchUncertain {
		return false, ErrUncertain
	}
	// A persisted terminal state is positive, authenticated EC2 evidence.
	// EC2 can age a terminated instance out of DescribeInstances; IDs never revive.
	if a.InstanceID != "" && a.State != "terminated" {
		v, e := c.Cloud.Inspect(ctx, a.InstanceID)
		if e != nil {
			return false, e
		}
		if !v.Owned || v.ID != a.InstanceID {
			return false, errors.New("refusing to terminate an unowned instance")
		}
		c.scheduleDiagnostics(ctx, &a)
		if v.State != "terminated" {
			a.State = "terminating"
			if e = c.update(ctx, a); e != nil {
				return false, e
			}
			c.lifecycle(a, "termination_requested", reason)
			if e = c.Cloud.Terminate(ctx, a.InstanceID); e != nil {
				return false, e
			}
			return false, nil
		}
		a.State = "terminated"
		a.EndReason = v.Reason
		c.terminationObserved(a)
		if e = c.update(ctx, a); e != nil {
			return false, e
		}
	}
	c.scheduleDiagnostics(ctx, &a)
	if a.State == "registering" || a.State == "registration-unknown" {
		runner, found, e := c.Runners.Find(ctx, a.Spec.Job.Repository, a.Spec.Name)
		if e != nil {
			return false, e
		}
		if found {
			a.RunnerID = runner.ID
		}
	}
	if a.RunnerID > 0 {
		runner, found, e := c.Runners.Get(ctx, a.Spec.Job.Repository, a.RunnerID)
		if e != nil {
			return false, e
		}
		if found {
			if runner.Busy {
				return false, nil
			}
			if e = c.Runners.Remove(ctx, a.Spec.Job.Repository, a.RunnerID); e != nil {
				return false, e
			}
		}
	}
	err := c.forget(ctx, a)
	if err == nil {
		c.lifecycle(a, "retirement_completed", reason)
	}
	return true, err
}

// Reconcile runs even if GitHub discovery fails, ensuring lifetime limits do
// not depend on workflow availability. Uncertain launches keep their slots.
func (c *Controller) Reconcile(ctx context.Context) error {
	c.mu.Lock()
	state, e := c.Store.Load(ctx)
	if e == nil {
		inventory, err := c.Cloud.Inventory(ctx)
		c.inventoryBlocked = err != nil
		if err != nil {
			e = err
		} else {
			known := map[string]bool{}
			for id, a := range state.Allocations {
				matches := []ManagedInstance{}
				for _, v := range inventory {
					if v.Owned && v.Token == a.Spec.ClientToken {
						matches = append(matches, v)
						known[v.ID] = true
					}
				}
				if len(matches) > 1 {
					c.inventoryBlocked = true
					e = ErrUncertain
					continue
				}
				if len(matches) == 1 && a.InstanceID == "" && a.LaunchUncertain {
					a.InstanceID = matches[0].ID
					a.LaunchUncertain = false
					a.State = "booting"
					if err := c.update(ctx, a); err != nil {
						e = err
						continue
					}
					state.Allocations[id] = a
				}
			}
			for _, v := range inventory {
				if v.Owned && v.State != "terminated" && !known[v.ID] {
					c.inventoryBlocked = true
					if err := c.Cloud.Terminate(ctx, v.ID); err != nil {
						e = err
					}
				}
			}
		}
	}
	c.mu.Unlock()
	if e != nil {
		return e
	}
	var errs []error
	for id, a := range state.Allocations {
		if a.State == "terminating" {
			if _, err := c.Retire(ctx, id); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		if !c.now().Before(a.Spec.Expires) && a.InstanceID != "" && a.State != "terminated" {
			c.mu.Lock()
			c.scheduleDiagnostics(ctx, &a)
			c.mu.Unlock()
			// Retain the receipt until the queue has observed the worker result. Killing
			// a VM must never erase evidence needed to distinguish an interruption.
			c.lifecycle(a, "termination_requested", "lifetime_expired")
			if err := c.Cloud.Terminate(ctx, a.InstanceID); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
func (c *Controller) Status(ctx context.Context) ([]PublicAllocation, error) {
	s, e := c.Store.Load(ctx)
	if e != nil {
		return nil, e
	}
	r := []PublicAllocation{}
	for _, a := range s.Allocations {
		r = append(r, a.Public())
	}
	return r, nil
}

func (c *Controller) Policy(repository string) *Policy {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Settings.Policy(repository)
}

// Observe refreshes only public lifecycle data; it never starts another VM.
func (c *Controller) Observe(ctx context.Context, id string) (PublicAllocation, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, e := c.Store.Load(ctx)
	if e != nil {
		return PublicAllocation{}, false, e
	}
	a, ok := s.Allocations[id]
	if !ok {
		return PublicAllocation{}, false, nil
	}
	refreshReason := a.State == "terminated" && (a.EndReason == "" || (Interrupted(a.EndReason) && a.InterruptedAt.IsZero()))
	if a.InstanceID != "" && (a.State != "terminated" || refreshReason) {
		v, e := c.Cloud.Inspect(ctx, a.InstanceID)
		if e != nil {
			// Reason enrichment is best-effort after positive termination. Keep
			// that evidence if EC2 ages out the instance or a read fails.
			if refreshReason {
				return a.Public(), true, nil
			}
			return a.Public(), true, e
		}
		if !v.Owned || v.ID != a.InstanceID {
			return a.Public(), true, errors.New("Spot instance ownership changed")
		}
		if v.State == "terminated" && (!refreshReason || v.Reason != "") {
			a = observeTermination(a, v, c.now())
			c.terminationObserved(a)
			if e = c.update(ctx, a); e != nil {
				return a.Public(), true, e
			}
		}
	}
	if a.InstanceID != "" && a.State != "terminated" && a.State != "terminating" && a.RunnerID > 0 {
		runner, found, e := c.Runners.Get(ctx, a.Spec.Job.Repository, a.RunnerID)
		if e != nil {
			return a.Public(), true, e
		}
		if found && runner.Busy && a.State != "running" {
			a.State = "running"
			if e = c.update(ctx, a); e != nil {
				return a.Public(), true, e
			}
		}
	}

	return a.Public(), true, nil
}

// RecordStartupFailure persists an AMI-wide cooldown before its failed allocation
// is retired. Existing allocations remain observable; only new launches wait.
// The key comes from the original immutable spec, never current configuration.
func (c *Controller) RecordStartupFailure(ctx context.Context, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for tries := 0; tries < 8; tries++ {
		state, err := c.Store.Load(ctx)
		if err != nil {
			return err
		}
		allocation, found := state.Allocations[id]
		if !found || allocation.StartupFailed || !errors.Is(terminatedStartupError(allocation), ErrStartupFailed) {
			return nil
		}
		now := c.now()
		for image, until := range state.ImageCooldowns {
			if !now.Before(until) {
				delete(state.ImageCooldowns, image)
			}
		}
		if state.ImageCooldowns == nil {
			state.ImageCooldowns = map[string]time.Time{}
		}
		image := allocation.Spec.ImageID
		if len(state.ImageCooldowns) >= 64 && state.ImageCooldowns[image].IsZero() {
			return errors.New("runner image cooldown inventory exceeds its bound")
		}
		until := now.Add(ImageStartupCooldown)
		if until.After(state.ImageCooldowns[image]) {
			state.ImageCooldowns[image] = until
		}
		allocation.StartupFailed = true
		state.Allocations[id] = allocation
		if err = c.Store.Save(ctx, &state); errors.Is(err, ErrConflict) {
			continue
		} else {
			return err
		}
	}
	return ErrConflict
}
