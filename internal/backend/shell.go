package backend

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"android-agent/internal/imgutil"
)

//go:embed cliphelper.jar
var embeddedClipHelperJar []byte

var (
	wmSizeRe      = regexp.MustCompile(`(\d+)x(\d+)`)
	wmDensityRe   = regexp.MustCompile(`(\d+)`)
	fgRecordRe    = regexp.MustCompile(`u\d+\s+([a-zA-Z0-9_.]+)/([a-zA-Z0-9_.$]+)`)
	safeKeycodeRe = regexp.MustCompile(`^[A-Z0-9_]+$`)
	safePkgRe     = regexp.MustCompile(`^[a-zA-Z0-9_]+(\.[a-zA-Z0-9_]+)+$`)
)

var friendlyKeycodes = map[string]string{
	"HOME":        "KEYCODE_HOME",
	"BACK":        "KEYCODE_BACK",
	"RECENTS":     "KEYCODE_APP_SWITCH",
	"APP_SWITCH":  "KEYCODE_APP_SWITCH",
	"ENTER":       "KEYCODE_ENTER",
	"DEL":         "KEYCODE_DEL",
	"BACKSPACE":   "KEYCODE_DEL",
	"PASTE":       "KEYCODE_PASTE",
	"COPY":        "KEYCODE_COPY",
	"CUT":         "KEYCODE_CUT",
	"TAB":         "KEYCODE_TAB",
	"ESC":         "KEYCODE_ESCAPE",
	"ESCAPE":      "KEYCODE_ESCAPE",
	"SPACE":       "KEYCODE_SPACE",
	"POWER":       "KEYCODE_POWER",
	"WAKEUP":      "KEYCODE_WAKEUP",
	"SLEEP":       "KEYCODE_SLEEP",
	"VOLUME_UP":   "KEYCODE_VOLUME_UP",
	"VOLUME_DOWN": "KEYCODE_VOLUME_DOWN",
	"DPAD_UP":     "KEYCODE_DPAD_UP",
	"DPAD_DOWN":   "KEYCODE_DPAD_DOWN",
	"DPAD_LEFT":   "KEYCODE_DPAD_LEFT",
	"DPAD_RIGHT":  "KEYCODE_DPAD_RIGHT",
	"DPAD_CENTER": "KEYCODE_DPAD_CENTER",
	"MENU":        "KEYCODE_MENU",
	"SEARCH":      "KEYCODE_SEARCH",
	"MOVE_HOME":   "KEYCODE_MOVE_HOME",
	"MOVE_END":    "KEYCODE_MOVE_END",
}

type ShellBackend struct {
	clipHelperPath string
	shellTimeout   time.Duration

	clipMu          sync.Mutex
	clipHelperReady bool

	kernel *MicroKernel
	vdisp  *vdisplayManager
	// vdispPolicy records packages launched on the virtual display, mutes their audio
	// via appops and restores it on destroy / abnormal restart.
	vdispPolicy *vdisplayPolicy

	uiCacheMu sync.RWMutex
	uiCaches  map[int]*uiNodeCache

	treeFgMu    sync.Mutex
	treeFgCache map[int]uiForegroundCacheEntry

	screenMu       sync.RWMutex
	cachedScreen   ScreenInfo
	cachedScreenAt time.Time
	screenQueryFn  func(ctx context.Context) (ScreenInfo, error)

	touchMu          sync.Mutex
	evTouch          *EvdevTouch
	touchProbe       TouchDeviceInfo
	touchLastProbeAt time.Time
	touchProbeFailN  int
	touchRetryBase   time.Duration
	touchProbeFunc   func() (TouchDeviceInfo, error)

	touchMethodMu sync.RWMutex
	lastTouchMeth string

	rotMu     sync.RWMutex
	lastRot   int
	lastRotAt time.Time

	screenGateMu       sync.Mutex
	lastGateAt         time.Time
	lastGateErr        error
	screenGateFunc     func(ctx context.Context) error
	backlightCheckFunc func() bool
	policyQueryFunc    func(ctx context.Context) (string, error)
}

// uiNodeCache holds the numbered nodes of the most recent UI tree per display so
// node ids never collide between display 0 and a virtual display.
type uiNodeCache struct {
	nodes map[int]UINode
	pkg   string
	w     int
	h     int
}

// uiForegroundCacheEntry memoizes the best-effort foreground lookup done while
// building a UI tree, so tight polling loops (WaitFor / diff refresh) do not fork
// dumpsys on every poll. TTL is short to keep activity switches visible quickly.
type uiForegroundCacheEntry struct {
	info ForegroundInfo
	err  error
	at   time.Time
}

const uiTreeForegroundCacheTTL = 350 * time.Millisecond

const (
	screenInfoCacheTTL    = 60 * time.Second
	defaultClipHelperPath = "/data/local/tmp/.ag_cache/helper.jar"
	legacyClipHelperPath  = "/data/local/tmp/android_agent_cliphelper.jar"
)

func NewShellBackend(clipHelperPath string, shellTimeout time.Duration) *ShellBackend {
	if clipHelperPath == "" || clipHelperPath == legacyClipHelperPath {
		clipHelperPath = defaultClipHelperPath
	}
	if shellTimeout <= 0 {
		shellTimeout = 10 * time.Second
	}
	b := &ShellBackend{
		clipHelperPath: clipHelperPath,
		shellTimeout:   shellTimeout,
		uiCaches:       make(map[int]*uiNodeCache),
		lastTouchMeth:  "uninitialized",
	}
	b.kernel = NewMicroKernel(b.ensureClipHelper, defaultKernelIdleTimeout)
	b.kernel.SetOnStop(b.cleanupClipHelper)
	b.vdisp = newVDisplayManager(b.ensureClipHelper)
	b.vdispPolicy = newVDisplayPolicy(defaultVDisplayStatePath, nil)
	// Abnormal restart recovery: restore audio appops left behind by a previous
	// backend process. Missing state is a no-op; failures are best effort.
	b.restoreVDisplayPolicy()
	b.screenGateFunc = b.checkScreenInteractive
	return b
}

// Close stops the micro-kernel and waits for any in-flight evdev touch gesture to release cleanly.
func (b *ShellBackend) Close() {
	if b.vdisp != nil {
		b.vdisp.Stop()
	}
	b.restoreVDisplayPolicy()
	if b.kernel != nil {
		b.kernel.Stop("backend close")
	}
	b.touchMu.Lock()
	ev := b.evTouch
	b.touchMu.Unlock()
	if ev != nil {
		ev.Drain()
	}
}

func (b *ShellBackend) Name() string {
	return "hybrid-layered-v2"
}

func (b *ShellBackend) withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, b.shellTimeout)
}

func (b *ShellBackend) queryScreenInfo(ctx context.Context) (ScreenInfo, error) {
	if b.screenQueryFn != nil {
		return b.screenQueryFn(ctx)
	}
	var info ScreenInfo
	if out, err := exec.CommandContext(ctx, "/system/bin/cmd", "window", "size").Output(); err == nil {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		// Prefer Override size if present (usually the last line)
		for i := len(lines) - 1; i >= 0; i-- {
			if m := wmSizeRe.FindStringSubmatch(lines[i]); len(m) == 3 {
				info.Width, _ = strconv.Atoi(m[1])
				info.Height, _ = strconv.Atoi(m[2])
				break
			}
		}
	}
	if out, err := exec.CommandContext(ctx, "/system/bin/cmd", "window", "density").Output(); err == nil {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			if m := wmDensityRe.FindStringSubmatch(lines[i]); len(m) == 2 {
				info.Density, _ = strconv.Atoi(m[1])
				break
			}
		}
	}
	if info.Width > 0 && info.Height > 0 {
		return info, nil
	}
	return ScreenInfo{}, errors.New("unable to query screen size via wm")
}

func (b *ShellBackend) ScreenInfo(ctx context.Context) (ScreenInfo, error) {
	b.screenMu.RLock()
	cached := b.cachedScreen
	cachedAt := b.cachedScreenAt
	b.screenMu.RUnlock()
	if cached.Width > 0 && cached.Height > 0 && !cachedAt.IsZero() && time.Since(cachedAt) < screenInfoCacheTTL {
		return cached, nil
	}

	cctx, cancel := b.withTimeout(ctx)
	defer cancel()

	if info, err := b.queryScreenInfo(cctx); err == nil && info.Width > 0 && info.Height > 0 {
		b.screenMu.Lock()
		b.cachedScreen = info
		b.cachedScreenAt = time.Now()
		b.screenMu.Unlock()
		return info, nil
	}
	if cached.Width > 0 && cached.Height > 0 {
		return cached, nil
	}
	return ScreenInfo{}, errors.New("unable to query screen size via wm")
}

func (b *ShellBackend) Screenshot(ctx context.Context, targetWidth, quality int) (*ScreenshotResult, error) {
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()

	start := time.Now()
	// Fast path: raw RGBA screencap (~250ms on Xiaomi 13 vs ~1170ms for `screencap -p`)
	rawOut, rawErr := exec.CommandContext(cctx, "/system/bin/screencap").Output()
	if rawErr == nil && len(rawOut) > 16 {
		if compressed, err := imgutil.CompressRawScreencap(rawOut, targetWidth, quality); err == nil {
			// Detect protected (all-black/FLAG_SECURE) frames from the raw pixels.
			protected := imgutil.ProtectedScreenResult{}
			if rgba, derr := imgutil.DecodeRawScreencap(rawOut); derr == nil {
				protected = imgutil.DetectProtectedScreenImage(rgba)
			}
			b.screenMu.Lock()
			b.cachedScreen.Width = compressed.OrigWidth
			b.cachedScreen.Height = compressed.OrigHeight
			b.screenMu.Unlock()
			return &ScreenshotResult{
				JPEG:            compressed.JPEG,
				Width:           compressed.Width,
				Height:          compressed.Height,
				OrigWidth:       compressed.OrigWidth,
				OrigHeight:      compressed.OrigHeight,
				ProtectedScreen: protected.Protected,
				ProtectedReason: protected.Reason,
				CaptureMethod:   "screencap-raw",
				ElapsedMs:       time.Since(start).Milliseconds(),
			}, nil
		}
	}

	// Fallback: `screencap -p` (PNG)
	pngOut, pngErr := exec.CommandContext(cctx, "/system/bin/screencap", "-p").Output()
	if pngErr != nil {
		return nil, fmt.Errorf("screencap failed (raw=%v, png=%v)", rawErr, pngErr)
	}
	protected := imgutil.ProtectedScreenResult{}
	if decoded, derr := png.Decode(bytes.NewReader(pngOut)); derr == nil {
		protected = imgutil.DetectProtectedScreenImage(decoded)
	}
	compressed, err := imgutil.CompressPNG(pngOut, targetWidth, quality)
	if err != nil {
		return nil, fmt.Errorf("compress screencap png: %w", err)
	}
	b.screenMu.Lock()
	b.cachedScreen.Width = compressed.OrigWidth
	b.cachedScreen.Height = compressed.OrigHeight
	b.screenMu.Unlock()
	return &ScreenshotResult{
		JPEG:            compressed.JPEG,
		Width:           compressed.Width,
		Height:          compressed.Height,
		OrigWidth:       compressed.OrigWidth,
		OrigHeight:      compressed.OrigHeight,
		ProtectedScreen: protected.Protected,
		ProtectedReason: protected.Reason,
		CaptureMethod:   "screencap-png-fallback",
		ElapsedMs:       time.Since(start).Milliseconds(),
	}, nil
}

func (b *ShellBackend) ensureTouch() *EvdevTouch {
	b.touchMu.Lock()
	defer b.touchMu.Unlock()

	if b.evTouch != nil {
		return b.evTouch
	}
	if !b.touchLastProbeAt.IsZero() && b.touchProbeFailN > 0 {
		base := b.touchRetryBase
		if base <= 0 {
			base = 5 * time.Second
		}
		shift := b.touchProbeFailN - 1
		if shift > 4 {
			shift = 4
		}
		backoff := base << shift
		if backoff > 60*time.Second {
			backoff = 60 * time.Second
		}
		if time.Since(b.touchLastProbeAt) < backoff {
			return nil
		}
	}

	probeFn := b.touchProbeFunc
	if probeFn == nil {
		probeFn = ProbeTouchscreen
	}
	info, err := probeFn()
	b.touchLastProbeAt = time.Now()
	if err != nil {
		info.ProbeError = err.Error()
		info.Available = false
	}
	b.touchProbe = info
	if info.Available {
		b.evTouch = NewEvdevTouch(info)
		b.touchProbeFailN = 0
		return b.evTouch
	}
	b.touchProbeFailN++
	return nil
}

func (b *ShellBackend) setLastTouchMethod(m string) {
	b.touchMethodMu.Lock()
	b.lastTouchMeth = m
	b.touchMethodMu.Unlock()
}

func (b *ShellBackend) TouchStatus() TouchStatusInfo {
	ev := b.ensureTouch()
	b.touchMethodMu.RLock()
	meth := b.lastTouchMeth
	b.touchMethodMu.RUnlock()
	b.touchMu.Lock()
	dev := b.touchProbe
	b.touchMu.Unlock()
	if ev != nil {
		dev = ev.Device()
	}
	return TouchStatusInfo{
		Device:     dev,
		LastMethod: meth,
	}
}

func (b *ShellBackend) portraitDimensions(ctx context.Context) (int, int) {
	b.screenMu.RLock()
	w, h := b.cachedScreen.Width, b.cachedScreen.Height
	b.screenMu.RUnlock()
	if w <= 0 || h <= 0 {
		if scr, err := b.ScreenInfo(ctx); err == nil {
			w, h = scr.Width, scr.Height
		}
	}
	if w > h && h > 0 {
		w, h = h, w
	}
	if w <= 0 || h <= 0 {
		return 1080, 2400
	}
	return w, h
}

func (b *ShellBackend) isPortrait(ctx context.Context) bool {
	b.rotMu.RLock()
	cachedRot, cachedAt := b.lastRot, b.lastRotAt
	b.rotMu.RUnlock()
	if !cachedAt.IsZero() && time.Since(cachedAt) < 800*time.Millisecond {
		return cachedRot == 0
	}

	cctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(cctx, "/system/bin/dumpsys", "window", "displays").Output()
	if err != nil {
		return false
	}
	s := string(out)
	if strings.Contains(s, "mCurrentRotation=ROTATION_0") {
		b.rotMu.Lock()
		b.lastRot = 0
		b.lastRotAt = time.Now()
		b.rotMu.Unlock()
		return true
	}
	rot := -1
	switch {
	case strings.Contains(s, "mCurrentRotation=ROTATION_90"):
		rot = 1
	case strings.Contains(s, "mCurrentRotation=ROTATION_180"):
		rot = 2
	case strings.Contains(s, "mCurrentRotation=ROTATION_270"):
		rot = 3
	}
	if rot >= 0 {
		b.rotMu.Lock()
		b.lastRot = rot
		b.lastRotAt = time.Now()
		b.rotMu.Unlock()
	}
	return false
}

// IsBacklightScreenOn performs a zero-fork sysfs check to see if the display panel is interactively on.
// Requires DRM dpms=="On" when exposed alongside backlight brightness > 0 so OLED AOD is treated as off.
// Returns true on unknown/non-Android hosts so unit tests and fallback behavior remain intact.
func IsBacklightScreenOn() bool {
	dpmsChecked := false
	dpmsOn := false
	dpmsMatches, _ := filepath.Glob("/sys/class/drm/card*-DSI-*/dpms")
	for _, p := range dpmsMatches {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		dpmsChecked = true
		if strings.EqualFold(strings.TrimSpace(string(raw)), "On") {
			dpmsOn = true
		}
	}
	if dpmsChecked && !dpmsOn {
		return false
	}

	patterns := []string{
		"/sys/class/backlight/*/brightness",
		"/sys/class/leds/*backlight*/brightness",
	}
	blChecked := false
	blOn := false
	for _, pat := range patterns {
		matches, _ := filepath.Glob(pat)
		for _, p := range matches {
			raw, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			blChecked = true
			if v, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && v > 0 {
				blOn = true
			}
		}
	}
	if blChecked {
		return blOn
	}
	if dpmsChecked {
		return dpmsOn
	}
	return true
}

func parseScreenInteractivePolicy(policyOut string) error {
	if strings.Contains(policyOut, "screenState=SCREEN_STATE_OFF") ||
		strings.Contains(policyOut, "screenState=SCREEN_STATE_DOZE") ||
		strings.Contains(policyOut, "screenState=SCREEN_STATE_DOZE_SUSPEND") {
		return errors.New("screen is off; refusing touch injection")
	}
	if strings.Contains(policyOut, "mDreamingLockscreen=true") ||
		strings.Contains(policyOut, "isKeyguardShowing=true") ||
		strings.Contains(policyOut, "mShowingLockscreen=true") {
		return errors.New("device is locked (keyguard showing); refusing touch injection")
	}
	inKeyguard := false
	for _, line := range strings.Split(policyOut, "\n") {
		trim := strings.TrimSpace(line)
		if strings.Contains(trim, "KeyguardServiceDelegate") {
			inKeyguard = true
			continue
		}
		if inKeyguard {
			if strings.HasPrefix(trim, "showing=true") || strings.Contains(trim, "showing=true") {
				return errors.New("device is locked (keyguard showing); refusing touch injection")
			}
			if strings.HasPrefix(trim, "showing=false") || trim == "" {
				inKeyguard = false
			}
		}
	}
	return nil
}

func (b *ShellBackend) queryWindowPolicy(ctx context.Context) (string, error) {
	if b.policyQueryFunc != nil {
		return b.policyQueryFunc(ctx)
	}
	out, err := exec.CommandContext(ctx, "/system/bin/dumpsys", "window", "policy").Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func (b *ShellBackend) checkScreenInteractive(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	blCheck := b.backlightCheckFunc
	if blCheck == nil {
		blCheck = IsBacklightScreenOn
	}
	if !blCheck() {
		return errors.New("screen is off; refusing touch injection")
	}
	b.screenGateMu.Lock()
	lastAt := b.lastGateAt
	lastErr := b.lastGateErr
	b.screenGateMu.Unlock()
	if !lastAt.IsZero() && time.Since(lastAt) < 800*time.Millisecond {
		return lastErr
	}

	cctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	out, err := b.queryWindowPolicy(cctx)
	if err != nil {
		// Fail closed: never permit touch/input injection when lockscreen policy cannot be verified.
		return fmt.Errorf("screen policy check failed (refusing touch injection): %w", err)
	}
	gateErr := parseScreenInteractivePolicy(out)
	b.screenGateMu.Lock()
	b.lastGateAt = time.Now()
	b.lastGateErr = gateErr
	b.screenGateMu.Unlock()
	return gateErr
}

// IsScreenUnlocked returns true only when the display is on AND the keyguard is not locked.
func (b *ShellBackend) IsScreenUnlocked(ctx context.Context) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	return b.enforceScreenInteractive(ctx) == nil
}

func (b *ShellBackend) enforceScreenInteractive(ctx context.Context) error {
	if b.screenGateFunc != nil {
		return b.screenGateFunc(ctx)
	}
	return b.checkScreenInteractive(ctx)
}

func (b *ShellBackend) Tap(ctx context.Context, x, y int) error {
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()

	if err := b.enforceScreenInteractive(cctx); err != nil {
		return err
	}

	if ev := b.ensureTouch(); ev != nil && ev.Available() {
		if rot, ok := b.currentRotation(cctx); ok {
			sw, sh := b.portraitDimensions(cctx)
			px, py := RotateToPortrait(x, y, sw, sh, rot)
			if err := ev.Tap(cctx, px, py, sw, sh); err == nil {
				b.setLastTouchMethod("evdev:" + ev.Device().Path)
				return nil
			} else if cctx.Err() != nil {
				return err
			}
		}
	}

	out, err := exec.CommandContext(cctx, "/system/bin/cmd", "input", "tap", strconv.Itoa(x), strconv.Itoa(y)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("input tap failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	b.setLastTouchMethod("cmd-input-fallback")
	return nil
}

func (b *ShellBackend) LongPress(ctx context.Context, x, y, durationMs int) error {
	if durationMs <= 0 {
		durationMs = 800
	}
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()

	if err := b.enforceScreenInteractive(cctx); err != nil {
		return err
	}

	if ev := b.ensureTouch(); ev != nil && ev.Available() {
		if rot, ok := b.currentRotation(cctx); ok {
			sw, sh := b.portraitDimensions(cctx)
			px, py := RotateToPortrait(x, y, sw, sh, rot)
			if err := ev.LongPress(cctx, px, py, sw, sh, durationMs); err == nil {
				b.setLastTouchMethod("evdev:" + ev.Device().Path)
				return nil
			} else if cctx.Err() != nil {
				return err
			}
		}
	}
	return b.cmdInputSwipe(cctx, x, y, x, y, durationMs)
}

func (b *ShellBackend) Swipe(ctx context.Context, x1, y1, x2, y2, durationMs int) error {
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()
	if durationMs <= 0 {
		durationMs = 300
	}

	if err := b.enforceScreenInteractive(cctx); err != nil {
		return err
	}

	if ev := b.ensureTouch(); ev != nil && ev.Available() {
		if rot, ok := b.currentRotation(cctx); ok {
			sw, sh := b.portraitDimensions(cctx)
			px1, py1 := RotateToPortrait(x1, y1, sw, sh, rot)
			px2, py2 := RotateToPortrait(x2, y2, sw, sh, rot)
			if err := ev.Swipe(cctx, px1, py1, px2, py2, sw, sh, durationMs); err == nil {
				b.setLastTouchMethod("evdev:" + ev.Device().Path)
				return nil
			} else if cctx.Err() != nil {
				return err
			}
		}
	}
	return b.cmdInputSwipe(cctx, x1, y1, x2, y2, durationMs)
}

func (b *ShellBackend) cmdInputSwipe(ctx context.Context, x1, y1, x2, y2, durationMs int) error {
	out, err := exec.CommandContext(ctx, "/system/bin/cmd", "input", "swipe",
		strconv.Itoa(x1), strconv.Itoa(y1),
		strconv.Itoa(x2), strconv.Itoa(y2),
		strconv.Itoa(durationMs),
	).CombinedOutput()
	if err != nil {
		return fmt.Errorf("input swipe failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	b.setLastTouchMethod("cmd-input-fallback")
	return nil
}

func (b *ShellBackend) KeyEvent(ctx context.Context, keycode string) error {
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()
	key := strings.ToUpper(strings.TrimSpace(keycode))
	if key == "" {
		return errors.New("keycode is required")
	}
	if mapped, ok := friendlyKeycodes[key]; ok {
		key = mapped
	}
	if !safeKeycodeRe.MatchString(key) {
		return fmt.Errorf("invalid keycode: %q", keycode)
	}
	out, err := exec.CommandContext(cctx, "/system/bin/cmd", "input", "keyevent", key).CombinedOutput()
	if err != nil {
		return fmt.Errorf("input keyevent %s failed: %w (%s)", key, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (b *ShellBackend) InputText(ctx context.Context, text string, method string, submit bool) (string, error) {
	if text == "" {
		return "", errors.New("text is required")
	}
	gateCtx, gateCancel := b.withTimeout(ctx)
	defer gateCancel()
	if err := b.enforceScreenInteractive(gateCtx); err != nil {
		return "", err
	}
	method = strings.ToLower(strings.TrimSpace(method))
	if method == "" {
		method = "auto"
	}

	usedMethod := method
	if method == "input" || (method == "auto" && isSafeInputASCII(text)) {
		cctx, cancel := b.withTimeout(ctx)
		escaped := strings.ReplaceAll(text, " ", "%s")
		out, err := exec.CommandContext(cctx, "/system/bin/cmd", "input", "text", escaped).CombinedOutput()
		cancel()
		if err == nil {
			usedMethod = "input-text-ascii"
		} else if method == "input" {
			return "", fmt.Errorf("input text failed: %w (%s)", err, strings.TrimSpace(string(out)))
		} else {
			// Fall through to clipboard + paste with clipboard save/restore.
			if err := b.pasteViaClipboard(ctx, text, func(pctx context.Context) error {
				return b.KeyEvent(pctx, "279")
			}); err != nil {
				return "", fmt.Errorf("clipboard input fallback failed: %w", err)
			}
			usedMethod = "clipboard-paste"
		}
	} else {
		// Chinese / UTF-8 / multi-line / special chars -> app_process64 clipboard + KEYCODE_PASTE (279)
		if err := b.pasteViaClipboard(ctx, text, func(pctx context.Context) error {
			return b.KeyEvent(pctx, "279")
		}); err != nil {
			return "", fmt.Errorf("clipboard/UTF-8 input failed (%w); you may also install ADBKeyboard as an alternative", err)
		}
		usedMethod = "clipboard-paste"
	}

	if submit {
		time.Sleep(50 * time.Millisecond)
		if err := b.KeyEvent(ctx, "KEYCODE_ENTER"); err != nil {
			return usedMethod, fmt.Errorf("submit enter failed: %w", err)
		}
	}
	return usedMethod, nil
}

// pasteViaClipboard saves the current clipboard, puts text on it, triggers paste via
// pressPaste, waits ~150ms for the paste to settle, then restores the previous
// clipboard (best effort). A restore failure never turns a successful paste into an
// error; a paste failure restores the clipboard and returns the error.
func (b *ShellBackend) pasteViaClipboard(ctx context.Context, text string, pressPaste func(context.Context) error) error {
	oldClip, oldErr := b.GetClipboard(ctx)
	oldKnown := oldErr == nil
	if err := b.SetClipboard(ctx, text); err != nil {
		return fmt.Errorf("set clipboard: %w", err)
	}
	if err := pressPaste(ctx); err != nil {
		b.restoreClipboard(oldClip, oldKnown)
		return fmt.Errorf("paste: %w", err)
	}
	timer := time.NewTimer(clipboardPasteSettle)
	select {
	case <-ctx.Done():
		timer.Stop()
		b.restoreClipboard(oldClip, oldKnown)
		return ctx.Err()
	case <-timer.C:
	}
	b.restoreClipboard(oldClip, oldKnown)
	return nil
}

// restoreClipboard puts the saved clipboard text back using a fresh bounded context
// so a cancelled input context cannot prevent restoration. Failures are ignored.
func (b *ShellBackend) restoreClipboard(old string, known bool) {
	if !known {
		return
	}
	rctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = b.SetClipboard(rctx, old)
}

func isSafeInputASCII(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		// Only allow safe alphanumeric and basic punctuation for `input text`;
		// everything else (Chinese, spaces, shell metacharacters, newlines) goes through clipboard+paste.
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-' || c == ':' || c == '/' || c == '@' {
			continue
		}
		return false
	}
	return true
}

func isPrivateCacheDir(dir string) bool {
	clean := filepath.Clean(dir)
	return clean != "" && clean != "." && clean != "/" && clean != "/tmp" && clean != "/data/local/tmp"
}

func (b *ShellBackend) ensureClipHelper() (string, error) {
	b.clipMu.Lock()
	defer b.clipMu.Unlock()

	dir := filepath.Dir(b.clipHelperPath)
	if b.clipHelperReady {
		if fileMatchesBytes(b.clipHelperPath, embeddedClipHelperJar) {
			return b.clipHelperPath, nil
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("mkdir cliphelper dir: %w", err)
	}
	if isPrivateCacheDir(dir) {
		_ = os.Chmod(dir, 0o700)
		_ = os.Chown(dir, 2000, 2000)
	}
	if fileMatchesBytes(b.clipHelperPath, embeddedClipHelperJar) {
		_ = os.Chmod(b.clipHelperPath, 0o600)
		_ = os.Chown(b.clipHelperPath, 2000, 2000)
		b.clipHelperReady = true
		return b.clipHelperPath, nil
	}
	tmpPath := b.clipHelperPath + ".tmp"
	if err := os.WriteFile(tmpPath, embeddedClipHelperJar, 0o600); err != nil {
		return "", fmt.Errorf("write cliphelper.jar: %w", err)
	}
	_ = os.Chmod(tmpPath, 0o600)
	_ = os.Chown(tmpPath, 2000, 2000)
	if err := os.Rename(tmpPath, b.clipHelperPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("install cliphelper.jar: %w", err)
	}
	if b.clipHelperPath != legacyClipHelperPath {
		_ = os.Remove(legacyClipHelperPath)
	}
	b.clipHelperReady = true
	return b.clipHelperPath, nil
}

func (b *ShellBackend) cleanupClipHelper() {
	b.clipMu.Lock()
	defer b.clipMu.Unlock()

	b.clipHelperReady = false
	if b.clipHelperPath != "" {
		_ = os.Remove(b.clipHelperPath)
		_ = os.Remove(b.clipHelperPath + ".tmp")
		dir := filepath.Dir(b.clipHelperPath)
		if isPrivateCacheDir(dir) {
			_ = os.Remove(dir)
		}
	}
	_ = os.Remove(legacyClipHelperPath)
}

func (b *ShellBackend) runClipHelper(ctx context.Context, action string, stdin string) (string, error) {
	jarPath, err := b.ensureClipHelper()
	if err != nil {
		return "", err
	}
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()

	// Run app_process64 as shell (uid=2000, gid=2000) so ClipboardService accepts
	// callingPackage="com.android.shell" cleanly on Android 16.
	runOnce := func(asShell bool) (string, string, error) {
		cmd := exec.CommandContext(cctx, "/system/bin/app_process64", "/system/bin", "AgentClip", action)
		cmd.Env = append(os.Environ(), "CLASSPATH="+jarPath)
		if asShell && os.Geteuid() == 0 {
			cmd.SysProcAttr = &syscall.SysProcAttr{
				Credential: &syscall.Credential{Uid: 2000, Gid: 2000},
			}
		}
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}

	out, errOut, err := runOnce(true)
	if err == nil {
		return out, nil
	}
	// Fallback attempt without credential switch in case SELinux restricts direct setuid
	if os.Geteuid() == 0 {
		out2, errOut2, err2 := runOnce(false)
		if err2 == nil {
			return out2, nil
		}
		return "", fmt.Errorf("app_process64 AgentClip %s failed (as shell: %v [%s]; as root: %v [%s])",
			action, err, strings.TrimSpace(errOut), err2, strings.TrimSpace(errOut2))
	}
	return "", fmt.Errorf("app_process64 AgentClip %s failed: %v (%s)", action, err, strings.TrimSpace(errOut))
}

func (b *ShellBackend) SetClipboard(ctx context.Context, text string) error {
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()
	if b.kernel != nil {
		if _, err := b.kernel.Call(cctx, kernelRequest{Cmd: "clip_set", Text: text}); err == nil {
			return nil
		}
	}
	_, err := b.runClipHelper(ctx, "set", text)
	return err
}

func (b *ShellBackend) GetClipboard(ctx context.Context) (string, error) {
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()
	if b.kernel != nil {
		if resp, err := b.kernel.Call(cctx, kernelRequest{Cmd: "clip_get"}); err == nil {
			return resp.Text, nil
		}
	}
	return b.runClipHelper(ctx, "get", "")
}

func (b *ShellBackend) StopMicroKernel(reason string) {
	if b.vdisp != nil {
		b.vdisp.Stop()
	}
	b.restoreVDisplayPolicy()
	if b.kernel != nil {
		b.kernel.Stop(reason)
	}
	b.cleanupClipHelper()
	b.uiCacheMu.Lock()
	b.uiCaches = make(map[int]*uiNodeCache)
	b.uiCacheMu.Unlock()
}

func (b *ShellBackend) MicroKernelRunning() bool {
	return b.kernel != nil && b.kernel.Running()
}

// UITree returns the purified accessibility tree for the display selected by
// opts.DisplayID (default 0 = main display).
func (b *ShellBackend) UITree(ctx context.Context, opts UITreeOptions) (*UITreeResult, error) {
	displayID := opts.DisplayID
	if displayID < 0 {
		displayID = 0
	}
	return b.UITreeForDisplay(ctx, displayID, opts)
}

// UITreeForDisplay traverses displayID's accessibility tree in one AgentKernel call
// (kernelRequest.DisplayID), stores the numbered nodes in that display's cache and
// attributes the foreground activity/package of the same display. Display 0 keeps
// the existing behavior; virtual displays get their own node-id namespace.
func (b *ShellBackend) UITreeForDisplay(ctx context.Context, displayID int, opts UITreeOptions) (*UITreeResult, error) {
	if displayID < 0 {
		displayID = 0
	}
	opts = opts.normalized()
	opts.DisplayID = displayID
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()

	start := time.Now()
	resp, err := b.kernel.Call(cctx, kernelRequest{
		Cmd:       "ui_tree",
		DisplayID: displayID,
		MaxDepth:  opts.MaxDepth,
		MaxNodes:  opts.MaxNodes,
	})
	if err != nil {
		return nil, err
	}

	screenW, screenH := resp.Width, resp.Height
	if screenW > 0 && screenH > 0 && displayID <= 0 {
		// Only display 0 drives the physical evdev rotation cache.
		b.rotMu.Lock()
		b.lastRot = resp.Rotation
		b.lastRotAt = time.Now()
		b.rotMu.Unlock()
	}
	if screenW <= 0 || screenH <= 0 {
		if displayID > 0 {
			if vd := b.VirtualDisplayStatus(); vd.Active && vd.DisplayID == displayID && vd.Width > 0 && vd.Height > 0 {
				screenW, screenH = vd.Width, vd.Height
			}
		}
		if screenW <= 0 || screenH <= 0 {
			b.screenMu.RLock()
			screenW, screenH = b.cachedScreen.Width, b.cachedScreen.Height
			b.screenMu.RUnlock()
		}
		if screenW <= 0 || screenH <= 0 {
			if scr, serr := b.ScreenInfo(cctx); serr == nil {
				screenW, screenH = scr.Width, scr.Height
			} else {
				screenW, screenH = 1080, 2400
			}
		}
	}

	// Best-effort foreground attribution for the target display. A failure only
	// leaves Activity empty; it never fails the tree.
	fg, fgErr := b.foregroundForUITree(cctx, displayID)
	pkg := resp.Package
	activity := ""
	if fgErr == nil {
		activity = fg.Activity
		if pkg == "" || pkg == "unknown" {
			pkg = fg.Package
		}
	}

	res := PurifyUITree(resp.Nodes, pkg, screenW, screenH, opts)
	res.DisplayID = displayID
	res.Activity = activity
	res.ElapsedMs = time.Since(start).Milliseconds()
	if resp.RawCount > res.RawCount {
		res.RawCount = resp.RawCount
	}
	if resp.Truncated {
		res.Truncated = true
	}
	b.storeUICache(displayID, res)
	return res, nil
}

// foregroundForUITree bounds the best-effort foreground lookup so a slow dumpsys
// never stalls UI tree extraction for long. Results (including errors) are cached
// per display for uiTreeForegroundCacheTTL to keep WaitFor polling cheap.
func (b *ShellBackend) foregroundForUITree(ctx context.Context, displayID int) (ForegroundInfo, error) {
	now := time.Now()
	b.treeFgMu.Lock()
	if e, ok := b.treeFgCache[displayID]; ok && now.Sub(e.at) < uiTreeForegroundCacheTTL {
		b.treeFgMu.Unlock()
		return e.info, e.err
	}
	b.treeFgMu.Unlock()

	fctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	info, err := b.ForegroundAppOnDisplay(fctx, displayID)

	b.treeFgMu.Lock()
	if b.treeFgCache == nil {
		b.treeFgCache = make(map[int]uiForegroundCacheEntry)
	}
	b.treeFgCache[displayID] = uiForegroundCacheEntry{info: info, err: err, at: time.Now()}
	b.treeFgMu.Unlock()
	return info, err
}

func (b *ShellBackend) storeUICache(displayID int, res *UITreeResult) {
	cache := &uiNodeCache{
		nodes: make(map[int]UINode, len(res.Nodes)),
		pkg:   res.Package,
		w:     res.ScreenWidth,
		h:     res.ScreenHeight,
	}
	for _, n := range res.Nodes {
		cache.nodes[n.ID] = n
	}
	b.uiCacheMu.Lock()
	if b.uiCaches == nil {
		b.uiCaches = make(map[int]*uiNodeCache)
	}
	b.uiCaches[displayID] = cache
	b.uiCacheMu.Unlock()
}

func (b *ShellBackend) uiCacheForDisplay(displayID int) (uiNodeCache, bool) {
	b.uiCacheMu.RLock()
	defer b.uiCacheMu.RUnlock()
	c, ok := b.uiCaches[displayID]
	if !ok || c == nil {
		return uiNodeCache{}, false
	}
	return *c, true
}

func (b *ShellBackend) invalidateUICache(displayID int) {
	b.uiCacheMu.Lock()
	delete(b.uiCaches, displayID)
	b.uiCacheMu.Unlock()
}

func uiCacheMissError(displayID, id int) error {
	if displayID <= 0 {
		return fmt.Errorf("ui node id %d not found in cache; call phone_ui_tree first", id)
	}
	return fmt.Errorf("ui node id %d not found in cache for display %d; call phone_ui_tree(display_id=%d) first", id, displayID, displayID)
}

// TapNode taps a cached node on the main display (display 0).
func (b *ShellBackend) TapNode(ctx context.Context, id int) (*UINode, int, int, error) {
	return b.TapNodeForDisplay(ctx, 0, id)
}

// TapNodeForDisplay taps a cached node from displayID's UI tree cache, using that
// display's own node ids, screen size and touch injection path.
func (b *ShellBackend) TapNodeForDisplay(ctx context.Context, displayID, id int) (*UINode, int, int, error) {
	if displayID < 0 {
		displayID = 0
	}
	cache, ok := b.uiCacheForDisplay(displayID)
	if !ok {
		return nil, 0, 0, uiCacheMissError(displayID, id)
	}
	node, ok := cache.nodes[id]
	if !ok {
		return nil, 0, 0, uiCacheMissError(displayID, id)
	}
	x, y := TapPointForNode(node, cache.w, cache.h)
	if err := b.TapOnDisplay(ctx, displayID, x, y); err != nil {
		return &node, x, y, err
	}
	return &node, x, y, nil
}

// ScrollNode scrolls a cached node (or the largest scrollable container) on display 0.
func (b *ShellBackend) ScrollNode(ctx context.Context, id int, direction string, distance float64, durationMs int) ([4]int, [4]int, error) {
	return b.ScrollNodeForDisplay(ctx, 0, id, direction, distance, durationMs)
}

// ScrollNodeForDisplay is the display-aware variant of ScrollNode. For virtual
// displays it uses that display's node cache and SwipeOnDisplay.
func (b *ShellBackend) ScrollNodeForDisplay(ctx context.Context, displayID, id int, direction string, distance float64, durationMs int) ([4]int, [4]int, error) {
	if displayID < 0 {
		displayID = 0
	}
	var bounds [4]int
	cache, hasCache := b.uiCacheForDisplay(displayID)
	sw, sh := cache.w, cache.h
	if id > 0 {
		if !hasCache {
			return bounds, [4]int{}, uiCacheMissError(displayID, id)
		}
		node, ok := cache.nodes[id]
		if !ok {
			return bounds, [4]int{}, uiCacheMissError(displayID, id)
		}
		bounds = node.Bounds
	} else if hasCache {
		bestArea := 0
		for _, n := range cache.nodes {
			if !n.Scrollable {
				continue
			}
			area := (n.Bounds[2] - n.Bounds[0]) * (n.Bounds[3] - n.Bounds[1])
			if area > bestArea {
				bestArea = area
				bounds = n.Bounds
			}
		}
	}

	if bounds[2] <= bounds[0] || bounds[3] <= bounds[1] {
		if sw <= 0 || sh <= 0 {
			if displayID > 0 {
				if vd := b.VirtualDisplayStatus(); vd.Active && vd.DisplayID == displayID && vd.Width > 0 && vd.Height > 0 {
					sw, sh = vd.Width, vd.Height
				}
			}
		}
		if sw <= 0 || sh <= 0 {
			if scr, err := b.ScreenInfo(ctx); err == nil {
				sw, sh = scr.Width, scr.Height
			} else {
				sw, sh = 1080, 2400
			}
		}
		bounds = [4]int{60, 260, sw - 60, sh - 240}
	}

	x1, y1, x2, y2, err := ScrollCoordsForBounds(bounds, direction, distance)
	if err != nil {
		return bounds, [4]int{}, err
	}
	if durationMs <= 0 {
		durationMs = 340
	}
	if err := b.SwipeOnDisplay(ctx, displayID, x1, y1, x2, y2, durationMs); err != nil {
		return bounds, [4]int{x1, y1, x2, y2}, err
	}
	return bounds, [4]int{x1, y1, x2, y2}, nil
}

const (
	inputTextVerifyDelay = 150 * time.Millisecond
	clipboardPasteSettle = 150 * time.Millisecond
)

// VerifyInputTextOnDisplay waits for a paste/input to settle (~150ms), refreshes the
// target display's UI tree and compares the text of the node that corresponds to
// nodeID's cached node (matched by resource id, then bounds overlap, then nearest
// editable node). It never fails the input action: when the target cannot be found
// or the tree is unavailable it returns (false, clear note).
func (b *ShellBackend) VerifyInputTextOnDisplay(ctx context.Context, displayID, nodeID int, expected string) (bool, string) {
	if ctx == nil {
		ctx = context.Background()
	}
	if displayID < 0 {
		displayID = 0
	}
	expectedNorm := collapseSpace(expected)
	if expectedNorm == "" {
		return false, "no expected text to verify"
	}

	// Snapshot the pre-input cache entry before refreshing the tree.
	var oldNode UINode
	haveOld := false
	if nodeID > 0 {
		if cache, ok := b.uiCacheForDisplay(displayID); ok {
			if n, found := cache.nodes[nodeID]; found {
				oldNode = n
				haveOld = true
			}
		}
	}

	if err := sleepCtx(ctx, inputTextVerifyDelay); err != nil {
		return false, "verification interrupted: " + err.Error()
	}
	vctx, cancel := b.withTimeout(ctx)
	defer cancel()
	tree, err := b.UITreeForDisplay(vctx, displayID, UITreeOptions{})
	if err != nil {
		return false, "ui tree unavailable: " + err.Error()
	}
	if tree == nil {
		return false, "ui tree unavailable"
	}

	if nodeID > 0 && !haveOld {
		return false, fmt.Sprintf("node id %d not found in cache for display %d; call phone_ui_tree first", nodeID, displayID)
	}
	if nodeID <= 0 {
		// No target node id was supplied: accept only when some node now carries the text.
		for _, n := range tree.Nodes {
			if inputTextMatches(n.Label, expectedNorm) {
				return true, n.Label
			}
		}
		return false, "no node with the expected text found in UI tree"
	}

	target, found := matchVerificationNode(oldNode, tree.Nodes)
	if !found {
		return false, fmt.Sprintf("target node (id=%d resource=%q) not found in refreshed UI tree for display %d", nodeID, oldNode.ResourceID, displayID)
	}
	if inputTextMatches(target.Label, expectedNorm) {
		return true, target.Label
	}
	return false, target.Label
}

// inputTextMatches compares a purified node label with the expected text. Labels
// have whitespace collapsed; fields that already had text keep it around the typed
// text, so a contained match counts. Masked password labels never verify.
func inputTextMatches(actual, expected string) bool {
	a := collapseSpace(actual)
	e := collapseSpace(expected)
	if a == "" || e == "" {
		return false
	}
	if a == "***" || a == "•••" {
		return false
	}
	return a == e || strings.Contains(a, e)
}

func rectArea(b [4]int) int {
	w, h := b[2]-b[0], b[3]-b[1]
	if w <= 0 || h <= 0 {
		return 0
	}
	return w * h
}

func rectIntersectionArea(a, b [4]int) int {
	l := a[0]
	if b[0] > l {
		l = b[0]
	}
	t := a[1]
	if b[1] > t {
		t = b[1]
	}
	r := a[2]
	if b[2] < r {
		r = b[2]
	}
	bo := a[3]
	if b[3] < bo {
		bo = b[3]
	}
	if r <= l || bo <= t {
		return 0
	}
	return (r - l) * (bo - t)
}

func rectCenterDistanceSq(a, b [4]int) int {
	dx := (a[0]+a[2])/2 - (b[0]+b[2])/2
	dy := (a[1]+a[3])/2 - (b[1]+b[3])/2
	return dx*dx + dy*dy
}

func rectIoU(a, b [4]int) float64 {
	inter := rectIntersectionArea(a, b)
	if inter <= 0 {
		return 0
	}
	union := rectArea(a) + rectArea(b) - inter
	if union <= 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

// matchVerificationNode finds the refreshed-tree node corresponding to the cached
// pre-input target. Matching order: resource id, bounds IoU (preferring editable
// nodes when the target was editable), nearest editable node, else not found.
func matchVerificationNode(old UINode, fresh []UINode) (UINode, bool) {
	// 1. Same non-empty resource id is the strongest identity signal; break ties by
	// overlap with the cached bounds, then by center distance.
	if old.ResourceID != "" {
		var best UINode
		found := false
		bestOverlap, bestDist := -1, 0
		for _, n := range fresh {
			if n.ResourceID != old.ResourceID {
				continue
			}
			overlap := rectIntersectionArea(old.Bounds, n.Bounds)
			dist := rectCenterDistanceSq(old.Bounds, n.Bounds)
			if !found || overlap > bestOverlap || (overlap == bestOverlap && dist < bestDist) {
				best, found, bestOverlap, bestDist = n, true, overlap, dist
			}
		}
		if found {
			return best, true
		}
	}

	// 2. Largest bounds overlap (IoU avoids picking a large parent container over the
	// exact input node). When the cached target was editable, prefer editable nodes.
	pickOverlap := func(editableOnly bool) (UINode, bool) {
		var best UINode
		found := false
		bestScore, bestDist := -1.0, 0
		for _, n := range fresh {
			if editableOnly && !n.Editable {
				continue
			}
			score := rectIoU(old.Bounds, n.Bounds)
			if score <= 0 {
				continue
			}
			dist := rectCenterDistanceSq(old.Bounds, n.Bounds)
			if !found || score > bestScore || (score == bestScore && dist < bestDist) {
				best, found, bestScore, bestDist = n, true, score, dist
			}
		}
		return best, found
	}
	if old.Editable {
		if n, ok := pickOverlap(true); ok {
			return n, true
		}
	}
	if n, ok := pickOverlap(false); ok {
		return n, true
	}

	// 3. Layout may have shifted (keyboard/insets): fall back to the nearest editable
	// node when the cached target was an input field.
	if old.Editable {
		var best UINode
		found := false
		bestDist := 0
		for _, n := range fresh {
			if !n.Editable {
				continue
			}
			dist := rectCenterDistanceSq(old.Bounds, n.Bounds)
			if !found || dist < bestDist {
				best, found, bestDist = n, true, dist
			}
		}
		if found {
			return best, true
		}
	}
	return UINode{}, false
}

func (b *ShellBackend) ForegroundApp(ctx context.Context) (ForegroundInfo, error) {
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()

	if out, err := exec.CommandContext(cctx, "/system/bin/dumpsys", "window", "displays").Output(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, "mCurrentFocus=") || strings.Contains(line, "mFocusedApp=") {
				if m := fgRecordRe.FindStringSubmatch(line); len(m) == 3 {
					return ForegroundInfo{Package: m[1], Activity: m[2]}, nil
				}
			}
		}
	}
	if out, err := exec.CommandContext(cctx, "/system/bin/dumpsys", "activity", "activities").Output(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, "topResumedActivity=") || strings.Contains(line, "ResumedActivity:") {
				if m := fgRecordRe.FindStringSubmatch(line); len(m) == 3 {
					return ForegroundInfo{Package: m[1], Activity: m[2]}, nil
				}
			}
		}
	}
	return ForegroundInfo{}, errors.New("could not determine foreground app")
}

func (b *ShellBackend) LaunchApp(ctx context.Context, pkg string) error {
	pkg = strings.TrimSpace(pkg)
	if !safePkgRe.MatchString(pkg) {
		return fmt.Errorf("invalid package name: %q", pkg)
	}
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()
	// /system/bin/monkey lacks a #! shebang on Android 16, so invoke it via /system/bin/sh.
	out, err := exec.CommandContext(cctx, "/system/bin/sh", "/system/bin/monkey", "-p", pkg, "-c", "android.intent.category.LAUNCHER", "1").CombinedOutput()
	if err != nil {
		return fmt.Errorf("launch %s failed: %w (%s)", pkg, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (b *ShellBackend) OpenDeepLink(ctx context.Context, uri, pkg string) error {
	uri = strings.TrimSpace(uri)
	if !strings.HasPrefix(uri, "openapp.jdmobile://") && !strings.HasPrefix(uri, "https://") && !strings.HasPrefix(uri, "http://") {
		return fmt.Errorf("unsupported deep link scheme: %q", uri)
	}
	args := []string{"start", "-a", "android.intent.action.VIEW", "-d", uri}
	pkg = strings.TrimSpace(pkg)
	if pkg != "" {
		if !safePkgRe.MatchString(pkg) {
			return fmt.Errorf("invalid package name: %q", pkg)
		}
		args = append(args, pkg)
	}
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()
	out, err := exec.CommandContext(cctx, "/system/bin/am", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("open deeplink failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (b *ShellBackend) PostNotification(ctx context.Context, tag, title, text string) error {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		tag = "android_agent"
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = "Android Agent"
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return errors.New("notification text is empty")
	}
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()
	cmd := exec.CommandContext(cctx, "/system/bin/cmd", "notification", "post", "-S", "bigtext", "-t", title, tag, text)
	if os.Geteuid() == 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{Uid: 2000, Gid: 2000},
		}
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("post notification failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}
