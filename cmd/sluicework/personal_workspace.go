package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"sluicework/internal/personalworkspace"
	"sluicework/internal/schedule"
)

func personalWorkspaceCommand(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("personal-agent workspace {login|sign-out|accounts|select|chat|prepare|preview|approve|tasks|revoke|acknowledge|retry-publication|pause|resume|status|tick|install-service}")
	}
	op := args[0]
	f := flag.NewFlagSet("personal-agent workspace "+op, flag.ContinueOnError)
	f.SetOutput(out)
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir := f.String("dir", filepath.Join(home, ".local", "share", "sluicework", "personal-workspace"), "private OS-user-owned workspace")
	account := f.String("account", "", "explicit ChatGPT account label")
	file := f.String("file", "", "private task proposal JSON (mode 600)")
	taskID := f.String("task", "", "task ID")
	runID := f.String("run", "", "exact occurrence to review")
	apply := f.Bool("apply", false, "publish an exact retained patch after interactive local confirmation")
	model := f.String("model", "", "model for an ad-hoc conversation")
	cwd := f.String("cwd", "", "ad-hoc chat working directory; default private scratch directory")
	codex := f.String("codex", "codex", "reviewed official Codex CLI executable")
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("use named flags; prompts belong in a task file or interactive chat")
	}
	w, err := personalworkspace.Open(*dir)
	if err != nil {
		return err
	}
	print := func(value any) error { e := json.NewEncoder(out); e.SetIndent("", "  "); return e.Encode(value) }
	switch op {
	case "login":
		if *account == "" {
			return errors.New("provide --account personal (or another stable label)")
		}
		fmt.Fprintln(out, "Continue with ChatGPT using the official Codex CLI. This profile is private to Sluicework; existing Codex sessions are unchanged. Schedules pause until you resume them.")
		return w.Login(ctx, *account, *codex, in, out, os.Stderr)
	case "accounts":
		s, err := w.State()
		if err != nil {
			return err
		}
		names := []string{}
		for name := range s.Accounts {
			names = append(names, name)
		}
		sort.Strings(names)
		return print(map[string]any{"accounts": names, "activeAccount": s.ActiveAccount, "paused": s.Paused})
	case "sign-out":
		return w.SignOut(ctx, *account, *codex, out)
	case "select":
		return w.Select(*account)
	case "chat":
		return w.Chat(ctx, personalworkspace.ChatOptions{Account: *account, Directory: *cwd, Model: *model, Binary: *codex, In: in, Out: out, Err: os.Stderr})
	case "prepare":
		if *file == "" {
			return errors.New("provide --file with a private task definition")
		}
		t, err := personalworkspace.ReadTask(*file)
		if err != nil {
			return err
		}
		if err := w.Prepare(t); err != nil {
			return err
		}
		fmt.Fprintf(out, "Prepared %s. Nothing is enabled. Review with: sluicework personal-agent workspace preview --task %s\n", t.ID, t.ID)
		return nil
	case "preview", "approve":
		t, err := w.Proposal(*taskID)
		if err != nil {
			return err
		}
		if err := print(t); err != nil {
			return err
		}
		fmt.Fprintln(out, "This exact prompt and occurrence will use the named ChatGPT account. One run at a time, fresh conversation and current-main checkout, workspace-write sandbox and network access. Reports and unpublished work remain private. Warranted PRs require a separate local publication preview and confirmation. No automatic retries, merge or deployment. Same-OS-user processes share this account's authority. Read-only chat is separate.")
		if op == "preview" {
			return nil
		}
		if err := confirmLocal(in, out, "Type approve to authorize this background task: ", "approve"); err != nil {
			return err
		}
		if err := w.Approve(t.ID, personalworkspace.Digest(t)); err != nil {
			return err
		}
		fmt.Fprintln(out, "Approved. Use workspace resume when ready; approval does not resume a paused scheduler.")
		return nil
	case "revoke":
		if *taskID == "" {
			return errors.New("provide --task")
		}
		return w.Revoke(*taskID)
	case "retry-publication":
		p, hash, patch, err := w.PreviewPublication(*runID)
		if err != nil {
			return err
		}
		if err := print(map[string]any{"publication": p, "previewHash": hash, "patch": patch, "draft": true}); err != nil {
			return err
		}
		fmt.Fprintln(out, "Review the exact diff, validation and public PR text for private information. This only publishes retained edits; it does not rerun research, tests, merge or deploy. A changed main or uncertain PR request stops publication. The original scheduler pause state is preserved.")
		if !*apply {
			return nil
		}
		if err := confirmLocal(in, out, "Type publish to push this exact patch and open or recover its draft PR: ", "publish"); err != nil {
			return err
		}
		url, err := w.RetryPublication(ctx, *runID, hash)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, url)
		return nil
	case "acknowledge":
		r, hash, err := w.RunReceipt(*runID)
		if err != nil {
			return err
		}
		if err := print(r); err != nil {
			return err
		}
		fmt.Fprintln(out, "Inspect this occurrence's private report/log and GitHub effects. Stop any leftover Codex, build or Git processes before acknowledging. This never retries the occurrence or claims its work did not happen.")
		if err := confirmLocal(in, out, "Type acknowledge after reconciling this exact occurrence: ", "acknowledge"); err != nil {
			return err
		}
		return w.Acknowledge(*runID, hash)
	case "pause":
		return w.Pause(true)
	case "resume":
		return w.Pause(false)
	case "tasks", "status":
		s, err := w.State()
		if err != nil {
			return err
		}
		items := []map[string]any{}
		for _, a := range s.Tasks {
			next, _ := schedule.NextOccurrence(a.Task.Cron, a.Task.Timezone, time.Now())
			items = append(items, map[string]any{"id": a.Task.ID, "name": a.Task.Name, "account": a.Task.Account, "repository": a.Task.Repository, "cron": a.Task.Cron, "timezone": a.Task.Timezone, "expires": a.Task.Expires, "nextOccurrence": next, "activeAccountMatches": a.Task.Account == s.ActiveAccount})
		}
		sort.Slice(items, func(i, j int) bool { return items[i]["id"].(string) < items[j]["id"].(string) })
		uncertain, err := w.UncertainRuns()
		if err != nil {
			return err
		}
		runs, err := w.RecentRuns()
		if err != nil {
			return err
		}
		return print(map[string]any{"paused": s.Paused, "activeAccount": s.ActiveAccount, "tasks": items, "uncertainOccurrences": uncertain, "recentRuns": runs, "reportsDirectory": filepath.Join(w.Dir, "runs"), "requiresAwakeMac": true})
	case "tick":
		return w.Tick(ctx, time.Now(), func(ctx context.Context, a personalworkspace.Approved, slot time.Time, runDir string) error {
			return w.Run(ctx, a, slot, runDir, *codex)
		})
	case "install-service":
		binary, err := os.Executable()
		if err != nil {
			return err
		}
		path, err := w.InstallService(binary, *codex)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Installed your login scheduler: %s\nExisting pause and approval state are preserved. The Mac must be awake and you must be logged in.\n", path)
		return nil
	default:
		return errors.New("unknown personal workspace operation")
	}
}
