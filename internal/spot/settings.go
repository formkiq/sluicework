// Package spot manages a bounded pool of single-job cloud runners.
package spot

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

const HardLimit = 3
const Variable = "SLUICEWORK_SPOT"

var namePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,99}$`)
var repoPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$`)

type Profile struct {
	Platform     string `json:"platform,omitempty"`
	ID           string `json:"id"`
	InstanceType string `json:"instanceType"`
	CPUs         int    `json:"cpus"`
	MemoryMiB    int    `json:"memoryMiB"`
	MaxPrice     string `json:"maxPrice"`
}

func Profiles() []Profile {
	return []Profile{{"", "small", "c6gd.medium", 1, 2048, "0.025"}, {"", "standard", "c8gn.large", 2, 4096, "0.06"}, {"linux-x64", "x64-standard", "c6i.large", 2, 4096, "0.06"}}
}
func ValidPlatform(platform string) bool { return platform == "linux-arm64" || platform == "linux-x64" }
func (p Profile) ExecutionPlatform() string {
	if p.Platform == "" {
		return "linux-arm64"
	}
	return p.Platform
}
func RunnerArch(platform string) string {
	if platform == "linux-x64" {
		return "x64"
	}
	return "arm64"
}
func LookupProfile(id string) (Profile, error) {
	for _, p := range Profiles() {
		if p.ID == id {
			return p, nil
		}
	}
	return Profile{}, errors.New("select a supported Linux runner profile")
}

type Image struct {
	ID             string `json:"id"`
	OwnerID        string `json:"ownerId"`
	RootDeviceName string `json:"rootDeviceName"`
}

type Infrastructure struct {
	Images            map[string]Image `json:"images,omitempty"`
	RegistrationScope string           `json:"registrationScope,omitempty"`
	AccountID         string           `json:"accountId"`
	RootDeviceName    string           `json:"rootDeviceName"`
	Region            string           `json:"region"`
	ImageID           string           `json:"imageId"`
	SubnetIDs         []string         `json:"subnetIds"`
	SecurityGroupID   string           `json:"securityGroupId"`
	RunnerGroupID     int64            `json:"runnerGroupId"`
	ControlRepository string           `json:"controlRepository"`
	VolumeGiB         int              `json:"volumeGiB"`
}

func (c Infrastructure) ImageFor(platform string) (Image, error) {
	if !ValidPlatform(platform) {
		return Image{}, errors.New("unsupported Spot execution platform")
	}
	if image, ok := c.Images[platform]; ok {
		return image, nil
	}
	if platform == "linux-arm64" && c.ImageID != "" {
		return Image{ID: c.ImageID, RootDeviceName: c.RootDeviceName}, nil
	}
	return Image{}, errors.New("no approved Spot image for the requested architecture")
}

func (c Infrastructure) Validate(approved []string) error {
	if (c.RegistrationScope != "" && c.RegistrationScope != "organization" && c.RegistrationScope != "repository") || (c.RegistrationScope == "repository" && c.RunnerGroupID != 0) {
		return errors.New("select organization groups or repository-scoped Spot registration")
	}
	if !regexp.MustCompile(`^[0-9]{12}$`).MatchString(c.AccountID) || !regexp.MustCompile(`^[a-z]{2}(?:-[a-z]+)+-[0-9]+$`).MatchString(c.Region) || !regexp.MustCompile(`^sg-[a-f0-9]{8,17}$`).MatchString(c.SecurityGroupID) || (c.RegistrationScope != "repository" && c.RunnerGroupID <= 0) || c.VolumeGiB < 16 || c.VolumeGiB > 128 || len(c.SubnetIDs) < 1 || len(c.SubnetIDs) > 6 {
		return errors.New("configure the Spot region, runner images, registration scope/group, public subnets and encrypted root volume")
	}
	if len(c.Images) > 2 || (len(c.Images) == 0 && c.ImageID == "") {
		return errors.New("configure at least one approved runner image")
	}
	if c.ImageID != "" && (!regexp.MustCompile(`^ami-[a-f0-9]{8,17}$`).MatchString(c.ImageID) || c.RootDeviceName != "/dev/sda1") {
		return errors.New("invalid legacy ARM64 image")
	}
	for platform, image := range c.Images {
		if !ValidPlatform(platform) || !regexp.MustCompile(`^ami-[a-f0-9]{8,17}$`).MatchString(image.ID) || (image.RootDeviceName != "/dev/sda1" && image.RootDeviceName != "/dev/xvda") || (image.OwnerID != c.AccountID && image.OwnerID != "099720109477") {
			return errors.New("configure an approved owner, architecture and EBS root for each image")
		}
	}
	allowed := false
	for _, r := range approved {
		if r == c.ControlRepository {
			allowed = true
		}
	}
	if !allowed {
		return errors.New("Spot control repository is outside the dispatcher allowlist")
	}
	seen := map[string]bool{}
	for _, id := range c.SubnetIDs {
		if !regexp.MustCompile(`^subnet-[a-f0-9]{8,17}$`).MatchString(id) || seen[id] {
			return errors.New("invalid or repeated Spot subnet")
		}
		seen[id] = true
	}
	return nil
}

type Settings struct {
	Version        int               `json:"version"`
	BackendID      string            `json:"backendId"`
	Enabled        bool              `json:"enabled"`
	MaxConcurrent  int               `json:"maxConcurrent"`
	QueueMinutes   int               `json:"queueMinutes"`
	StartupMinutes int               `json:"startupMinutes"`
	RuntimeMinutes int               `json:"runtimeMinutes"`
	Repositories   map[string]string `json:"repositories"`
}

func Defaults(backend string) Settings {
	return Settings{Version: 1, BackendID: backend, MaxConcurrent: HardLimit, QueueMinutes: 5, StartupMinutes: 10, RuntimeMinutes: 90, Repositories: map[string]string{}}
}
func (s Settings) Validate(backend string, approved []string) error {
	if s.Version != 1 || !namePattern.MatchString(backend) || s.BackendID != backend || s.MaxConcurrent < 0 || s.MaxConcurrent > HardLimit || s.QueueMinutes < 1 || s.QueueMinutes > 30 || s.StartupMinutes < 1 || s.StartupMinutes > 15 || s.RuntimeMinutes < 15 || s.RuntimeMinutes > 180 || len(s.Repositories) > 10 {
		return fmt.Errorf("invalid Spot settings: maximum concurrent runners must be between zero and %d", HardLimit)
	}
	allow := map[string]bool{}
	for _, r := range approved {
		allow[r] = true
	}
	for r, p := range s.Repositories {
		if !repoPattern.MatchString(r) || !allow[r] {
			return errors.New("Spot repository is outside the approved connection")
		}
		if _, e := LookupProfile(p); e != nil {
			return e
		}
	}
	return nil
}
func ParseSettings(raw string, backend string, approved []string) (Settings, error) {
	var s Settings
	if len(raw) > 16384 {
		return s, errors.New("Spot configuration is too large")
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&s); err != nil {
		return s, errors.New("invalid Spot configuration")
	}
	if d.Decode(&struct{}{}) != io.EOF {
		return s, errors.New("invalid Spot configuration")
	}
	return s, s.Validate(backend, approved)
}

type Policy struct {
	Platform       string `json:"platform,omitempty"`
	Profile        string `json:"profile"`
	QueueMinutes   int    `json:"queueMinutes"`
	StartupMinutes int    `json:"startupMinutes"`
	RuntimeMinutes int    `json:"runtimeMinutes"`
}

func (s Settings) Policy(repository string) *Policy {
	p, ok := s.Repositories[repository]
	if !s.Enabled || s.MaxConcurrent == 0 || !ok {
		return nil
	}
	return &Policy{Profile: p, QueueMinutes: s.QueueMinutes, StartupMinutes: s.StartupMinutes, RuntimeMinutes: s.RuntimeMinutes}
}
func (p Policy) ExecutionPlatform() string {
	profile, _ := LookupProfile(p.Profile)
	if p.Platform != "" {
		return p.Platform
	}
	return profile.ExecutionPlatform()
}
func (p Policy) Validate() error {
	profile, e := LookupProfile(p.Profile)
	if e != nil {
		return e
	}
	if !ValidPlatform(p.ExecutionPlatform()) || p.ExecutionPlatform() != profile.ExecutionPlatform() {
		return errors.New("Spot profile differs from the requested execution platform")
	}
	if p.QueueMinutes < 1 || p.QueueMinutes > 30 || p.StartupMinutes < 1 || p.StartupMinutes > 15 || p.RuntimeMinutes < 15 || p.RuntimeMinutes > 180 {
		return errors.New("invalid accepted Spot policy")
	}
	return nil
}
func (p Policy) QueueWindow() time.Duration { return time.Duration(p.QueueMinutes) * time.Minute }
