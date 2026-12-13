package spot

import "errors"

type launchRejection struct{ reason string }

func (e launchRejection) Error() string { return "Spot launch rejected (" + e.reason + ")" }
func (e launchRejection) Unwrap() error { return ErrLaunchRejected }

// RejectLaunch excludes raw bootstrap and provider errors at this boundary.
func RejectLaunch(reason string) error {
	switch reason {
	case "bootstrap_invalid", "bootstrap_size", "image_validation", "network_validation":
	default:
		reason = "launch_rejected"
	}
	return launchRejection{reason: reason}
}
func launchRejectionReason(err error) string {
	var rejected launchRejection
	if errors.As(err, &rejected) {
		return rejected.reason
	}
	if errors.Is(err, ErrNoCapacity) {
		return "capacity_unavailable"
	}
	return "launch_rejected"
}
