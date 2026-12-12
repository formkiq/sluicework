package githubqueue

import (
	"errors"
	"sluicework/internal/spot"
	"strings"
)

// Execution is trusted dispatcher configuration, never a workflow input.
// Once accepted it is persisted with the request, independently of artifact target.
type Execution struct {
	RunnerLossRetry       *RunnerLossRetryPolicy `json:"runnerLossRetry,omitempty"`
	ContainerCapabilities []string               `json:"containerCapabilities,omitempty"`
	ServiceNames          []string               `json:"serviceNames,omitempty"`
	Capability            string                 `json:"capability,omitempty"`
	Platform              string                 `json:"platform"`
	SpotProfile           string                 `json:"spotProfile,omitempty"`
	SpotQueueMinutes      int                    `json:"spotQueueMinutes,omitempty"`
	ArtifactTarget        string                 `json:"artifactTarget,omitempty"`
}

func (e Execution) Validate() error {
	if e.RunnerLossRetry != nil && (e.RunnerLossRetry.SpotQueueMinutes < 1 || e.RunnerLossRetry.SpotQueueMinutes > 30) {
		return errors.New("runner loss retry requires a bounded 1–30 minute Spot placement window")
	}
	if !spot.ValidateContainerModes(e.SpotProfile, strings.Join(e.ContainerCapabilities, ","), strings.Join(e.ServiceNames, ",")) {
		return errors.New("select approved container capabilities and ordered service names for the container profile")
	}
	if !spot.ValidPlatform(e.Platform) || e.SpotQueueMinutes < 0 || e.SpotQueueMinutes > 30 || (e.ArtifactTarget != "" && !namePattern.MatchString(e.ArtifactTarget)) {
		return errors.New("invalid trusted execution platform, capacity window or artifact target")
	}
	if e.Capability != "" && (e.Capability != spot.DockerCapability || e.Platform != "linux-x64" || (e.SpotProfile != "x64-docker" && e.SpotProfile != spot.ContainerProfile)) {
		return errors.New("Docker requires the trusted native x86-64 Docker profile")
	}
	if e.SpotProfile != "" {
		p, err := spot.LookupProfile(e.SpotProfile)
		if err != nil || p.ExecutionPlatform() != e.Platform {
			return errors.New("Spot profile architecture differs from the trusted execution platform")
		}
	}
	return nil
}
func resolvedExecution(repo Repository, coordinator Coordinator) (*Execution, error) {
	if repo.Execution == nil && coordinator.Execution == nil {
		return nil, nil
	}
	e := Execution{Platform: repo.CloudPlatform}
	for _, override := range []*Execution{repo.Execution, coordinator.Execution} {
		if override == nil {
			continue
		}
		if override.RunnerLossRetry != nil {
			p := *override.RunnerLossRetry
			e.RunnerLossRetry = &p
		}
		if override.ContainerCapabilities != nil {
			e.ContainerCapabilities = append([]string(nil), override.ContainerCapabilities...)
		}
		if override.ServiceNames != nil {
			e.ServiceNames = append([]string(nil), override.ServiceNames...)
		}
		if override.Capability != "" {
			e.Capability = override.Capability
		}
		if override.Platform != "" {
			e.Platform = override.Platform
		}
		if override.SpotProfile != "" {
			e.SpotProfile = override.SpotProfile
		}
		if override.SpotQueueMinutes != 0 {
			e.SpotQueueMinutes = override.SpotQueueMinutes
		}
		if override.ArtifactTarget != "" {
			e.ArtifactTarget = override.ArtifactTarget
		}
	}
	return &e, e.Validate()
}

func snapshotExecution(r *Request) error {
	if r.Policy.Execution == nil {
		return nil
	}
	e := *r.Policy.Execution
	if e.RunnerLossRetry != nil {
		p := *e.RunnerLossRetry
		e.RunnerLossRetry = &p
	}
	e.ContainerCapabilities = append([]string(nil), e.ContainerCapabilities...)
	e.ServiceNames = append([]string(nil), e.ServiceNames...)
	if err := e.Validate(); err != nil {
		return err
	}
	if e.SpotProfile == "" {
		if r.Policy.Spot != nil {
			p, _ := spot.LookupProfile(r.Policy.Spot.Profile)
			if p.ExecutionPlatform() == e.Platform {
				e.SpotProfile = p.ID
			}
		}
		if e.SpotProfile == "" {
			e.SpotProfile = map[string]string{"linux-arm64": "standard", "linux-x64": "x64-standard"}[e.Platform]
		}
	}
	profile, err := spot.LookupProfile(e.SpotProfile)
	if err != nil {
		return err
	}
	e.Capability = profile.Capability
	if e.SpotQueueMinutes == 0 {
		e.SpotQueueMinutes = 5
		if r.Policy.Spot != nil {
			e.SpotQueueMinutes = r.Policy.Spot.QueueMinutes
		}
	}
	if r.Policy.Spot != nil {
		p := *r.Policy.Spot
		p.Profile, p.Platform, p.QueueMinutes = e.SpotProfile, e.Platform, e.SpotQueueMinutes
		r.Policy.Spot = &p
	}
	r.Policy.Execution = &e
	r.Policy.Cloud.Platform = e.Platform
	if r.Policy.Primary.Platform == "linux" && r.Policy.Primary.Label == "self-hosted" {
		r.Policy.Primary.Platform = e.Platform
	}
	return nil
}

func executionMatches(r Request, target Target) bool {
	return r.Policy.Execution == nil || (r.Policy.Execution.Capability == "" && r.Policy.Execution.Platform == target.Platform)
}
