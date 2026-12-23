package guard

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestLoopGuardDefaultThresholds(t *testing.T) {
	if DefaultLoopWarnThreshold != 3 || DefaultLoopTripThreshold != 6 {
		t.Fatalf("default thresholds changed: warn=%d trip=%d", DefaultLoopWarnThreshold, DefaultLoopTripThreshold)
	}
	// Thresholds <= 0 fall back to defaults 3/6.
	for _, g := range []*LoopGuard{NewLoopGuard(0, 0), NewLoopGuard(-1, -5)} {
		for i := 1; i <= 5; i++ {
			d := g.Before("phone_tap", fmt.Sprintf(`{"x":%d}`, i), "screen-1")
			if !d.Allowed || d.Blocked {
				t.Fatalf("default thresholds: call %d must be allowed: %+v", i, d)
			}
		}
		// Identical calls: 3rd warns, 6th blocks.
		g.Reset()
		var d LoopDecision
		for i := 1; i <= 6; i++ {
			d = g.Before("phone_tap", `{"x":1,"y":2}`, "screen-1")
			if i < 3 && d.Warning != "" {
				t.Fatalf("defaults: call %d warned too early: %+v", i, d)
			}
			if i >= 3 && i < 6 && d.Warning == "" {
				t.Fatalf("defaults: call %d should warn: %+v", i, d)
			}
			if i < 6 && d.Blocked {
				t.Fatalf("defaults: call %d blocked too early: %+v", i, d)
			}
			if i == 6 && !d.Blocked {
				t.Fatalf("defaults: call 6 must block: %+v", d)
			}
		}
	}
}

func TestLoopGuardCustomThresholds(t *testing.T) {
	g := NewLoopGuard(2, 4)
	key := `{"x":1}`
	if d := g.Before("phone_tap", key, "h"); d.Warning != "" || d.Blocked {
		t.Fatalf("custom: call 1 should be clean: %+v", d)
	}
	if d := g.Before("phone_tap", key, "h"); d.Warning == "" || d.Blocked || !d.Allowed || d.Repeat != 2 {
		t.Fatalf("custom: call 2 should warn: %+v", d)
	}
	if d := g.Before("phone_tap", key, "h"); d.Warning == "" || d.Blocked || d.Repeat != 3 {
		t.Fatalf("custom: call 3 should warn: %+v", d)
	}
	if d := g.Before("phone_tap", key, "h"); !d.Blocked || d.Allowed || d.Repeat != 4 || d.Reason == "" {
		t.Fatalf("custom: call 4 should block: %+v", d)
	}

	// A trip threshold below the warning threshold is raised to the warning threshold.
	g = NewLoopGuard(5, 2)
	for i := 1; i <= 4; i++ {
		if d := g.Before("phone_tap", key, "h"); d.Blocked || d.Warning != "" {
			t.Fatalf("raised trip: call %d should be clean: %+v", i, d)
		}
	}
	if d := g.Before("phone_tap", key, "h"); !d.Blocked || d.Allowed || d.Repeat != 5 {
		t.Fatalf("raised trip: call 5 should block: %+v", d)
	}
}

func TestLoopGuardRepeatWarnAt3BlockAt6AndRecover(t *testing.T) {
	g := NewLoopGuard(3, 6)
	key := NormalizeLoopArgs(map[string]any{"x": 100, "y": 200})

	for i := 1; i <= 2; i++ {
		d := g.Before("phone_tap", key, "hash-A")
		if !d.Allowed || d.Blocked || d.Warning != "" || d.Reason != "" {
			t.Fatalf("call %d should be clean: %+v", i, d)
		}
		if d.Repeat != i || d.NoEffect != 0 || d.Failures != 0 {
			t.Fatalf("call %d counts = %+v", i, d)
		}
	}
	// 3rd consecutive identical call: allowed with a non-empty warning string.
	d := g.Before("phone_tap", key, "hash-A")
	if !d.Allowed || d.Blocked || d.Warning == "" || d.Reason != "" || d.Repeat != 3 {
		t.Fatalf("3rd identical call must be allowed with Warning text: %+v", d)
	}
	if !strings.Contains(d.Warning, "3 times") || !strings.Contains(d.Warning, "phone_tap") {
		t.Fatalf("warning should mention count and tool, got %q", d.Warning)
	}
	for i := 4; i <= 5; i++ {
		d = g.Before("phone_tap", key, "hash-A")
		if !d.Allowed || d.Blocked || d.Warning == "" || d.Repeat != i {
			t.Fatalf("call %d should still warn but stay allowed: %+v", i, d)
		}
	}
	// 6th consecutive identical call: blocked before execution.
	d = g.Before("phone_tap", key, "hash-A")
	if d.Allowed || !d.Blocked || d.Reason == "" || d.Warning != "" || d.Repeat != 6 {
		t.Fatalf("6th identical call must be blocked with Reason text: %+v", d)
	}
	if !strings.Contains(d.Reason, "6 times") || !strings.Contains(d.Reason, "phone_tap") {
		t.Fatalf("block reason should mention count and tool, got %q", d.Reason)
	}
	// Further identical attempts stay blocked.
	d = g.Before("phone_tap", key, "hash-A")
	if d.Allowed || !d.Blocked || d.Repeat != 7 {
		t.Fatalf("7th identical call must stay blocked: %+v", d)
	}

	// Changing arguments resets the repeat streak (but not a tripped no-effect/failure streak).
	d = g.Before("phone_tap", NormalizeLoopArgs(map[string]any{"x": 101, "y": 200}), "hash-A")
	if !d.Allowed || d.Blocked || d.Warning != "" || d.Repeat != 1 {
		t.Fatalf("different arguments should reset repeat and be allowed: %+v", d)
	}
	// Changing tool resets the repeat streak too.
	d = g.Before("phone_swipe", NormalizeLoopArgs(map[string]any{"x": 101, "y": 200}), "hash-A")
	if !d.Allowed || d.Warning != "" || d.Repeat != 1 {
		t.Fatalf("different tool should reset repeat: %+v", d)
	}
}

func TestLoopGuardRepeatKeyIncludesScreenHashAndNormalizesArgs(t *testing.T) {
	g := NewLoopGuard(3, 6)
	// Same semantic JSON with different key order/whitespace must count as identical.
	variants := []string{
		`{"x":1,"y":2}`,
		`{"y": 2, "x": 1}`,
		` { "x" : 1 , "y" : 2 } `,
	}
	for i, a := range variants {
		d := g.Before("phone_tap", a, "h1")
		if d.Repeat != i+1 {
			t.Fatalf("variant %d should count as repeat %d, got %+v", i, i+1, d)
		}
		if i == 2 && d.Warning == "" {
			t.Fatalf("3 semantically identical arg variants should warn: %+v", d)
		}
	}

	// A changed screen hash means the same call is no longer a repeat.
	d := g.Before("phone_tap", variants[0], "h2")
	if !d.Allowed || d.Blocked || d.Warning != "" || d.Repeat != 1 {
		t.Fatalf("new screen hash should reset repeat count: %+v", d)
	}
	// Same args/hash but different tool is a different key.
	d = g.Before("phone_swipe", variants[0], "h2")
	if d.Repeat != 1 || d.Warning != "" {
		t.Fatalf("different tool must not inherit repeat count: %+v", d)
	}
}

func TestLoopGuardNoEffectWarnTripAndScreenRecovery(t *testing.T) {
	g := NewLoopGuard(3, 6)
	const hash = "hash-A"

	for i := 1; i <= 6; i++ {
		// Distinct args keep Repeat at 1 so only the no-effect counter grows.
		key := NormalizeLoopArgs(map[string]any{"x": i, "y": 100})
		d := g.Before("phone_tap", key, hash)
		if !d.Allowed || d.Blocked {
			t.Fatalf("no-effect call %d should be allowed before execution: %+v", i, d)
		}
		if d.Repeat != 1 {
			t.Fatalf("no-effect call %d: expected Repeat=1, got %+v", i, d)
		}
		if i < 4 && (d.Warning != "" || d.NoEffect != i-1) {
			t.Fatalf("no-effect call %d: expected clean with NoEffect=%d, got %+v", i, i-1, d)
		}
		if i >= 4 && (d.Warning == "" || d.NoEffect != i-1) {
			t.Fatalf("no-effect call %d: expected warning with NoEffect=%d, got %+v", i, i-1, d)
		}
		// Successful action whose screen hash did not change: noEffect increments.
		g.After("phone_tap", true, hash, hash, false)
	}

	// After 6 ineffective actions, the next action is blocked once.
	d := g.Before("phone_tap", `{"x":99}`, hash)
	if d.Allowed || !d.Blocked || d.NoEffect != 6 || d.Repeat != 1 || d.Reason == "" || d.Warning != "" {
		t.Fatalf("7th action after 6 no-effect actions must be blocked: %+v", d)
	}
	if !strings.Contains(d.Reason, "no screen change") {
		t.Fatalf("block reason should mention no screen change, got %q", d.Reason)
	}
	// The no-effect trip is one-shot: the blocked Before consumed it and reset NoEffect to 0,
	// so a new/different call is allowed immediately with a fresh budget and can succeed.
	d = g.Before("phone_swipe", `{"different":true}`, hash)
	if !d.Allowed || d.Blocked || d.Warning != "" || d.NoEffect != 0 || d.Repeat != 1 {
		t.Fatalf("one-shot no-effect trip should allow the next call: %+v", d)
	}
	g.After("phone_swipe", true, hash, hash, false) // its outcome starts a fresh no-effect streak
	d = g.Before("phone_tap", `{"x":100}`, hash)
	if !d.Allowed || d.Blocked || d.Warning != "" || d.NoEffect != 1 {
		t.Fatalf("one-shot recovery should restart no-effect counting from 0: %+v", d)
	}

	// A screen change observed at Before also clears an in-progress no-effect streak.
	g = NewLoopGuard(3, 6)
	for i := 1; i <= 2; i++ {
		g.Before("phone_tap", fmt.Sprintf(`{"x":%d}`, i), hash)
		g.After("phone_tap", true, hash, hash, false) // NoEffect -> 2
	}
	d = g.Before("phone_tap", `{"x":3}`, "hash-B")
	if !d.Allowed || d.Blocked || d.Warning != "" || d.NoEffect != 0 || d.Repeat != 1 {
		t.Fatalf("screen hash change should clear no-effect streak: %+v", d)
	}
	// The new screen becomes the baseline: identical next call is just Repeat=1, not a reset bug.
	d = g.Before("phone_tap", `{"x":4}`, "hash-B")
	if !d.Allowed || d.NoEffect != 0 || d.Repeat != 1 {
		t.Fatalf("subsequent call on new screen should be clean: %+v", d)
	}
}

func TestLoopGuardNoEffectReadOnlyAndEffectRules(t *testing.T) {
	g := NewLoopGuard(3, 6)
	const h, h2 = "h1", "h2"

	// One action with no screen change -> NoEffect=1.
	if d := g.Before("phone_tap", `{"x":1}`, h); !d.Allowed || d.NoEffect != 0 {
		t.Fatalf("initial action: %+v", d)
	}
	g.After("phone_tap", true, h, h, false)

	// Read-only tools with an unchanged screen neither increment nor reset NoEffect.
	for i, args := range []string{`{"max_nodes":50}`, `{"max_nodes":100}`, `{"max_nodes":200}`} {
		d := g.Before("phone_ui_tree", args, h)
		if !d.Allowed || d.NoEffect != 1 || d.Repeat != 1 || d.Warning != "" {
			t.Fatalf("read-only call %d should leave NoEffect=1: %+v", i, d)
		}
		g.After("phone_ui_tree", false, h, h, false)
	}
	// The next action still sees the accumulated NoEffect=1 before incrementing.
	if d := g.Before("phone_tap", `{"x":2}`, h); d.NoEffect != 1 {
		t.Fatalf("read-only calls must not reset or increment NoEffect: %+v", d)
	}
	// A changed screen observed by a read-only call resets NoEffect.
	g.After("phone_tap", true, h, h, false) // NoEffect -> 2
	if d := g.Before("phone_ui_tree", `{"max_nodes":300}`, h); d.NoEffect != 2 {
		t.Fatalf("expected NoEffect=2 before read-only observe: %+v", d)
	}
	g.After("phone_ui_tree", false, h, h2, false) // screen changed -> reset
	if d := g.Before("phone_tap", `{"x":3}`, h2); !d.Allowed || d.NoEffect != 0 {
		t.Fatalf("screen change observed by read-only tool should reset NoEffect: %+v", d)
	}
	g.After("phone_tap", true, h2, h2, false) // NoEffect -> 1
	if d := g.Before("phone_tap", `{"x":4}`, h2); d.NoEffect != 1 {
		t.Fatalf("expected NoEffect=1 before effective action: %+v", d)
	}

	// A successful action that changes the screen resets NoEffect and Failures.
	g.After("phone_tap", true, h2, "h3", false)
	if d := g.Before("phone_swipe", `{"x":5}`, "h3"); !d.Allowed || d.NoEffect != 0 || d.Failures != 0 {
		t.Fatalf("effective action should reset NoEffect: %+v", d)
	}

	// External screen change seen only at Before also resets NoEffect.
	g.After("phone_swipe", true, "h3", "h3", false) // NoEffect -> 1
	if d := g.Before("phone_tap", `{"x":6}`, "h4"); d.NoEffect != 0 || !d.Allowed {
		t.Fatalf("external screen change at Before should reset NoEffect: %+v", d)
	}
}

func TestLoopGuardFailuresWarnTripAndResetOnSuccess(t *testing.T) {
	g := NewLoopGuard(3, 6)
	const hash = "hash-F"

	// Read-only failing calls with distinct args: Repeat stays 1 and NoEffect is untouched,
	// isolating the failure counter.
	for i := 1; i <= 6; i++ {
		key := NormalizeLoopArgs(map[string]any{"max_depth": i})
		d := g.Before("phone_ui_tree", key, hash)
		if !d.Allowed || d.Blocked {
			t.Fatalf("failing call %d should be allowed before execution: %+v", i, d)
		}
		if i < 4 && (d.Warning != "" || d.Failures != i-1 || d.NoEffect != 0) {
			t.Fatalf("failing call %d: expected clean with Failures=%d, got %+v", i, i-1, d)
		}
		if i >= 4 && (d.Warning == "" || d.Failures != i-1 || d.NoEffect != 0) {
			t.Fatalf("failing call %d: expected warning with Failures=%d, got %+v", i, i-1, d)
		}
		g.After("phone_ui_tree", false, hash, hash, true)
	}
	d := g.Before("phone_ui_tree", `{"max_depth":99}`, hash)
	if d.Allowed || !d.Blocked || d.Failures != 6 || d.NoEffect != 0 || d.Repeat != 1 || d.Reason == "" {
		t.Fatalf("7th call after 6 consecutive failures must be blocked: %+v", d)
	}
	if !strings.Contains(d.Reason, "failed") {
		t.Fatalf("failure block reason should mention failures, got %q", d.Reason)
	}

	// The failure trip is one-shot: the blocked Before consumed it and reset Failures to 0,
	// so the next new/different call gets a fresh budget and can succeed.
	d = g.Before("phone_ui_tree", `{"max_depth":100}`, hash)
	if !d.Allowed || d.Blocked || d.Warning != "" || d.Failures != 0 || d.NoEffect != 0 || d.Repeat != 1 {
		t.Fatalf("one-shot failure trip should allow the next call with a fresh budget: %+v", d)
	}
	g.After("phone_ui_tree", false, hash, hash, false) // succeeds -> Failures stays 0
	d = g.Before("phone_ui_tree", `{"max_depth":101}`, hash)
	if !d.Allowed || d.Blocked || d.Warning != "" || d.Failures != 0 {
		t.Fatalf("successful recovery call should leave Failures at 0: %+v", d)
	}

	// A single success resets the consecutive failure streak before it can trip.
	g = NewLoopGuard(3, 6)
	for i := 1; i <= 3; i++ {
		g.Before("phone_ui_tree", fmt.Sprintf(`{"max_depth":%d}`, i), hash)
		g.After("phone_ui_tree", false, hash, hash, true)
	}
	d = g.Before("phone_ui_tree", `{"max_depth":4}`, hash)
	if !d.Allowed || d.Warning == "" || d.Failures != 3 {
		t.Fatalf("expected failure warning at 3: %+v", d)
	}
	g.After("phone_ui_tree", false, hash, hash, false) // success resets failures
	d = g.Before("phone_ui_tree", `{"max_depth":5}`, hash)
	if !d.Allowed || d.Blocked || d.Warning != "" || d.Failures != 0 {
		t.Fatalf("success should reset Failures and clear warning: %+v", d)
	}
	// A later failure restarts the streak at 1.
	g.After("phone_ui_tree", false, hash, hash, true)
	d = g.Before("phone_ui_tree", `{"max_depth":6}`, hash)
	if d.Failures != 1 || d.Warning != "" || d.Blocked {
		t.Fatalf("failure streak should restart after success: %+v", d)
	}
}

func TestLoopGuardActionFailureAndScreenChangeInterplay(t *testing.T) {
	g := NewLoopGuard(3, 6)

	// Failed action without screen change increments BOTH Failures and NoEffect.
	g.Before("phone_tap", `{"x":1}`, "h1")
	g.After("phone_tap", true, "h1", "h1", true)
	d := g.Before("phone_tap", `{"x":2}`, "h1")
	if d.Failures != 1 || d.NoEffect != 1 || d.Warning != "" || d.Blocked {
		t.Fatalf("failed no-effect action should count as both failure and no-effect: %+v", d)
	}

	// Failed action that did change the screen increments Failures but resets NoEffect.
	g.After("phone_tap", true, "h1", "h2", true)
	d = g.Before("phone_tap", `{"x":3}`, "h2")
	if d.Failures != 2 || d.NoEffect != 0 || d.Warning != "" || d.Blocked {
		t.Fatalf("failed action with screen change should reset NoEffect only: %+v", d)
	}

	// Successful action with an unchanged screen increments NoEffect and resets Failures.
	g.After("phone_tap", true, "h2", "h2", false)
	d = g.Before("phone_tap", `{"x":4}`, "h2")
	if d.Failures != 0 || d.NoEffect != 1 || d.Warning != "" || d.Blocked {
		t.Fatalf("successful no-effect action should reset Failures and increment NoEffect: %+v", d)
	}

	// Successful action that moved the screen resets both.
	g.After("phone_tap", true, "h2", "h3", false)
	d = g.Before("phone_tap", `{"x":5}`, "h3")
	if d.Failures != 0 || d.NoEffect != 0 || d.Warning != "" || d.Blocked {
		t.Fatalf("successful effective action should reset both streaks: %+v", d)
	}
}

func TestLoopGuardNoEffectRequiresObservedHashes(t *testing.T) {
	// Failed action whose screen could not be re-hashed (afterHash empty, as the server does
	// for failed actions): only the failure counter moves; NoEffect is unknown, not unchanged.
	g := NewLoopGuard(3, 6)
	g.Before("phone_tap", `{"x":1}`, "h")
	g.After("phone_tap", true, "h", "", true)
	d := g.Before("phone_tap", `{"x":2}`, "h")
	if d.Failures != 1 || d.NoEffect != 0 || d.Warning != "" || d.Blocked {
		t.Fatalf("unknown-if-changed failed action must only increment Failures: %+v", d)
	}
	// With two observed equal hashes a failed action counts as both, as documented.
	g.After("phone_tap", true, "h", "h", true)
	d = g.Before("phone_tap", `{"x":3}`, "h")
	if d.Failures != 2 || d.NoEffect != 1 {
		t.Fatalf("failed action with observed unchanged screen should count as both: %+v", d)
	}
	// A read-only call with no after hash (empty) leaves NoEffect unchanged.
	g.After("phone_ui_tree", false, "h", "", false)
	d = g.Before("phone_ui_tree", `{"max_nodes":10}`, "h")
	if d.NoEffect != 1 || d.Failures != 0 {
		t.Fatalf("read-only call with empty after hash must leave NoEffect unchanged: %+v", d)
	}

	// Action with an empty before hash (screen state unknown before the call) and a known
	// after hash must not be counted as no-effect; once hashes are observable, counting resumes.
	g = NewLoopGuard(3, 6)
	g.Before("phone_tap", `{"x":1}`, "")
	g.After("phone_tap", true, "", "h2", false)
	d = g.Before("phone_tap", `{"x":2}`, "h2")
	if d.NoEffect != 0 || d.Failures != 0 || !d.Allowed {
		t.Fatalf("action with unknown before hash must not increment NoEffect: %+v", d)
	}
	g.After("phone_tap", true, "h2", "h2", false)
	d = g.Before("phone_tap", `{"x":3}`, "h2")
	if d.NoEffect != 1 {
		t.Fatalf("observed equal hashes should resume NoEffect counting: %+v", d)
	}
}

func TestLoopGuardOneShotRecoveryNoEffect(t *testing.T) {
	g := NewLoopGuard(3, 6)
	const h = "h"
	for i := 1; i <= 6; i++ {
		d := g.Before("phone_tap", fmt.Sprintf(`{"x":%d}`, i), h)
		if d.Blocked || !d.Allowed {
			t.Fatalf("no-effect action %d should be allowed: %+v", i, d)
		}
		g.After("phone_tap", true, h, h, false)
	}

	// The trip itself is still reported (with the tripped count and reason) ...
	d := g.Before("phone_tap", `{"x":99}`, h)
	if d.Allowed || !d.Blocked || d.NoEffect != 6 || d.Warning != "" || d.Reason == "" {
		t.Fatalf("7th action after 6 no-effect actions must be blocked once: %+v", d)
	}
	// ... but it is one-shot: the very next, different call gets a fresh budget immediately.
	d = g.Before("phone_swipe", `{"x":1}`, h)
	if !d.Allowed || d.Blocked || d.Warning != "" || d.NoEffect != 0 || d.Repeat != 1 {
		t.Fatalf("one-shot no-effect trip should allow the next call with fresh counters: %+v", d)
	}
	// That new call can succeed and move the screen; the fresh budget keeps counting normally.
	g.After("phone_swipe", true, h, "h2", false)
	d = g.Before("phone_tap", `{"x":100}`, "h2")
	if !d.Allowed || d.Blocked || d.Warning != "" || d.NoEffect != 0 || d.Failures != 0 || d.Repeat != 1 {
		t.Fatalf("call after recovered screen change should be clean: %+v", d)
	}
	g.After("phone_tap", true, "h2", "h2", false)
	d = g.Before("phone_tap", `{"x":101}`, "h2")
	if !d.Allowed || d.NoEffect != 1 || d.Warning != "" {
		t.Fatalf("no-effect counting should restart from zero after a one-shot trip: %+v", d)
	}
}

func TestLoopGuardOneShotRecoveryFailures(t *testing.T) {
	g := NewLoopGuard(3, 6)
	const h = "h"
	for i := 1; i <= 6; i++ {
		d := g.Before("phone_ui_tree", fmt.Sprintf(`{"max_depth":%d}`, i), h)
		if d.Blocked || !d.Allowed {
			t.Fatalf("failing call %d should be allowed: %+v", i, d)
		}
		g.After("phone_ui_tree", false, h, h, true)
	}

	d := g.Before("phone_ui_tree", `{"max_depth":99}`, h)
	if d.Allowed || !d.Blocked || d.Failures != 6 || d.NoEffect != 0 || d.Warning != "" || d.Reason == "" {
		t.Fatalf("7th call after 6 failures must be blocked once: %+v", d)
	}
	// The blocked Before consumed the failure trip, so a new/different call is allowed at once.
	d = g.Before("phone_ui_tree", `{"max_depth":100}`, h)
	if !d.Allowed || d.Blocked || d.Warning != "" || d.Failures != 0 || d.NoEffect != 0 || d.Repeat != 1 {
		t.Fatalf("one-shot failure trip should allow the next call with a fresh budget: %+v", d)
	}
	// The recovering call can succeed; failures stay cleared and later failures restart at 1.
	g.After("phone_ui_tree", false, h, h, false)
	d = g.Before("phone_tap", `{"x":1}`, h)
	if !d.Allowed || d.Blocked || d.Warning != "" || d.Failures != 0 || d.NoEffect != 0 {
		t.Fatalf("successful recovery call should leave both streaks at zero: %+v", d)
	}
	g.After("phone_tap", true, h, h, false)
	d = g.Before("phone_ui_tree", `{"max_depth":101}`, h)
	if !d.Allowed || d.Blocked || d.Warning != "" || d.Failures != 0 || d.NoEffect != 1 {
		t.Fatalf("failure counting should restart from zero after a one-shot trip: %+v", d)
	}
}

func TestLoopGuardOneShotRecoveryFailedActions(t *testing.T) {
	// Mirrors the server path for failed actions: afterHash is empty, so only Failures moves.
	g := NewLoopGuard(3, 6)
	const h = "h"
	for i := 1; i <= 6; i++ {
		d := g.Before("phone_tap", fmt.Sprintf(`{"x":%d}`, i), h)
		if d.Blocked || !d.Allowed {
			t.Fatalf("failed action %d should be allowed: %+v", i, d)
		}
		if d.Failures != i-1 || d.NoEffect != 0 {
			t.Fatalf("failed action %d: expected Failures=%d NoEffect=0, got %+v", i, i-1, d)
		}
		g.After("phone_tap", true, h, "", true)
	}
	d := g.Before("phone_tap", `{"x":99}`, h)
	if d.Allowed || !d.Blocked || d.Failures != 6 || d.NoEffect != 0 || d.Reason == "" {
		t.Fatalf("7th failed action after 6 failures must be blocked once: %+v", d)
	}
	d = g.Before("phone_tap", `{"x":100}`, h)
	if !d.Allowed || d.Blocked || d.Warning != "" || d.Failures != 0 || d.NoEffect != 0 || d.Repeat != 1 {
		t.Fatalf("one-shot failure trip should allow the next action with fresh counters: %+v", d)
	}
}

func TestLoopGuardRepeatTripStaysLatched(t *testing.T) {
	g := NewLoopGuard(3, 6)
	key := `{"x":1}`
	for i := 1; i <= 5; i++ {
		if d := g.Before("phone_tap", key, "h"); !d.Allowed || d.Blocked {
			t.Fatalf("call %d before the trip should be allowed: %+v", i, d)
		}
	}
	// 6th identical call is blocked, and the repeat trip stays latched for identical calls.
	for i := 6; i <= 9; i++ {
		d := g.Before("phone_tap", key, "h")
		if d.Allowed || !d.Blocked || d.Repeat != i || d.Warning != "" || d.Reason == "" {
			t.Fatalf("identical call %d must stay blocked with Repeat=%d: %+v", i, i, d)
		}
	}
	// Changing arguments releases the latch and starts a fresh repeat count.
	d := g.Before("phone_tap", `{"x":2}`, "h")
	if !d.Allowed || d.Blocked || d.Warning != "" || d.Repeat != 1 {
		t.Fatalf("different args should release the repeat latch: %+v", d)
	}
	// Returning to the old args is also a fresh streak because the call key changed.
	d = g.Before("phone_tap", key, "h")
	if !d.Allowed || d.Blocked || d.Warning != "" || d.Repeat != 1 {
		t.Fatalf("old args after a key change should start a fresh streak: %+v", d)
	}

	// A changed screen hash releases the latch for identical tool+args.
	g = NewLoopGuard(3, 6)
	var last LoopDecision
	for i := 0; i < 6; i++ {
		last = g.Before("phone_tap", key, "h1")
	}
	if !last.Blocked {
		t.Fatalf("expected repeat trip on 6th identical call: %+v", last)
	}
	d = g.Before("phone_tap", key, "h2")
	if !d.Allowed || d.Blocked || d.Warning != "" || d.Repeat != 1 {
		t.Fatalf("new screen hash should release the repeat latch: %+v", d)
	}

	// Reset clears a latched repeat trip.
	g = NewLoopGuard(3, 6)
	for i := 0; i < 6; i++ {
		last = g.Before("phone_tap", key, "h1")
	}
	if !last.Blocked {
		t.Fatalf("expected repeat trip before Reset: %+v", last)
	}
	g.Reset()
	d = g.Before("phone_tap", key, "h1")
	if !d.Allowed || d.Blocked || d.Warning != "" || d.Repeat != 1 || d.NoEffect != 0 || d.Failures != 0 {
		t.Fatalf("Reset must clear a latched repeat trip: %+v", d)
	}
}

func TestLoopGuardResetClearsAllCounters(t *testing.T) {
	// Tripped via repeat.
	g := NewLoopGuard(3, 6)
	for i := 0; i < 6; i++ {
		if d := g.Before("phone_tap", `{"x":1}`, "h"); i == 5 && !d.Blocked {
			t.Fatalf("expected repeat trip on 6th call: %+v", d)
		}
	}
	g.Reset()
	d := g.Before("phone_tap", `{"x":1}`, "h")
	if !d.Allowed || d.Blocked || d.Warning != "" || d.Reason != "" || d.Repeat != 1 || d.NoEffect != 0 || d.Failures != 0 {
		t.Fatalf("Reset should clear repeat state: %+v", d)
	}

	// Tripped via no-effect.
	g = NewLoopGuard(3, 6)
	for i := 0; i < 6; i++ {
		g.Before("phone_tap", fmt.Sprintf(`{"x":%d}`, i), "h")
		g.After("phone_tap", true, "h", "h", false)
	}
	if d := g.Before("phone_tap", `{"x":100}`, "h"); !d.Blocked || d.NoEffect != 6 {
		t.Fatalf("expected no-effect trip: %+v", d)
	}
	g.Reset()
	d = g.Before("phone_tap", `{"x":100}`, "h")
	if !d.Allowed || d.Blocked || d.Warning != "" || d.Repeat != 1 || d.NoEffect != 0 || d.Failures != 0 {
		t.Fatalf("Reset should clear no-effect state: %+v", d)
	}

	// Tripped via failures.
	g = NewLoopGuard(3, 6)
	for i := 0; i < 6; i++ {
		g.Before("phone_ui_tree", fmt.Sprintf(`{"max_depth":%d}`, i), "h")
		g.After("phone_ui_tree", false, "h", "h", true)
	}
	if d := g.Before("phone_ui_tree", `{"max_depth":100}`, "h"); !d.Blocked || d.Failures != 6 {
		t.Fatalf("expected failure trip: %+v", d)
	}
	g.Reset()
	d = g.Before("phone_ui_tree", `{"max_depth":100}`, "h")
	if !d.Allowed || d.Blocked || d.Warning != "" || d.Repeat != 1 || d.NoEffect != 0 || d.Failures != 0 {
		t.Fatalf("Reset should clear failure state: %+v", d)
	}

	// Reset preserves configured thresholds.
	g = NewLoopGuard(2, 4)
	g.Reset()
	g.Before("phone_tap", `{"x":1}`, "h")
	if d := g.Before("phone_tap", `{"x":1}`, "h"); !d.Allowed || d.Warning == "" || d.Blocked {
		t.Fatalf("Reset must preserve custom warn threshold 2: %+v", d)
	}
}

func TestLoopGuardNormalizeArgsKeyAndToolClassification(t *testing.T) {
	// NormalizeLoopArgs: deterministic JSON with sorted keys and canonical numbers.
	if got := NormalizeLoopArgs(nil); got != "{}" {
		t.Fatalf("NormalizeLoopArgs(nil) = %q, want {}", got)
	}
	if got := NormalizeLoopArgs(map[string]any{}); got != "{}" {
		t.Fatalf("NormalizeLoopArgs(empty) = %q, want {}", got)
	}
	if got := NormalizeLoopArgs(map[string]any{"y": 2, "x": 1}); got != `{"x":1,"y":2}` {
		t.Fatalf("NormalizeLoopArgs sort failed: %q", got)
	}
	nested := map[string]any{"b": map[string]any{"z": true, "a": []any{1, "two"}}, "a": 1.0}
	first := NormalizeLoopArgs(nested)
	for i := 0; i < 10; i++ {
		if got := NormalizeLoopArgs(nested); got != first {
			t.Fatalf("NormalizeLoopArgs is not deterministic: %q vs %q", got, first)
		}
	}
	if first != `{"a":1,"b":{"a":[1,"two"],"z":true}}` {
		t.Fatalf("unexpected nested normalized args: %q", first)
	}
	// A raw JSON argsKey that happens to contain a map is still valid JSON.
	var parsed map[string]any
	if err := json.Unmarshal([]byte(first), &parsed); err != nil {
		t.Fatalf("normalized args should be valid JSON: %v", err)
	}

	// LoopCallKey: stable for equivalent args, distinct for tool/args/screen.
	k1 := LoopCallKey("phone_tap", `{"x":1,"y":2}`, "h1")
	k2 := LoopCallKey("phone_tap", `{ "y": 2, "x": 1 }`, "h1")
	if k1 != k2 || len(k1) != 16 {
		t.Fatalf("LoopCallKey should normalize equivalent args: %q vs %q", k1, k2)
	}
	if k1 == LoopCallKey("phone_swipe", `{"x":1,"y":2}`, "h1") {
		t.Fatalf("LoopCallKey must differ by tool")
	}
	if k1 == LoopCallKey("phone_tap", `{"x":1,"y":2}`, "h2") {
		t.Fatalf("LoopCallKey must differ by screen hash")
	}
	if k1 == LoopCallKey("phone_tap", `{"x":1,"y":3}`, "h1") {
		t.Fatalf("LoopCallKey must differ by args")
	}

	// Action tool classification used by the documented server pattern.
	actions := []string{
		"phone_tap", "phone_tap_node", "phone_double_tap", "phone_long_press",
		"phone_swipe", "phone_scroll_node", "phone_keyevent", "phone_key", "phone_input_text",
		"phone_tap_and_type", "phone_launch_app", "phone_open_deeplink", "phone_stop_app",
	}
	for _, tool := range actions {
		if !IsLoopActionTool(tool) {
			t.Fatalf("expected %q to be classified as an action tool", tool)
		}
		if !IsLoopActionTool("  " + strings.ToUpper(tool) + " ") {
			t.Fatalf("tool classification should trim/case-fold %q", tool)
		}
	}
	nonActions := []string{
		"phone_status", "phone_ui_tree", "phone_screenshot", "phone_wait_for",
		"phone_clipboard_get", "phone_clipboard_set", "phone_list_apps",
		"phone_notifications_list", "phone_net_capture", "phone_foreground_app",
		"phone_vdisplay_create", "phone_vdisplay_destroy", "post_notification",
		"cdp_list_sockets", "cdp_status", "cdp_list_targets", "cdp_command",
		"agent_pause", "agent_resume", "mystery_tool", "",
	}
	for _, tool := range nonActions {
		if IsLoopActionTool(tool) {
			t.Fatalf("expected %q NOT to be classified as an action tool", tool)
		}
	}
}

func TestLoopGuardServerPatternNoEffectThenRecovery(t *testing.T) {
	// Exercise the documented integration pattern end-to-end: Before -> execute -> After,
	// with IsLoopActionTool driving isAction and hashing before/after for action tools.
	g := NewLoopGuard(0, 0)
	screen := "screen-v1"
	argsList := []map[string]any{
		{"x": 10, "y": 20}, {"x": 30, "y": 40}, {"x": 50, "y": 60},
		{"x": 70, "y": 80}, {"x": 90, "y": 100}, {"x": 110, "y": 120},
	}
	for i, args := range argsList {
		argsKey := NormalizeLoopArgs(args)
		before := screen
		dec := g.Before("phone_tap", argsKey, before)
		if dec.Blocked {
			t.Fatalf("action %d unexpectedly blocked before 6 no-effect outcomes: %+v", i+1, dec)
		}
		isAction := IsLoopActionTool("phone_tap")
		after := screen // simulated tap changed nothing
		g.After("phone_tap", isAction, before, after, false)
		if i+1 < 6 && dec.Warning == "" && dec.NoEffect >= 3 {
			t.Fatalf("action %d should have carried a warning once NoEffect>=3: %+v", i+1, dec)
		}
	}
	// 7th action is blocked; do not execute and do not call After.
	dec := g.Before("phone_tap", NormalizeLoopArgs(map[string]any{"x": 130, "y": 140}), screen)
	if !dec.Blocked || dec.Allowed || dec.NoEffect != 6 || dec.Reason == "" {
		t.Fatalf("7th action should be blocked after 6 no-effect outcomes: %+v", dec)
	}
	// User/other actor changes the screen; the next Before observes it and allows acting again.
	screen = "screen-v2"
	dec = g.Before("phone_tap", NormalizeLoopArgs(map[string]any{"x": 130, "y": 140}), screen)
	if !dec.Allowed || dec.Blocked || dec.NoEffect != 0 || dec.Warning != "" {
		t.Fatalf("action should be allowed again after the screen changes: %+v", dec)
	}
	g.After("phone_tap", IsLoopActionTool("phone_tap"), "screen-v2", "screen-v2", false)
	dec = g.Before("phone_tap", NormalizeLoopArgs(map[string]any{"x": 150, "y": 160}), screen)
	if dec.NoEffect != 1 || !dec.Allowed {
		t.Fatalf("no-effect streak should restart at 1 after screen change: %+v", dec)
	}
}
