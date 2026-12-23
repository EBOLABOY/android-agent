package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// defaultVDisplayStatePath lives under /data/adb/android_agent (NOT the helper
	// cache in /data/local/tmp/.ag_cache) so managed packages survive cache cleanup
	// and can be restored after an abnormal restart.
	defaultVDisplayStatePath = "/data/adb/android_agent/vdisplay_state.json"
	vdisplayPolicyVersion    = 1

	// vdisplayOverflowPasses/vdisplayOverflowDelay bound how long a launch may be
	// delayed by task-overflow repair. Policy failures never fail the launch.
	vdisplayOverflowPasses = 2
	vdisplayOverflowDelay  = 150 * time.Millisecond
)

// vdisplayMuteOps are the AppOps operations set to "ignore" for packages launched on
// the virtual display and restored afterwards. Ops that the device does not expose
// (e.g. `appops get` fails or prints nothing parseable) are skipped.
var vdisplayMuteOps = []string{"PLAY_AUDIO", "TAKE_AUDIO_FOCUS"}

type managedVDisplayPackage struct {
	Package    string            `json:"package"`
	PrevModes  map[string]string `json:"prev_modes,omitempty"`
	MutedOps   []string          `json:"muted_ops,omitempty"`
	RecordedAt string            `json:"recorded_at,omitempty"`
}

type vdisplayPolicyState struct {
	Version   int                      `json:"version"`
	DisplayID int                      `json:"display_id,omitempty"`
	Packages  []managedVDisplayPackage `json:"packages,omitempty"`
	UpdatedAt string                   `json:"updated_at,omitempty"`
}

// vdisplayCommandRunner executes one policy command and returns combined output.
// It is injectable so the policy can be tested without Android binaries.
type vdisplayCommandRunner func(ctx context.Context, name string, args ...string) ([]byte, error)

// vdisplayPolicy tracks packages launched on the hidden virtual display, mutes their
// audio via `cmd appops`, repairs tasks that Android overflowed onto display 0, and
// restores the audio modes when the virtual display is destroyed or on recovery.
type vdisplayPolicy struct {
	mu        sync.Mutex
	statePath string
	run       vdisplayCommandRunner
	now       func() time.Time
}

func newVDisplayPolicy(statePath string, run vdisplayCommandRunner) *vdisplayPolicy {
	if strings.TrimSpace(statePath) == "" {
		statePath = defaultVDisplayStatePath
	}
	if run == nil {
		run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, name, args...).CombinedOutput()
		}
	}
	return &vdisplayPolicy{
		statePath: statePath,
		run:       run,
		now:       time.Now,
	}
}

func (p *vdisplayPolicy) nowString() string {
	if p.now == nil {
		return time.Now().UTC().Format(time.RFC3339)
	}
	return p.now().UTC().Format(time.RFC3339)
}

func (p *vdisplayPolicy) loadStateLocked() (vdisplayPolicyState, error) {
	var st vdisplayPolicyState
	data, err := os.ReadFile(p.statePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, nil
		}
		return st, fmt.Errorf("read vdisplay policy state %s: %w", p.statePath, err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return st, nil
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return vdisplayPolicyState{}, fmt.Errorf("parse vdisplay policy state %s: %w", p.statePath, err)
	}
	return st, nil
}

func (p *vdisplayPolicy) saveStateLocked(st vdisplayPolicyState) error {
	if len(st.Packages) == 0 {
		return p.removeStateLocked()
	}
	st.Version = vdisplayPolicyVersion
	st.UpdatedAt = p.nowString()
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(p.statePath), 0o700); err != nil {
		return fmt.Errorf("mkdir vdisplay policy dir: %w", err)
	}
	tmp := p.statePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write vdisplay policy state: %w", err)
	}
	if err := os.Rename(tmp, p.statePath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("install vdisplay policy state: %w", err)
	}
	return nil
}

func (p *vdisplayPolicy) removeStateLocked() error {
	err := os.Remove(p.statePath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_ = os.Remove(p.statePath + ".tmp")
	return nil
}

func findManagedPackage(st *vdisplayPolicyState, pkg string) int {
	for i := range st.Packages {
		if st.Packages[i].Package == pkg {
			return i
		}
	}
	return -1
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// AfterLaunch applies vdisplay policy for a package just started on displayID.
// It returns an error for diagnostics/tests, but callers (LaunchAppOnDisplay,
// OpenDeepLinkOnDisplay) intentionally ignore it so policy problems never break a launch.
func (p *vdisplayPolicy) AfterLaunch(ctx context.Context, pkg string, displayID int) error {
	pkg = strings.TrimSpace(pkg)
	if pkg == "" || displayID <= 0 {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	var firstErr error
	if err := p.muteLocked(ctx, pkg, displayID); err != nil && firstErr == nil {
		firstErr = err
	}
	// Overflow repair is independent of muting: even if appops fails we still move a
	// managed package task that Android put on display 0 back to the virtual display.
	if err := p.fixOverflowLocked(ctx, pkg, displayID); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// muteLocked records pkg in the persistent state file and sets its audio appops to
// ignore, saving the previous modes for a later restore.
func (p *vdisplayPolicy) muteLocked(ctx context.Context, pkg string, displayID int) error {
	st, err := p.loadStateLocked()
	if err != nil {
		return err
	}
	idx := findManagedPackage(&st, pkg)
	entry := managedVDisplayPackage{Package: pkg, PrevModes: map[string]string{}}
	if idx >= 0 {
		entry = st.Packages[idx]
	}

	changed := idx < 0 || st.DisplayID != displayID
	st.DisplayID = displayID
	for _, op := range vdisplayMuteOps {
		if entry.PrevModes == nil {
			entry.PrevModes = map[string]string{}
		}
		// Already recorded on a previous launch (or previous query).
		if _, seen := entry.PrevModes[op]; seen {
			continue
		}
		mode, ok := p.getAppOpModeLocked(ctx, pkg, op)
		if !ok {
			// The query may report "No app ops" for an op still at its default. Keep
			// an empty prior mode and use "default" on restore; still apply "ignore"
			// below so audio is muted even when the prior mode cannot be read.
			mode = ""
		}
		entry.PrevModes[op] = mode
		if !containsString(entry.MutedOps, op) {
			entry.MutedOps = append(entry.MutedOps, op)
		}
		changed = true
	}
	if entry.RecordedAt == "" {
		entry.RecordedAt = p.nowString()
		changed = true
	}
	if idx < 0 {
		st.Packages = append(st.Packages, entry)
	} else {
		st.Packages[idx] = entry
	}
	// Persist BEFORE muting so a crash between set and save can still be recovered.
	if changed {
		if err := p.saveStateLocked(st); err != nil {
			return err
		}
	}

	var firstErr error
	for _, op := range entry.MutedOps {
		out, err := p.run(ctx, "/system/bin/cmd", "appops", "set", pkg, op, "ignore")
		if err != nil && firstErr == nil {
			firstErr = fmt.Errorf("appops set %s %s ignore: %w (%s)", pkg, op, err, strings.TrimSpace(string(out)))
		}
	}
	return firstErr
}

func (p *vdisplayPolicy) getAppOpModeLocked(ctx context.Context, pkg, op string) (string, bool) {
	out, err := p.run(ctx, "/system/bin/cmd", "appops", "get", pkg, op)
	if err != nil {
		return "", false
	}
	mode := parseAppOpsMode(op, string(out))
	if mode == "" {
		return "", false
	}
	return mode, true
}

// restoreEntryLocked resets the audio appops of one managed package to the modes
// captured before it was muted (or "default" when unknown).
func (p *vdisplayPolicy) restoreEntryLocked(ctx context.Context, entry managedVDisplayPackage) error {
	ops := entry.MutedOps
	if len(ops) == 0 && len(entry.PrevModes) > 0 {
		// Tolerate state written without MutedOps: restore every recorded op.
		ops = make([]string, 0, len(entry.PrevModes))
		for op := range entry.PrevModes {
			if containsString(vdisplayMuteOps, op) {
				ops = append(ops, op)
			}
		}
		sort.Strings(ops)
	}
	var firstErr error
	for _, op := range ops {
		mode := entry.PrevModes[op]
		if mode == "" {
			mode = "default"
		}
		out, err := p.run(ctx, "/system/bin/cmd", "appops", "set", entry.Package, op, mode)
		if err != nil {
			if isIgnorableAppOpsError(string(out)) {
				continue
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("restore appops %s %s=%s: %w (%s)", entry.Package, op, mode, err, strings.TrimSpace(string(out)))
			}
		}
	}
	return firstErr
}

// restoreAllLocked restores every managed package. Entries whose restore command
// failed are kept in the state file so a later Destroy/recovery can retry them.
func (p *vdisplayPolicy) restoreAllLocked(ctx context.Context) error {
	st, err := p.loadStateLocked()
	if err != nil {
		return err
	}
	if len(st.Packages) == 0 {
		return p.removeStateLocked()
	}
	var remaining []managedVDisplayPackage
	var firstErr error
	for _, entry := range st.Packages {
		if err := p.restoreEntryLocked(ctx, entry); err != nil {
			remaining = append(remaining, entry)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	st.Packages = remaining
	if len(remaining) == 0 {
		if err := p.removeStateLocked(); err != nil && firstErr == nil {
			firstErr = err
		}
		return firstErr
	}
	if err := p.saveStateLocked(st); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// RestoreAll restores the audio modes of all packages recorded for the virtual
// display and clears the state file. It is called on Destroy and when the helper is
// stopped.
func (p *vdisplayPolicy) RestoreAll(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.restoreAllLocked(ctx)
}

// Recover restores leftover state from a previous backend process (abnormal exit).
// It is invoked during backend initialization; a missing state file is a no-op.
func (p *vdisplayPolicy) Recover(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.restoreAllLocked(ctx)
}

// fixOverflowLocked finds tasks of pkg that Android placed on display 0 instead of
// the virtual display and tries `am task move-root-task-to-display <taskId> <displayId>`.
func (p *vdisplayPolicy) fixOverflowLocked(ctx context.Context, pkg string, displayID int) error {
	var firstErr error
	for pass := 0; pass < vdisplayOverflowPasses; pass++ {
		out, err := p.run(ctx, "/system/bin/dumpsys", "activity", "activities")
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("dumpsys activity activities: %w (%s)", err, strings.TrimSpace(string(out)))
			}
			return firstErr
		}
		overflow := overflowedRootTasks(string(out), pkg, displayID)
		if len(overflow) == 0 {
			return firstErr
		}
		for _, taskID := range overflow {
			moveOut, moveErr := p.run(ctx, "/system/bin/am", "task", "move-root-task-to-display", strconv.Itoa(taskID), strconv.Itoa(displayID))
			if moveErr != nil && firstErr == nil {
				firstErr = fmt.Errorf("move task %d to display %d: %w (%s)", taskID, displayID, moveErr, strings.TrimSpace(string(moveOut)))
			}
		}
		if pass+1 >= vdisplayOverflowPasses {
			break
		}
		if err := sleepCtx(ctx, vdisplayOverflowDelay); err != nil {
			return err
		}
	}
	return firstErr
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// applyVDisplayPolicy runs the best-effort post-launch policy with a bounded budget.
// It is deliberately silent on errors: muting/overflow repair must never fail a launch.
func (b *ShellBackend) applyVDisplayPolicy(ctx context.Context, pkg string, displayID int) {
	if b == nil || b.vdispPolicy == nil || displayID <= 0 || strings.TrimSpace(pkg) == "" {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = b.vdispPolicy.AfterLaunch(pctx, pkg, displayID)
}

// restoreVDisplayPolicy restores audio appops for all managed packages and clears
// the state file. Called on Destroy, helper Stop/Close and backend initialization.
func (b *ShellBackend) restoreVDisplayPolicy() {
	if b == nil || b.vdispPolicy == nil {
		return
	}
	rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = b.vdispPolicy.Recover(rctx)
}

// isIgnorableAppOpsError reports whether a failed `cmd appops set` is permanent
// (package/op gone) and therefore safe to drop from the managed state.
func isIgnorableAppOpsError(out string) bool {
	low := strings.ToLower(out)
	for _, needle := range []string{"unknown package", "no app ops", "unknown operation", "not found", "does not exist"} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

// parseAppOpsMode extracts the mode for op from `cmd appops get <pkg> <op>` output.
// Examples: "PLAY_AUDIO: allow", "Uid mode: PLAY_AUDIO: ignore",
// "PLAY_AUDIO: allow; time=+1s". It returns "" when no known mode is present.
func parseAppOpsMode(op, out string) string {
	op = strings.ToUpper(strings.TrimSpace(op))
	if op == "" || out == "" {
		return ""
	}
	re := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(op) + `\s*:\s*([a-zA-Z]+)`)
	m := re.FindStringSubmatch(out)
	if len(m) != 2 {
		return ""
	}
	mode := strings.ToLower(strings.TrimSpace(m[1]))
	switch mode {
	case "allow", "ignore", "deny", "default", "foreground", "ask", "errored":
		return mode
	default:
		return ""
	}
}

// taskDisplayEntry is one root task parsed from `dumpsys activity activities`.
type taskDisplayEntry struct {
	TaskID    int
	DisplayID int
	Packages  []string
}

func (e taskDisplayEntry) hasPackage(pkg string) bool {
	for _, p := range e.Packages {
		if p == pkg {
			return true
		}
	}
	return false
}

var (
	displaySectionRe = regexp.MustCompile(`^Display #(\d+)\b`)
	taskHeaderRe     = regexp.MustCompile(`^\*\s*Task\{[^}]*#(\d+)`)
	activityTaskRe   = regexp.MustCompile(`\bt(\d+)\}`)
)

// parseTaskDisplayDump parses `dumpsys activity activities` into root tasks with
// their display ids and the packages of the activity records inside each task.
func parseTaskDisplayDump(dump string) []taskDisplayEntry {
	var out []taskDisplayEntry
	displayID := -1
	curTask := -1
	idxByTask := make(map[int]int)

	for _, line := range strings.Split(dump, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" {
			continue
		}
		if m := displaySectionRe.FindStringSubmatch(trim); len(m) == 2 {
			displayID, _ = strconv.Atoi(m[1])
			curTask = -1
			continue
		}
		if strings.HasPrefix(trim, "Display #") {
			displayID = -1
			curTask = -1
			continue
		}
		// Global summary lines appear after all Display sections and must not be
		// attributed to the last parsed task.
		if strings.HasPrefix(trim, "ResumedActivity:") || strings.HasPrefix(trim, "mResumedActivity:") ||
			strings.HasPrefix(trim, "Resumed:") || strings.HasPrefix(trim, "ActivityTaskSupervisor state:") {
			curTask = -1
			continue
		}
		if m := taskHeaderRe.FindStringSubmatch(trim); len(m) == 2 {
			tid, _ := strconv.Atoi(m[1])
			curTask = tid
			if idx, ok := idxByTask[tid]; ok {
				if out[idx].DisplayID < 0 && displayID >= 0 {
					out[idx].DisplayID = displayID
				}
			} else {
				idxByTask[tid] = len(out)
				out = append(out, taskDisplayEntry{TaskID: tid, DisplayID: displayID})
			}
			continue
		}
		if curTask < 0 {
			continue
		}
		if m := fgRecordRe.FindStringSubmatch(trim); len(m) == 3 {
			// Attribute an ActivityRecord only when its trailing task id matches the
			// current root task; other records may be summaries for a different task.
			if tm := activityTaskRe.FindStringSubmatch(trim); len(tm) == 2 {
				if tid, err := strconv.Atoi(tm[1]); err == nil && tid != curTask {
					continue
				}
			}
			idx := idxByTask[curTask]
			if !containsString(out[idx].Packages, m[1]) {
				out[idx].Packages = append(out[idx].Packages, m[1])
			}
		}
	}
	return out
}

// overflowedRootTasks returns sorted root task ids belonging to pkg that are on
// display 0 even though the package was supposed to launch on targetDisplayID (>0).
func overflowedRootTasks(activitiesDump, pkg string, targetDisplayID int) []int {
	pkg = strings.TrimSpace(pkg)
	if pkg == "" || targetDisplayID <= 0 {
		return nil
	}
	seen := make(map[int]bool)
	var ids []int
	for _, e := range parseTaskDisplayDump(activitiesDump) {
		if e.DisplayID != 0 || !e.hasPackage(pkg) || seen[e.TaskID] {
			continue
		}
		seen[e.TaskID] = true
		ids = append(ids, e.TaskID)
	}
	sort.Ints(ids)
	return ids
}
