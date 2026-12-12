// Package publication conditionally admits releases from authenticated desired
// state. Provider adapters own authentication; manifests never contain commands.
package publication

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	_ "time/tzdata"
)

const MaxManifestBytes = 2 << 20
const MaxEntries = 10000
const Contract = 1

var ErrInvalid = errors.New("invalid publication metadata")
var ErrConflict = errors.New("publication state changed")
var ErrNotFound = errors.New("publication target not found")
var ErrNeedsReconcile = errors.New("publication requires verified reconciliation")
var ErrSourceMoved = errors.New("publication source moved before confirmation")
var name = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
var sha = regexp.MustCompile(`^[a-f0-9]{40}$`)
var digest = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
var branch = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)

type Target struct {
	Repository          string `json:"repository"`
	RepositoryID        int64  `json:"repositoryId"`
	Name                string `json:"target"`
	Branch              string `json:"ref"`
	Owner               string `json:"owner"`
	Timezone            string `json:"timezone"`
	HugoVersion         string `json:"hugoVersion"`
	TimezoneDataVersion string `json:"timezoneDataVersion"`
	Origin              string `json:"origin"`
	InventoryPath       string `json:"inventoryPath"`
	BuildWorkflow       string `json:"buildWorkflow"`
	ManifestWorkflow    string `json:"manifestWorkflow"`
	AutomationActorID   int64  `json:"automationActorId"`
	Enabled             bool   `json:"enabled"`
	DryRun              bool   `json:"dryRun"`
}

func (t Target) Key() string { return fmt.Sprintf("%d:%s", t.RepositoryID, t.Name) }
func (t Target) Validate() error {
	parts := strings.Split(t.Repository, "/")
	if len(parts) != 2 || !name.MatchString(parts[0]) || !name.MatchString(parts[1]) || t.RepositoryID <= 0 || !name.MatchString(t.Name) || !name.MatchString(t.Owner) || !branch.MatchString(t.Branch) || strings.Contains(t.Branch, "..") || strings.HasPrefix(t.Branch, "/") || t.AutomationActorID <= 0 {
		return ErrInvalid
	}
	for _, file := range []string{t.BuildWorkflow, t.ManifestWorkflow} {
		if !name.MatchString(file) || !strings.HasSuffix(file, ".yml") {
			return ErrInvalid
		}
	}
	if t.Timezone == "" || t.Timezone == "Local" || !name.MatchString(t.HugoVersion) || !name.MatchString(t.TimezoneDataVersion) {
		return ErrInvalid
	}
	if _, e := time.LoadLocation(t.Timezone); e != nil {
		return ErrInvalid
	}
	u, e := url.Parse(t.Origin)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || u.RawPath != "" {
		return ErrInvalid
	}
	return ValidPath(t.InventoryPath)
}

// ValidPath rejects encoded traversal too. A configured origin is never replaced
// by a path or redirect received from an artifact or a deployed inventory.
func ValidPath(value string) error {
	if len(value) == 0 || len(value) > 2048 || !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") || strings.ContainsAny(value, "\\?#\x00\r\n") {
		return ErrInvalid
	}
	decoded, e := url.PathUnescape(value)
	if e != nil || strings.ContainsAny(decoded, "\\?#\x00\r\n") || strings.HasPrefix(decoded, "//") {
		return ErrInvalid
	}
	for _, component := range strings.Split(decoded, "/") {
		if component == "." || component == ".." {
			return ErrInvalid
		}
	}
	if strings.TrimSuffix(path.Clean(decoded), "/") != strings.TrimSuffix(decoded, "/") {
		return ErrInvalid
	}
	return nil
}

type Entry struct {
	ContentID     string     `json:"contentId"`
	Language      string     `json:"language"`
	PublishAt     time.Time  `json:"publishAt"`
	ExpiresAt     *time.Time `json:"expiresAt,omitempty"`
	CanonicalPath string     `json:"canonicalPath"`
}

func (e Entry) Key(t Target) string {
	return Hash([]byte(fmt.Sprintf("%d\x00%s\x00%s\x00%s\x00%s", t.RepositoryID, t.Name, e.ContentID, e.Language, e.PublishAt.UTC().Format(time.RFC3339Nano))))
}
func (e Entry) valid() bool {
	return name.MatchString(e.ContentID) && name.MatchString(e.Language) && !e.PublishAt.IsZero() && (e.ExpiresAt == nil || e.ExpiresAt.After(e.PublishAt)) && ValidPath(e.CanonicalPath) == nil
}

type TimezoneProbe struct {
	At     time.Time `json:"at"`
	Offset string    `json:"offset"`
}
type Generator struct {
	TimezoneProbes      []TimezoneProbe `json:"timezoneProbes"`
	AdapterVersion      string          `json:"adapterVersion"`
	HugoVersion         string          `json:"hugoVersion"`
	TimezoneDataVersion string          `json:"timezoneDataVersion"`
}
type Manifest struct {
	SchemaVersion int       `json:"schemaVersion"`
	Repository    string    `json:"repository"`
	RepositoryID  int64     `json:"repositoryId"`
	Ref           string    `json:"ref"`
	Target        string    `json:"target"`
	SourceSHA     string    `json:"sourceSha"`
	Timezone      string    `json:"timezone"`
	GeneratedAt   time.Time `json:"generatedAt"`
	Generator     Generator `json:"generator"`
	Complete      bool      `json:"complete"`
	EntryCount    int       `json:"entryCount"`
	Entries       []Entry   `json:"entries"`
}

func Hash(raw []byte) string { h := sha256.Sum256(raw); return "sha256:" + hex.EncodeToString(h[:]) }

// Decode rejects duplicate keys, unknown fields and trailing objects. A signed
// producer is still required to supply structurally complete metadata.
func Decode(raw []byte, out any) error {
	if len(raw) > MaxManifestBytes || len(raw) == 0 {
		return ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	var value func() error
	value = func() error {
		tok, e := d.Token()
		if e != nil {
			return e
		}
		delim, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			keys := map[string]bool{}
			for d.More() {
				k, e := d.Token()
				if e != nil {
					return e
				}
				s, ok := k.(string)
				if !ok || keys[s] {
					return ErrInvalid
				}
				keys[s] = true
				if e = value(); e != nil {
					return e
				}
			}
		case '[':
			for d.More() {
				if e := value(); e != nil {
					return e
				}
			}
		default:
			return ErrInvalid
		}
		_, e = d.Token()
		return e
	}
	if e := value(); e != nil {
		return ErrInvalid
	}
	if _, e := d.Token(); e != io.EOF {
		return ErrInvalid
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if e := d.Decode(out); e != nil {
		return ErrInvalid
	}
	return nil
}
func ParseManifest(raw []byte, t Target) (Manifest, error) {
	var m Manifest
	if t.Validate() != nil || Decode(raw, &m) != nil || m.SchemaVersion != 1 || m.Repository != t.Repository || m.RepositoryID != t.RepositoryID || m.Ref != t.Branch || m.Target != t.Name || m.Timezone != t.Timezone || !sha.MatchString(m.SourceSHA) || m.GeneratedAt.IsZero() || !m.Complete || m.Entries == nil || len(m.Entries) > MaxEntries || m.EntryCount != len(m.Entries) || m.Generator.AdapterVersion != "1" || m.Generator.HugoVersion == "" || m.Generator.TimezoneDataVersion == "" {
		return m, ErrInvalid
	}
	if m.Generator.HugoVersion != t.HugoVersion || m.Generator.TimezoneDataVersion != t.TimezoneDataVersion || len(m.Generator.TimezoneProbes) < 2 || len(m.Generator.TimezoneProbes) > MaxEntries+2 {
		return m, ErrInvalid
	}
	location, _ := time.LoadLocation(t.Timezone)
	probed := map[string]bool{}
	for _, p := range m.Generator.TimezoneProbes {
		if p.At.IsZero() || p.At.In(location).Format("-07:00") != p.Offset {
			return m, errors.New("Hugo and scheduler timezone rules disagree")
		}
		probed[p.At.UTC().Format(time.RFC3339Nano)] = true
	}
	seen := map[string]bool{}
	for _, e := range m.Entries {
		key := e.ContentID + "\x00" + e.Language
		if !e.valid() || seen[key] || !probed[e.PublishAt.UTC().Format(time.RFC3339Nano)] {
			return m, ErrInvalid
		}
		seen[key] = true
	}
	return m, nil
}

type Provenance struct {
	RunID          int64  `json:"runId"`
	RunAttempt     int    `json:"runAttempt"`
	WorkflowSHA    string `json:"workflowSha"`
	ArtifactID     int64  `json:"artifactId"`
	ArtifactDigest string `json:"artifactDigest"`
}
type Snapshot struct {
	Raw        []byte     `json:"raw,omitempty"`
	Manifest   Manifest   `json:"manifest"`
	Digest     string     `json:"digest"`
	Generation int64      `json:"generation"`
	Provenance Provenance `json:"provenance"`
	AcceptedAt time.Time  `json:"acceptedAt"`
}
type Occurrence struct {
	PreviousEvidence []Evidence `json:"previousEvidence,omitempty"`
	Entry            Entry      `json:"entry"`
	Current          bool       `json:"current"`
	RetiredReason    string     `json:"retiredReason,omitempty"`
	Confirmed        *Evidence  `json:"confirmed,omitempty"`
}
type Intent struct {
	DispatchProtocol int       `json:"dispatchProtocol,omitempty"`
	DispatchPhase    string    `json:"dispatchPhase,omitempty"`
	Manual           bool      `json:"manual,omitempty"`
	ID               string    `json:"id"`
	Kind             string    `json:"kind"`
	SourceSHA        string    `json:"sourceSha"`
	CreatedAt        time.Time `json:"createdAt"`
	RunID            int64     `json:"runId,omitempty"`
	Dispatched       bool      `json:"dispatched"`
	CheckID          int64     `json:"checkId,omitempty"`
}
type Release struct {
	ConfirmationDeadline *time.Time `json:"confirmationDeadline,omitempty"`
	ID                   string     `json:"id"`
	Generation           int64      `json:"generation"`
	ManifestDigest       string     `json:"manifestDigest"`
	Boundary             time.Time  `json:"boundary"`
	Occurrences          []string   `json:"occurrences"`
	Attempts             []Intent   `json:"attempts"`
	NextAttemptAt        *time.Time `json:"nextAttemptAt,omitempty"`
	State                string     `json:"state"`
}

func (r Release) DueDigest() string {
	keys := slices.Clone(r.Occurrences)
	slices.Sort(keys)
	return Hash([]byte(strings.Join(keys, "\n")))
}

type Evidence struct {
	OperationKey    string    `json:"operationKey,omitempty"`
	Version         int       `json:"version"`
	RequestID       string    `json:"requestId"`
	Target          string    `json:"target"`
	SourceSHA       string    `json:"sourceSha"`
	WorkflowSHA     string    `json:"workflowSha"`
	WorkerRunID     int64     `json:"workerRunId"`
	ArtifactID      int64     `json:"artifactId"`
	ArtifactDigest  string    `json:"artifactDigest"`
	RenderedAt      time.Time `json:"renderedAt"`
	InventoryDigest string    `json:"inventoryDigest"`
	LiveRevision    string    `json:"liveRevision"`
	Generation      int64     `json:"generation"`
	ManifestDigest  string    `json:"manifestDigest"`
	DueDigest       string    `json:"dueDigest"`
}
type Inventory struct {
	SchemaVersion int       `json:"schemaVersion"`
	RepositoryID  int64     `json:"repositoryId"`
	Target        string    `json:"target"`
	SourceSHA     string    `json:"sourceSha"`
	RenderedAt    time.Time `json:"renderedAt"`
	Entries       []Entry   `json:"entries"`
}
type Outcome struct {
	AttemptsDetail []Intent  `json:"attemptsDetail,omitempty"`
	RequestID      string    `json:"requestId"`
	State          string    `json:"state"`
	At             time.Time `json:"at"`
	Attempts       int       `json:"attempts"`
}
type State struct {
	LastPublication  *Evidence             `json:"lastPublication,omitempty"`
	Target           Target                `json:"target"`
	Revision         int64                 `json:"revision"`
	Generation       int64                 `json:"generation"`
	Snapshot         *Snapshot             `json:"snapshot,omitempty"`
	History          []Snapshot            `json:"history,omitempty"`
	Occurrences      map[string]Occurrence `json:"occurrences"`
	Refresh          *Intent               `json:"refresh,omitempty"`
	Active           *Release              `json:"active,omitempty"`
	Recent           []Outcome             `json:"recent"`
	Status           string                `json:"status"`
	Issue            string                `json:"issue,omitempty"`
	NextDueAt        *time.Time            `json:"nextDueAt,omitempty"`
	NextWakeAt       *time.Time            `json:"nextWakeAt,omitempty"`
	RestoreRequired  bool                  `json:"restoreRequired"`
	RefreshRequested bool                  `json:"refreshRequested"`
	NoopCount        uint64                `json:"noopCount"`
}
type Summary struct {
	NoopCount        uint64     `json:"noopCount"`
	Target           Target     `json:"target"`
	Revision         int64      `json:"revision"`
	Generation       int64      `json:"generation"`
	Status           string     `json:"status"`
	Issue            string     `json:"issue,omitempty"`
	SourceSHA        string     `json:"sourceSha,omitempty"`
	AcceptedAt       *time.Time `json:"acceptedAt,omitempty"`
	NextDueAt        *time.Time `json:"nextDueAt,omitempty"`
	NextWakeAt       *time.Time `json:"nextWakeAt,omitempty"`
	Outstanding      int        `json:"outstanding"`
	DueCount         int        `json:"dueCount"`
	Active           *Release   `json:"active,omitempty"`
	Recent           []Outcome  `json:"recent"`
	RestoreRequired  bool       `json:"restoreRequired"`
	RefreshRequested bool       `json:"refreshRequested"`
}

func (s State) Summary() Summary {
	v := Summary{Target: s.Target, Revision: s.Revision, Generation: s.Generation, Status: s.Status, Issue: s.Issue, NextDueAt: s.NextDueAt, NextWakeAt: s.NextWakeAt, Active: s.Active, Recent: s.Recent, RestoreRequired: s.RestoreRequired}
	v.RefreshRequested = s.RefreshRequested
	v.NoopCount = s.NoopCount
	if s.Active != nil {
		copy := *s.Active
		v.DueCount = len(copy.Occurrences)
		copy.Occurrences = nil
		v.Active = &copy
	}
	if s.Snapshot != nil {
		v.SourceSHA = s.Snapshot.Manifest.SourceSHA
		v.AcceptedAt = &s.Snapshot.AcceptedAt
	}
	for _, o := range s.Occurrences {
		if o.Current && o.Confirmed == nil {
			v.Outstanding++
		}
	}
	return v
}
