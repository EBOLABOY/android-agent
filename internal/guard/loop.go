package guard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

const (
	// DefaultLoopWarnThreshold is the consecutive count at which LoopGuard emits a warning.
	DefaultLoopWarnThreshold = 3
	// DefaultLoopTripThreshold is the consecutive count at which LoopGuard trips/blocks.
	DefaultLoopTripThreshold = 6
)

// LoopGuard detects repetitive agent loops using three independent consecutive counters:
//
//   - Repeat: identical calls, keyed by tool + normalized arguments + screen hash. The
//     current call is included, so with defaults the 3rd identical call warns and the 6th
//     is blocked before it executes. The repeat trip stays latched: identical calls remain
//     blocked until the tool, normalized args, or screen hash changes, or Reset is called.
//   - NoEffect: consecutive screen-mutating action calls whose screen hash demonstrably did
//     not change (beforeHash == afterHash, both non-empty). Read-only tools and calls where
//     either hash is empty leave it unchanged. It is reset when two non-empty hashes differ
//     in After or the screen hash changes between Before calls, or by Reset.
//   - Failures: consecutive failed tool calls (failed=true in After); reset by any success.
//
// NoEffect and Failures trips are one-shot: the Before call that reports Blocked because
// one of those counters reached the trip threshold resets that counter to 0 in the same
// call, so the very next call gets a fresh budget and a new/different strategy can recover
// (the returned LoopDecision still reports the tripped counts and Reason). The Repeat trip
// is not one-shot; it stays latched as described above.
//
// Warning vs. Reason in LoopDecision: when Allowed is true and a warn threshold was reached,
// Warning holds plain warning text (no "LoopGuard:" prefix; callers may add their own) and
// Reason is empty. When Blocked is true, Allowed is false and Reason holds plain block text
// (Warning is empty). Both are empty for a normal call. Counters are reported in
// Repeat/NoEffect/Failures.
//
// Server call pattern (one LoopGuard per Server; call Before before executing a tool and
// After exactly once for every executed, non-blocked tool):
//
//	argsKey := guard.NormalizeLoopArgs(args) // deterministic key for the tool arguments
//	before := s.loopScreenHash(ctx, displayID) // e.g. sha256 hex of purified UI tree text or JPEG
//	dec := s.loopGuard.Before(name, argsKey, before)
//	if dec.Blocked {
//	    return textErrorResult(dec.Reason) // do not execute; do not call After
//	}
//	ok := true
//	res := s.callToolInner(ctx, name, args) // ok=false if the tool result is an error
//	after := before
//	if guard.IsLoopActionTool(name) {
//	    after = s.loopScreenHash(ctx, displayID) // re-hash after the action
//	}
//	s.loopGuard.After(name, guard.IsLoopActionTool(name), before, after, !ok)
//	if dec.Warning != "" { /* optionally append dec.Warning to the tool result */ }
//
// Callers may override IsLoopActionTool by passing their own isAction (e.g. true for an
// action-like cdp_command) and may pass an empty hash when the screen cannot be hashed
// (hash-based resets are then simply disabled). Reset() clears all state, e.g. after user
// takeover, agent_resume, or a display switch.
type LoopGuard struct {
	mu sync.Mutex

	warnThreshold int
	tripThreshold int

	lastKey        string
	lastTool       string
	lastScreenHash string
	repeatCount    int
	noEffectCount  int
	failureCount   int
}

// LoopDecision is the result of LoopGuard.Before.
type LoopDecision struct {
	Allowed  bool
	Blocked  bool
	Warning  string
	Reason   string
	Repeat   int
	NoEffect int
	Failures int
}

// NewLoopGuard creates a LoopGuard. Thresholds <= 0 fall back to the defaults (3 warn,
// 6 trip). A trip threshold below the warning threshold is raised to the warning threshold.
func NewLoopGuard(warnThreshold, tripThreshold int) *LoopGuard {
	g := &LoopGuard{warnThreshold: warnThreshold, tripThreshold: tripThreshold}
	g.warnThreshold, g.tripThreshold = g.effectiveThresholds()
	return g
}

func (g *LoopGuard) effectiveThresholds() (warn, trip int) {
	warn, trip = g.warnThreshold, g.tripThreshold
	if warn <= 0 {
		warn = DefaultLoopWarnThreshold
	}
	if trip <= 0 {
		trip = DefaultLoopTripThreshold
	}
	if trip < warn {
		trip = warn
	}
	return warn, trip
}

// NormalizeLoopArgs converts tool arguments into a deterministic key: JSON object keys are
// sorted, numbers/booleans/strings use canonical JSON forms, and nil/empty args become "{}".
// Use this (or canonical json.Marshal) as argsKey for Before.
func NormalizeLoopArgs(args map[string]any) string {
	if len(args) == 0 {
		return "{}"
	}
	b, err := json.Marshal(args)
	if err != nil {
		// Best-effort fallback for non-JSON-serializable values (channels, funcs, ...).
		return fmt.Sprintf("%v", args)
	}
	return string(b)
}

// normalizeLoopArgsKey trims argsKey and, when it looks like JSON, re-encodes it
// canonically so that key-order/whitespace differences do not defeat repeat detection.
func normalizeLoopArgsKey(argsKey string) string {
	s := strings.TrimSpace(argsKey)
	if s == "" {
		return ""
	}
	if s[0] == '{' || s[0] == '[' {
		var v any
		if err := json.Unmarshal([]byte(s), &v); err == nil {
			if b, err := json.Marshal(v); err == nil {
				return string(b)
			}
		}
	}
	return s
}

// LoopCallKey returns a short, stable digest of tool + normalized args + screen hash.
// It is used internally as the repeat key and is exported for logging/debugging.
func LoopCallKey(tool, argsKey, screenHash string) string {
	h := sha256.New()
	h.Write([]byte(strings.TrimSpace(tool)))
	h.Write([]byte{0})
	h.Write([]byte(normalizeLoopArgsKey(argsKey)))
	h.Write([]byte{0})
	h.Write([]byte(strings.TrimSpace(screenHash)))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// defaultLoopActionTools lists built-in screen-mutating MCP tools. Read-only tools,
// display lifecycle tools, clipboard/notification helpers, and cdp_command (often used for
// read-only DOM queries) are intentionally excluded; callers can pass their own isAction to
// After for those. Keep this list in sync with the MCP tool set.
var defaultLoopActionTools = map[string]struct{}{
	"phone_tap":           {},
	"phone_tap_node":      {},
	"phone_double_tap":    {},
	"phone_long_press":    {},
	"phone_swipe":         {},
	"phone_scroll_node":   {},
	"phone_keyevent":      {},
	"phone_key":           {},
	"phone_input_text":    {},
	"phone_tap_and_type":  {},
	"phone_launch_app":    {},
	"phone_open_deeplink": {},
	"phone_stop_app":      {},
}

// IsLoopActionTool reports whether tool is classified as a screen-mutating action for
// no-effect tracking (see defaultLoopActionTools). The caller may override this decision by
// passing isAction explicitly to After.
func IsLoopActionTool(tool string) bool {
	_, ok := defaultLoopActionTools[strings.ToLower(strings.TrimSpace(tool))]
	return ok
}

// Before must be called before executing a tool. It advances the consecutive-repeat counter
// for tool + normalized args + screen hash and evaluates all three counters. When it returns
// Blocked=true the call must not be executed and After must not be called. A screen hash that
// differs from the last observed hash clears the no-effect counter (the screen moved).
//
// A Blocked decision caused by NoEffect or Failures consuming the trip threshold also resets
// that counter to 0 for the next call (one-shot). A Blocked decision caused by Repeat leaves
// the repeat counter latched; it only clears when the call key changes or Reset is called.
func (g *LoopGuard) Before(tool, argsKey, screenHash string) LoopDecision {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.warnThreshold, g.tripThreshold = g.effectiveThresholds()
	tool = strings.TrimSpace(tool)
	argsKey = normalizeLoopArgsKey(argsKey)
	screenHash = strings.TrimSpace(screenHash)

	if screenHash != "" {
		if g.lastScreenHash != "" && screenHash != g.lastScreenHash {
			// The screen changed since the previous observation: previous actions are no
			// longer stuck on the same frame, so the no-effect streak ends here.
			g.noEffectCount = 0
		}
		g.lastScreenHash = screenHash
	}

	key := LoopCallKey(tool, argsKey, screenHash)
	if key == g.lastKey {
		g.repeatCount++
	} else {
		g.lastKey = key
		g.repeatCount = 1
	}
	g.lastTool = tool
	d := g.decisionLocked(tool)
	if d.Blocked {
		// Consume one-shot no-effect / failure trips so the next call can recover. The
		// returned decision still exposes the tripped counts and reason. Repeat is latched
		// and intentionally not reset here.
		if g.noEffectCount >= g.tripThreshold {
			g.noEffectCount = 0
		}
		if g.failureCount >= g.tripThreshold {
			g.failureCount = 0
		}
	}
	return d
}

// After records the outcome of an executed tool call. isAction marks screen-mutating calls
// for no-effect tracking; compare beforeHash (the hash passed to Before) with afterHash
// (the hash observed after the call) to detect whether the screen changed. failed must be
// true when the tool call itself failed.
//
//   - Any success resets the failure streak; failed=true increments it.
//   - A screen hash change (both non-empty and different) resets the no-effect streak.
//   - Otherwise, for action calls with both hashes non-empty and equal, noEffect increments.
//     Read-only calls leave noEffect unchanged; so do calls where either hash is empty
//     (the screen change is unknown, e.g. a failed action the server could not re-hash).
//   - Counters are independent: a failed action with two equal non-empty hashes increments
//     both Failures and NoEffect; a failed action with an empty afterHash increments only
//     Failures; a successful action that moved the screen resets both.
//
// Counters updated here are reported by the next Before (warning at >= warn threshold,
// blocked at >= trip threshold). After itself has no return value.
func (g *LoopGuard) After(tool string, isAction bool, beforeHash, afterHash string, failed bool) {
	g.mu.Lock()
	defer g.mu.Unlock()

	beforeHash = strings.TrimSpace(beforeHash)
	afterHash = strings.TrimSpace(afterHash)
	hashesObserved := beforeHash != "" && afterHash != ""
	screenChanged := hashesObserved && beforeHash != afterHash

	if failed {
		g.failureCount++
	} else {
		g.failureCount = 0
	}
	switch {
	case screenChanged:
		g.noEffectCount = 0
	case isAction && hashesObserved:
		// Both hashes were observed and are equal: the action demonstrably did not move the
		// screen. Read-only calls and unknown-hash calls leave the streak untouched.
		g.noEffectCount++
	}
	if afterHash != "" {
		g.lastScreenHash = afterHash
	}
}

// Reset clears all loop-detection state (repeat, no-effect and failure streaks and the
// remembered screen hash). Thresholds are preserved.
func (g *LoopGuard) Reset() {
	g.mu.Lock()
	g.lastKey = ""
	g.lastTool = ""
	g.lastScreenHash = ""
	g.repeatCount = 0
	g.noEffectCount = 0
	g.failureCount = 0
	g.mu.Unlock()
}

func (g *LoopGuard) decisionLocked(tool string) LoopDecision {
	warnT, tripT := g.effectiveThresholds()
	d := LoopDecision{
		Repeat:   g.repeatCount,
		NoEffect: g.noEffectCount,
		Failures: g.failureCount,
	}

	var warns, blocks []string
	if g.repeatCount >= warnT {
		msg := fmt.Sprintf("%s called %d times in a row with identical arguments on the same screen", tool, g.repeatCount)
		if g.repeatCount >= tripT {
			blocks = append(blocks, msg)
		} else {
			warns = append(warns, msg)
		}
	}
	if g.noEffectCount >= warnT {
		msg := fmt.Sprintf("%d consecutive actions produced no screen change", g.noEffectCount)
		if g.noEffectCount >= tripT {
			blocks = append(blocks, msg)
		} else {
			warns = append(warns, msg)
		}
	}
	if g.failureCount >= warnT {
		msg := fmt.Sprintf("%d consecutive tool calls failed", g.failureCount)
		if g.failureCount >= tripT {
			blocks = append(blocks, msg)
		} else {
			warns = append(warns, msg)
		}
	}

	switch {
	case len(blocks) > 0:
		d.Allowed = false
		d.Blocked = true
		d.Reason = strings.Join(append(blocks, warns...), "; ") +
			"; stop repeating, try a different approach, re-observe the screen, or ask the user"
	case len(warns) > 0:
		d.Allowed = true
		d.Warning = strings.Join(warns, "; ") +
			"; try a different action if the screen does not change"
	default:
		d.Allowed = true
	}
	return d
}
