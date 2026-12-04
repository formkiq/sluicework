package spot

// PrivateLifecycle contains only fixed reasons and the opaque allocation key.
// It correlates VM observations with authenticated control-plane decisions.
// In particular a guest poweroff never establishes cancellation/interruption.
type PrivateLifecycle struct {
	Version      int    `json:"version"`
	AllocationID string `json:"allocationId"`
	Profile      string `json:"profile"`
	At           int64  `json:"at"`
	Event        string `json:"event"`
	Reason       string `json:"reason"`
}

func (c *Controller) lifecycle(a Allocation, event, reason string) {
	if c.PrivateLifecycleLog == nil || a.Spec.Profile.Capability != DockerCapability || (a.Spec.Profile.ID != "x64-docker" && a.Spec.Profile.ID != ContainerProfile) {
		return
	}
	switch reason {
	case "cleanup", "capacity_fallback", "job_finished", "github_cancelled", "lifetime_expired", "aws_interruption", "guest_shutdown", "external_shutdown", "unknown":
	default:
		reason = "unknown"
	}
	c.PrivateLifecycleLog(PrivateLifecycle{Version: 1, AllocationID: a.Spec.ClientToken, Profile: a.Spec.Profile.ID, At: c.now().UnixMilli(), Event: event, Reason: reason})
}
func (c *Controller) terminationObserved(a Allocation) {
	reason := "unknown"
	switch a.EndReason {
	case "Server.SpotInstanceShutdown", "Server.SpotInstanceTermination":
		reason = "aws_interruption"
	case "Client.InstanceInitiatedShutdown":
		reason = "guest_shutdown"
	case "Client.UserInitiatedShutdown":
		reason = "external_shutdown"
	}
	c.lifecycle(a, "termination_observed", reason)
}
