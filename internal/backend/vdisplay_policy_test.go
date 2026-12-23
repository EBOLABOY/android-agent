package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseAppOpsMode(t *testing.T) {
	cases := []struct {
		name string
		op   string
		out  string
		want string
	}{
		{"simple_allow", "PLAY_AUDIO", "PLAY_AUDIO: allow\n", "allow"},
		{"uid_mode_ignore", "PLAY_AUDIO", "Uid mode: PLAY_AUDIO: ignore\n", "ignore"},
		{"with_time_suffix", "TAKE_AUDIO_FOCUS", "TAKE_AUDIO_FOCUS: allow; time=+1m2s\n", "allow"},
		{"case_insensitive", "PLAY_AUDIO", "play_audio: ALLOW\n", "allow"},
		{"default_mode", "PLAY_AUDIO", "PLAY_AUDIO: default\n", "default"},
		{"foreground_mode", "PLAY_AUDIO", "PLAY_AUDIO: foreground\n", "foreground"},
		{"no_ops_for_package", "PLAY_AUDIO", "No app ops for package: 10123 com.demo\n", ""},
		{"other_op_only", "PLAY_AUDIO", "TAKE_AUDIO_FOCUS: allow\n", ""},
		{"empty_output", "PLAY_AUDIO", "", ""},
		{"empty_op", "", "PLAY_AUDIO: allow\n", ""},
		{"unknown_mode_token", "PLAY_AUDIO", "PLAY_AUDIO: something\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseAppOpsMode(tc.op, tc.out); got != tc.want {
				t.Fatalf("parseAppOpsMode(%q, %q) = %q, want %q", tc.op, tc.out, got, tc.want)
			}
		})
	}
}

const testActivitiesWithOverflow = `Display #0 (activities from top to bottom):
  * Task{aaa #101 type=standard mode=fullscreen translucent=true sz=1}
    * Hist #0: ActivityRecord{bbb u0 com.jingdong.app.mall/.MainFrameActivity t101}
      packageName=com.jingdong.app.mall processName=com.jingdong.app.mall
      rootOfTask=true task=Task{aaa #101}
  * Task{ddd #102 type=standard mode=fullscreen}
    * Hist #0: ActivityRecord{eee u0 com.android.settings/.Settings t102}
      packageName=com.android.settings processName=com.android.settings
Display #7 (activities from top to bottom):
  * Task{fff #303 type=standard mode=fullscreen}
    * Hist #0: ActivityRecord{ggg u0 com.microsoft.emmx/.MainActivity t303}
      packageName=com.microsoft.emmx processName=com.microsoft.emmx
  topResumedActivity=ActivityRecord{hhh u0 com.other.app/.Other t999}
ResumedActivity: ActivityRecord{bbb u0 com.jingdong.app.mall/.MainFrameActivity t101}
`

const testActivitiesAfterMove = `Display #0 (activities from top to bottom):
  * Task{ddd #102 type=standard mode=fullscreen}
    * Hist #0: ActivityRecord{eee u0 com.android.settings/.Settings t102}
      packageName=com.android.settings processName=com.android.settings
Display #7 (activities from top to bottom):
  * Task{aaa #101 type=standard mode=fullscreen translucent=true sz=1}
    * Hist #0: ActivityRecord{bbb u0 com.jingdong.app.mall/.MainFrameActivity t101}
      packageName=com.jingdong.app.mall processName=com.jingdong.app.mall
  * Task{fff #303 type=standard mode=fullscreen}
    * Hist #0: ActivityRecord{ggg u0 com.microsoft.emmx/.MainActivity t303}
      packageName=com.microsoft.emmx processName=com.microsoft.emmx
`

func TestParseTaskDisplayDump(t *testing.T) {
	entries := parseTaskDisplayDump(testActivitiesWithOverflow)
	if len(entries) != 3 {
		t.Fatalf("expected 3 root tasks, got %d: %+v", len(entries), entries)
	}
	byID := make(map[int]taskDisplayEntry)
	for _, e := range entries {
		byID[e.TaskID] = e
	}
	if e := byID[101]; e.DisplayID != 0 || !e.hasPackage("com.jingdong.app.mall") {
		t.Fatalf("task 101 parsed wrong: %+v", e)
	}
	if e := byID[102]; e.DisplayID != 0 || !e.hasPackage("com.android.settings") || e.hasPackage("com.jingdong.app.mall") {
		t.Fatalf("task 102 parsed wrong: %+v", e)
	}
	if e := byID[303]; e.DisplayID != 7 || !e.hasPackage("com.microsoft.emmx") {
		t.Fatalf("task 303 parsed wrong: %+v", e)
	}
	if byID[303].hasPackage("com.other.app") {
		t.Fatalf("activity record for task 999 leaked into task 303: %+v", byID[303])
	}
	// Global ResumedActivity after all Display sections must not be attributed to a task.
	for _, e := range entries {
		if e.TaskID != 101 && e.hasPackage("com.jingdong.app.mall") {
			t.Fatalf("global resumed activity leaked into task %d: %+v", e.TaskID, e)
		}
	}

	if got := overflowedRootTasks(testActivitiesWithOverflow, "com.jingdong.app.mall", 7); len(got) != 1 || got[0] != 101 {
		t.Fatalf("expected overflow [101] for JD on display 0, got %v", got)
	}
	if got := overflowedRootTasks(testActivitiesWithOverflow, "com.android.settings", 7); len(got) != 1 || got[0] != 102 {
		t.Fatalf("expected overflow [102] for settings, got %v", got)
	}
	if got := overflowedRootTasks(testActivitiesWithOverflow, "com.microsoft.emmx", 7); len(got) != 0 {
		t.Fatalf("task already on display 7 must not be reported as overflow, got %v", got)
	}
	if got := overflowedRootTasks(testActivitiesWithOverflow, "com.jingdong.app.mall", 0); len(got) != 0 {
		t.Fatalf("display 0 target has no overflow concept, got %v", got)
	}
	if got := overflowedRootTasks(testActivitiesWithOverflow, "", 7); len(got) != 0 {
		t.Fatalf("empty package must return no overflow, got %v", got)
	}
	if got := overflowedRootTasks("garbage without display headers", "com.jingdong.app.mall", 7); len(got) != 0 {
		t.Fatalf("malformed dump must return no overflow, got %v", got)
	}
}

func TestVDisplayPolicyStatePathIsStable(t *testing.T) {
	if defaultVDisplayStatePath != "/data/adb/android_agent/vdisplay_state.json" {
		t.Fatalf("unexpected default state path %q", defaultVDisplayStatePath)
	}
	if strings.Contains(defaultVDisplayStatePath, ".ag_cache") || strings.Contains(defaultVDisplayStatePath, "/data/local/tmp") {
		t.Fatal("vdisplay policy state must not live in the helper cache")
	}
}

func TestVDisplayPolicyAfterLaunchMuteOverflowAndRestore(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "android_agent", "vdisplay_state.json")
	const pkg = "com.jingdong.app.mall"

	var mu sync.Mutex
	var cmds []string
	moved := false
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		cmds = append(cmds, name+" "+strings.Join(args, " "))
		switch name {
		case "/system/bin/cmd":
			if len(args) >= 2 && args[0] == "appops" {
				switch args[1] {
				case "get":
					op := args[len(args)-1]
					return []byte(op + ": allow\n"), nil
				case "set":
					return nil, nil
				}
			}
			return []byte("unexpected cmd"), fmt.Errorf("unexpected cmd args %v", args)
		case "/system/bin/dumpsys":
			if moved {
				return []byte(testActivitiesAfterMove), nil
			}
			return []byte(testActivitiesWithOverflow), nil
		case "/system/bin/am":
			if len(args) >= 4 && args[0] == "task" && args[1] == "move-root-task-to-display" {
				if args[2] == "101" && args[3] == "7" {
					moved = true
					return nil, nil
				}
				return []byte("bad task"), fmt.Errorf("unexpected move target %v", args)
			}
			return []byte("unexpected am"), fmt.Errorf("unexpected am args %v", args)
		}
		return []byte("unexpected binary"), fmt.Errorf("unexpected binary %s", name)
	}

	p := newVDisplayPolicy(statePath, run)
	ctx := context.Background()

	// First launch: records pkg, mutes both ops, moves overflowed task #101 to display 7.
	if err := p.AfterLaunch(ctx, pkg, 7); err != nil {
		t.Fatalf("AfterLaunch failed: %v", err)
	}
	// Second launch of the same package must not duplicate the record or re-query appops.
	if err := p.AfterLaunch(ctx, pkg, 7); err != nil {
		t.Fatalf("second AfterLaunch failed: %v", err)
	}

	data, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("state file not written to %s: %v", statePath, err)
	}
	var st vdisplayPolicyState
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatalf("state file is not valid JSON: %v\n%s", err, data)
	}
	if st.Version != vdisplayPolicyVersion || st.DisplayID != 7 {
		t.Fatalf("unexpected state header: %+v", st)
	}
	if len(st.Packages) != 1 {
		t.Fatalf("expected exactly 1 managed package, got %+v", st.Packages)
	}
	entry := st.Packages[0]
	if entry.Package != pkg || len(entry.MutedOps) != 2 {
		t.Fatalf("unexpected managed entry: %+v", entry)
	}
	if entry.PrevModes["PLAY_AUDIO"] != "allow" || entry.PrevModes["TAKE_AUDIO_FOCUS"] != "allow" {
		t.Fatalf("previous appop modes not captured: %+v", entry.PrevModes)
	}

	mu.Lock()
	snapshot := append([]string(nil), cmds...)
	mu.Unlock()
	joined := strings.Join(snapshot, "\n")
	for _, want := range []string{
		"/system/bin/cmd appops set " + pkg + " PLAY_AUDIO ignore",
		"/system/bin/cmd appops set " + pkg + " TAKE_AUDIO_FOCUS ignore",
		"/system/bin/am task move-root-task-to-display 101 7",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected command %q in:\n%s", want, joined)
		}
	}
	if got := strings.Count(joined, "/system/bin/cmd appops get"); got != 2 {
		t.Fatalf("expected exactly 2 appops get queries across two launches, got %d:\n%s", got, joined)
	}
	if got := strings.Count(joined, "/system/bin/am task move-root-task-to-display"); got != 1 {
		t.Fatalf("expected exactly one task move, got %d:\n%s", got, joined)
	}
	if got := strings.Count(joined, "/system/bin/dumpsys activity activities"); got != 3 {
		t.Fatalf("expected 3 dumpsys calls (2 first launch, 1 second), got %d:\n%s", got, joined)
	}

	// Restore: previous modes are set back and the state file is removed.
	if err := p.RestoreAll(ctx); err != nil {
		t.Fatalf("RestoreAll failed: %v", err)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("expected state file removed after restore, stat err=%v", err)
	}
	mu.Lock()
	joined = strings.Join(cmds, "\n")
	mu.Unlock()
	for _, want := range []string{
		"/system/bin/cmd appops set " + pkg + " PLAY_AUDIO allow",
		"/system/bin/cmd appops set " + pkg + " TAKE_AUDIO_FOCUS allow",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected restore command %q in:\n%s", want, joined)
		}
	}
	// Restoring again is a no-op.
	before := len(cmds)
	if err := p.RestoreAll(ctx); err != nil {
		t.Fatalf("second RestoreAll failed: %v", err)
	}
	mu.Lock()
	after := len(cmds)
	mu.Unlock()
	if after != before {
		t.Fatalf("second RestoreAll ran %d extra commands", after-before)
	}
}

func TestVDisplayPolicyRecoverLeftoverState(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "vdisplay_state.json")
	const pkg = "com.microsoft.emmx"
	st := vdisplayPolicyState{
		Version:   vdisplayPolicyVersion,
		DisplayID: 7,
		Packages: []managedVDisplayPackage{{
			Package:   pkg,
			PrevModes: map[string]string{"PLAY_AUDIO": "allow", "TAKE_AUDIO_FOCUS": "deny"},
			MutedOps:  []string{"PLAY_AUDIO", "TAKE_AUDIO_FOCUS"},
		}},
	}
	data, _ := json.MarshalIndent(st, "", "  ")
	if err := os.WriteFile(statePath, data, 0o600); err != nil {
		t.Fatalf("write stale state: %v", err)
	}

	var cmds []string
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		cmds = append(cmds, name+" "+strings.Join(args, " "))
		return nil, nil
	}
	p := newVDisplayPolicy(statePath, run)

	// Simulate new backend init recovering a crashed process's state file.
	be := NewShellBackend("", 500*time.Millisecond)
	be.vdispPolicy = p
	be.restoreVDisplayPolicy()

	joined := strings.Join(cmds, "\n")
	for _, want := range []string{
		"/system/bin/cmd appops set " + pkg + " PLAY_AUDIO allow",
		"/system/bin/cmd appops set " + pkg + " TAKE_AUDIO_FOCUS deny",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected recovery command %q in:\n%s", want, joined)
		}
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("expected stale state file removed after recovery, stat err=%v", err)
	}
}

func TestVDisplayPolicyRecoverIgnoresPermanentAppOpsErrors(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "vdisplay_state.json")
	st := vdisplayPolicyState{
		Version:   vdisplayPolicyVersion,
		DisplayID: 7,
		Packages: []managedVDisplayPackage{{
			Package:   "com.uninstalled.app",
			PrevModes: map[string]string{"PLAY_AUDIO": "allow"},
			MutedOps:  []string{"PLAY_AUDIO"},
		}},
	}
	data, _ := json.MarshalIndent(st, "", "  ")
	if err := os.WriteFile(statePath, data, 0o600); err != nil {
		t.Fatalf("write stale state: %v", err)
	}
	run := func(_ context.Context, _ string, _ ...string) ([]byte, error) {
		return []byte("Unknown package: com.uninstalled.app"), errors.New("exit status 1")
	}
	p := newVDisplayPolicy(statePath, run)
	if err := p.Recover(context.Background()); err != nil {
		t.Fatalf("permanent appops error should be treated as already restored, got %v", err)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("expected state cleared after ignorable error, stat err=%v", err)
	}
}

func TestVDisplayPolicyRestoreFailureKeepsStateForRetry(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "vdisplay_state.json")
	const pkg = "com.demo.app"
	st := vdisplayPolicyState{
		Version:   vdisplayPolicyVersion,
		DisplayID: 7,
		Packages: []managedVDisplayPackage{{
			Package:   pkg,
			PrevModes: map[string]string{"PLAY_AUDIO": "allow", "TAKE_AUDIO_FOCUS": "allow"},
			MutedOps:  []string{"PLAY_AUDIO", "TAKE_AUDIO_FOCUS"},
		}},
	}
	data, _ := json.MarshalIndent(st, "", "  ")
	if err := os.WriteFile(statePath, data, 0o600); err != nil {
		t.Fatalf("write stale state: %v", err)
	}

	fail := true
	run := func(_ context.Context, _ string, _ ...string) ([]byte, error) {
		if fail {
			return []byte("Operation not allowed"), errors.New("exit status 1")
		}
		return nil, nil
	}
	p := newVDisplayPolicy(statePath, run)
	if err := p.Recover(context.Background()); err == nil {
		t.Fatal("expected Recover error when appops restore fails")
	}
	leftover, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("state file must remain after failed restore: %v", err)
	}
	var gotState vdisplayPolicyState
	if err := json.Unmarshal(leftover, &gotState); err != nil || len(gotState.Packages) != 1 {
		t.Fatalf("expected 1 leftover managed package, err=%v state=%+v", err, gotState)
	}

	fail = false
	if err := p.Recover(context.Background()); err != nil {
		t.Fatalf("retry Recover failed: %v", err)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("expected state removed after successful retry, stat err=%v", err)
	}
}

func TestVDisplayPolicyFailuresDoNotLoseManagedState(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "vdisplay_state.json")
	const pkg = "com.demo.app"
	failRun := func(_ context.Context, _ string, _ ...string) ([]byte, error) {
		return []byte("permission denied"), errors.New("exit status 1")
	}
	p := newVDisplayPolicy(statePath, failRun)
	ctx := context.Background()

	// Every policy command failing must still record the package so a later restore
	// can undo whatever did get applied.
	if err := p.AfterLaunch(ctx, pkg, 7); err == nil {
		t.Fatal("expected AfterLaunch error when all policy commands fail")
	}
	data, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("state file should be written even when appops/dumpsys fail: %v", err)
	}
	var st vdisplayPolicyState
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatalf("bad state JSON: %v", err)
	}
	if len(st.Packages) != 1 || st.Packages[0].Package != pkg {
		t.Fatalf("expected recorded package, got %+v", st.Packages)
	}
	// Prior mode unknown -> empty string, and both ops are still marked to be restored
	// to "default".
	entry := st.Packages[0]
	if len(entry.MutedOps) != 2 || entry.PrevModes["PLAY_AUDIO"] != "" || entry.PrevModes["TAKE_AUDIO_FOCUS"] != "" {
		t.Fatalf("unexpected entry after failed queries: %+v", entry)
	}

	var restoreCmds []string
	p.run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		restoreCmds = append(restoreCmds, name+" "+strings.Join(args, " "))
		return nil, nil
	}
	if err := p.RestoreAll(ctx); err != nil {
		t.Fatalf("RestoreAll with working commands failed: %v", err)
	}
	joined := strings.Join(restoreCmds, "\n")
	for _, want := range []string{
		"/system/bin/cmd appops set " + pkg + " PLAY_AUDIO default",
		"/system/bin/cmd appops set " + pkg + " TAKE_AUDIO_FOCUS default",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected default restore %q in:\n%s", want, joined)
		}
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("expected state cleared after restore, stat err=%v", err)
	}
}

func TestIsIgnorableAppOpsError(t *testing.T) {
	ignorable := []string{
		"Unknown package: com.foo",
		"No app ops for package: 10123 com.foo",
		"Unknown operation: FOO",
		"Package com.foo not found",
		"UID does not exist",
	}
	for _, out := range ignorable {
		if !isIgnorableAppOpsError(out) {
			t.Fatalf("expected ignorable: %q", out)
		}
	}
	if isIgnorableAppOpsError("Permission Denial: requires android.permission.MANAGE_APP_OPS_MODES") {
		t.Fatal("permission error must not be ignored")
	}
}

func TestVDisplayPolicySkipsUnreadablePriorModesButStillMutes(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "vdisplay_state.json")
	const pkg = "com.demo.app"
	var sets, gets int
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name != "/system/bin/cmd" {
			return nil, nil
		}
		if len(args) >= 2 && args[0] == "appops" {
			switch args[1] {
			case "get":
				gets++
				return []byte("No app ops for package: 10123 " + pkg + "\n"), nil
			case "set":
				sets++
				return nil, nil
			}
		}
		return nil, nil
	}
	p := newVDisplayPolicy(statePath, run)
	ctx := context.Background()
	if err := p.AfterLaunch(ctx, pkg, 7); err != nil {
		t.Fatalf("AfterLaunch failed: %v", err)
	}
	if gets != 2 || sets != 2 {
		t.Fatalf("expected 2 gets and 2 mute sets even with unreadable prior modes, got gets=%d sets=%d", gets, sets)
	}
	// Restore uses "default" for unknown prior modes.
	restores := 0
	p.run = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if len(args) >= 2 && args[0] == "appops" && args[1] == "set" && args[len(args)-1] == "default" {
			restores++
		}
		return nil, nil
	}
	if err := p.RestoreAll(ctx); err != nil {
		t.Fatalf("RestoreAll failed: %v", err)
	}
	if restores != 2 {
		t.Fatalf("expected 2 default restores, got %d", restores)
	}
}
