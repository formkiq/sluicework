package personalworkspace

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Publication is private runtime state, never a task definition or permission to
// run commands from a model's report. Only the local owner can publish its patch.
type Publication struct {
	Version         int    `json:"version"`
	ID              string `json:"id"`
	Repository      string `json:"repository"`
	SourceSHA       string `json:"sourceSha"`
	TaskDigest      string `json:"taskDigest"`
	AccountIdentity string `json:"accountIdentity"`
	PatchSHA256     string `json:"patchSha256"`
	Title           string `json:"title"`
	Body            string `json:"body"`
	Phase           string `json:"phase"`
	Commit          string `json:"commit,omitempty"`
	PRURL           string `json:"prUrl,omitempty"`
}

type taskResult struct {
	Outcome string `json:"outcome"`
	Report  string `json:"report"`
	Title   string `json:"title"`
	Body    string `json:"body"`
}

const resultSchema = `{"type":"object","additionalProperties":false,"required":["outcome","report","title","body"],"properties":{"outcome":{"type":"string","enum":["no_changes","publication_pending","blocked","failed"]},"report":{"type":"string"},"title":{"type":"string"},"body":{"type":"string"}}}`

var hashPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
var commitPattern = regexp.MustCompile(`^[a-f0-9]{40}$`)
var publicationIDPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

func decodePrivate(path string, limit int64, value any) error {
	b, err := privateRead(path, limit)
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(value) != nil || d.Decode(&struct{}{}) != io.EOF {
		return errors.New("invalid private publication data")
	}
	return nil
}

func sha(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }

// Git used for publication never loads the model checkout's config, hooks,
// external filters, pager or credential helpers. GitHub's credential helper is
// selected explicitly for the trusted, fixed HTTPS destination only.
func publicationEnv() []string {
	var env []string
	for _, e := range os.Environ() {
		key, _, _ := strings.Cut(e, "=")
		if strings.HasPrefix(key, "GIT_") || key == "GH_REPO" || key == "GH_HOST" || key == "GH_DEBUG" || key == "GH_PAGER" || key == "PAGER" {
			continue
		}
		env = append(env, e)
	}
	return append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GH_HOST=github.com", "GH_PAGER=cat")
}

func commandOutput(ctx context.Context, env []string, binary string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout = &boundedWriter{out: &out, remaining: 8 << 20}
	// Provider errors can contain URLs or credentials. Do not return raw stderr.
	cmd.Stderr = io.Discard
	if err := subprocess(ctx, cmd); err != nil {
		return nil, fmt.Errorf("%s operation failed; no raw provider output retained: %w", filepath.Base(binary), err)
	}
	return out.Bytes(), nil
}

func gitOutput(ctx context.Context, gitDir, work string, args ...string) ([]byte, error) {
	base := []string{"--no-pager", "--no-optional-locks", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "core.attributesFile=/dev/null", "-c", "core.autocrlf=false"}
	if gitDir != "" {
		base = append(base, "--git-dir="+gitDir)
	}
	if work != "" {
		// apply and pathspecs also use Git's current directory. --work-tree
		// alone is insufficient and can write relative to the caller's cwd.
		base = append(base, "-C", work, "--work-tree="+work)
	}
	return commandOutput(ctx, publicationEnv(), "git", append(base, args...)...)
}

func clonePublication(ctx context.Context, repository, destination string) error {
	if !repositoryPattern.MatchString(repository) {
		return errors.New("invalid publication repository")
	}
	gh, err := exec.LookPath("gh")
	if err != nil {
		return errors.New("install and sign in to GitHub CLI before publication")
	}
	gh, err = filepath.Abs(gh)
	if err != nil {
		return err
	}
	helper := "!" + "'" + strings.ReplaceAll(gh, "'", "'\\''") + "' auth git-credential"
	_, err = gitOutput(ctx, "", "", "-c", "credential.helper=", "-c", "credential.https://github.com.helper="+helper, "clone", "--template=", "--depth=1", "--single-branch", "--branch=main", "--", "https://github.com/"+repository+".git", destination)
	return err
}

// This independent index/config is captured before untrusted task execution.
// Later snapshots do not execute the task's .git hooks or clean/smudge filters.
func prepareBaseline(ctx context.Context, dir string) (string, error) {
	work := filepath.Join(dir, "repository")
	baseline := filepath.Join(dir, "baseline.git")
	if _, err := gitOutput(ctx, "", "", "clone", "--template=", "--bare", "--no-hardlinks", "--", work, baseline); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(baseline, "config"), []byte("[core]\nrepositoryformatversion = 0\nbare = false\n"), 0600); err != nil {
		return "", err
	}
	b, err := gitOutput(ctx, baseline, work, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	source := strings.TrimSpace(string(b))
	if !commitPattern.MatchString(source) {
		return "", errors.New("invalid source revision")
	}
	_, err = gitOutput(ctx, baseline, work, "read-tree", source)
	return source, err
}

func safeChange(work, name string) error {
	if name == "" || filepath.IsAbs(name) || strings.ContainsAny(name, "\\\x00\r\n\t") {
		return errors.New("unsupported publication path")
	}
	for _, ch := range name {
		if ch < 32 || ch == 127 {
			return errors.New("control character in publication path")
		}
	}
	parts := strings.Split(name, "/")
	path := work
	for index, part := range parts {
		if part == "" || part == "." || part == ".." || strings.EqualFold(part, ".git") {
			return errors.New("unsafe publication path")
		}
		path = filepath.Join(path, part)
		i, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if i.Mode()&os.ModeSymlink != 0 || (!i.IsDir() && !i.Mode().IsRegular()) || i.Size() > 2<<20 {
			return errors.New("publication changes require small regular files without symlink parents")
		}
		if index == len(parts)-1 && !i.Mode().IsRegular() {
			return errors.New("directory or submodule changes require manual review")
		}
	}
	return nil
}

func snapshotPatch(ctx context.Context, dir, source string) ([]byte, error) {
	baseline, work := filepath.Join(dir, "baseline.git"), filepath.Join(dir, "repository")
	if i, err := os.Lstat(work); err != nil || !i.IsDir() {
		return nil, errors.New("unsafe retained checkout")
	}
	names, err := gitOutput(ctx, baseline, work, "ls-files", "--modified", "--deleted", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	paths := strings.Split(strings.TrimSuffix(string(names), "\x00"), "\x00")
	if len(paths) > 128 {
		return nil, errors.New("too many changed files for a publication retry")
	}
	for _, name := range paths {
		if name != "" {
			if err := safeChange(work, name); err != nil {
				return nil, err
			}
		}
	}
	if _, err := gitOutput(ctx, baseline, work, "add", "-A", "--", "."); err != nil {
		return nil, err
	}
	patch, err := gitOutput(ctx, baseline, work, "diff", "--cached", "--binary", "--no-ext-diff", "--no-textconv", "--no-renames", source, "--")
	if len(patch) >= 8<<20 {
		return nil, errors.New("publication patch exceeds limit; checkout retained")
	}
	return patch, err
}

func finishTask(ctx context.Context, approved Approved, dir, source string) error {
	var result taskResult
	if err := decodePrivate(filepath.Join(dir, "result.json"), 160<<10, &result); err != nil {
		return errors.New("task result is missing or malformed; checkout retained for local review")
	}
	if result.Report == "" || len(result.Report) > 128<<10 {
		return errors.New("invalid task report; checkout retained")
	}
	if err := os.WriteFile(filepath.Join(dir, "report.md"), []byte(result.Report), 0600); err != nil {
		return err
	}
	patch, err := snapshotPatch(ctx, dir, source)
	if err != nil {
		return err
	}
	if result.Outcome == "no_changes" && len(patch) == 0 {
		return os.RemoveAll(filepath.Join(dir, "repository"))
	}
	if len(patch) > 0 {
		if err := os.WriteFile(filepath.Join(dir, "publication.patch"), patch, 0600); err != nil {
			return err
		}
		id := make([]byte, 16)
		if _, err := rand.Read(id); err != nil {
			return err
		}
		p := Publication{Version: 1, ID: hex.EncodeToString(id), Repository: approved.Task.Repository, SourceSHA: source, TaskDigest: approved.Digest, AccountIdentity: approved.AccountIdentity, PatchSHA256: sha(patch), Title: result.Title, Body: result.Body, Phase: "prepared"}
		if err := save(filepath.Join(dir, "publication.json"), p); err != nil {
			return err
		}
	}
	if result.Outcome == "publication_pending" && len(patch) > 0 && approved.Task.AllowPR && validPRText(result.Title, result.Body) {
		return errPublicationPending
	}
	if result.Outcome == "blocked" {
		return errTaskBlocked
	}
	return errors.New("task failed or result contradicts saved edits; retained work requires local review, not an automatic rerun")
}

var errPublicationPending = errors.New("publication pending: retained edits require an explicit local publication review")
var errTaskBlocked = errors.New("task blocked: checkout and report retained for local review")

func validPRText(title, body string) bool {
	return strings.TrimSpace(title) != "" && len(title) <= 200 && !strings.ContainsAny(title, "\r\n\x00") && strings.TrimSpace(body) != "" && len(body) <= 48<<10 && !strings.ContainsRune(body, 0)
}

func (w *Workspace) loadPublication(name string) (Publication, string, string, error) {
	r, _, err := w.RunReceipt(name)
	if err != nil {
		return Publication{}, "", "", err
	}
	if r["state"] == "running" {
		return Publication{}, "", "", errors.New("occurrence is still running or uncertain; reconcile it first")
	}
	dir := filepath.Join(w.Dir, "runs", name)
	var p Publication
	if err := decodePrivate(filepath.Join(dir, "publication.json"), 64<<10, &p); err != nil {
		return p, "", "", errors.New("no valid retained publication; legacy runs may require manual reconstruction")
	}
	if p.Version != 1 || !publicationIDPattern.MatchString(p.ID) || !commitPattern.MatchString(p.SourceSHA) || !hashPattern.MatchString(p.PatchSHA256) || !repositoryPattern.MatchString(p.Repository) || !validPRText(p.Title, p.Body) {
		return p, "", "", errors.New("invalid publication manifest")
	}
	patch, err := privateRead(filepath.Join(dir, "publication.patch"), 8<<20)
	if err != nil || len(patch) == 0 || sha(patch) != p.PatchSHA256 {
		return p, "", "", errors.New("retained patch changed; publication refused")
	}
	s, err := w.State()
	if err != nil {
		return p, "", "", err
	}
	id, _ := r["taskId"].(string)
	a, ok := s.Tasks[id]
	if !ok || r["taskDigest"] != p.TaskDigest {
		return p, "", "", errors.New("publication occurrence does not match its task approval")
	}
	identity, identityErr := w.identity(a.Task.Account)
	if !ok || !a.Task.AllowPR || Digest(a.Task) != p.TaskDigest || a.Digest != p.TaskDigest || a.Task.Repository != p.Repository || s.ActiveAccount != a.Task.Account || a.AccountIdentity != p.AccountIdentity || identityErr != nil || identity != p.AccountIdentity || !time.Now().Before(a.Task.Expires) {
		return p, "", "", errors.New("publication task approval or selected account no longer matches")
	}
	b, _ := json.Marshal(p)
	return p, sha(b), string(patch), nil
}

// RecentRuns includes legacy receipts without inventing a business outcome for
// them. Publication state is shown separately from completion of the research.
func (w *Workspace) RecentRuns() ([]map[string]any, error) {
	entries, err := os.ReadDir(filepath.Join(w.Dir, "runs"))
	if err != nil {
		return nil, err
	}
	items := []map[string]any{}
	for i := len(entries) - 1; i >= 0 && len(items) < 24; i-- {
		if !entries[i].IsDir() {
			continue
		}
		r, _, err := w.RunReceipt(entries[i].Name())
		if err != nil {
			return nil, err
		}
		item := map[string]any{"run": entries[i].Name(), "state": r["state"], "scheduled_for": r["scheduled_for"], "checkoutRetained": false}
		dir := filepath.Join(w.Dir, "runs", entries[i].Name())
		if info, err := os.Lstat(filepath.Join(dir, "repository")); err == nil && info.IsDir() {
			item["checkoutRetained"] = true
		}
		var p Publication
		if decodePrivate(filepath.Join(dir, "publication.json"), 64<<10, &p) == nil {
			item["publicationPhase"], item["prUrl"] = p.Phase, p.PRURL
		}
		if r["taskDigest"] == nil {
			item["legacyOutcomeUnverified"] = true
		}
		items = append(items, item)
	}
	return items, nil
}

func (w *Workspace) PreviewPublication(name string) (Publication, string, string, error) {
	lock, err := w.lock("execution.lock")
	if err != nil {
		return Publication{}, "", "", err
	}
	defer lock.Close()
	return w.loadPublication(name)
}

type remotePR struct {
	URL               string `json:"url"`
	HeadRefOID        string `json:"headRefOid"`
	HeadRefName       string `json:"headRefName"`
	IsCrossRepository bool   `json:"isCrossRepository"`
	Body              string `json:"body"`
	BaseRefName       string `json:"baseRefName"`
}

func publicationMarker(p Publication) string {
	return "<!-- sluicework-publication:" + p.ID + ":" + p.PatchSHA256 + " -->"
}

// RetryPublication is deliberately not an agent rerun. Its caller must obtain
// interactive local consent for the exact preview hash before calling it.
func (w *Workspace) RetryPublication(ctx context.Context, name, expected string) (string, error) {
	lock, err := w.lock("execution.lock")
	if err != nil {
		return "", err
	}
	defer lock.Close()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	p, hash, patch, err := w.loadPublication(name)
	if err != nil {
		return "", err
	}
	if hash != expected {
		return "", errors.New("publication changed; preview and approve it again")
	}
	branch := "sluicework/publication-" + p.ID
	// An exact head filter has at most one PR per branch/base. Hitting the
	// bound, conflicting matches or unavailable listings is never absence proof.
	b, err := commandOutput(ctx, publicationEnv(), "gh", "pr", "list", "--repo", p.Repository, "--state", "all", "--head", branch, "--limit", "100", "--json", "url,headRefOid,headRefName,isCrossRepository,body,baseRefName")
	if err != nil {
		return "", err
	}
	var prs []remotePR
	if json.Unmarshal(b, &prs) != nil || len(prs) > 1 {
		return "", errors.New("publication PR lookup is malformed or ambiguous")
	}
	if len(prs) == 1 {
		pr := prs[0]
		if !commitPattern.MatchString(p.Commit) || pr.HeadRefOID != p.Commit || pr.HeadRefName != branch || pr.IsCrossRepository || pr.BaseRefName != "main" || !strings.Contains(pr.Body, publicationMarker(p)) || !strings.HasPrefix(pr.URL, "https://github.com/"+p.Repository+"/pull/") {
			return "", errors.New("existing publication PR conflicts; local reconciliation required")
		}
		p.Phase, p.PRURL = "published", pr.URL
		return pr.URL, save(filepath.Join(w.Dir, "runs", name, "publication.json"), p)
	}
	if p.Phase == "pr_uncertain" || p.Phase == "published" {
		return "", errors.New("PR request may already have been accepted; do not repeat it until its existing PR is visible")
	}
	if p.Phase != "prepared" && p.Phase != "push_pending" && p.Phase != "pushed" {
		return "", errors.New("unsupported publication phase")
	}
	b, err = commandOutput(ctx, publicationEnv(), "gh", "api", "repos/"+p.Repository+"/git/ref/heads/main", "--jq", ".object.sha")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(string(b)) != p.SourceSHA {
		return "", errors.New("main advanced since this review; revalidate saved changes before preparing a new publication")
	}
	dir := filepath.Join(w.Dir, "runs", name)
	// Inspect an exact remote branch without relying on a possibly modified
	// checkout. A ref can be reused only when it points to our saved commit.
	b, err = commandOutput(ctx, publicationEnv(), "gh", "api", "repos/"+p.Repository+"/git/matching-refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	var refs []struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if json.Unmarshal(b, &refs) != nil || len(refs) > 1 {
		return "", errors.New("invalid remote branch response")
	}
	if len(refs) == 1 && (refs[0].Ref != "refs/heads/"+branch || p.Commit == "" || refs[0].Object.SHA != p.Commit) {
		return "", errors.New("publication branch conflicts; nothing was overwritten")
	}
	if len(refs) == 0 && p.Phase == "pushed" {
		return "", errors.New("previously pushed branch disappeared; local reconciliation required")
	}
	if len(refs) == 0 {
		if p.Phase == "push_pending" {
			return "", errors.New("push outcome is uncertain; wait for the exact branch or reconcile locally")
		}
		checkout, err := os.MkdirTemp(dir, "publisher-")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(checkout)
		// clone requires an empty directory, which MkdirTemp provides.
		if err := clonePublication(ctx, p.Repository, checkout); err != nil {
			return "", err
		}
		gitDir := filepath.Join(checkout, ".git")
		b, err := gitOutput(ctx, gitDir, checkout, "rev-parse", "HEAD")
		if err != nil || strings.TrimSpace(string(b)) != p.SourceSHA {
			return "", errors.New("main advanced since this review; revalidate saved changes before preparing a new publication")
		}
		// Apply the bytes that were hashed and previewed, rather than reopening
		// a mutable input file after network operations.
		approvedPatch, err := os.CreateTemp(dir, "approved-*.patch")
		if err != nil {
			return "", err
		}
		patchPath := approvedPatch.Name()
		defer os.Remove(patchPath)
		_, writeErr := approvedPatch.Write([]byte(patch))
		closeErr := approvedPatch.Close()
		if err := errors.Join(writeErr, closeErr); err != nil {
			return "", err
		}
		if _, err := gitOutput(ctx, gitDir, checkout, "apply", "--index", "--whitespace=nowarn", "--", patchPath); err != nil {
			return "", err
		}
		b, err = commandOutput(ctx, publicationEnv(), "gh", "api", "user")
		if err != nil {
			return "", err
		}
		var user struct {
			ID    int64  `json:"id"`
			Login string `json:"login"`
		}
		if json.Unmarshal(b, &user) != nil || user.ID <= 0 || !regexp.MustCompile(`^[A-Za-z0-9-]+$`).MatchString(user.Login) {
			return "", errors.New("cannot establish GitHub publication identity")
		}
		if _, err := gitOutput(ctx, gitDir, checkout, "-c", "commit.gpgsign=false", "-c", "user.name="+user.Login, "-c", fmt.Sprintf("user.email=%d+%s@users.noreply.github.com", user.ID, user.Login), "commit", "--no-gpg-sign", "-m", p.Title); err != nil {
			return "", err
		}
		b, err = gitOutput(ctx, gitDir, checkout, "rev-parse", "HEAD")
		if err != nil {
			return "", err
		}
		p.Commit, p.Phase = strings.TrimSpace(string(b)), "push_pending"
		if !commitPattern.MatchString(p.Commit) {
			return "", errors.New("invalid publication commit")
		}
		if _, _, _, err := w.loadPublication(name); err != nil {
			return "", err
		}
		if err := save(filepath.Join(dir, "publication.json"), p); err != nil {
			return "", err
		}
		gh, err := exec.LookPath("gh")
		if err != nil {
			return "", err
		}
		gh, err = filepath.Abs(gh)
		if err != nil {
			return "", err
		}
		helper := "!'" + strings.ReplaceAll(gh, "'", "'\\''") + "' auth git-credential"
		// The empty expected ref rejects a competing branch creation. No
		// existing remote ref is ever replaced, even by a fast-forward push.
		if _, err := gitOutput(ctx, gitDir, checkout, "-c", "credential.helper=", "-c", "credential.https://github.com.helper="+helper, "push", "--force-with-lease=refs/heads/"+branch+":", "--", "https://github.com/"+p.Repository+".git", p.Commit+":refs/heads/"+branch); err != nil {
			return "", err
		}
	}
	p.Phase = "pushed"
	if err := save(filepath.Join(dir, "publication.json"), p); err != nil {
		return "", err
	}
	body := filepath.Join(dir, "publication-body.md")
	if err := os.WriteFile(body, []byte(p.Body+"\n\n"+publicationMarker(p)+"\n"), 0600); err != nil {
		return "", err
	}
	// Persist before a possibly accepted POST. An empty later listing alone
	// must never authorize another PR creation after an uncertain response.
	if _, _, _, err := w.loadPublication(name); err != nil {
		return "", err
	}
	p.Phase = "pr_uncertain"
	if err := save(filepath.Join(dir, "publication.json"), p); err != nil {
		return "", err
	}
	b, err = commandOutput(ctx, publicationEnv(), "gh", "pr", "create", "--repo", p.Repository, "--base", "main", "--head", branch, "--draft", "--title", p.Title, "--body-file", body)
	if err != nil {
		return "", err
	}
	url := strings.TrimSpace(string(b))
	if !strings.HasPrefix(url, "https://github.com/"+p.Repository+"/pull/") || strings.ContainsAny(url, "\r\n \t") {
		return "", errors.New("unrecognized PR response; reconcile before retrying")
	}
	p.Phase, p.PRURL = "published", url
	return url, save(filepath.Join(dir, "publication.json"), p)
}
