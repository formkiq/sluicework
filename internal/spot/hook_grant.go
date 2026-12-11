package spot

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

// HookDeliveryConfig is trusted infrastructure configuration, never a job input.
// A nil value disables acknowledged delivery, independently of console export.
const ScopedSessionDelivery = "scoped-session-v1"
const HookDeliveryMargin = 2 * time.Minute

// Request transit may move STS's credential expiration a few seconds past our
// clock. The session policy's absolute DateLessThan bound remains authoritative.
const HookGrantResponseTolerance = 5 * time.Second

type HookDeliveryConfig struct {
	CredentialMode string `json:"credentialMode,omitempty"`
	RoleARN        string `json:"roleArn"`
	LogGroupARN    string `json:"logGroupArn"`
}

func (d HookDeliveryConfig) Validate(account, region string) error {
	if d.CredentialMode != "" && d.CredentialMode != ScopedSessionDelivery {
		return errors.New("unsupported lifecycle credential mode")
	}
	roleValid := d.RoleARN == "" && d.CredentialMode == ScopedSessionDelivery
	if d.CredentialMode == "" {
		roleValid = regexp.MustCompile(`^arn:aws:iam::` + regexp.QuoteMeta(account) + `:role/[A-Za-z0-9_+=,.@/-]{1,128}$`).MatchString(d.RoleARN)
	}
	if !roleValid || !regexp.MustCompile(`^arn:aws:logs:`+regexp.QuoteMeta(region)+`:`+regexp.QuoteMeta(account)+`:log-group:[A-Za-z0-9_./#-]{1,512}$`).MatchString(d.LogGroupARN) {
		return errors.New("hook delivery requires an exact private group and either a same-account legacy role or scoped-session-v1 without roleArn")
	}
	return nil
}

// HookGrant is private bootstrap material, like JIT. It is persisted BEFORE
// RunInstances to keep EC2's idempotent launch payload identical after restart.
// Never include this in public allocations, checks, errors or process arguments.
type HookGrant struct {
	Version      int       `json:"version,omitempty"`
	Binding      string    `json:"binding,omitempty"`
	IssuedAt     time.Time `json:"issuedAt,omitzero"`
	BoundUntil   time.Time `json:"boundUntil,omitzero"`
	Region       string    `json:"region"`
	LogGroup     string    `json:"logGroup"`
	Stream       string    `json:"stream"`
	AllocationID string    `json:"allocationId"`
	AccessKey    string    `json:"accessKey"`
	SecretKey    string    `json:"secretKey"`
	SessionToken string    `json:"sessionToken"`
	Expires      time.Time `json:"expires"`
}

func (g HookGrant) Valid(s LaunchSpec) bool {
	if s.HookDelivery == nil {
		return false
	}
	parts := strings.Split(s.HookDelivery.LogGroupARN, ":")
	if len(parts) != 7 || parts[5] != "log-group" {
		return false
	}
	region := parts[3]
	group := parts[6]
	lifetime := !g.Expires.Before(s.Expires) && !g.Expires.After(s.Expires.Add(5*time.Minute)) && g.Version == 0 && g.Binding == "" && g.IssuedAt.IsZero() && g.BoundUntil.IsZero()
	if s.HookDelivery.CredentialMode == ScopedSessionDelivery {
		lifetime = g.Version == 2 && g.Binding == HookBinding(s) && !g.IssuedAt.IsZero() && g.IssuedAt.Before(s.Expires) && g.BoundUntil.Equal(s.Expires.Truncate(time.Second).Add(HookDeliveryMargin)) && !g.Expires.Before(g.BoundUntil) && !g.Expires.After(g.BoundUntil.Add(HookGrantResponseTolerance)) && g.Expires.Sub(g.IssuedAt) <= 182*time.Minute+HookGrantResponseTolerance
	}
	return lifetime && g.Region == region && g.LogGroup == group && g.Stream == "sluicework-hooks/"+s.BackendID+"/"+s.ClientToken &&
		g.AllocationID == s.ClientToken && len(g.AccessKey) >= 16 && len(g.AccessKey) <= 128 && len(g.SecretKey) >= 16 && len(g.SecretKey) <= 128 &&
		len(g.SessionToken) >= 16 && len(g.SessionToken) <= 4096
}

// HookGrantStatus is the only setup information eligible for private logging.
type HookGrantStatus struct {
	AllocationID string `json:"allocationId"`
	Status       string `json:"status"`
}

// Context is immutable allocation identity, not caller-selected refresh state.
// Whole-lifetime credentials need no worker refresh or new network service.
func HookContext(s LaunchSpec) map[string]any {
	return map[string]any{"version": 2, "allocationId": s.ClientToken, "backendId": s.BackendID, "imageId": s.ImageID, "imageVersion": s.ImageVersion, "nativeRuntimeVersion": s.NativeRuntimeVersion, "nativeLifecycleVersion": s.NativeLifecycleVersion, "profile": s.Profile.ID, "expires": s.Expires.Unix(), "allocationExpires": s.Expires.UTC().Format(time.RFC3339Nano)}
}
func HookBinding(s LaunchSpec) string {
	b, _ := json.Marshal(HookContext(s))
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
