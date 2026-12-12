package spot

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

var ErrConflict = errors.New("Spot fleet changed")
var ErrCapacity = errors.New("all Spot runner slots are reserved")
var ErrDisabled = errors.New("Spot runner admission is paused")
var ErrUncertain = errors.New("Spot launch outcome is not confirmed; reservation retained")

type Job struct {
	NativeQualification *NativeQualification `json:"nativeQualification,omitempty"`
	WorkerEvidence      bool                 `json:"workerEvidence,omitempty"`
	WorkflowFile        string               `json:"workflowFile,omitempty"`
	ContainerModes      string               `json:"containerModes,omitempty"`
	ServiceNames        string               `json:"serviceNames,omitempty"`
	Capability          string               `json:"capability,omitempty"`
	CapacityAttempt     int                  `json:"capacityAttempt,omitempty"`
	Platform            string               `json:"platform,omitempty"`
	ArtifactTarget      string               `json:"artifactTarget,omitempty"`
	Kind                string               `json:"kind"`
	ID                  string               `json:"id"`
	Repository          string               `json:"repository"`
	WorkflowRef         string               `json:"workflowRef"`
	WorkflowSHA         string               `json:"workflowSha"`
	SourceSHA           string               `json:"sourceSha"`
	RequestID           string               `json:"requestId"`
	Policy              Policy               `json:"policy"`
}
type Package struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

// LaunchSpec is persisted before RunInstances. Retries must reuse every field,
// especially ClientToken and SubnetID: EC2 idempotency is scoped to its AZ.
// JIT is a one-job secret and must never be included in receipts or admin output.
type LaunchSpec struct {
	NativeRuntimeVersion   int                 `json:"nativeRuntimeVersion,omitempty"`
	NativeLifecycleVersion string              `json:"nativeLifecycleVersion,omitempty"`
	HookDelivery           *HookDeliveryConfig `json:"hookDelivery,omitempty"`
	HookGrant              *HookGrant          `json:"hookGrant,omitempty"`
	HookDiagnosticsConsole bool                `json:"hookDiagnosticsConsole,omitempty"`
	ImageVersion           string              `json:"imageVersion,omitempty"`
	ImageOwnerID           string              `json:"imageOwnerId,omitempty"`
	RegistrationScope      string              `json:"registrationScope,omitempty"`
	RootDeviceName         string              `json:"rootDeviceName"`
	ClientToken            string              `json:"clientToken"`
	Name                   string              `json:"name"`
	Label                  string              `json:"label"`
	BackendID              string              `json:"backendId"`
	Job                    Job                 `json:"job"`
	Profile                Profile             `json:"profile"`
	ImageID                string              `json:"imageId"`
	SubnetID               string              `json:"subnetId"`
	SecurityGroupID        string              `json:"securityGroupId"`
	VolumeGiB              int                 `json:"volumeGiB"`
	Expires                time.Time           `json:"expires"`
	Package                Package             `json:"package"`
	JIT                    string              `json:"jit"`
}
type Allocation struct {
	InterruptedAt        time.Time `json:"interruptedAt,omitempty"`
	HookGrantPrepared    bool      `json:"hookGrantPrepared,omitempty"`
	DiagnosticsScheduled bool      `json:"diagnosticsScheduled,omitempty"`
	// StartupFailureConfirmed is private evidence from an authenticated EC2
	// observation while booting, separate from whether cooldown was recorded.
	StartupFailureConfirmed bool       `json:"startupFailureConfirmed,omitempty"`
	StartupFailed           bool       `json:"startupFailed,omitempty"`
	Spec                    LaunchSpec `json:"spec"`
	State                   string     `json:"state"`
	Created                 time.Time  `json:"created"`
	RunnerID                int64      `json:"runnerId,omitempty"`
	InstanceID              string     `json:"instanceId,omitempty"`
	LaunchUncertain         bool       `json:"launchUncertain,omitempty"`
	EndReason               string     `json:"endReason,omitempty"`
}
type State struct {
	DiagnosticPolls map[string]DiagnosticPoll `json:"diagnosticPolls,omitempty"`
	ImageCooldowns  map[string]time.Time      `json:"imageCooldowns,omitempty"`
	Version         int64                     `json:"version"`
	Allocations     map[string]Allocation     `json:"allocations"`
}

// Store atomically saves the whole bounded fleet, so concurrent admissions
// cannot exceed the global cap. Occupied records have no TTL.
type Store interface {
	Load(context.Context) (State, error)
	Save(context.Context, *State) error
}
type PublicAllocation struct {
	InterruptedAt  time.Time `json:"interruptedAt,omitempty"`
	ContainerModes string    `json:"containerModes,omitempty"`
	DockerVersion  string    `json:"dockerVersion,omitempty"`
	Capability     string    `json:"capability,omitempty"`
	ImageVersion   string    `json:"imageVersion,omitempty"`
	Platform       string    `json:"platform"`
	ID             string    `json:"id"`
	State          string    `json:"state"`
	Profile        string    `json:"profile"`
	InstanceType   string    `json:"instanceType"`
	InstanceID     string    `json:"instanceId,omitempty"`
	RunnerID       int64     `json:"runnerId,omitempty"`
	Label          string    `json:"label"`
	Created        time.Time `json:"created"`
	Expires        time.Time `json:"expires"`
	EndReason      string    `json:"endReason,omitempty"`
}

func (a Allocation) Public() PublicAllocation {
	return PublicAllocation{InterruptedAt: a.InterruptedAt, ContainerModes: a.Spec.Job.ContainerModes, DockerVersion: a.Spec.Profile.DockerVersion, Capability: a.Spec.Profile.Capability, ImageVersion: a.Spec.ImageVersion, Platform: a.Spec.Profile.ExecutionPlatform(), ID: a.Spec.Job.ID, State: a.State, Profile: a.Spec.Profile.ID, InstanceType: a.Spec.Profile.InstanceType, InstanceID: a.InstanceID, RunnerID: a.RunnerID, Label: a.Spec.Label, Created: a.Created, Expires: a.Spec.Expires, EndReason: a.EndReason}
}
func (j Job) ExecutionPlatform() string {
	if j.Platform != "" {
		return j.Platform
	}
	return j.Policy.ExecutionPlatform()
}
func cloneState(s State) State {
	b, _ := json.Marshal(s)
	var n State
	_ = json.Unmarshal(b, &n)
	if n.Allocations == nil {
		n.Allocations = map[string]Allocation{}
	}
	return n
}

// Validate rejects mutated persisted bootstrap inputs before an EC2 call.
func (s LaunchSpec) ValidateIdentity() error {
	if err := s.validateQualification(); err != nil {
		return err
	}
	if s.NativeRuntimeVersion < 0 || s.NativeRuntimeVersion > 1 || s.NativeRuntimeVersion != 0 && (s.NativeLifecycleVersion != "" || s.Profile.Capability != "") {
		return errors.New("invalid trial native runtime revision")
	}

	if s.NativeLifecycleVersion != "" && (!validNativeLifecycleVersion(s.NativeLifecycleVersion) || s.Profile.Capability != "") {
		return errors.New("invalid native supervisor revision")
	}
	if s.HookDelivery != nil {
		parts := strings.Split(s.HookDelivery.LogGroupARN, ":")
		if len(parts) != 7 || s.HookDelivery.Validate(parts[4], parts[3]) != nil || (s.Profile.Capability != DockerCapability && s.NativeRuntimeVersion != 1 && !validNativeLifecycleVersion(s.NativeLifecycleVersion)) || (s.HookDelivery.CredentialMode != ScopedSessionDelivery && s.Job.Policy.RuntimeMinutes > 55) {
			return errors.New("invalid acknowledged hook delivery allocation")
		}
	}
	if s.HookGrant != nil && (s.HookDelivery == nil || !s.HookGrant.Valid(s)) {
		return errors.New("invalid private hook delivery grant")
	}

	if s.HookDiagnosticsConsole && s.Profile.ID != ContainerProfile {
		return errors.New("hook console diagnostics require the Actions container profile")
	}
	if s.RegistrationScope != "" && s.RegistrationScope != "organization" && s.RegistrationScope != "repository" {
		return errors.New("invalid persisted Spot registration scope")
	}
	p, e := ProfileForVersion(s.Profile.ID, s.ImageVersion)
	if e != nil || p != s.Profile || s.ImageVersion != p.ImageVersion || (p.Capability != "" && (s.VolumeGiB < 32 || s.ImageOwnerID == "")) || s.Profile.ExecutionPlatform() != s.Job.ExecutionPlatform() || !validJob(s.Job) || !namePattern.MatchString(s.BackendID) || !namePattern.MatchString(s.Name) || s.Name != s.Label || !strings.HasPrefix(s.Name, "sluicework-spot-") || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(s.ClientToken) || !regexp.MustCompile(`^ami-[a-f0-9]{8,17}$`).MatchString(s.ImageID) || !regexp.MustCompile(`^subnet-[a-f0-9]{8,17}$`).MatchString(s.SubnetID) || !regexp.MustCompile(`^sg-[a-f0-9]{8,17}$`).MatchString(s.SecurityGroupID) || (s.RootDeviceName != "/dev/sda1" && s.RootDeviceName != "/dev/xvda") || (s.ImageOwnerID != "" && !regexp.MustCompile(`^[0-9]{12}$`).MatchString(s.ImageOwnerID)) || s.VolumeGiB < 16 || s.VolumeGiB > 128 || s.Expires.IsZero() {
		return errors.New("invalid persisted Spot launch specification")
	}
	if (s.NativeLifecycleVersion == NativeScopedLifecycleVersion || s.NativeLifecycleVersion == LegacyNativeScopedLifecycleVersion) && (s.HookDelivery == nil || s.HookDelivery.CredentialMode != ScopedSessionDelivery) {
		return errors.New("scoped native runtime requires scoped-session delivery")
	}
	if s.NativeLifecycleVersion == NativeScopedLifecycleVersion && (s.ImageVersion != NativeScopedImageVersion || s.ImageOwnerID == "") {
		return errors.New("native v6 requires its reviewed runtime image")
	}
	if s.HookDelivery != nil && s.HookDelivery.CredentialMode == ScopedSessionDelivery {
		if s.Profile.Capability == "" && s.NativeLifecycleVersion != NativeScopedLifecycleVersion && s.NativeLifecycleVersion != LegacyNativeScopedLifecycleVersion || s.Profile.Capability != "" && s.ImageVersion != DockerImageVersion && s.ImageVersion != ContainerImageVersion {
			return errors.New("full-lifetime delivery requires the versioned native runtime or rebuilt Docker image")
		}
	}
	return nil
}
func (s LaunchSpec) Validate() error {
	if err := s.ValidateIdentity(); err != nil {
		return err
	}
	if !approvedPackageFor(s.Package, s.Job.ExecutionPlatform()) || s.Profile.RunnerVersion != "" && !strings.HasSuffix(s.Package.URL, "-"+s.Profile.RunnerVersion+".tar.gz") || len(s.JIT) == 0 || len(s.JIT) > 8192 {
		return errors.New("invalid one-job runner package or grant")
	}
	if _, e := base64.StdEncoding.DecodeString(s.JIT); e != nil {
		return errors.New("invalid one-job runner grant")
	}
	return nil
}
