package backend

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// DefaultVDisplayJPEGQuality is the quality requested from VDisplayHelper when the
// caller does not provide a valid value (1-100).
const DefaultVDisplayJPEGQuality = 78

// VirtualDisplayInfo describes the currently active hidden offscreen VirtualDisplay.
type VirtualDisplayInfo struct {
	Active    bool `json:"active"`
	DisplayID int  `json:"display_id,omitempty"`
	Width     int  `json:"width,omitempty"`
	Height    int  `json:"height,omitempty"`
	DPI       int  `json:"dpi,omitempty"`
}

type vdisplayResponse struct {
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
	DisplayID  int    `json:"display_id,omitempty"`
	Width      int    `json:"w,omitempty"`
	Height     int    `json:"h,omitempty"`
	DPI        int    `json:"dpi,omitempty"`
	Bytes      int    `json:"bytes,omitempty"`
	Quality    int    `json:"quality,omitempty"`
	JPEGBase64 string `json:"jpeg_b64,omitempty"`
	Blank      bool   `json:"blank,omitempty"`
	Injected   bool   `json:"injected,omitempty"`
}

// vdisplayCapture is one decoded VDisplayHelper capture plus the helper-side
// blank-screen signal and dimensions. Blank is computed on the RGBA frame before
// JPEG encoding, so callers can trust it even when they pass JPEG bytes through
// without decoding.
type vdisplayCapture struct {
	JPEG    []byte
	Width   int
	Height  int
	Quality int
	Blank   bool
}

type vdisplayManager struct {
	mu         sync.Mutex
	ensureJar  func() (string, error)
	cmdFactory func(jarPath string) *exec.Cmd

	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	info   VirtualDisplayInfo
}

func newVDisplayManager(ensureJar func() (string, error)) *vdisplayManager {
	return &vdisplayManager{
		ensureJar: ensureJar,
		cmdFactory: func(jarPath string) *exec.Cmd {
			cmd := exec.Command("/system/bin/app_process64", "/system/bin", "VDisplayHelper")
			cmd.Env = append(os.Environ(),
				"CLASSPATH="+jarPath,
				"ANDROID_DATA=/data/local/tmp",
			)
			return cmd
		},
	}
}

func (m *vdisplayManager) Status() VirtualDisplayInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.info
}

func (m *vdisplayManager) Create(ctx context.Context, width, height, dpi int) (VirtualDisplayInfo, error) {
	if width <= 0 {
		width = 720
	}
	if height <= 0 {
		height = 1600
	}
	if dpi <= 0 {
		dpi = 300
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.info.Active && m.cmd != nil {
		if m.info.Width == width && m.info.Height == height && m.info.DPI == dpi {
			if resp, err := m.roundTripLocked(ctx, map[string]any{"cmd": "ping"}); err == nil && resp.OK && resp.DisplayID > 0 {
				return m.info, nil
			}
		}
		m.stopLocked()
	}

	if m.ensureJar == nil {
		return VirtualDisplayInfo{}, errors.New("cliphelper jar provider unavailable")
	}
	jarPath, err := m.ensureJar()
	if err != nil {
		return VirtualDisplayInfo{}, fmt.Errorf("prepare cliphelper jar: %w", err)
	}

	cmd := m.cmdFactory(jarPath)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return VirtualDisplayInfo{}, fmt.Errorf("vdisplay stdin pipe: %w", err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return VirtualDisplayInfo{}, fmt.Errorf("vdisplay stdout pipe: %w", err)
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return VirtualDisplayInfo{}, fmt.Errorf("start VDisplayHelper: %w", err)
	}

	m.cmd = cmd
	m.stdin = stdin
	m.stdout = bufio.NewReaderSize(stdoutPipe, 16*1024)

	resp, err := m.roundTripLocked(ctx, map[string]any{
		"cmd": "create",
		"w":   width,
		"h":   height,
		"dpi": dpi,
	})
	if err != nil {
		m.stopLocked()
		return VirtualDisplayInfo{}, err
	}
	if !resp.OK || resp.DisplayID <= 0 {
		m.stopLocked()
		msg := resp.Error
		if msg == "" {
			msg = "VDisplayHelper returned invalid display_id"
		}
		return VirtualDisplayInfo{}, errors.New(msg)
	}

	m.info = VirtualDisplayInfo{
		Active:    true,
		DisplayID: resp.DisplayID,
		Width:     resp.Width,
		Height:    resp.Height,
		DPI:       resp.DPI,
	}
	return m.info, nil
}

func normalizeVDisplayQuality(quality int) int {
	if quality <= 0 || quality > 100 {
		return DefaultVDisplayJPEGQuality
	}
	return quality
}

// decodeVDisplayJPEG decodes the base64 JPEG payload returned by VDisplayHelper in
// memory. Whitespace is tolerated so line-wrapped base64 also works.
func decodeVDisplayJPEG(jpegB64 string) ([]byte, error) {
	if strings.TrimSpace(jpegB64) == "" {
		return nil, errors.New("VDisplayHelper capture returned empty jpeg_b64")
	}
	compact := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, jpegB64)
	raw, err := base64.StdEncoding.DecodeString(compact)
	if err != nil {
		return nil, fmt.Errorf("decode virtual display jpeg_b64: %w", err)
	}
	if len(raw) < 2 || raw[0] != 0xFF || raw[1] != 0xD8 {
		return nil, fmt.Errorf("VDisplayHelper capture returned invalid JPEG payload (%d bytes)", len(raw))
	}
	return raw, nil
}

// Capture captures the active virtual display and returns the decoded JPEG plus
// helper-reported dimensions/blank flag from VDisplayHelper's in-memory payload
// ({"cmd":"capture","quality":q} -> {"ok":true,"w":..,"h":..,"quality":..,
// "blank":..,"jpeg_b64":".."}). No temp files are used.
func (m *vdisplayManager) Capture(ctx context.Context, displayID, quality int) (*vdisplayCapture, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.info.Active || m.cmd == nil {
		return nil, errors.New("no active virtual display; call phone_vdisplay_create first")
	}
	if displayID > 0 && displayID != m.info.DisplayID {
		return nil, fmt.Errorf("requested display_id=%d does not match active virtual display_id=%d", displayID, m.info.DisplayID)
	}

	q := normalizeVDisplayQuality(quality)
	resp, err := m.roundTripLocked(ctx, map[string]any{
		"cmd":     "capture",
		"quality": q,
	})
	if err != nil {
		return nil, err
	}
	if !resp.OK {
		msg := resp.Error
		if msg == "" {
			msg = "VDisplayHelper capture returned ok=false"
		}
		return nil, errors.New(msg)
	}
	jpegBytes, err := decodeVDisplayJPEG(resp.JPEGBase64)
	if err != nil {
		return nil, err
	}
	width, height := resp.Width, resp.Height
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("VDisplayHelper capture returned invalid dimensions %dx%d", width, height)
	}
	respQuality := resp.Quality
	if respQuality <= 0 {
		respQuality = q
	}
	return &vdisplayCapture{
		JPEG:    jpegBytes,
		Width:   width,
		Height:  height,
		Quality: respQuality,
		Blank:   resp.Blank,
	}, nil
}

// CaptureJPEG is the legacy bytes-only wrapper around Capture.
func (m *vdisplayManager) CaptureJPEG(ctx context.Context, displayID, quality int) ([]byte, error) {
	capture, err := m.Capture(ctx, displayID, quality)
	if err != nil {
		return nil, err
	}
	return capture.JPEG, nil
}

// Tap injects a tap on the active virtual display via VDisplayHelper's persistent
// InputManager path. Callers must fall back to `cmd input -d` when this errors.
func (m *vdisplayManager) Tap(ctx context.Context, displayID, x, y int) error {
	return m.input(ctx, displayID, map[string]any{"action": "tap", "x": x, "y": y})
}

// Swipe injects a swipe on the active virtual display via VDisplayHelper.
func (m *vdisplayManager) Swipe(ctx context.Context, displayID, x1, y1, x2, y2, durationMs int) error {
	return m.input(ctx, displayID, map[string]any{
		"action":      "swipe",
		"x1":          x1,
		"y1":          y1,
		"x2":          x2,
		"y2":          y2,
		"duration_ms": durationMs,
	})
}

// Key injects a key event on the active virtual display via VDisplayHelper.
func (m *vdisplayManager) Key(ctx context.Context, displayID int, keycode string) error {
	return m.input(ctx, displayID, map[string]any{"action": "key", "keycode": keycode})
}

// input round-trips a {"cmd":"input","action":...} request to VDisplayHelper.
// Any failure (not active, wrong display, ok=false, malformed reply) is returned so
// the ShellBackend can fall back to `/system/bin/cmd input -d`.
func (m *vdisplayManager) input(ctx context.Context, displayID int, fields map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.info.Active || m.cmd == nil || m.stdin == nil {
		return errors.New("no active virtual display")
	}
	if displayID <= 0 || displayID != m.info.DisplayID {
		return fmt.Errorf("requested display_id=%d does not match active virtual display_id=%d", displayID, m.info.DisplayID)
	}
	payload := make(map[string]any, len(fields)+1)
	for k, v := range fields {
		payload[k] = v
	}
	payload["cmd"] = "input"

	resp, err := m.roundTripLocked(ctx, payload)
	if err != nil {
		return err
	}
	if !resp.OK {
		if resp.Error != "" {
			return errors.New(resp.Error)
		}
		return errors.New("VDisplayHelper input returned ok=false")
	}
	if !resp.Injected {
		return errors.New("VDisplayHelper input returned ok=true but injected=false")
	}
	return nil
}

func (m *vdisplayManager) Destroy(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.cmd == nil {
		m.info = VirtualDisplayInfo{}
		return nil
	}
	dctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	_, _ = m.roundTripLocked(dctx, map[string]any{"cmd": "destroy"})
	cancel()
	m.stopLocked()
	return nil
}

func (m *vdisplayManager) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cmd != nil && m.stdin != nil {
		_, _ = io.WriteString(m.stdin, "{\"cmd\":\"destroy\"}\n")
	}
	m.stopLocked()
}

func (m *vdisplayManager) stopLocked() {
	if m.stdin != nil {
		_ = m.stdin.Close()
		m.stdin = nil
	}
	if m.cmd != nil {
		done := make(chan struct{})
		cmd := m.cmd
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(400 * time.Millisecond):
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			<-done
		}
		m.cmd = nil
	}
	m.stdout = nil
	m.info = VirtualDisplayInfo{}
}

func (m *vdisplayManager) roundTripLocked(ctx context.Context, payload map[string]any) (*vdisplayResponse, error) {
	if m.stdin == nil || m.stdout == nil {
		return nil, errors.New("VDisplayHelper not running")
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if _, err := m.stdin.Write(append(b, '\n')); err != nil {
		return nil, fmt.Errorf("write VDisplayHelper: %w", err)
	}

	type readRes struct {
		line string
		err  error
	}
	ch := make(chan readRes, 1)
	go func(r *bufio.Reader) {
		line, err := r.ReadString('\n')
		ch <- readRes{line: line, err: err}
	}(m.stdout)

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case rr := <-ch:
		if rr.err != nil {
			return nil, fmt.Errorf("read VDisplayHelper: %w", rr.err)
		}
		var resp vdisplayResponse
		if err := json.Unmarshal([]byte(strings.TrimSpace(rr.line)), &resp); err != nil {
			return nil, fmt.Errorf("decode VDisplayHelper response %q: %w", strings.TrimSpace(rr.line), err)
		}
		return &resp, nil
	}
}

// CreateVirtualDisplay creates an isolated offscreen virtual display on demand.
func (b *ShellBackend) CreateVirtualDisplay(ctx context.Context, width, height, dpi int) (VirtualDisplayInfo, error) {
	old := b.VirtualDisplayStatus()
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()
	info, err := b.vdisp.Create(cctx, width, height, dpi)
	if err != nil {
		return info, err
	}
	// A replaced virtual display (different id or newly recreated with other specs)
	// has a brand-new UI: drop stale per-display node ids and restore the audio appops
	// of packages that were managed on the previous display.
	replaced := old.Active && old.DisplayID > 0 &&
		(old.DisplayID != info.DisplayID || old.Width != info.Width || old.Height != info.Height || old.DPI != info.DPI)
	if replaced {
		b.restoreVDisplayPolicy()
		b.invalidateUICache(old.DisplayID)
	}
	return info, nil
}

// DestroyVirtualDisplay releases the active offscreen virtual display and cleans up its helper process.
func (b *ShellBackend) DestroyVirtualDisplay(ctx context.Context) error {
	st := b.VirtualDisplayStatus()
	err := b.vdisp.Destroy(ctx)
	// Restore audio appops for packages that were muted while on the virtual display
	// and clear the persistent state. Best effort: never mask the Destroy result.
	b.restoreVDisplayPolicy()
	if st.DisplayID > 0 {
		b.invalidateUICache(st.DisplayID)
	}
	return err
}

// VirtualDisplayStatus returns metadata about the active offscreen virtual display, if any.
func (b *ShellBackend) VirtualDisplayStatus() VirtualDisplayInfo {
	if b.vdisp == nil {
		return VirtualDisplayInfo{}
	}
	return b.vdisp.Status()
}

// TapOnDisplay taps (x, y) on displayID (0 = physical screen via evdev; >0 = offscreen virtual display).
func (b *ShellBackend) TapOnDisplay(ctx context.Context, displayID, x, y int) error {
	if displayID <= 0 {
		return b.Tap(ctx, x, y)
	}
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()
	var helperErr error
	if b.vdisp != nil {
		if err := b.vdisp.Tap(cctx, displayID, x, y); err == nil {
			b.setLastTouchMethod("vdisplay-helper")
			return nil
		} else {
			helperErr = err
		}
	}
	out, err := exec.CommandContext(cctx, "/system/bin/cmd", "input", "-d", strconv.Itoa(displayID), "tap", strconv.Itoa(x), strconv.Itoa(y)).CombinedOutput()
	if err != nil {
		if helperErr != nil {
			return fmt.Errorf("input -d %d tap failed: %w (%s); VDisplayHelper input failed: %v", displayID, err, strings.TrimSpace(string(out)), helperErr)
		}
		return fmt.Errorf("input -d %d tap failed: %w (%s)", displayID, err, strings.TrimSpace(string(out)))
	}
	b.setLastTouchMethod("cmd-input-fallback")
	return nil
}

// DoubleTapOnDisplay performs a rapid double tap on displayID.
func (b *ShellBackend) DoubleTapOnDisplay(ctx context.Context, displayID, x, y int) error {
	if displayID <= 0 {
		return b.DoubleTap(ctx, x, y)
	}
	if err := b.TapOnDisplay(ctx, displayID, x, y); err != nil {
		return err
	}
	gap := time.Duration(65+rand.Intn(21)) * time.Millisecond
	timer := time.NewTimer(gap)
	select {
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	case <-timer.C:
	}
	return b.TapOnDisplay(ctx, displayID, x, y)
}

// LongPressOnDisplay performs a long press on displayID.
func (b *ShellBackend) LongPressOnDisplay(ctx context.Context, displayID, x, y, durationMs int) error {
	if displayID <= 0 {
		return b.LongPress(ctx, x, y, durationMs)
	}
	if durationMs <= 0 {
		durationMs = 800
	}
	return b.SwipeOnDisplay(ctx, displayID, x, y, x, y, durationMs)
}

// SwipeOnDisplay swipes from (x1, y1) to (x2, y2) on displayID.
func (b *ShellBackend) SwipeOnDisplay(ctx context.Context, displayID, x1, y1, x2, y2, durationMs int) error {
	if displayID <= 0 {
		return b.Swipe(ctx, x1, y1, x2, y2, durationMs)
	}
	if durationMs <= 0 {
		durationMs = 300
	}
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()
	var helperErr error
	if b.vdisp != nil {
		if err := b.vdisp.Swipe(cctx, displayID, x1, y1, x2, y2, durationMs); err == nil {
			b.setLastTouchMethod("vdisplay-helper")
			return nil
		} else {
			helperErr = err
		}
	}
	out, err := exec.CommandContext(cctx, "/system/bin/cmd", "input", "-d", strconv.Itoa(displayID), "swipe",
		strconv.Itoa(x1), strconv.Itoa(y1),
		strconv.Itoa(x2), strconv.Itoa(y2),
		strconv.Itoa(durationMs),
	).CombinedOutput()
	if err != nil {
		if helperErr != nil {
			return fmt.Errorf("input -d %d swipe failed: %w (%s); VDisplayHelper input failed: %v", displayID, err, strings.TrimSpace(string(out)), helperErr)
		}
		return fmt.Errorf("input -d %d swipe failed: %w (%s)", displayID, err, strings.TrimSpace(string(out)))
	}
	b.setLastTouchMethod("cmd-input-fallback")
	return nil
}

// normalizeDisplayKeycode maps friendly names/numeric keycodes to the canonical
// KEYCODE_* form expected by VDisplayHelper. Numeric codes are returned unchanged.
func normalizeDisplayKeycode(keycode string) string {
	key := strings.ToUpper(strings.TrimSpace(keycode))
	if mapped, ok := friendlyKeycodes[key]; ok {
		return mapped
	}
	if !strings.HasPrefix(key, "KEYCODE_") {
		if _, err := strconv.Atoi(key); err != nil {
			key = "KEYCODE_" + key
		}
	}
	return key
}

// KeyEventOnDisplay sends an Android keyevent targeted to displayID.
func (b *ShellBackend) KeyEventOnDisplay(ctx context.Context, displayID int, keycode string) error {
	if displayID <= 0 {
		return b.KeyEvent(ctx, keycode)
	}
	key := normalizeDisplayKeycode(keycode)
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()
	var helperErr error
	// VDisplayHelper only understands symbolic keycodes (KEYCODE_*); numeric keycodes
	// go straight to the `cmd input -d` fallback.
	if b.vdisp != nil && strings.HasPrefix(key, "KEYCODE_") && safeKeycodeRe.MatchString(key) {
		if err := b.vdisp.Key(cctx, displayID, key); err == nil {
			b.setLastTouchMethod("vdisplay-helper")
			return nil
		} else {
			helperErr = err
		}
	}
	out, err := exec.CommandContext(cctx, "/system/bin/cmd", "input", "-d", strconv.Itoa(displayID), "keyevent", key).CombinedOutput()
	if err != nil {
		if helperErr != nil {
			return fmt.Errorf("input -d %d keyevent %s failed: %w (%s); VDisplayHelper input failed: %v", displayID, key, err, strings.TrimSpace(string(out)), helperErr)
		}
		return fmt.Errorf("input -d %d keyevent %s failed: %w (%s)", displayID, key, err, strings.TrimSpace(string(out)))
	}
	b.setLastTouchMethod("cmd-input-fallback")
	return nil
}

// InputTextOnDisplay inputs UTF-8 or ASCII text on displayID.
func (b *ShellBackend) InputTextOnDisplay(ctx context.Context, displayID int, text, method string, submit bool) (string, error) {
	if displayID <= 0 {
		return b.InputText(ctx, text, method, submit)
	}
	if text == "" {
		return "", errors.New("text is required")
	}
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()

	method = strings.ToLower(strings.TrimSpace(method))
	if method == "" {
		method = "auto"
	}
	useInput := method == "input" || (method == "auto" && isSafeInputASCII(text))
	used := "clipboard-paste"
	if useInput {
		out, err := exec.CommandContext(cctx, "/system/bin/cmd", "input", "-d", strconv.Itoa(displayID), "text", text).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("input -d %d text failed: %w (%s)", displayID, err, strings.TrimSpace(string(out)))
		}
		used = "input-text-display"
	} else {
		if err := b.pasteViaClipboard(cctx, text, func(pctx context.Context) error {
			return b.KeyEventOnDisplay(pctx, displayID, "PASTE")
		}); err != nil {
			return "", err
		}
	}
	if submit {
		if err := b.KeyEventOnDisplay(cctx, displayID, "ENTER"); err != nil {
			return used, err
		}
	}
	return used, nil
}

// LaunchAppOnDisplay starts a package strictly on displayID without disturbing Display #0.
func (b *ShellBackend) LaunchAppOnDisplay(ctx context.Context, pkg string, displayID int) error {
	if displayID <= 0 {
		return b.LaunchApp(ctx, pkg)
	}
	pkg = strings.TrimSpace(pkg)
	if !stopPkgRe.MatchString(pkg) {
		return fmt.Errorf("invalid package name %q", pkg)
	}
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()

	// Resolve launcher component so `am start --display <id>` targets the exact display cleanly
	out, err := exec.CommandContext(cctx, "/system/bin/cmd", "package", "resolve-activity", "--brief", pkg).Output()
	component := ""
	if err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			line = strings.TrimSpace(line)
			if strings.Contains(line, "/") && !strings.Contains(line, " ") {
				component = line
			}
		}
	}

	var args []string
	if component != "" {
		args = []string{"start", "--display", strconv.Itoa(displayID), "--activity-exclude-from-recents", "-a", "android.intent.action.MAIN", "-c", "android.intent.category.LAUNCHER", "-n", component}
	} else {
		args = []string{"start", "--display", strconv.Itoa(displayID), "--activity-exclude-from-recents", "-a", "android.intent.action.MAIN", "-c", "android.intent.category.LAUNCHER", pkg}
	}
	startOut, startErr := exec.CommandContext(cctx, "/system/bin/am", args...).CombinedOutput()
	if startErr != nil {
		return fmt.Errorf("am start --display %d %s failed: %w (%s)", displayID, pkg, startErr, strings.TrimSpace(string(startOut)))
	}
	// Best-effort vdisplay policy: record the managed package, mute its audio via
	// appops and move tasks that Android overflowed onto display 0 back to displayID.
	// Policy failures must never fail the launch itself.
	b.applyVDisplayPolicy(ctx, pkg, displayID)
	return nil
}

// OpenDeepLinkOnDisplay opens a URI intent strictly on displayID.
func (b *ShellBackend) OpenDeepLinkOnDisplay(ctx context.Context, uri, pkg string, displayID int) error {
	if displayID <= 0 {
		return b.OpenDeepLink(ctx, uri, pkg)
	}
	uri = strings.TrimSpace(uri)
	if uri == "" {
		return errors.New("uri is required")
	}
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()

	args := []string{"start", "--display", strconv.Itoa(displayID), "--activity-exclude-from-recents", "-a", "android.intent.action.VIEW", "-d", uri}
	if p := strings.TrimSpace(pkg); p != "" {
		if !stopPkgRe.MatchString(p) {
			return fmt.Errorf("invalid package name %q", p)
		}
		args = append(args, p)
	}
	out, err := exec.CommandContext(cctx, "/system/bin/am", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("open deeplink on display %d failed: %w (%s)", displayID, err, strings.TrimSpace(string(out)))
	}
	targetPkg := strings.TrimSpace(pkg)
	if targetPkg == "" {
		// The intent did not name a package. Resolve the VIEW intent's component
		// deterministically instead of guessing from the (possibly stale) foreground,
		// so the vdisplay policy still covers the target app.
		targetPkg = resolveDeepLinkPackage(cctx, uri)
	}
	if targetPkg != "" && safePkgRe.MatchString(targetPkg) {
		b.applyVDisplayPolicy(ctx, targetPkg, displayID)
	}
	return nil
}

// resolveDeepLinkPackage asks PackageManager which component handles a VIEW intent
// and returns its package name, or "" when it cannot be resolved.
func resolveDeepLinkPackage(ctx context.Context, uri string) string {
	out, err := exec.CommandContext(ctx, "/system/bin/cmd", "package", "resolve-activity", "--brief",
		"-a", "android.intent.action.VIEW", "-d", uri).Output()
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if idx := strings.Index(line, "/"); idx > 0 && !strings.Contains(line, " ") {
			return line[:idx]
		}
	}
	return ""
}

func parseForegroundForDisplay(activitiesDump string, displayID int) (ForegroundInfo, bool) {
	header := fmt.Sprintf("Display #%d ", displayID)
	inDisplay := false
	inFreeform := false
	var fallback ForegroundInfo
	hasFallback := false
	for _, line := range strings.Split(activitiesDump, "\n") {
		trim := strings.TrimSpace(line)
		// Global summary lines appear after all Display sections; do not attribute them to the last Display.
		if strings.HasPrefix(trim, "ResumedActivity:") || strings.HasPrefix(trim, "ActivityTaskSupervisor state:") {
			if inDisplay {
				return fallback, hasFallback
			}
			continue
		}
		if strings.HasPrefix(trim, "Display #") {
			if inDisplay {
				return fallback, hasFallback
			}
			inDisplay = strings.HasPrefix(trim, header) || trim == fmt.Sprintf("Display #%d", displayID)
			inFreeform = false
			continue
		}
		if !inDisplay {
			continue
		}
		if strings.Contains(trim, "mode=freeform") {
			inFreeform = true
		} else if strings.Contains(trim, "mode=fullscreen") {
			inFreeform = false
		}
		if strings.Contains(trim, "topResumedActivity=") || strings.HasPrefix(trim, "Resumed:") || strings.Contains(trim, "mResumedActivity:") {
			if m := fgRecordRe.FindStringSubmatch(trim); len(m) == 3 {
				info := ForegroundInfo{Package: m[1], Activity: m[2]}
				if !inFreeform && strings.Contains(trim, "topResumedActivity=") {
					return info, true
				}
				if !hasFallback {
					fallback = info
					hasFallback = true
				}
			}
		}
	}
	return fallback, hasFallback
}

// ForegroundAppOnDisplay returns the top resumed activity on the requested displayID.
func (b *ShellBackend) ForegroundAppOnDisplay(ctx context.Context, displayID int) (ForegroundInfo, error) {
	if displayID <= 0 && !b.VirtualDisplayStatus().Active {
		return b.ForegroundApp(ctx)
	}
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()
	out, err := exec.CommandContext(cctx, "/system/bin/dumpsys", "activity", "activities").Output()
	if err != nil {
		if displayID <= 0 {
			return b.ForegroundApp(ctx)
		}
		return ForegroundInfo{}, fmt.Errorf("dumpsys activity activities failed: %w", err)
	}
	if info, ok := parseForegroundForDisplay(string(out), displayID); ok {
		return info, nil
	}
	if displayID <= 0 {
		return b.ForegroundApp(ctx)
	}
	// A freshly created or cleared VirtualDisplay has no resumed activity; return a benign empty result.
	return ForegroundInfo{}, nil
}
