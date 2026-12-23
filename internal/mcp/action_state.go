package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"android-agent/internal/backend"
	"android-agent/internal/guard"
	"android-agent/internal/imgutil"
)

var actionTools = map[string]bool{
	"phone_tap":           true,
	"phone_double_tap":    true,
	"phone_tap_node":      true,
	"phone_scroll_node":   true,
	"phone_long_press":    true,
	"phone_swipe":         true,
	"phone_keyevent":      true,
	"phone_key":           true,
	"phone_input_text":    true,
	"phone_tap_and_type":  true,
	"phone_launch_app":    true,
	"phone_stop_app":      true,
	"phone_open_deeplink": true,
}

// returnStateTools are the action tools whose handler uses finishAction and
// therefore understands return_state/settle_ms. Other action tools (double tap,
// long press, node taps, input text, launches) keep the legacy post-action
// observation path in callTool.
var returnStateTools = map[string]bool{
	"phone_tap":          true,
	"phone_swipe":        true,
	"phone_keyevent":     true,
	"phone_key":          true,
	"phone_tap_and_type": true,
}

const (
	defaultSettleMs       = 350
	defaultAutoMaxWaitMs  = 800
	autoNoChangeConfirmMs = 350
	autoInitialWaitMs     = 70
	autoPollIntervalMs    = 70
)

func isActionTool(name string) bool {
	return actionTools[name]
}

func actionSupportsReturnState(name string) bool {
	return returnStateTools[name]
}

func loopGuardExempt(name string) bool {
	switch name {
	case "phone_status", "phone_device_info", "agent_pause", "agent_resume":
		return true
	default:
		return false
	}
}

func normalizeReturnState(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "none", "auto", "diff", "tree", "screenshot":
		return strings.ToLower(strings.TrimSpace(s))
	default:
		return "auto"
	}
}

func clampSettleMs(ms int) int {
	if ms < 0 {
		return 0
	}
	if ms > 5000 {
		return 5000
	}
	return ms
}

func settleMsFromArgs(args map[string]any) int {
	if _, ok := args["settle_ms"]; ok {
		return clampSettleMs(getInt(args, "settle_ms", 0))
	}
	switch returnStateFromArgs(args) {
	case "none":
		// Fast path: return as soon as the action is injected.
		return 0
	case "auto":
		// Maximum adaptive wait window for slow transitions.
		return defaultAutoMaxWaitMs
	default:
		return defaultSettleMs
	}
}

func returnStateFromArgs(args map[string]any) string {
	return normalizeReturnState(getString(args, "return_state", "auto"))
}

func screenHashFromTree(tree *backend.UITreeResult) string {
	if tree == nil {
		return ""
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00", tree.Package, tree.Activity)
	for _, n := range tree.Nodes {
		fmt.Fprintf(h, "%d|%s|%s|%s|%v|%t|%t|%t|%t|%t|%t\n",
			n.ID, n.Type, n.Label, n.ResourceID, n.Bounds,
			n.Clickable, n.Scrollable, n.Editable, n.Checkable, n.Checked, n.Selected)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func snapshotFromUITree(tree *backend.UITreeResult) backend.ScreenSnapshot {
	snap := backend.ScreenSnapshot{}
	if tree == nil {
		return snap
	}
	snap.Package = tree.Package
	snap.Activity = tree.Activity
	snap.Nodes = tree.Nodes
	snap.Text = tree.Text
	return snap
}

func (s *Server) setScreenHash(displayID int, hash string) {
	if hash == "" {
		return
	}
	s.hashMu.Lock()
	s.screenHashes[displayID] = hash
	s.hashMu.Unlock()
}

func (s *Server) clearScreenHash(displayID int) {
	s.hashMu.Lock()
	delete(s.screenHashes, displayID)
	s.hashMu.Unlock()
}

func (s *Server) getScreenHash(displayID int) string {
	s.hashMu.RLock()
	h := s.screenHashes[displayID]
	s.hashMu.RUnlock()
	return h
}

// loopGuardFor returns the LoopGuard scoped to displayID. Main-screen and
// virtual-display actions therefore never share repetition/no-effect/failure
// streaks.
func (s *Server) loopGuardFor(displayID int) *guard.LoopGuard {
	s.loopGuardMu.Lock()
	defer s.loopGuardMu.Unlock()
	if s.loopGuards == nil {
		s.loopGuards = make(map[int]*guard.LoopGuard)
	}
	g := s.loopGuards[displayID]
	if g == nil {
		g = guard.NewLoopGuard(3, 6)
		s.loopGuards[displayID] = g
	}
	return g
}

func (s *Server) resetLoopGuard(displayID int) {
	s.loopGuardMu.Lock()
	g := s.loopGuards[displayID]
	s.loopGuardMu.Unlock()
	if g != nil {
		g.Reset()
	}
}

func (s *Server) resetAllLoopGuards() {
	s.loopGuardMu.Lock()
	guards := make([]*guard.LoopGuard, 0, len(s.loopGuards))
	for _, g := range s.loopGuards {
		guards = append(guards, g)
	}
	s.loopGuardMu.Unlock()
	for _, g := range guards {
		g.Reset()
	}
}

// fetchUITree obtains a full purified UI tree for displayID. The concrete
// ShellBackend implements display-aware traversal; legacy/fake backends only
// support display 0. Activity is best-effort enriched from the foreground.
func (s *Server) fetchUITree(ctx context.Context, displayID int, opts backend.UITreeOptions) (*backend.UITreeResult, error) {
	opts.DisplayID = displayID
	var (
		tree *backend.UITreeResult
		err  error
	)
	if displayID > 0 {
		db, ok := s.backend.(backend.DisplayUITreeBackend)
		if !ok {
			return nil, fmt.Errorf("backend %s does not support UI trees on display_id=%d", s.backend.Name(), displayID)
		}
		tree, err = db.UITreeForDisplay(ctx, displayID, opts)
	} else {
		tree, err = s.backend.UITree(ctx, opts)
	}
	if err != nil || tree == nil {
		return tree, err
	}
	if tree.DisplayID == 0 && displayID > 0 {
		tree.DisplayID = displayID
	}
	if tree.Activity == "" || tree.Package == "" {
		if fg, ferr := s.backend.ForegroundAppOnDisplay(ctx, displayID); ferr == nil {
			if tree.Package == "" {
				tree.Package = fg.Package
			}
			if tree.Activity == "" {
				tree.Activity = fg.Activity
			}
		}
	}
	return tree, nil
}

// refreshScreenHash fetches a fresh tree and returns a hash for LoopGuard
// noEffect detection. It deliberately does NOT advance ScreenDiffer: only an
// explicit observation/return_state=diff|tree may consume the diff baseline.
func (s *Server) refreshScreenHash(ctx context.Context, displayID int) string {
	tree, err := s.fetchUITree(ctx, displayID, backend.UITreeOptions{})
	if err != nil || tree == nil {
		return ""
	}
	h := screenHashFromTree(tree)
	s.setScreenHash(displayID, h)
	return h
}

// primeScreenHash seeds the LoopGuard pre-action hash without advancing the
// ScreenDiff baseline, so the first post-action diff can still be a full frame.
func (s *Server) primeScreenHash(ctx context.Context, displayID int) string {
	tree, err := s.fetchUITree(ctx, displayID, backend.UITreeOptions{})
	if err != nil || tree == nil {
		return ""
	}
	h := screenHashFromTree(tree)
	s.setScreenHash(displayID, h)
	return h
}

func (s *Server) waitAfterAction(ctx context.Context, settleMs int) error {
	settleMs = clampSettleMs(settleMs)
	if settleMs > 0 {
		if err := sleepCtx(ctx, time.Duration(settleMs)*time.Millisecond); err != nil {
			return err
		}
	}
	if blocked, reason := s.guard.IsActionBlocked(); blocked {
		return errors.New(reason)
	}
	return nil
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

// finishAction builds the single MCP response carrying action metadata plus
// optional post-action state.
//
//   - none: return immediately after injection (settle_ms defaults to 0).
//   - auto (default): adaptively poll the UI tree; return as soon as a changed
//     tree is stable (calculator-style updates) or wait for a slow page
//     transition to become usable; a stable unchanged screen confirms no-change
//     after ~350ms, and a completely empty tree waits up to settle_ms (800ms
//     default) before degrading. Explicit settle_ms is the maximum wait window.
//   - diff/tree: fixed settle_ms wait (350ms default) then one tree read.
//   - screenshot: fixed settle_ms wait then screenshot capture.
func (s *Server) finishAction(ctx context.Context, displayID int, meta map[string]any, returnState string, settleMs int) map[string]any {
	rs := normalizeReturnState(returnState)
	clamped := clampSettleMs(settleMs)
	meta["settle_ms"] = clamped
	meta["return_state"] = rs

	if rs == "auto" {
		return s.finishActionAuto(ctx, displayID, meta, clamped)
	}
	if err := s.waitAfterAction(ctx, clamped); err != nil {
		return textErrorResult(err.Error())
	}

	switch rs {
	case "none":
		meta["state_kind"] = "none"
		return textJSONResult(meta, false)

	case "diff", "tree":
		tree, err := s.fetchUITree(ctx, displayID, backend.UITreeOptions{})
		if err != nil || tree == nil || (tree.Empty && rs == "diff") {
			return s.degradedTreeStateResult(displayID, meta, rs, err)
		}
		return s.buildTreeStateResult(displayID, meta, rs, tree)

	case "screenshot":
		shotMeta, shotContent, err := s.takeScreenshot(ctx, screenshotRequest{
			Width:       s.cfg.ScreenshotWidth,
			Quality:     s.cfg.ScreenshotJPEGQuality,
			DisplayID:   displayID,
			MarkLastTap: true,
		})
		if err != nil {
			if ok, reason := imgutil.DetectProtectedScreenError(err.Error()); ok {
				s.resetLoopGuard(displayID)
				return protectedScreenFailure(reason, err)
			}
			meta["state_kind"] = "none"
			meta["state_requested"] = "screenshot"
			meta["state_degraded"] = true
			meta["state_note"] = "post-action screenshot failed: " + err.Error()
			return textJSONResult(meta, false)
		}
		if p, _ := shotMeta["protected_screen"].(bool); p {
			meta["protected_screen"] = true
			meta["need_user_takeover"] = true
			if r, ok := shotMeta["protected_reason"]; ok {
				meta["protected_reason"] = r
			}
			s.resetLoopGuard(displayID)
		}
		meta["state_kind"] = "screenshot"
		meta["state_nodes"] = 0
		meta["screenshot"] = shotMeta
		// Prefer the target display's UI-tree hash for LoopGuard. If no UI tree is
		// available, the screenshot bytes themselves are the screen observation:
		// use their SHA-256 so repeated identical frames still count as noEffect.
		if s.primeScreenHash(ctx, displayID) != "" {
			meta["state_hash_source"] = "ui_tree"
		} else if jhash, ok := shotMeta["jpeg_sha256"].(string); ok && jhash != "" {
			s.setScreenHash(displayID, jhash)
			meta["state_hash_source"] = "screenshot"
		}
		b, _ := json.Marshal(meta)
		content := []map[string]any{{"type": "text", "text": string(b)}}
		content = append(content, shotContent...)
		return map[string]any{"content": content, "isError": false}

	default:
		meta["state_kind"] = "none"
		return textJSONResult(meta, false)
	}
}

func (s *Server) degradedTreeStateResult(displayID int, meta map[string]any, rs string, err error) map[string]any {
	meta["state_kind"] = "none"
	meta["state_requested"] = rs
	meta["state_degraded"] = true
	// Do not leave a stale pre-action hash behind: with no tree there is no
	// reliable post-action observation for LoopGuard noEffect.
	s.clearScreenHash(displayID)
	if err != nil {
		meta["state_note"] = "UI tree unavailable: " + err.Error()
	} else {
		meta["state_note"] = "target display has no usable UI tree; state omitted"
	}
	return textJSONResult(meta, false)
}

// buildTreeStateResult applies the ScreenDiffer baseline and formats a
// post-action state from an already-fetched tree.
func (s *Server) buildTreeStateResult(displayID int, meta map[string]any, rs string, tree *backend.UITreeResult) map[string]any {
	snap := snapshotFromUITree(tree)
	opaque := len(tree.Nodes) == 0 && strings.TrimSpace(tree.Text) != ""
	var diffRes backend.ScreenDiffResult
	if !opaque {
		diffRes = s.screenDiffer.Update(displayID, snap)
	} else {
		diffRes = backend.ScreenDiffResult{Mode: "full", Full: true, Text: tree.Text}
	}
	s.setScreenHash(displayID, screenHashFromTree(tree))
	stateText := diffRes.Text
	if rs == "tree" || opaque {
		meta["state_kind"] = "tree"
		meta["state_mode"] = "full"
		stateText = tree.Text
		if rs == "diff" {
			meta["state_kind"] = "diff"
			meta["state_full"] = true
		}
	} else {
		meta["state_kind"] = "diff"
		meta["state_mode"] = diffRes.Mode
		meta["state_full"] = diffRes.Full
	}
	meta["state_nodes"] = tree.NodeCount
	meta["state_added"] = diffRes.Added
	meta["state_modified"] = diffRes.Modified
	meta["state_removed"] = diffRes.Removed
	meta["state_changed"] = diffRes.Changed
	meta["state_total"] = diffRes.Total
	b, _ := json.Marshal(meta)
	content := []map[string]any{
		{"type": "text", "text": string(b)},
		{"type": "text", "text": fmt.Sprintf("Post-action state (%s, %s):\n%s", meta["state_kind"], meta["state_mode"], stateText)},
	}
	return map[string]any{"content": content, "isError": false}
}

// finishActionAuto implements the adaptive post-action observation.
//
// The initial delay lets a fast tap/key update render. Polling then exits early
// once a changed tree is observed twice in a row (stable changed frame), which
// keeps calculator-like updates far below the old fixed 350ms settle. If the
// tree stays non-empty and unchanged for autoNoChangeConfirmMs with no
// empty/error poll, the action is reported as a confirmed no-change. If an
// empty/error tree is seen (typical of a page transition), polling waits until
// a usable changed tree appears or the maximum window expires, which prevents
// the old premature state_degraded at 350ms during slow navigation.
func (s *Server) finishActionAuto(ctx context.Context, displayID int, meta map[string]any, maxWaitMs int) map[string]any {
	start := time.Now()
	beforeHash := s.getScreenHash(displayID)
	maxWait := time.Duration(clampSettleMs(maxWaitMs)) * time.Millisecond
	deadline := start.Add(maxWait)

	initial := time.Duration(autoInitialWaitMs) * time.Millisecond
	if maxWait <= 0 {
		initial = 0
	} else if initial > maxWait {
		initial = maxWait
	}
	if err := sleepCtx(ctx, initial); err != nil {
		return textErrorResult(err.Error())
	}

	var (
		bestTree      *backend.UITreeResult
		bestHash      string
		lastUsable    *backend.UITreeResult
		sawChanged    bool
		sawEmptyOrErr bool
		lastErr       error
	)
	noChangeDeadline := start.Add(time.Duration(autoNoChangeConfirmMs) * time.Millisecond)
	if noChangeDeadline.After(deadline) {
		noChangeDeadline = deadline
	}

	for {
		if blocked, reason := s.guard.IsActionBlocked(); blocked {
			return textErrorResult(reason)
		}
		tree, err := s.fetchUITree(ctx, displayID, backend.UITreeOptions{})
		now := time.Now()
		if err == nil && tree != nil && !tree.Empty {
			h := screenHashFromTree(tree)
			lastUsable = tree
			if beforeHash == "" || h != beforeHash {
				if sawChanged && h == bestHash {
					return s.autoTreeResult(displayID, meta, start, tree, true)
				}
				sawChanged = true
				bestTree = tree
				bestHash = h
			}
		} else {
			sawEmptyOrErr = true
			if err != nil {
				lastErr = err
			}
		}

		if sawChanged && bestTree != nil {
			// Use the latest changed tree even if it never stabilized within the window.
			if !now.Before(deadline) {
				return s.autoTreeResult(displayID, meta, start, bestTree, true)
			}
		} else if !sawEmptyOrErr && lastUsable != nil && !now.Before(noChangeDeadline) {
			// Stable non-empty tree with no sign of a transition: confirmed no-change.
			return s.autoTreeResult(displayID, meta, start, lastUsable, false)
		} else if !now.Before(deadline) {
			if lastUsable != nil {
				return s.autoTreeResult(displayID, meta, start, lastUsable, sawChanged)
			}
			meta["state_wait_ms"] = time.Since(start).Milliseconds()
			meta["state_auto"] = true
			return s.degradedTreeStateResult(displayID, meta, "auto", lastErr)
		}

		wait := time.Duration(autoPollIntervalMs) * time.Millisecond
		if remain := time.Until(deadline); remain < wait {
			wait = remain
		}
		if err := sleepCtx(ctx, wait); err != nil {
			return textErrorResult(err.Error())
		}
	}
}

func (s *Server) autoTreeResult(displayID int, meta map[string]any, start time.Time, tree *backend.UITreeResult, changed bool) map[string]any {
	meta["state_wait_ms"] = time.Since(start).Milliseconds()
	meta["state_auto"] = true
	if !changed {
		meta["state_no_change"] = true
	}
	return s.buildTreeStateResult(displayID, meta, "diff", tree)
}

func appendTextBlock(result map[string]any, text string) map[string]any {
	if result == nil {
		return result
	}
	var content []map[string]any
	switch c := result["content"].(type) {
	case []map[string]any:
		content = append(content, c...)
	case []any:
		for _, item := range c {
			if m, ok := item.(map[string]any); ok {
				content = append(content, m)
			}
		}
	}
	content = append(content, map[string]any{"type": "text", "text": text})
	result["content"] = content
	return result
}

func actionResultContentBlocks(result map[string]any) []map[string]any {
	if result == nil {
		return nil
	}
	switch c := result["content"].(type) {
	case []map[string]any:
		return c
	case []any:
		blocks := make([]map[string]any, 0, len(c))
		for _, item := range c {
			if m, ok := item.(map[string]any); ok {
				blocks = append(blocks, m)
			}
		}
		return blocks
	default:
		return nil
	}
}

// actionResultStateDegraded reports whether finishAction attached a metadata
// block saying the post-action UI tree was unavailable/empty. callTool must not
// fetch the tree a second time for LoopGuard in that case.
func actionResultStateDegraded(result map[string]any) bool {
	for _, block := range actionResultContentBlocks(result) {
		if block["type"] != "text" {
			continue
		}
		text, _ := block["text"].(string)
		var meta map[string]any
		if json.Unmarshal([]byte(text), &meta) != nil {
			continue
		}
		degraded, _ := meta["state_degraded"].(bool)
		return degraded
	}
	return false
}

func appendPostActionStateWarning(result map[string]any, warning string) map[string]any {
	if warning == "" {
		return result
	}
	return appendTextBlock(result, "LoopGuard: "+warning)
}

// loopGuardArgsKey uses the deterministic normalizer supplied by the guard
// package so map key order and integral float values do not defeat repetition
// detection.
func loopGuardArgsKey(args map[string]any) string {
	return guard.NormalizeLoopArgs(args)
}

func protectedScreenFailure(reason string, err error) map[string]any {
	meta := map[string]any{
		"ok":                 false,
		"protected_screen":   true,
		"need_user_takeover": true,
		"reason":             reason,
	}
	if err != nil {
		meta["error"] = err.Error()
	}
	b, _ := json.Marshal(meta)
	return map[string]any{
		"content": []map[string]any{
			{"type": "text", "text": string(b)},
			{"type": "text", "text": "PROTECTED_SCREEN: stop automation and ask the user to take over."},
		},
		"isError": false,
	}
}
