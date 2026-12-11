package personalworkspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Real Git against a synthetic local remote; neither GitHub nor Codex is called.
func publicationFixture(t *testing.T, w *Workspace) (string, string) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	remote := filepath.Join(root, "remote")
	run := func(args ...string) {
		t.Helper()
		c := exec.Command(realGit, args...)
		c.Env = publicationEnv()
		if b, err := c.CombinedOutput(); err != nil {
			t.Fatalf("fixture git: %s: %v", b, err)
		}
	}
	run("init", "--template=", "--initial-branch=main", remote)
	if err := os.WriteFile(filepath.Join(remote, "article.md"), []byte("Original facts.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	run("-C", remote, "add", "article.md")
	run("-C", remote, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Initial fixture")
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	scripts := map[string]string{
		"git": `#!/usr/bin/python3
import os,sys
args=[os.environ['SW_TEST_REMOTE'] if x=='https://github.com/example-org/site.git' else x for x in sys.argv[1:]]
if 'push' in args and os.environ.get('SW_TEST_LOST_PUSH')=='yes':
 import subprocess
 result=subprocess.run([os.environ['SW_TEST_GIT']]+args)
 sys.exit(1 if result.returncode==0 else result.returncode)
os.execv(os.environ['SW_TEST_GIT'],[os.environ['SW_TEST_GIT']]+args)
`,
		"gh": `#!/usr/bin/python3
import os,sys,json,pathlib
root=pathlib.Path(os.environ['SW_TEST_ROOT']);args=sys.argv[1:]
with (root/'gh-calls').open('a') as f: f.write(json.dumps(args)+'\n')
if args[:2]==['auth','git-credential']: sys.exit(1)
if args[:2]==['pr','list']:
 print((root/'prs').read_text() if (root/'prs').exists() else '[]')
elif args[:2]==['pr','create']:
 p=json.loads(pathlib.Path(os.environ['SW_TEST_PUBLICATION']).read_text())
 pr={'url':'https://github.com/example-org/site/pull/42','headRefOid':p['commit'],'headRefName':'sluicework/publication-'+p['id'],'isCrossRepository':False,'body':p['body']+'\n<!-- sluicework-publication:'+p['id']+':'+p['patchSha256']+' -->','baseRefName':'main'}
 (root/'prs').write_text(json.dumps([pr]))
 if os.environ.get('SW_TEST_LOST_PR')=='yes': sys.exit(1)
 print(pr['url'])
elif args==['api','user']:
 if os.environ.get('SW_TEST_REVOKE'):
  path=pathlib.Path(os.environ['SW_TEST_REVOKE']);state=json.loads(path.read_text());state['tasks']={};path.write_text(json.dumps(state));path.chmod(0o600)
 print('{"id":42,"login":"fixture-user"}')
elif args[0]=='api' and args[1].endswith('/git/ref/heads/main'):
 import subprocess
 print(subprocess.check_output([os.environ['SW_TEST_GIT'],'-C',os.environ['SW_TEST_REMOTE'],'rev-parse','refs/heads/main'],text=True).strip())
elif args[0]=='api' and '/git/matching-refs/' in args[1]:
 branch=args[1].split('/git/matching-refs/')[1]
 import subprocess
 r=subprocess.run([os.environ['SW_TEST_GIT'],'-C',os.environ['SW_TEST_REMOTE'],'rev-parse','--verify','refs/'+branch],capture_output=True,text=True)
 print(json.dumps([] if r.returncode else [{'ref':'refs/'+branch,'object':{'sha':r.stdout.strip()}}]))
else: sys.exit(2)
`,
		"codex": `#!/usr/bin/python3
import os,sys,json,pathlib
if sys.argv[1:]==['--version']: print('codex-cli 0.175.0');sys.exit(0)
args=sys.argv[1:];out=pathlib.Path(args[args.index('--output-last-message')+1]);repo=pathlib.Path(args[args.index('-C')+1])
out.with_suffix('.input').write_text(sys.stdin.read());out.with_suffix('.args').write_text(json.dumps(args))
result=json.loads(os.environ.get('SW_TEST_RESULT','{"outcome":"no_changes","report":"Checked fixture listings; no PR warranted.","title":"","body":""}'))
if os.environ.get('SW_TEST_DIRTY')=='yes': (repo/'article.md').write_text('Verified new facts.\n')
if os.environ.get('SW_TEST_ABORT')=='yes': sys.exit(1)
out.write_text(json.dumps(result));out.chmod(0o600)
`}
	for name, source := range scripts {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(source), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SW_TEST_GIT", realGit)
	t.Setenv("SW_TEST_ROOT", root)
	t.Setenv("SW_TEST_REMOTE", remote)
	return bin, root
}

func runPublicationFixture(t *testing.T, w *Workspace, bin string) string {
	t.Helper()
	_ = w.Pause(false)
	slot := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	var dir string
	err := w.Tick(context.Background(), slot, func(ctx context.Context, a Approved, intended time.Time, d string) error {
		dir = d
		return w.Run(ctx, a, intended, d, filepath.Join(bin, "codex"))
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
func pendingFixture(t *testing.T) (*Workspace, string, string, string) {
	t.Helper()
	w := testWorkspace(t)
	_ = approveFixture(t, w)
	bin, root := publicationFixture(t, w)
	t.Setenv("SW_TEST_DIRTY", "yes")
	t.Setenv("SW_TEST_RESULT", `{"outcome":"publication_pending","report":"Verified fixture facts; visual check unavailable.","title":"Correct fixture facts","body":"Correct verified facts. Validation: fixture checks passed; visual review remains outstanding."}`)
	dir := runPublicationFixture(t, w, bin)
	t.Setenv("SW_TEST_PUBLICATION", filepath.Join(dir, "publication.json"))
	return w, filepath.Base(dir), dir, root
}

func TestBlockedAndInterruptedTasksRetainWork(t *testing.T) {
	for _, kind := range []string{"blocked", "invalid", "abort", "contradictory"} {
		t.Run(kind, func(t *testing.T) {
			w := testWorkspace(t)
			_ = approveFixture(t, w)
			bin, _ := publicationFixture(t, w)
			_ = w.Pause(false)
			t.Setenv("SW_TEST_DIRTY", "yes")
			result := `{"outcome":"blocked","report":"Publication permission unavailable.","title":"Fix fixture","body":"Verified fixture correction."}`
			if kind == "invalid" {
				result = `{"outcome":"invalid","report":"Invalid result.","title":"","body":""}`
			}
			if kind == "contradictory" {
				result = `{"outcome":"no_changes","report":"Nothing changed.","title":"","body":""}`
			}
			t.Setenv("SW_TEST_RESULT", result)
			if kind == "abort" {
				t.Setenv("SW_TEST_ABORT", "yes")
			}
			slot := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
			var dir string
			err := w.Tick(context.Background(), slot, func(ctx context.Context, a Approved, intended time.Time, d string) error {
				dir = d
				return w.Run(ctx, a, intended, d, filepath.Join(bin, "codex"))
			})
			if err == nil {
				t.Fatal("blocked process reported success")
			}
			if _, err := os.Stat(filepath.Join(dir, "repository", "article.md")); err != nil {
				t.Fatal("lost unpublished work", err)
			}
			r, _, err := w.RunReceipt(filepath.Base(dir))
			if err != nil || r["state"] == "succeeded" {
				t.Fatal(r, err)
			}
			s, _ := w.State()
			if !s.Paused {
				t.Fatal("blocked failure did not pause")
			}
		})
	}
}
func TestPublicationRetryUsesExactSavedWorkWithoutAgentRerun(t *testing.T) {
	w, name, dir, root := pendingFixture(t)
	p, hash, patch, err := w.PreviewPublication(name)
	if err != nil {
		t.Fatal(err)
	}
	if p.Phase != "prepared" || !strings.Contains(patch, "Verified new facts") {
		t.Fatal(p, patch)
	}
	r, _, _ := w.RunReceipt(name)
	if r["state"] != "publication_pending" {
		t.Fatal(r)
	}
	s, _ := w.State()
	if s.Paused {
		t.Fatal("pending publication paused unrelated occurrences")
	}
	// Change the old checkout: publication still uses only the frozen patch.
	_ = os.WriteFile(filepath.Join(dir, "repository", "article.md"), []byte("Unreviewed edit.\n"), 0644)
	if _, err := w.RetryPublication(context.Background(), name, "stale-preview"); err == nil {
		t.Fatal("stale review accepted")
	}
	url, err := w.RetryPublication(context.Background(), name, hash)
	if err != nil {
		t.Fatal(err)
	}
	if url != "https://github.com/example-org/site/pull/42" {
		t.Fatal(url)
	}
	p, hash, _, err = w.PreviewPublication(name)
	if err != nil || p.Phase != "published" {
		t.Fatal(p, err)
	}
	// Repeating/restarting recovers the same PR, never pushes another commit.
	restarted, _ := Open(w.Dir)
	if _, err := restarted.RetryPublication(context.Background(), name, hash); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(filepath.Join(root, "gh-calls"))
	if strings.Count(string(calls), `["pr", "create"`) != 1 {
		t.Fatal(string(calls))
	}
	b, err := gitOutput(context.Background(), "", "", "-C", os.Getenv("SW_TEST_REMOTE"), "show", p.Commit+":article.md")
	if err != nil || string(b) != "Verified new facts.\n" {
		t.Fatal(string(b), err)
	}
	// Local --body-file paths remain private; only their contents, title and
	// opaque head are transmitted in the public PR payload.
	body, _ := os.ReadFile(filepath.Join(dir, "publication-body.md"))
	if strings.Contains(string(body)+p.Title+p.ID, "hourly-review") || strings.Contains(string(body), w.Dir) {
		t.Fatal("private task metadata in public payload")
	}
}
func TestUncertainPRResponseNeverRepeatsPost(t *testing.T) {
	w, name, _, root := pendingFixture(t)
	t.Setenv("SW_TEST_LOST_PR", "yes")
	_, hash, _, _ := w.PreviewPublication(name)
	if _, err := w.RetryPublication(context.Background(), name, hash); err == nil {
		t.Fatal("lost response claimed success")
	}
	_, hash, _, _ = w.PreviewPublication(name)
	// Simulate delayed listings; absence is not proof the POST failed.
	prs, _ := os.ReadFile(filepath.Join(root, "prs"))
	_ = os.WriteFile(filepath.Join(root, "prs"), []byte("[]"), 0600)
	if _, err := w.RetryPublication(context.Background(), name, hash); err == nil {
		t.Fatal("repeated uncertain POST")
	}
	_ = os.WriteFile(filepath.Join(root, "prs"), prs, 0600)
	if _, err := w.RetryPublication(context.Background(), name, hash); err != nil {
		t.Fatal("failed to recover visible PR", err)
	}
	calls, _ := os.ReadFile(filepath.Join(root, "gh-calls"))
	if strings.Count(string(calls), `["pr", "create"`) != 1 {
		t.Fatal("duplicate PR")
	}
}
func TestPublicationRejectsStaleSourceChangedAccountAndTamperedPatch(t *testing.T) {
	for _, kind := range []string{"source", "account", "patch", "approval", "receipt"} {
		t.Run(kind, func(t *testing.T) {
			w, name, dir, _ := pendingFixture(t)
			_, hash, _, _ := w.PreviewPublication(name)
			switch kind {
			case "source":
				remote := os.Getenv("SW_TEST_REMOTE")
				_ = os.WriteFile(filepath.Join(remote, "article.md"), []byte("New main.\n"), 0644)
				_, err := gitOutput(context.Background(), "", "", "-C", remote, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-am", "Advance main")
				if err != nil {
					t.Fatal(err)
				}
			case "account":
				syntheticLogin(t, w, "personal", "different-user", "another-workspace")
			case "patch":
				_ = os.WriteFile(filepath.Join(dir, "publication.patch"), []byte("corrupt"), 0600)
			case "approval":
				_ = w.Revoke("hourly-review")
			case "receipt":
				r, _, _ := w.RunReceipt(name)
				r["taskDigest"] = "wrong"
				_ = save(filepath.Join(dir, "run.json"), r)
			}
			if _, err := w.RetryPublication(context.Background(), name, hash); err == nil {
				t.Fatal("unsafe publication accepted", kind)
			}
		})
	}
}
func TestSnapshotRejectsSymlinkAndIgnoresCheckoutGitCommands(t *testing.T) {
	w := testWorkspace(t)
	bin, _ := publicationFixture(t, w)
	_ = bin
	dir := filepath.Join(w.Dir, "snapshot")
	_ = os.Mkdir(dir, 0700)
	if err := clonePublication(context.Background(), "example-org/site", filepath.Join(dir, "repository")); err != nil {
		t.Fatal(err)
	}
	source, err := prepareBaseline(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(dir, "repository")
	sentinel := filepath.Join(dir, "should-not-run")
	// Malicious local config must never be loaded by the parent snapshotter.
	_ = os.WriteFile(filepath.Join(work, ".git", "config"), []byte("[core]\nfsmonitor = touch "+sentinel+"\n[filter \"evil\"]\nclean = touch "+sentinel+"\n"), 0600)
	_ = os.WriteFile(filepath.Join(work, ".gitattributes"), []byte("*.md filter=evil\n"), 0644)
	_ = os.WriteFile(filepath.Join(work, "article.md"), []byte("Verified.\n"), 0644)
	if _, err := snapshotPatch(context.Background(), dir, source); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatal("executed checkout command")
	}
	_ = os.Remove(filepath.Join(work, "article.md"))
	_ = os.Symlink(filepath.Join(dir, "private"), filepath.Join(work, "article.md"))
	if _, err := snapshotPatch(context.Background(), dir, source); err == nil {
		t.Fatal("symlink accepted")
	}
	for _, name := range []string{"../outside", "a/../outside", ".git/config", "a/.GIT/hooks/pre-commit", "a\nfile"} {
		if safeChange(work, name) == nil {
			t.Fatal("unsafe path", name)
		}
	}
}
func TestAmbiguousPRAndBusyWorkspaceAreNotRetried(t *testing.T) {
	w, name, _, root := pendingFixture(t)
	_, hash, _, _ := w.PreviewPublication(name)
	_ = os.WriteFile(filepath.Join(root, "prs"), []byte(`[{},{}]`), 0600)
	if _, err := w.RetryPublication(context.Background(), name, hash); err == nil {
		t.Fatal("ambiguous PR accepted")
	}
	lock, err := w.lock("execution.lock")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, _, _, err := w.PreviewPublication(name); err == nil {
		t.Fatal("preview raced active work")
	}
}
func TestLegacyReceiptsAreNotReclassifiedAsVerifiedSuccess(t *testing.T) {
	w := testWorkspace(t)
	dir := filepath.Join(w.Dir, "runs", "legacy-run")
	_ = os.Mkdir(dir, 0700)
	_ = save(filepath.Join(dir, "run.json"), map[string]any{"state": "succeeded"})
	items, err := w.RecentRuns()
	if err != nil || len(items) != 1 || items[0]["legacyOutcomeUnverified"] != true {
		t.Fatal(items, err)
	}
	if _, _, _, err := w.PreviewPublication("legacy-run"); err == nil {
		t.Fatal("invented legacy patch")
	}
}

func TestLostPushReconcilesExactCommitWithoutSecondPush(t *testing.T) {
	w, name, dir, _ := pendingFixture(t)
	t.Setenv("SW_TEST_LOST_PUSH", "yes")
	_, hash, _, _ := w.PreviewPublication(name)
	if _, err := w.RetryPublication(context.Background(), name, hash); err == nil {
		t.Fatal("lost push response claimed success")
	}
	p, hash, _, err := w.PreviewPublication(name)
	if err != nil || p.Phase != "push_pending" {
		t.Fatal(p, err)
	}
	// The same commit is present remotely. Reconcile it without another push.
	t.Setenv("SW_TEST_LOST_PUSH", "no")
	if _, err := w.RetryPublication(context.Background(), name, hash); err != nil {
		t.Fatal(err)
	}
	var saved Publication
	if err := decodePrivate(filepath.Join(dir, "publication.json"), 64<<10, &saved); err != nil || saved.Commit != p.Commit || saved.Phase != "published" {
		t.Fatal(saved, err)
	}
}
func TestConflictingRemoteBranchIsNeverOverwritten(t *testing.T) {
	w, name, _, _ := pendingFixture(t)
	p, hash, _, _ := w.PreviewPublication(name)
	_, err := gitOutput(context.Background(), "", "", "-C", os.Getenv("SW_TEST_REMOTE"), "branch", "sluicework/publication-"+p.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.RetryPublication(context.Background(), name, hash); err == nil {
		t.Fatal("conflicting remote branch reused")
	}
	p, _, _, _ = w.PreviewPublication(name)
	if p.Commit != "" || p.Phase != "prepared" {
		t.Fatal("advanced a conflicting publication", p)
	}
}

func TestRevocationDuringPreparationStopsBeforePush(t *testing.T) {
	w, name, _, root := pendingFixture(t)
	t.Setenv("SW_TEST_REVOKE", filepath.Join(w.Dir, "state.json"))
	_, hash, _, _ := w.PreviewPublication(name)
	if _, err := w.RetryPublication(context.Background(), name, hash); err == nil {
		t.Fatal("revoked approval still published")
	}
	calls, _ := os.ReadFile(filepath.Join(root, "gh-calls"))
	if strings.Contains(string(calls), `["pr", "create"`) {
		t.Fatal("opened PR after revocation")
	}
	var p Publication
	if err := decodePrivate(filepath.Join(w.Dir, "runs", name, "publication.json"), 64<<10, &p); err != nil || p.Phase != "prepared" || p.Commit != "" {
		t.Fatal("saved write intent after revocation", p, err)
	}
}
