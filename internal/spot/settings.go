// Package spot manages a bounded pool of single-job cloud runners.
package spot

import (
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"
)

const DefaultMaxConcurrent = 3
const NativeScopedLifecycleVersion = "native-lifecycle-v6"
const LegacyNativeScopedLifecycleVersion = "native-lifecycle-v5"
const NativeScopedImageVersion = "ubuntu24.04-native-lifecycle-v6"
const NativeWorkerLifecycleVersion = "native-lifecycle-v4"
const NativeLifecycleVersion = "native-lifecycle-v3"
const NativeLifecycleV1 = "native-lifecycle-v1"
const NativeLifecycleV2 = "native-lifecycle-v2"

const Variable = "SLUICEWORK_SPOT"
const DockerCapability = "docker-shell-v1"
const PreviousDockerImageVersion = "ubuntu24.04-docker29.10.1-v9"
const PreviousContainerImageVersion = "ubuntu24.04-docker29.10.1-actions-v18"
const LegacyDockerImageVersion = "ubuntu24.04-docker29.10.1-v10"
const DockerImageVersion = "ubuntu24.04-docker29.10.1-v11"
const LegacyContainerImageVersion = "ubuntu24.04-docker29.10.1-actions-v19"
const ContainerImageVersion = "ubuntu24.04-docker29.10.1-actions-v20"
const ContainerProfile = "x64-actions-containers"
const ContainerModes = "docker-job-v1,docker-service-v1,docker-action-v1"
const DockerVersion = "29.10.1"

var namePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,99}$`)
var repoPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$`)

type Profile struct {
	ContainerModes string `json:"containerModes,omitempty"`
	DockerVersion  string `json:"dockerVersion,omitempty"`
	RunnerVersion  string `json:"runnerVersion,omitempty"`
	Capability     string `json:"capability,omitempty"`
	ImageVersion   string `json:"imageVersion,omitempty"`
	Platform       string `json:"platform,omitempty"`
	ID             string `json:"id"`
	InstanceType   string `json:"instanceType"`
	CPUs           int    `json:"cpus"`
	MemoryMiB      int    `json:"memoryMiB"`
	MaxPrice       string `json:"maxPrice"`
}

func Profiles() []Profile {
	return []Profile{
		{ID: "small", InstanceType: "c6gd.medium", CPUs: 1, MemoryMiB: 2048, MaxPrice: "0.025"},
		{ID: "standard", InstanceType: "c8gn.large", CPUs: 2, MemoryMiB: 4096, MaxPrice: "0.06"},
		{ID: "memory", InstanceType: "m8g.large", CPUs: 2, MemoryMiB: 8192, MaxPrice: "0.08"},
		{ID: "x64-standard", Platform: "linux-x64", InstanceType: "c6i.large", CPUs: 2, MemoryMiB: 4096, MaxPrice: "0.06"},
		{ID: "x64-memory", Platform: "linux-x64", InstanceType: "m6i.large", CPUs: 2, MemoryMiB: 8192, MaxPrice: "0.08"},
		{ID: "x64-docker", DockerVersion: DockerVersion, RunnerVersion: "2.338.2", Platform: "linux-x64", Capability: DockerCapability, ImageVersion: DockerImageVersion, InstanceType: "c6i.large", CPUs: 2, MemoryMiB: 4096, MaxPrice: "0.06"},
		{ID: ContainerProfile, ContainerModes: ContainerModes, DockerVersion: DockerVersion, RunnerVersion: "2.338.2", Platform: "linux-x64", Capability: DockerCapability, ImageVersion: ContainerImageVersion, InstanceType: "c6i.large", CPUs: 2, MemoryMiB: 4096, MaxPrice: "0.06"},
	}
}
func CompatibleImageVersion(profile, version string) bool {
	switch profile {
	case "x64-docker":
		return version == DockerImageVersion || version == LegacyDockerImageVersion || version == PreviousDockerImageVersion
	case ContainerProfile:
		return version == ContainerImageVersion || version == LegacyContainerImageVersion || version == PreviousContainerImageVersion
	}
	return version == "" || version == NativeScopedImageVersion
}
func ProfileForVersion(id, version string) (Profile, error) {
	p, err := LookupProfile(id)
	if err != nil || !CompatibleImageVersion(id, version) {
		return Profile{}, errors.New("unsupported persisted runner image version")
	}
	p.ImageVersion = version
	return p, nil
}
func ValidPlatform(platform string) bool { return platform == "linux-arm64" || platform == "linux-x64" }
func validNativeLifecycleVersion(version string) bool {
	return version == NativeScopedLifecycleVersion || version == LegacyNativeScopedLifecycleVersion || version == NativeWorkerLifecycleVersion || version == NativeLifecycleVersion || version == NativeLifecycleV1 || version == NativeLifecycleV2
}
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
	Version        string `json:"version,omitempty"`
	ID             string `json:"id"`
	OwnerID        string `json:"ownerId"`
	RootDeviceName string `json:"rootDeviceName"`
}

type Infrastructure struct {
	StandardLifecycleDelivery bool                `json:"standardLifecycleDelivery,omitempty"`
	HookDiagnosticsDelivery   *HookDeliveryConfig `json:"hookDiagnosticsDelivery,omitempty"`
	WorkerLifecycleDelivery   bool                `json:"workerLifecycleDelivery,omitempty"`
	HookDiagnosticsConsole    bool                `json:"hookDiagnosticsConsole,omitempty"`
	ContainerImage            *Image              `json:"containerImage,omitempty"`
	DockerImage               *Image              `json:"dockerImage,omitempty"`
	Images                    map[string]Image    `json:"images,omitempty"`
	RegistrationScope         string              `json:"registrationScope,omitempty"`
	AccountID                 string              `json:"accountId"`
	RootDeviceName            string              `json:"rootDeviceName"`
	Region                    string              `json:"region"`
	ImageID                   string              `json:"imageId"`
	SubnetIDs                 []string            `json:"subnetIds"`
	SecurityGroupID           string              `json:"securityGroupId"`
	RunnerGroupID             int64               `json:"runnerGroupId"`
	ControlRepository         string              `json:"controlRepository"`
	VolumeGiB                 int                 `json:"volumeGiB"`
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

func (c Infrastructure) ImageForProfile(p Profile) (Image, error) {
	if p.Capability == "" {
		return c.ImageFor(p.ExecutionPlatform())
	}
	image := c.DockerImage
	if p.ID == ContainerProfile {
		image = c.ContainerImage
	}
	if p.Capability != DockerCapability || image == nil || !CompatibleImageVersion(p.ID, image.Version) {
		return Image{}, errors.New("configure the reviewed Docker image for the selected profile")
	}
	return *image, nil
}

func (c Infrastructure) Validate(approved []string) error {
	if c.HookDiagnosticsDelivery != nil {
		if err := c.HookDiagnosticsDelivery.Validate(c.AccountID, c.Region); err != nil {
			return err
		}
	}
	if (c.WorkerLifecycleDelivery || c.StandardLifecycleDelivery) && c.HookDiagnosticsDelivery == nil {
		return errors.New("worker lifecycle export requires private hook delivery configuration")
	}
	if (c.RegistrationScope != "" && c.RegistrationScope != "organization" && c.RegistrationScope != "repository") || (c.RegistrationScope == "repository" && c.RunnerGroupID != 0) {
		return errors.New("select organization groups or repository-scoped Spot registration")
	}
	if !regexp.MustCompile(`^[0-9]{12}$`).MatchString(c.AccountID) || !regexp.MustCompile(`^[a-z]{2}(?:-[a-z]+)+-[0-9]+$`).MatchString(c.Region) || !regexp.MustCompile(`^sg-[a-f0-9]{8,17}$`).MatchString(c.SecurityGroupID) || (c.RegistrationScope != "repository" && c.RunnerGroupID <= 0) || c.VolumeGiB < 16 || c.VolumeGiB > 128 || len(c.SubnetIDs) < 1 || len(c.SubnetIDs) > 6 {
		return errors.New("configure the Spot region, runner images, registration scope/group, public subnets and encrypted root volume")
	}
	for profile, i := range map[string]*Image{"x64-docker": c.DockerImage, ContainerProfile: c.ContainerImage} {
		if i != nil && (!CompatibleImageVersion(profile, i.Version) || i.OwnerID != c.AccountID || !regexp.MustCompile(`^ami-[a-f0-9]{8,17}$`).MatchString(i.ID) || i.RootDeviceName != "/dev/sda1" || c.VolumeGiB < 32) {
			return errors.New("Docker requires the selected reviewed account-owned x86-64 image and at least 32 GiB root storage")
		}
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
		if image.Version != "" && (image.Version != NativeScopedImageVersion || image.OwnerID != c.AccountID) {
			return errors.New("native runtime image requires its reviewed version and fleet owner")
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
	return Settings{Version: 1, BackendID: backend, MaxConcurrent: DefaultMaxConcurrent, QueueMinutes: 5, StartupMinutes: 10, RuntimeMinutes: 90, Repositories: map[string]string{}}
}
func (s Settings) Validate(backend string, approved []string) error {
	if s.Version != 1 || !namePattern.MatchString(backend) || s.BackendID != backend || s.MaxConcurrent < 0 || s.QueueMinutes < 1 || s.QueueMinutes > 30 || s.StartupMinutes < 1 || s.StartupMinutes > 15 || s.RuntimeMinutes < 15 || s.RuntimeMinutes > 180 || len(s.Repositories) > 10 {
		return errors.New("invalid Spot settings: select nonnegative concurrency and valid timeouts")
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
func (p Policy) Capability() string {
	profile, _ := LookupProfile(p.Profile)
	return profile.Capability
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

// ValidateContainerModes preserves comparable persisted Job/Profile records.
// CSV ordering is canonical, so retries cannot silently mutate the grant.
func ValidateContainerModes(profile, modes, names string) bool {
	if profile != ContainerProfile {
		return modes == "" && names == ""
	}
	if modes == "" {
		return false
	}
	selected := strings.Split(modes, ",")
	seen := map[string]bool{}
	previous := -1
	for _, mode := range selected {
		index := -1
		for i, allowed := range strings.Split(ContainerModes, ",") {
			if mode == allowed {
				index = i
			}
		}
		if index < 0 || index <= previous || seen[mode] {
			return false
		}
		previous = index
		seen[mode] = true
	}
	if names == "" {
		return !seen["docker-service-v1"]
	}
	if !seen["docker-service-v1"] {
		return false
	}
	aliases := strings.Split(names, ",")
	used := map[string]bool{}
	if len(aliases) > 8 {
		return false
	}
	for _, name := range aliases {
		if !regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,62}$`).MatchString(name) || used[name] {
			return false
		}
		used[name] = true
	}
	return true
}
