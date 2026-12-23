package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"math/rand"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"android-agent/internal/imgutil"
)

// RotateToPortrait maps logical display coordinates (x, y) under Android Surface rotation
// (0=0°, 1=90° CCW, 2=180°, 3=270° CCW) into physical portrait touch panel coordinates.
func RotateToPortrait(x, y, portW, portH, rotation int) (int, int) {
	if portW <= 1 {
		portW = 1080
	}
	if portH <= 1 {
		portH = 2400
	}
	switch rotation & 3 {
	case 1: // ROTATION_90 (CCW 90°): logical W=portH, H=portW
		return clampInt(portW-1-y, 0, portW-1), clampInt(x, 0, portH-1)
	case 2: // ROTATION_180
		return clampInt(portW-1-x, 0, portW-1), clampInt(portH-1-y, 0, portH-1)
	case 3: // ROTATION_270 (CW 90°): logical W=portH, H=portW
		return clampInt(y, 0, portW-1), clampInt(portH-1-x, 0, portH-1)
	default: // ROTATION_0
		return clampInt(x, 0, portW-1), clampInt(y, 0, portH-1)
	}
}

func (b *ShellBackend) currentRotation(ctx context.Context) (int, bool) {
	b.rotMu.RLock()
	cachedRot, cachedAt := b.lastRot, b.lastRotAt
	b.rotMu.RUnlock()
	if !cachedAt.IsZero() && time.Since(cachedAt) < 800*time.Millisecond {
		return cachedRot, true
	}

	cctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(cctx, "/system/bin/dumpsys", "window", "displays").Output()
	if err != nil {
		return 0, false
	}
	s := string(out)
	rot := -1
	switch {
	case strings.Contains(s, "mCurrentRotation=ROTATION_0"):
		rot = 0
	case strings.Contains(s, "mCurrentRotation=ROTATION_90"):
		rot = 1
	case strings.Contains(s, "mCurrentRotation=ROTATION_180"):
		rot = 2
	case strings.Contains(s, "mCurrentRotation=ROTATION_270"):
		rot = 3
	}
	if rot < 0 {
		return 0, false
	}
	b.rotMu.Lock()
	b.lastRot = rot
	b.lastRotAt = time.Now()
	b.rotMu.Unlock()
	return rot, true
}

// DeviceState gathers battery, screen backlight, orientation, and Wi-Fi link state directly
// from Linux kernel sysfs (<0.2ms, zero process forks on cached rotation).
func (b *ShellBackend) DeviceState(ctx context.Context) DeviceState {
	st := DeviceState{
		BatteryPercent: -1,
		ScreenOn:       IsBacklightScreenOn(),
		Orientation:    "portrait",
	}

	if raw, err := os.ReadFile("/sys/class/power_supply/battery/capacity"); err == nil {
		if v, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
			st.BatteryPercent = v
		}
	}
	if raw, err := os.ReadFile("/sys/class/power_supply/battery/status"); err == nil {
		st.BatteryStatus = strings.TrimSpace(string(raw))
	}
	if raw, err := os.ReadFile("/sys/class/power_supply/battery/temp"); err == nil {
		if v, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
			st.BatteryTempC = float64(v) / 10.0
		}
	}
	if raw, err := os.ReadFile("/sys/class/net/wlan0/operstate"); err == nil {
		st.WifiUp = strings.EqualFold(strings.TrimSpace(string(raw)), "up")
	}

	b.rotMu.RLock()
	rot, rotAt := b.lastRot, b.lastRotAt
	b.rotMu.RUnlock()
	if rotAt.IsZero() && ctx != nil {
		if r, ok := b.currentRotation(ctx); ok {
			rot = r
		}
	}
	st.Rotation = rot
	if rot == 1 || rot == 3 {
		st.Orientation = "landscape"
	}
	return st
}

// DoubleTap injects two rapid physical taps separated by ~65-85ms.
func (b *ShellBackend) DoubleTap(ctx context.Context, x, y int) error {
	if err := b.Tap(ctx, x, y); err != nil {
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
	return b.Tap(ctx, x, y)
}

// ScreenshotWithOptions captures the display (main display 0 or offscreen virtual display >0),
// optionally crops and draws Set-of-Mark [id] bounding boxes from a fresh in-memory UI tree,
// then scales and JPEG-encodes in pure Go.
func (b *ShellBackend) ScreenshotWithOptions(ctx context.Context, opts ScreenshotOptions) (*ScreenshotResult, error) {
	// Pure fast path only when nothing extra is requested: no display, no crop, no
	// annotations and no tap marker.
	if opts.DisplayID <= 0 && !opts.Annotate && opts.Crop == nil && opts.TapMarker == nil {
		return b.Screenshot(ctx, opts.TargetWidth, opts.Quality)
	}
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()

	start := time.Now()
	var srcImg image.Image
	var vdCapture *vdisplayCapture
	captureMethod := "screencap-raw"

	if opts.DisplayID > 0 {
		// VDisplayHelper compresses the ImageReader frame to JPEG in memory and returns
		// base64 plus helper-side blank/dimension metadata; no raw frame files are used.
		cap, err := b.vdisp.Capture(cctx, opts.DisplayID, opts.Quality)
		if err != nil {
			return nil, err
		}
		vdCapture = cap
		// Raw-JPEG passthrough: when nothing needs a pixel transform and the helper's
		// JPEG is already <= the requested target width, avoid decoding and re-encoding
		// the frame. ProcessImage never upscales, so the helper's bytes are already final.
		if opts.Crop == nil && !opts.Annotate && opts.TapMarker == nil &&
			(opts.TargetWidth <= 0 || cap.Width <= opts.TargetWidth) {
			return &ScreenshotResult{
				JPEG:            cap.JPEG,
				Width:           cap.Width,
				Height:          cap.Height,
				OrigWidth:       cap.Width,
				OrigHeight:      cap.Height,
				CropWidth:       cap.Width,
				CropHeight:      cap.Height,
				ProtectedScreen: cap.Blank,
				ProtectedReason: vdisplayProtectedReason(cap.Blank),
				DisplayID:       opts.DisplayID,
				CaptureMethod:   fmt.Sprintf("vdisplay-imagereader-jpeg-passthrough-d%d", opts.DisplayID),
				ElapsedMs:       time.Since(start).Milliseconds(),
			}, nil
		}
		decoded, err := jpeg.Decode(bytes.NewReader(cap.JPEG))
		if err != nil {
			return nil, fmt.Errorf("decode virtual display jpeg: %w", err)
		}
		srcImg = decoded
		captureMethod = fmt.Sprintf("vdisplay-imagereader-jpeg-d%d", opts.DisplayID)
	}

	var boxes []imgutil.AnnotationBox
	var uiText string
	if opts.Annotate {
		// Set-of-Mark annotations work for any display; boxes and node ids come from
		// that display's own UI tree cache.
		if treeRes, err := b.UITreeForDisplay(cctx, opts.DisplayID, UITreeOptions{}); err == nil && treeRes != nil {
			uiText = treeRes.Text
			boxes = make([]imgutil.AnnotationBox, 0, len(treeRes.Nodes))
			for _, n := range treeRes.Nodes {
				boxes = append(boxes, imgutil.AnnotationBox{ID: n.ID, Bounds: n.Bounds})
			}
		}
	}

	if srcImg == nil {
		rawOut, rawErr := exec.CommandContext(cctx, "/system/bin/screencap").Output()
		if rawErr == nil && len(rawOut) > 16 {
			if rgba, err := imgutil.DecodeRawScreencap(rawOut); err == nil {
				srcImg = rgba
			}
		}
		if srcImg == nil {
			pngOut, pngErr := exec.CommandContext(cctx, "/system/bin/screencap", "-p").Output()
			if pngErr != nil {
				return nil, fmt.Errorf("screencap failed (raw=%v, png=%v)", rawErr, pngErr)
			}
			decoded, err := png.Decode(bytes.NewReader(pngOut))
			if err != nil {
				return nil, fmt.Errorf("decode screencap png: %w", err)
			}
			srcImg = decoded
			captureMethod = "screencap-png-fallback"
		}
	}

	// Protected-screen detection happens before overlays. For virtual displays the
	// helper already sampled the raw RGBA frame (32x32 grid) before JPEG compression;
	// main-display captures use the decoded raw frame.
	protected := imgutil.ProtectedScreenResult{}
	if vdCapture != nil {
		protected.Protected = vdCapture.Blank
		protected.NeedUserTakeover = vdCapture.Blank
		if vdCapture.Blank {
			protected.Reason = vdisplayProtectedReason(true)
		}
	} else {
		protected = imgutil.DetectProtectedScreenImage(srcImg)
	}

	proc, err := imgutil.ProcessImage(srcImg, imgutil.ProcessOptions{
		TargetWidth: opts.TargetWidth,
		Quality:     opts.Quality,
		Crop:        opts.Crop,
		Annotations: boxes,
		TapMarker:   opts.TapMarker,
	})
	if err != nil {
		return nil, err
	}

	if opts.DisplayID <= 0 {
		b.screenMu.Lock()
		b.cachedScreen.Width = proc.OrigWidth
		b.cachedScreen.Height = proc.OrigHeight
		b.screenMu.Unlock()
	}

	return &ScreenshotResult{
		JPEG:            proc.JPEG,
		Width:           proc.Width,
		Height:          proc.Height,
		OrigWidth:       proc.OrigWidth,
		OrigHeight:      proc.OrigHeight,
		CropX:           proc.CropX,
		CropY:           proc.CropY,
		CropWidth:       proc.CropWidth,
		CropHeight:      proc.CropHeight,
		AnnotatedCount:  proc.AnnotatedCount,
		TapMarked:       proc.TapMarked,
		ProtectedScreen: protected.Protected,
		ProtectedReason: protected.Reason,
		UITreeText:      uiText,
		DisplayID:       opts.DisplayID,
		CaptureMethod:   captureMethod,
		ElapsedMs:       time.Since(start).Milliseconds(),
	}, nil
}

func vdisplayProtectedReason(blank bool) string {
	if !blank {
		return ""
	}
	return "raw captured frame is entirely black (possible secure/FLAG_SECURE window); ask the user to take over"
}

var criticalSystemPackages = map[string]bool{
	"android":                 true,
	"com.android.systemui":    true,
	"com.android.phone":       true,
	"com.android.settings":    true,
	"com.miui.home":           true,
	"com.miui.securitycenter": true,
	"com.xiaomi.xmsf":         true,
	"com.android.launcher":    true,
	"com.android.launcher3":   true,
	"com.android.inputmethod": true,
}

func isCriticalSystemPackage(pkg string) bool {
	p := strings.ToLower(strings.TrimSpace(pkg))
	if criticalSystemPackages[p] {
		return true
	}
	return strings.HasPrefix(p, "com.android.providers.")
}

var stopPkgRe = regexp.MustCompile(`^[a-zA-Z0-9._]+$`)

// StopApp force-stops a non-critical Android package via ActivityManager binder.
func (b *ShellBackend) StopApp(ctx context.Context, pkg string) error {
	pkg = strings.TrimSpace(pkg)
	if !stopPkgRe.MatchString(pkg) {
		return fmt.Errorf("invalid package name %q", pkg)
	}
	if isCriticalSystemPackage(pkg) {
		return fmt.Errorf("refusing to force-stop critical system package %q", pkg)
	}
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()

	out, err := exec.CommandContext(cctx, "/system/bin/am", "force-stop", pkg).CombinedOutput()
	if err != nil {
		return fmt.Errorf("force-stop %s failed: %w (%s)", pkg, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ListApps queries installed packages via `cmd package list packages` with optional substring filtering.
func (b *ShellBackend) ListApps(ctx context.Context, query string, thirdPartyOnly bool, limit int) ([]string, error) {
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()

	if limit <= 0 {
		limit = 80
	} else if limit > 300 {
		limit = 300
	}
	args := []string{"package", "list", "packages"}
	if thirdPartyOnly {
		args = append(args, "-3")
	}
	out, err := exec.CommandContext(cctx, "/system/bin/cmd", args...).Output()
	if err != nil {
		return nil, fmt.Errorf("list packages failed: %w", err)
	}
	q := strings.ToLower(strings.TrimSpace(query))
	var pkgs []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "package:") {
			continue
		}
		pkg := strings.TrimSpace(strings.TrimPrefix(line, "package:"))
		if pkg == "" {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(pkg), q) {
			continue
		}
		pkgs = append(pkgs, pkg)
	}
	sort.Strings(pkgs)
	if len(pkgs) > limit {
		pkgs = pkgs[:limit]
	}
	return pkgs, nil
}

var (
	notifRecordRe = regexp.MustCompile(`NotificationRecord\([^:]+:\s+pkg=([^\s]+)\s+.*?id=([^\s]+)\s+tag=([^\s]+).*?flags=([^\s)]*)`)
	notifExtraRe  = regexp.MustCompile(`android\.(title|text|bigText|subText)=\S+\s+\((.*)\)\s*$`)
	otpRedactRe   = regexp.MustCompile(`(?i)((?:验证码|校验码|动态码|确认码|code|otp|pin|passcode)\D{0,10})(\d{4,8})\b`)
	cardRedactRe  = regexp.MustCompile(`\b\d{15,19}\b`)
)

// RedactSensitiveText masks common verification codes and 15-19 digit card/ID numbers.
func RedactSensitiveText(s string) string {
	s = otpRedactRe.ReplaceAllString(s, `${1}[REDACTED_OTP]`)
	s = cardRedactRe.ReplaceAllString(s, `[REDACTED_NUM]`)
	return s
}

func parseNotificationDump(raw string, limit int, includeOngoing bool, redact bool) []NotificationItem {
	if limit <= 0 {
		limit = 20
	} else if limit > 100 {
		limit = 100
	}

	var items []NotificationItem
	var cur *NotificationItem
	curSkip := false

	flush := func() {
		if cur == nil || curSkip {
			cur = nil
			curSkip = false
			return
		}
		if cur.Title == "" && cur.Text == "" {
			cur = nil
			curSkip = false
			return
		}
		if redact {
			cur.Title = RedactSensitiveText(cur.Title)
			cur.Text = RedactSensitiveText(cur.Text)
		}
		items = append(items, *cur)
		cur = nil
		curSkip = false
	}

	for _, line := range strings.Split(raw, "\n") {
		if m := notifRecordRe.FindStringSubmatch(line); len(m) == 5 {
			flush()
			if len(items) >= limit {
				break
			}
			flags := m[4]
			ongoing := strings.Contains(flags, "ONGOING_EVENT") || strings.Contains(flags, "NO_CLEAR")
			isSummary := strings.Contains(flags, "GROUP_SUMMARY")
			if isSummary || (!includeOngoing && ongoing) {
				curSkip = true
				continue
			}
			tag := m[3]
			if tag == "null" {
				tag = ""
			}
			cur = &NotificationItem{
				Package: m[1],
				ID:      m[2],
				Tag:     tag,
				Ongoing: ongoing,
			}
			continue
		}
		if cur == nil || curSkip {
			continue
		}
		if m := notifExtraRe.FindStringSubmatch(line); len(m) == 3 {
			key := m[1]
			val := collapseSpace(strings.TrimSpace(m[2]))
			if val == "" || val == "null" {
				continue
			}
			switch key {
			case "title":
				if cur.Title == "" {
					cur.Title = truncateRunes(val, 120)
				}
			case "bigText":
				cur.Text = truncateRunes(val, 240)
			case "text":
				if cur.Text == "" {
					cur.Text = truncateRunes(val, 240)
				}
			}
		}
	}
	flush()
	if len(items) > limit {
		items = items[:limit]
	}
	return items
}

// ListNotifications reads active notifications via NotificationManager dumpsys.
func (b *ShellBackend) ListNotifications(ctx context.Context, limit int, includeOngoing bool, redact bool) ([]NotificationItem, error) {
	cctx, cancel := b.withTimeout(ctx)
	defer cancel()

	out, err := exec.CommandContext(cctx, "/system/bin/dumpsys", "notification", "--noredact").Output()
	if err != nil {
		return nil, fmt.Errorf("dumpsys notification failed: %w", err)
	}
	return parseNotificationDump(string(out), limit, includeOngoing, redact), nil
}

// WaitFor polls the fast in-memory UI tree on device until a target text appears, disappears,
// foreground package matches, or UI content changes, eliminating repeated remote round trips.
// opts.DisplayID selects the target display (0 = main screen, >0 = virtual display).
func (b *ShellBackend) WaitFor(ctx context.Context, opts WaitOptions, isBlocked func() (bool, string)) (*WaitResult, error) {
	wantText := strings.ToLower(strings.TrimSpace(opts.Text))
	goneText := strings.ToLower(strings.TrimSpace(opts.GoneText))
	wantPkg := strings.ToLower(strings.TrimSpace(opts.Package))
	if wantText == "" && goneText == "" && wantPkg == "" && !opts.UIChanged {
		return nil, errors.New("at least one condition (text, gone_text, package, or ui_changed) is required")
	}

	timeoutMs := opts.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = 5000
	} else if timeoutMs > 15000 {
		timeoutMs = 15000
	}
	pollMs := opts.PollMs
	if pollMs <= 0 {
		pollMs = 180
	} else if pollMs < 100 {
		pollMs = 100
	}

	start := time.Now()
	deadline := start.Add(time.Duration(timeoutMs) * time.Millisecond)
	displayID := opts.DisplayID
	if displayID < 0 {
		displayID = 0
	}
	var baselineText string
	var lastTree *UITreeResult
	var lastPkg string
	polls := 0

	for {
		if isBlocked != nil {
			if blocked, reason := isBlocked(); blocked {
				return nil, errors.New(reason)
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		polls++
		pctx, pcancel := context.WithTimeout(ctx, 2*time.Second)
		tree, err := b.UITreeForDisplay(pctx, displayID, UITreeOptions{})
		pcancel()

		curText := ""
		curPkg := ""
		if err == nil && tree != nil {
			lastTree = tree
			curText = tree.Text
			curPkg = tree.Package
		}
		if curPkg == "" && wantPkg != "" {
			if fg, ferr := b.ForegroundAppOnDisplay(ctx, displayID); ferr == nil {
				curPkg = fg.Package
			}
		}
		lastPkg = curPkg

		if polls == 1 && opts.UIChanged {
			baselineText = curText
		}

		lowerText := strings.ToLower(curText)
		lowerPkg := strings.ToLower(curPkg)

		matched := true
		if wantText != "" && !strings.Contains(lowerText, wantText) {
			matched = false
		}
		if goneText != "" && (err != nil || strings.Contains(lowerText, goneText)) {
			matched = false
		}
		if wantPkg != "" && !strings.Contains(lowerPkg, wantPkg) {
			matched = false
		}
		if opts.UIChanged && (polls == 1 || curText == baselineText) {
			matched = false
		}

		if matched {
			return &WaitResult{
				Matched:   true,
				Reason:    "condition matched",
				ElapsedMs: time.Since(start).Milliseconds(),
				Polls:     polls,
				Package:   lastPkg,
				UITree:    lastTree,
			}, nil
		}

		if !time.Now().Before(deadline) {
			return &WaitResult{
				Matched:   false,
				Reason:    fmt.Sprintf("timed out after %dms", timeoutMs),
				ElapsedMs: time.Since(start).Milliseconds(),
				Polls:     polls,
				Package:   lastPkg,
				UITree:    lastTree,
			}, nil
		}

		waitDur := time.Duration(pollMs) * time.Millisecond
		if rem := time.Until(deadline); rem < waitDur {
			waitDur = rem
		}
		timer := time.NewTimer(waitDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}
