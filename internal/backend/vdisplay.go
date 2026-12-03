package backend

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// VirtualDisplayInfo describes the currently active hidden offscreen VirtualDisplay.
type VirtualDisplayInfo struct {
	Active    bool `json:"active"`
	DisplayID int  `json:"display_id,omitempty"`
	Width     int  `json:"width,omitempty"`
	Height    int  `json:"height,omitempty"`
	DPI       int  `json:"dpi,omitempty"`
}

type vdisplayResponse struct {
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
	DisplayID int    `json:"display_id,omitempty"`
	Width     int    `json:"w,omitempty"`
	Height    int    `json:"h,omitempty"`
	DPI       int    `json:"dpi,omitempty"`
	Bytes     int    `json:"bytes,omitempty"`
}

type vdisplayManager struct {
	mu         sync.Mutex
	ensureJar  func() (string, error)
	cmdFactory func(jarPath string) *exec.Cmd

	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	info   VirtualDisplayInfo
	jarDir string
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
	m.jarDir = filepath.Dir(jarPath)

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

func (m *vdisplayManager) CaptureRaw(ctx context.Context, displayID int) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.info.Active || m.cmd == nil {
		return nil, errors.New("no active virtual display; call phone_vdisplay_create first")
	}
	if displayID > 0 && displayID != m.info.DisplayID {
		return nil, fmt.Errorf("requested display_id=%d does not match active virtual display_id=%d", displayID, m.info.DisplayID)
	}

	frameDir := m.jarDir
	if frameDir == "" {
		frameDir = "/data/local/tmp/.ag_cache"
	}
	framePath := filepath.Join(frameDir, "vd_frame.raw")
	defer os.Remove(framePath)

	resp, err := m.roundTripLocked(ctx, map[string]any{
		"cmd":  "capture",
		"path": framePath,
	})
	if err != nil {
		return nil, err
	}
	if !resp.OK {
		return nil, errors.New(resp.Error)
	}
	raw, err := os.ReadFile(framePath)
	if err != nil {
		return nil, fmt.Errorf("read virtual display frame: %w", err)
	}
	return raw, nil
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
	if m.jarDir != "" {
		_ = os.Remove(filepath.Join(m.jarDir, "vd_frame.raw"))
		_ = os.Remove(filepath.Join(m.jarDir, "vd_frame.raw.tmp"))
	}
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
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()
	return b.vdisp.Create(cctx, width, height, dpi)
}

// DestroyVirtualDisplay releases the active offscreen virtual display and cleans up its helper process.
func (b *ShellBackend) DestroyVirtualDisplay(ctx context.Context) error {
	return b.vdisp.Destroy(ctx)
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
	out, err := exec.CommandContext(cctx, "/system/bin/cmd", "input", "-d", strconv.Itoa(displayID), "tap", strconv.Itoa(x), strconv.Itoa(y)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("input -d %d tap failed: %w (%s)", displayID, err, strings.TrimSpace(string(out)))
	}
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
	out, err := exec.CommandContext(cctx, "/system/bin/cmd", "input", "-d", strconv.Itoa(displayID), "swipe",
		strconv.Itoa(x1), strconv.Itoa(y1),
		strconv.Itoa(x2), strconv.Itoa(y2),
		strconv.Itoa(durationMs),
	).CombinedOutput()
	if err != nil {
		return fmt.Errorf("input -d %d swipe failed: %w (%s)", displayID, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// KeyEventOnDisplay sends an Android keyevent targeted to displayID.
func (b *ShellBackend) KeyEventOnDisplay(ctx context.Context, displayID int, keycode string) error {
	if displayID <= 0 {
		return b.KeyEvent(ctx, keycode)
	}
	key := strings.ToUpper(strings.TrimSpace(keycode))
	if mapped, ok := friendlyKeycodes[key]; ok {
		key = mapped
	} else if !strings.HasPrefix(key, "KEYCODE_") {
		if _, err := strconv.Atoi(key); err != nil {
			key = "KEYCODE_" + key
		}
	}
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()
	out, err := exec.CommandContext(cctx, "/system/bin/cmd", "input", "-d", strconv.Itoa(displayID), "keyevent", key).CombinedOutput()
	if err != nil {
		return fmt.Errorf("input -d %d keyevent %s failed: %w (%s)", displayID, key, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// InputTextOnDisplay inputs UTF-8 or ASCII text on displayID.
func (b *ShellBackend) InputTextOnDisplay(ctx context.Context, displayID int, text, method string, submit bool) (string, error) {
	if displayID <= 0 {
		return b.InputText(ctx, text, method, submit)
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
		if err := b.SetClipboard(cctx, text); err != nil {
			return "", err
		}
		if err := b.KeyEventOnDisplay(cctx, displayID, "PASTE"); err != nil {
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
	return nil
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
