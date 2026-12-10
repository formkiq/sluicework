package personalworkspace

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testWorkspace(t *testing.T) *Workspace {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("personal workspace deliberately refuses root")
	}
	dir := filepath.Join(t.TempDir(), "personal")
	w, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return w
}
func syntheticLogin(t *testing.T, w *Workspace, name, subject, account string) {
	t.Helper()
	home, err := w.Profile(name)
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(map[string]string{"iss": "https://auth.openai.com", "sub": subject})
	// Synthetic metadata only. Production login verification belongs to official Codex.
	a := map[string]any{"auth_mode": "chatgpt", "tokens": map[string]string{"id_token": "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature", "account_id": account}}
	if err := save(filepath.Join(home, "auth.json"), a); err != nil {
		t.Fatal(err)
	}
}
func syntheticTask(now time.Time) Task {
	return Task{ID: "hourly-review", Name: "Scoped review", Account: "personal", Repository: "example-org/site", Branch: "main", Prompt: "Review only the assigned existing listings. Stop at the report and a warranted PR.", Cron: "0 * * * *", Timezone: "America/Winnipeg", Expires: now.Add(24 * time.Hour), TimeoutMinutes: 50, WebSearch: true, AllowPR: true}
}
func approveFixture(t *testing.T, w *Workspace) Task {
	t.Helper()
	syntheticLogin(t, w, "personal", "fixture-user", "fixture-workspace")
	if err := w.Register("personal"); err != nil {
		t.Fatal(err)
	}
	task := syntheticTask(time.Now())
	if err := w.Prepare(task); err != nil {
		t.Fatal(err)
	}
	if err := w.Approve(task.ID, Digest(task)); err != nil {
		t.Fatal(err)
	}
	return task
}

func TestPreparingDoesNotApproveOrEnable(t *testing.T) {
	w := testWorkspace(t)
	task := syntheticTask(time.Now())
	if err := w.Prepare(task); err != nil {
		t.Fatal(err)
	}
	s, _ := w.State()
	if !s.Paused || len(s.Tasks) != 0 {
		t.Fatal("proposal enabled execution")
	}
	if err := w.Approve(task.ID, Digest(task)); err == nil {
		t.Fatal("approved without a personal login")
	}
}
func TestApprovalBindsExactDefinitionAndAccount(t *testing.T) {
	w := testWorkspace(t)
	task := approveFixture(t, w)
	changed := task
	changed.AllowPR = false
	_ = w.Prepare(changed)
	if err := w.Approve(task.ID, Digest(task)); err == nil {
		t.Fatal("stale preview accepted")
	}
	s, _ := w.State()
	if s.Tasks[task.ID].Digest != Digest(task) {
		t.Fatal("remote/proposal edit changed immutable approval")
	}
	syntheticLogin(t, w, "other", "different-user", "workspace-2")
	if err := w.Register("other"); err != nil {
		t.Fatal(err)
	}
	if err := w.Approve(task.ID, Digest(changed)); err == nil {
		t.Fatal("approval silently selected another account")
	}
	if !s.Paused {
		t.Fatal("approval unexpectedly resumed scheduler")
	}
}
func TestSelectedAccountSwitchPausesAndNeverTransfersApproval(t *testing.T) {
	w := testWorkspace(t)
	task := approveFixture(t, w)
	if err := w.Pause(false); err != nil {
		t.Fatal(err)
	}
	syntheticLogin(t, w, "work", "fixture-user-2", "work-space")
	if err := w.Register("work"); err != nil {
		t.Fatal(err)
	}
	s, _ := w.State()
	if !s.Paused || s.ActiveAccount != "work" {
		t.Fatal(s)
	}
	_ = w.Pause(false)
	slot, _ := due(task, time.Now().Add(time.Hour).Truncate(time.Hour))
	calls := 0
	if err := w.Tick(context.Background(), slot, func(context.Context, Approved, time.Time, string) error { calls++; return nil }); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatal("task used a different selected account")
	}
	if err := w.Select("personal"); err != nil {
		t.Fatal(err)
	}
	s, _ = w.State()
	if !s.Paused || s.Tasks[task.ID].Task.Account != "personal" {
		t.Fatal(s)
	}
}
func TestOccurrenceSurvivesRestartWithoutDuplicateExecution(t *testing.T) {
	w := testWorkspace(t)
	task := approveFixture(t, w)
	if err := w.Pause(false); err != nil {
		t.Fatal(err)
	}
	slot := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	calls := 0
	failed := errors.New("result unknown after process interruption")
	run := func(_ context.Context, a Approved, intended time.Time, dir string) error {
		calls++
		if !intended.Equal(slot) || a.Task.ID != task.ID {
			t.Fatal("wrong intended occurrence")
		}
		var meta map[string]any
		raw, _ := os.ReadFile(filepath.Join(dir, "run.json"))
		_ = json.Unmarshal(raw, &meta)
		if meta["scheduled_for"] != slot.Format(time.RFC3339) {
			t.Fatal(meta)
		}
		return failed
	}
	if err := w.Tick(context.Background(), slot.Add(32*time.Second), run); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	restarted, err := Open(w.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.Tick(context.Background(), slot.Add(55*time.Second), run); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatal("uncertain occurrence was automatically rerun", calls)
	}
}
func TestChangedAccountPausesBeforeAnyTask(t *testing.T) {
	w := testWorkspace(t)
	_ = approveFixture(t, w)
	_ = w.Pause(false)
	syntheticLogin(t, w, "personal", "wrong-user", "different-workspace")
	calls := 0
	err := w.Tick(context.Background(), time.Now().UTC().Truncate(time.Hour).Add(time.Hour), func(context.Context, Approved, time.Time, string) error { calls++; return nil })
	s, _ := w.State()
	if err == nil || calls != 0 || !s.Paused {
		t.Fatal("identity mismatch did not stop scheduling", err)
	}
}
func TestHourlySlotsUseWinnipegDSTAndNeverActualDelayedStart(t *testing.T) {
	task := syntheticTask(time.Now())
	slot := time.Date(2027, 3, 14, 8, 0, 0, 0, time.UTC)
	resolved, ok := due(task, slot.Add(45*time.Second))
	if !ok || !resolved.Equal(slot) {
		t.Fatal(resolved, ok)
	}
	prompt := occurrencePrompt(task, slot)
	for _, text := range []string{"scheduled_for: 2027-03-14T08:00:00Z", "2027-03-14T03:00:00-05:00", "Never select another slot", "Do not merge, deploy"} {
		if !strings.Contains(prompt, text) {
			t.Fatal("missing occurrence constraint", text)
		}
	}
	if _, ok := due(task, slot.Add(2*time.Minute)); ok {
		t.Fatal("late tick invented a catch-up occurrence")
	}
}
func TestFallbackDSTSlotsDeduplicateByLocalOccurrence(t *testing.T) {
	w := testWorkspace(t)
	task := approveFixture(t, w)
	_ = w.Pause(false)
	// Use a historical transition rather than predicting future IANA rules.
	first := time.Date(2025, 11, 2, 6, 0, 0, 0, time.UTC)
	second := first.Add(time.Hour)
	_ = w.update(func(s *State) error {
		a := s.Tasks[task.ID]
		a.Task.Expires = second.Add(time.Hour)
		a.Digest = Digest(a.Task)
		a.ApprovedAt = first.Add(-time.Hour)
		s.Tasks[task.ID] = a
		return nil
	})
	calls := 0
	run := func(context.Context, Approved, time.Time, string) error { calls++; return nil }
	if err := w.Tick(context.Background(), first, run); err != nil {
		t.Fatal(err)
	}
	if err := w.Tick(context.Background(), second, run); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatal("repeated local hour ran twice", calls)
	}
}
func TestExecutionLockPreventsChatAndSchedulerOverlap(t *testing.T) {
	w := testWorkspace(t)
	_ = approveFixture(t, w)
	_ = w.Pause(false)
	lock, err := w.lock("execution.lock")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	calls := 0
	if err := w.Tick(context.Background(), time.Now(), func(context.Context, Approved, time.Time, string) error { calls++; return nil }); err == nil || calls != 0 {
		t.Fatal("overlapping task")
	}
}
func TestUnsafePathsAndAPIBillingAreRefused(t *testing.T) {
	w := testWorkspace(t)
	for _, name := range []string{"../other", "a/b", "", "UPPER"} {
		if _, err := w.Profile(name); err == nil {
			t.Fatal("invalid account label", name)
		}
	}
	home, _ := w.Profile("api")
	_ = save(filepath.Join(home, "auth.json"), map[string]any{"auth_mode": "apikey", "OPENAI_API_KEY": "synthetic-never-a-live-key"})
	if err := w.Register("api"); err == nil {
		t.Fatal("API-key profile accepted")
	}
	path := filepath.Join(w.Dir, "proposals", "linked.json")
	if err := os.Symlink(filepath.Join(home, "auth.json"), path); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTask(path); err == nil {
		t.Fatal("task symlink accepted")
	}
}
func TestChildDoesNotInheritOtherSessionOrBillingCredentials(t *testing.T) {
	for _, key := range []string{"OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_ACCESS_TOKEN", "CODEX_THREAD_ID", "CODEX_HOME", "OPENAI_BASE_URL"} {
		t.Setenv(key, "synthetic-private-value")
	}
	env := strings.Join(childEnv("/private/fixture-codex"), "\n")
	if strings.Contains(env, "synthetic-private-value") || !strings.Contains(env, "CODEX_HOME=/private/fixture-codex") {
		t.Fatal("credential/session environment inherited")
	}
	joined := strings.Join(settings(), " ")
	if strings.Contains(joined, "danger-full-access") || !strings.Contains(joined, `forced_login_method="chatgpt"`) {
		t.Fatal(joined)
	}
}
func TestSubprocessCancellationKillsItsProcessGroup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "sleep 30 & wait")
	start := time.Now()
	if err := subprocess(ctx, cmd); err == nil {
		t.Fatal("cancelled process succeeded")
	}
	if time.Since(start) > 4*time.Second {
		t.Fatal("cancelled descendant kept the run alive")
	}
}

func TestSuccessfulParentExitRetiresBackgroundTools(t *testing.T) {
	dir := t.TempDir()
	stopped, ready := filepath.Join(dir, "stopped"), filepath.Join(dir, "ready")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `(
trap 'printf stopped > "$1"; exit 0' TERM
printf ready > "$2"
while :; do sleep 1; done
) >/dev/null 2>&1 &
while [ ! -f "$2" ]; do sleep 0.01; done
`, "fixture", stopped, ready)
	if err := subprocess(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stopped); err != nil {
		t.Fatal("successful parent left its background tool running", err)
	}
}
func TestTaskScopeAndDeadlinesAreBounded(t *testing.T) {
	for _, change := range []func(*Task){func(t *Task) { t.Repository = "../elsewhere" }, func(t *Task) { t.Branch = "other" }, func(t *Task) { t.TimeoutMinutes = 0 }, func(t *Task) { t.TimeoutMinutes = 56 }, func(t *Task) { t.Cron = "* * * * * *" }, func(t *Task) { t.Timezone = "Local" }, func(t *Task) { t.Expires = time.Now().Add(-time.Hour) }} {
		task := syntheticTask(time.Now())
		change(&task)
		if err := task.Validate(time.Now()); err == nil {
			t.Fatal("invalid task accepted", task.ID)
		}
	}
}

func TestCrashReceiptBlocksFutureRunsUntilExactLocalAcknowledgement(t *testing.T) {
	w := testWorkspace(t)
	task := approveFixture(t, w)
	_ = w.Pause(false)
	slot := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	loc, _ := time.LoadLocation(task.Timezone)
	name := task.ID + "-" + slot.In(loc).Format("20060102T1504")
	dir := filepath.Join(w.Dir, "runs", name)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := save(filepath.Join(dir, "run.json"), map[string]any{"state": "running", "taskId": task.ID, "scheduled_for": slot}); err != nil {
		t.Fatal(err)
	}
	restarted, _ := Open(w.Dir)
	calls := 0
	run := func(context.Context, Approved, time.Time, string) error { calls++; return nil }
	if err := restarted.Tick(context.Background(), slot.Add(time.Hour), run); err == nil || calls != 0 {
		t.Fatal("uncertain earlier work allowed another task")
	}
	s, _ := w.State()
	if !s.Paused {
		t.Fatal("uncertain work did not pause")
	}
	_, hash, err := w.RunReceipt(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Acknowledge(name, "stale"); err == nil {
		t.Fatal("stale receipt acknowledged")
	}
	if err := w.Acknowledge(name, hash); err != nil {
		t.Fatal(err)
	}
	if err := w.Acknowledge(name, hash); err == nil {
		t.Fatal("conflicting acknowledgement accepted")
	}
	if err := w.Pause(false); err != nil {
		t.Fatal(err)
	}
	if err := w.Tick(context.Background(), slot, run); err != nil || calls != 0 {
		t.Fatal("acknowledgement retried the same occurrence", err)
	}
	if err := w.Tick(context.Background(), slot.Add(time.Hour), run); err != nil || calls != 1 {
		t.Fatal("future occurrence did not recover", err)
	}
}

func TestFreshRepositoryExecutionKeepsReportAndRemovesDisposableCheckout(t *testing.T) {
	w := testWorkspace(t)
	task := approveFixture(t, w)
	_ = w.Pause(false)
	bin := t.TempDir()
	git := `#!/bin/sh
for last do :; done
mkdir -p "$last"
`
	codex := `#!/bin/sh
if [ "$1" = "--version" ]; then echo 'codex-cli 0.175.0'; exit 0; fi
last=''
for arg do
  if [ "$last" = "--output-last-message" ]; then output="$arg"; fi
  last="$arg"
done
cat > "$output.input"
printf '%s\n' 'Checked existing fixture listings; no PR warranted.' > "$output"
`
	for name, source := range map[string]string{"git": git, "codex": codex} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(source), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	slot := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	var runDir string
	err := w.Tick(context.Background(), slot, func(ctx context.Context, a Approved, intended time.Time, dir string) error {
		runDir = dir
		return w.Run(ctx, a, intended, dir, filepath.Join(bin, "codex"))
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(runDir, "repository")); !os.IsNotExist(err) {
		t.Fatal("disposable checkout left behind", err)
	}
	report, err := privateRead(filepath.Join(runDir, "report.md"), 65536)
	if err != nil || !strings.Contains(string(report), "no PR warranted") {
		t.Fatal(string(report), err)
	}
	input, _ := os.ReadFile(filepath.Join(runDir, "report.md.input"))
	if !strings.Contains(string(input), "scheduled_for: "+slot.Format(time.RFC3339)) || !strings.Contains(string(input), task.Repository) {
		t.Fatal("missing intended occurrence or repository")
	}
	meta, _ := os.ReadFile(filepath.Join(runDir, "run.json"))
	if !strings.Contains(string(meta), `"state": "succeeded"`) {
		t.Fatal(string(meta))
	}
}
