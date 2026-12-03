package spot

import (
	"errors"
	"regexp"
	"strings"
	"time"
)

// HookDeliveryConfig is trusted infrastructure configuration, never a job input.
// A nil value disables acknowledged delivery, independently of console export.
type HookDeliveryConfig struct {
	RoleARN     string `json:"roleArn"`
	LogGroupARN string `json:"logGroupArn"`
}

func (d HookDeliveryConfig) Validate(account, region string) error {
	if !regexp.MustCompile(`^arn:aws:iam::`+regexp.QuoteMeta(account)+`:role/[A-Za-z0-9_+=,.@/-]{1,128}$`).MatchString(d.RoleARN) ||
		!regexp.MustCompile(`^arn:aws:logs:`+regexp.QuoteMeta(region)+`:`+regexp.QuoteMeta(account)+`:log-group:[A-Za-z0-9_./#-]{1,512}$`).MatchString(d.LogGroupARN) {
		return errors.New("hook delivery requires an exact same-account role and existing regional private log group ARN")
	}
	return nil
}

// HookGrant is private bootstrap material, like JIT. It is persisted BEFORE
// RunInstances to keep EC2's idempotent launch payload identical after restart.
// Never include this in public allocations, checks, errors or process arguments.
type HookGrant struct {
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
	return g.Region == region && g.LogGroup == group && g.Stream == "sluicework-hooks/"+s.BackendID+"/"+s.ClientToken &&
		g.AllocationID == s.ClientToken && len(g.AccessKey) >= 16 && len(g.AccessKey) <= 128 && len(g.SecretKey) >= 16 && len(g.SecretKey) <= 128 &&
		len(g.SessionToken) >= 16 && len(g.SessionToken) <= 4096 && !g.Expires.Before(s.Expires) && !g.Expires.After(s.Expires.Add(5*time.Minute))
}

// HookGrantStatus is the only setup information eligible for private logging.
type HookGrantStatus struct {
	AllocationID string `json:"allocationId"`
	Status       string `json:"status"`
}
