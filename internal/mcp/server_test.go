package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"android-agent/internal/backend"
	"android-agent/internal/cdp"
	"android-agent/internal/config"
	"android-agent/internal/guard"
	"android-agent/internal/imgutil"
)

type fakeBackend struct {
	mu               sync.Mutex
	lastTap          [2]int
	lastSwipe        [4]int
	lastText         string
	lastKey          string
	lastDeepLink     [2]string
	lastNotif        [3]string
	lastStoppedPkg   string
	lastLaunchedPkg  string
	lastDisplayID    int
	lastTouchMethod  string
	vdisp            backend.VirtualDisplayInfo
	doubleTaps       int
	clip             string
	shotOrigW        int
	shotOrigH        int
	microKernelStops int
	cachedNodes      map[int]backend.UINode
	rotation         int
	uiTreeDelay      time.Duration
	uiTreeCalls      int
	uiTreeErr        error
	uiTreeFunc       func(call int) (*backend.UITreeResult, error)
	afterTapTree     *backend.UITreeResult
	tapDelay         time.Duration
	customTree       *backend.UITreeResult
	blackShot        bool
}

func (f *fakeBackend) Name() string { return "fake-test-backend" }
func (f *fakeBackend) ScreenInfo(_ context.Context) (backend.ScreenInfo, error) {
	return backend.ScreenInfo{Width: 1080, Height: 2400, Density: 440}, nil
}
func (f *fakeBackend) Screenshot(_ context.Context, targetWidth, quality int) (*backend.ScreenshotResult, error) {
	f.mu.Lock()
	origW, origH := f.shotOrigW, f.shotOrigH
	black := f.blackShot
	f.mu.Unlock()
	if origW <= 0 || origH <= 0 {
		origW, origH = 1080, 2400
	}
	img := image.NewRGBA(image.Rect(0, 0, origW, origH))
	if !black {
		for y := 0; y < 100 && y < origH; y++ {
			for x := 0; x < 100 && x < origW; x++ {
				img.SetRGBA(x, y, color.RGBA{R: 20, G: 180, B: 90, A: 255})
			}
		}
	}
	c, err := imgutil.CompressImage(img, targetWidth, quality)
	if err != nil {
		return nil, err
	}
	protected := imgutil.DetectProtectedScreenImage(img)
	return &backend.ScreenshotResult{
		JPEG:            c.JPEG,
		Width:           c.Width,
		Height:          c.Height,
		OrigWidth:       c.OrigWidth,
		OrigHeight:      c.OrigHeight,
		CaptureMethod:   "fake",
		ElapsedMs:       5,
		ProtectedScreen: protected.Protected,
	}, nil
}
func (f *fakeBackend) DeviceState(_ context.Context) backend.DeviceState {
	f.mu.Lock()
	rotation := f.rotation
	f.mu.Unlock()
	orientation := "portrait"
	if rotation == 1 || rotation == 3 {
		orientation = "landscape"
	}
	return backend.DeviceState{
		BatteryPercent: 85,
		BatteryStatus:  "Discharging",
		BatteryTempC:   32.5,
		ScreenOn:       true,
		Rotation:       rotation,
		Orientation:    orientation,
		WifiUp:         true,
	}
}
func (f *fakeBackend) ScreenshotWithOptions(_ context.Context, opts backend.ScreenshotOptions) (*backend.ScreenshotResult, error) {
	f.mu.Lock()
	origW, origH := f.shotOrigW, f.shotOrigH
	vd := f.vdisp
	black := f.blackShot
	f.mu.Unlock()
	if opts.DisplayID > 0 && vd.Active && vd.DisplayID == opts.DisplayID {
		origW, origH = vd.Width, vd.Height
	}
	if origW <= 0 || origH <= 0 {
		origW, origH = 1080, 2400
	}
	img := image.NewRGBA(image.Rect(0, 0, origW, origH))
	if !black {
		for y := 0; y < 100 && y < origH; y++ {
			for x := 0; x < 100 && x < origW; x++ {
				img.SetRGBA(x, y, color.RGBA{R: 20, G: 180, B: 90, A: 255})
			}
		}
	}
	var boxes []imgutil.AnnotationBox
	uiText := ""
	if opts.Annotate {
		boxes = []imgutil.AnnotationBox{{ID: 1, Bounds: [4]int{100, 200, 300, 280}}}
		uiText = "[1] Button: 确认"
	}
	p, err := imgutil.ProcessImage(img, imgutil.ProcessOptions{
		TargetWidth: opts.TargetWidth,
		Quality:     opts.Quality,
		Crop:        opts.Crop,
		Annotations: boxes,
		TapMarker:   opts.TapMarker,
	})
	if err != nil {
		return nil, err
	}
	protected := imgutil.DetectProtectedScreenImage(img)
	return &backend.ScreenshotResult{
		JPEG:            p.JPEG,
		Width:           p.Width,
		Height:          p.Height,
		OrigWidth:       p.OrigWidth,
		OrigHeight:      p.OrigHeight,
		CropX:           p.CropX,
		CropY:           p.CropY,
		CropWidth:       p.CropWidth,
		CropHeight:      p.CropHeight,
		AnnotatedCount:  p.AnnotatedCount,
		TapMarked:       p.TapMarked,
		UITreeText:      uiText,
		DisplayID:       opts.DisplayID,
		CaptureMethod:   "fake",
		ElapsedMs:       5,
		ProtectedScreen: protected.Protected,
	}, nil
}
func (f *fakeBackend) CreateVirtualDisplay(_ context.Context, w, h, dpi int) (backend.VirtualDisplayInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.vdisp = backend.VirtualDisplayInfo{Active: true, DisplayID: 5, Width: w, Height: h, DPI: dpi}
	return f.vdisp, nil
}
func (f *fakeBackend) DestroyVirtualDisplay(_ context.Context) error {
	f.mu.Lock()
	f.vdisp = backend.VirtualDisplayInfo{}
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) VirtualDisplayStatus() backend.VirtualDisplayInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.vdisp
}
func (f *fakeBackend) TapOnDisplay(_ context.Context, displayID, x, y int) error {
	f.mu.Lock()
	delay := f.tapDelay
	f.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	f.mu.Lock()
	f.lastDisplayID = displayID
	f.lastTap = [2]int{x, y}
	if f.afterTapTree != nil {
		f.customTree = f.afterTapTree
	}
	if displayID > 0 {
		f.lastTouchMethod = "vdisplay-helper"
	}
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) DoubleTapOnDisplay(_ context.Context, displayID, x, y int) error {
	f.mu.Lock()
	f.lastDisplayID = displayID
	f.lastTap = [2]int{x, y}
	f.doubleTaps++
	if displayID > 0 {
		f.lastTouchMethod = "vdisplay-helper"
	}
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) LongPressOnDisplay(_ context.Context, displayID, x, y, _ int) error {
	f.mu.Lock()
	f.lastDisplayID = displayID
	f.lastTap = [2]int{x, y}
	if displayID > 0 {
		f.lastTouchMethod = "vdisplay-helper"
	}
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) SwipeOnDisplay(_ context.Context, displayID, x1, y1, x2, y2, _ int) error {
	f.mu.Lock()
	f.lastDisplayID = displayID
	f.lastSwipe = [4]int{x1, y1, x2, y2}
	if displayID > 0 {
		f.lastTouchMethod = "vdisplay-helper"
	}
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) KeyEventOnDisplay(_ context.Context, displayID int, kc string) error {
	f.mu.Lock()
	f.lastDisplayID = displayID
	f.lastKey = kc
	if displayID > 0 {
		f.lastTouchMethod = "vdisplay-helper"
	}
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) InputTextOnDisplay(_ context.Context, displayID int, text, _ string, _ bool) (string, error) {
	f.mu.Lock()
	f.lastDisplayID = displayID
	f.lastText = text
	f.mu.Unlock()
	return "clipboard-paste", nil
}
func (f *fakeBackend) ForegroundAppOnDisplay(_ context.Context, displayID int) (backend.ForegroundInfo, error) {
	if displayID > 0 {
		return backend.ForegroundInfo{Package: "com.android.settings", Activity: ".Settings"}, nil
	}
	return backend.ForegroundInfo{Package: "com.microsoft.emmx", Activity: ".Main"}, nil
}
func (f *fakeBackend) LaunchAppOnDisplay(_ context.Context, pkg string, displayID int) error {
	f.mu.Lock()
	f.lastDisplayID = displayID
	f.lastLaunchedPkg = pkg
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) OpenDeepLinkOnDisplay(_ context.Context, uri, pkg string, displayID int) error {
	f.mu.Lock()
	f.lastDisplayID = displayID
	f.lastDeepLink = [2]string{uri, pkg}
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) DoubleTap(_ context.Context, x, y int) error {
	f.mu.Lock()
	f.lastTap = [2]int{x, y}
	f.doubleTaps++
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) StopApp(_ context.Context, pkg string) error {
	f.mu.Lock()
	f.lastStoppedPkg = pkg
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) ListApps(_ context.Context, query string, _ bool, _ int) ([]string, error) {
	all := []string{"com.microsoft.emmx", "com.microsoft.bing", "com.jingdong.app.mall"}
	var out []string
	for _, p := range all {
		if query == "" || strings.Contains(p, query) {
			out = append(out, p)
		}
	}
	return out, nil
}
func (f *fakeBackend) ListNotifications(_ context.Context, _ int, _ bool, redact bool) ([]backend.NotificationItem, error) {
	txt := "验证码 123456"
	if redact {
		txt = backend.RedactSensitiveText(txt)
	}
	return []backend.NotificationItem{{Package: "com.demo.sms", Title: "SMS", Text: txt}}, nil
}
func (f *fakeBackend) WaitFor(_ context.Context, opts backend.WaitOptions, _ func() (bool, string)) (*backend.WaitResult, error) {
	return &backend.WaitResult{
		Matched:   true,
		Reason:    "condition matched",
		ElapsedMs: 120,
		Polls:     2,
		Package:   "com.microsoft.emmx",
		UITree:    &backend.UITreeResult{Text: "[1] Button: " + opts.Text},
	}, nil
}
func (f *fakeBackend) NetCapture(_ context.Context, opts backend.NetCaptureOptions, _ func() (bool, string)) (*backend.NetCaptureResult, error) {
	return &backend.NetCaptureResult{
		Package:    opts.Package,
		UID:        10312,
		LibSSL:     "/apex/com.android.conscrypt/lib64/libssl.so",
		DurationMs: 1200,
		Redacted:   opts.Redact,
		EventCount: 1,
		Events: []backend.CapturedHTTPEvent{
			{Direction: "REQ", Method: "GET", Host: "api.example.com", Path: "/v1/items"},
		},
	}, nil
}
func (f *fakeBackend) Tap(_ context.Context, x, y int) error {
	f.mu.Lock()
	f.lastTap = [2]int{x, y}
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) LongPress(_ context.Context, x, y, _ int) error {
	f.mu.Lock()
	f.lastTap = [2]int{x, y}
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) Swipe(_ context.Context, x1, y1, x2, y2, _ int) error {
	f.mu.Lock()
	f.lastSwipe = [4]int{x1, y1, x2, y2}
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) KeyEvent(_ context.Context, kc string) error {
	f.mu.Lock()
	f.lastKey = kc
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) InputText(_ context.Context, text, _ string, _ bool) (string, error) {
	f.mu.Lock()
	f.lastText = text
	f.clip = text
	f.mu.Unlock()
	return "clipboard-paste", nil
}
func (f *fakeBackend) SetClipboard(_ context.Context, text string) error {
	f.mu.Lock()
	f.clip = text
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) GetClipboard(_ context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clip, nil
}
func (f *fakeBackend) ForegroundApp(_ context.Context) (backend.ForegroundInfo, error) {
	return backend.ForegroundInfo{Package: "com.microsoft.emmx", Activity: ".Main"}, nil
}
func (f *fakeBackend) LaunchApp(_ context.Context, _ string) error { return nil }
func (f *fakeBackend) OpenDeepLink(_ context.Context, uri, pkg string) error {
	f.mu.Lock()
	f.lastDeepLink = [2]string{uri, pkg}
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) PostNotification(_ context.Context, tag, title, text string) error {
	f.mu.Lock()
	f.lastNotif = [3]string{tag, title, text}
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) UITree(_ context.Context, _ backend.UITreeOptions) (*backend.UITreeResult, error) {
	f.mu.Lock()
	delay := f.uiTreeDelay
	custom := f.customTree
	uiErr := f.uiTreeErr
	hook := f.uiTreeFunc
	f.uiTreeCalls++
	callNum := f.uiTreeCalls
	f.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	if hook != nil {
		return hook(callNum)
	}
	if uiErr != nil {
		return nil, uiErr
	}
	if custom != nil {
		copyRes := *custom
		return &copyRes, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cachedNodes = map[int]backend.UINode{
		1: {ID: 1, Type: "Button", Label: "确认", Bounds: [4]int{100, 200, 300, 280}},
		2: {ID: 2, Type: "EditText", Label: "搜索", Bounds: [4]int{50, 100, 950, 180}},
	}
	nodes := []backend.UINode{f.cachedNodes[1], f.cachedNodes[2]}
	return &backend.UITreeResult{
		Package:      "com.microsoft.emmx",
		Activity:     ".Main",
		Text:         "[1] Button: 确认\n[2] EditText: 搜索",
		Nodes:        nodes,
		NodeCount:    len(nodes),
		RawCount:     12,
		ElapsedMs:    18,
		ScreenWidth:  1080,
		ScreenHeight: 2400,
	}, nil
}

func (f *fakeBackend) UITreeForDisplay(ctx context.Context, displayID int, opts backend.UITreeOptions) (*backend.UITreeResult, error) {
	res, err := f.UITree(ctx, opts)
	if err == nil && res != nil {
		res.DisplayID = displayID
	}
	return res, err
}

func (f *fakeBackend) TapNodeForDisplay(ctx context.Context, displayID, id int) (*backend.UINode, int, int, error) {
	n, x, y, err := f.TapNode(ctx, id)
	if err == nil {
		f.mu.Lock()
		f.lastDisplayID = displayID
		f.mu.Unlock()
	}
	return n, x, y, err
}

func (f *fakeBackend) ScrollNodeForDisplay(ctx context.Context, displayID, id int, direction string, distance float64, durationMs int) ([4]int, [4]int, error) {
	b, s, err := f.ScrollNode(ctx, id, direction, distance, durationMs)
	if err == nil {
		f.mu.Lock()
		f.lastDisplayID = displayID
		f.mu.Unlock()
	}
	return b, s, err
}

func (f *fakeBackend) VerifyInputTextOnDisplay(_ context.Context, _, _ int, expected string) (bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastText == expected, f.lastText
}
func (f *fakeBackend) TapNode(_ context.Context, id int) (*backend.UINode, int, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.cachedNodes[id]
	if !ok {
		return nil, 0, 0, fmt.Errorf("node %d not found", id)
	}
	x := (n.Bounds[0] + n.Bounds[2]) / 2
	y := (n.Bounds[1] + n.Bounds[3]) / 2
	f.lastTap = [2]int{x, y}
	return &n, x, y, nil
}
func (f *fakeBackend) ScrollNode(_ context.Context, _ int, _ string, _ float64, _ int) ([4]int, [4]int, error) {
	return [4]int{0, 200, 1080, 2200}, [4]int{540, 1800, 540, 600}, nil
}
func (f *fakeBackend) StopMicroKernel(_ string) {
	f.mu.Lock()
	f.microKernelStops++
	f.mu.Unlock()
}
func (f *fakeBackend) MicroKernelRunning() bool { return false }
func (f *fakeBackend) TouchStatus() backend.TouchStatusInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return backend.TouchStatusInfo{LastMethod: f.lastTouchMethod}
}

type fakeDetector struct {
	mu  sync.Mutex
	pkg string
}

func (d *fakeDetector) DetectGuardedForeground(_ context.Context, _ []string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.pkg, nil
}

func newTestServer(t *testing.T) (*Server, *fakeBackend, *fakeDetector, *httptest.Server) {
	return newTestServerWithProfile(t, "")
}

func newTestServerWithProfile(t *testing.T, profile string) (*Server, *fakeBackend, *fakeDetector, *httptest.Server) {
	t.Helper()
	cfg := config.Default()
	cfg.ListenAddr = "127.0.0.1:0"
	cfg.BearerToken = "test-secret-token-123456"
	cfg.GuardPackages = []string{"com.tencent.tmgp.sgame", "com.android.bankabc"}
	cfg.PauseFlagPath = filepath.Join(t.TempDir(), "paused")

	be := &fakeBackend{}
	det := &fakeDetector{}
	g := guard.New(guard.Options{
		Packages:      cfg.GuardPackages,
		PollInterval:  50 * time.Millisecond,
		ResumeGrace:   0,
		PauseFlagPath: cfg.PauseFlagPath,
		Detector:      det,
	})
	cdpCli := cdp.NewClient("nonexistent_test_cdp_socket_xyz")
	srv := NewServer(cfg, be, g, cdpCli, nil, profile)
	ts := httptest.NewServer(srv.handler)
	t.Cleanup(func() {
		ts.Close()
		srv.Close()
	})
	return srv, be, det, ts
}

func postMCP(t *testing.T, ts *httptest.Server, token, sessionID string, payload any) (*http.Response, []byte) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/mcp", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, body
}

func TestHeadlessNoWebUIAndAuthRequired(t *testing.T) {
	_, _, _, ts := newTestServer(t)

	// Unauthenticated requests must be rejected everywhere (no public /ui or /)
	for _, path := range []string{"/", "/ui", "/health", "/api/v1/status", "/mcp"} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 for unauthenticated GET %s, got %d", path, resp.StatusCode)
		}
	}

	// Authenticated requests to removed agent/UI endpoints must return 404
	removed := []string{"/", "/ui", "/api/v1/chat", "/api/v1/llm/config", "/api/v1/memory", "/api/v1/schedule", "/api/v1/jobs/current", "/api/v1/profiles", "/api/v1/island/test"}
	for _, path := range removed {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.Header.Set("Authorization", "Bearer test-secret-token-123456")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404 for removed path %s, got %d", path, resp.StatusCode)
		}
	}
}

func TestMCPScaffoldLifecycleAndPureTools(t *testing.T) {
	_, be, _, ts := newTestServer(t)
	tok := "test-secret-token-123456"

	// 1. Initialize
	resp, body := postMCP(t, ts, tok, "", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": "2025-03-26"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initialize failed: %d %s", resp.StatusCode, string(body))
	}
	sid := resp.Header.Get("Mcp-Session-Id")
	if sid == "" {
		t.Fatal("expected Mcp-Session-Id header")
	}
	if !strings.Contains(string(body), `"instructions":`) || !strings.Contains(string(body), "phone_wait_for") {
		t.Fatalf("expected MCP initialize instructions in response: %s", string(body))
	}

	// 2. tools/list must contain ONLY pure scaffold primitives (zero on-device agent/workflow/memory/discover tools)
	resp, body = postMCP(t, ts, tok, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/list",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tools/list failed: %d %s", resp.StatusCode, string(body))
	}
	var listResp struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &listResp); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	toolSet := make(map[string]bool)
	for _, td := range listResp.Result.Tools {
		toolSet[td.Name] = true
	}
	for _, mustHave := range []string{
		"phone_status", "phone_ui_tree", "phone_tap_node", "phone_scroll_node",
		"phone_vdisplay_create", "phone_vdisplay_destroy",
		"phone_screenshot", "phone_double_tap", "phone_wait_for", "phone_tap", "phone_long_press", "phone_swipe",
		"phone_keyevent", "phone_input_text", "phone_clipboard_set", "phone_clipboard_get",
		"phone_foreground_app", "phone_launch_app", "phone_stop_app", "phone_list_apps", "phone_open_deeplink", "phone_tap_and_type",
		"post_notification", "phone_notifications_list", "phone_net_capture", "agent_pause", "agent_resume",
		"cdp_list_sockets", "cdp_status", "cdp_list_targets", "cdp_command",
	} {
		if !toolSet[mustHave] {
			t.Fatalf("missing expected scaffold tool %q", mustHave)
		}
	}
	for _, mustNotHave := range []string{
		"run_daily_all", "run_ms_rewards", "run_jd_daily",
		"read_memory", "append_memory",
		"app_discover_entries", "cdp_observe_network", "cdp_fast_read",
		"api_discover_web", "app_profile_get", "app_profile_record_fallback",
	} {
		if toolSet[mustNotHave] {
			t.Fatalf("removed agent tool %q must not be exposed", mustNotHave)
		}
	}

	// 3. Screenshot + image-coordinate scaling tap
	_, body = postMCP(t, ts, tok, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params":  map[string]any{"name": "phone_screenshot", "arguments": map[string]any{"width": 540, "quality": 70}},
	})
	var shotResp struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type     string `json:"type"`
				Data     string `json:"data"`
				MimeType string `json:"mimeType"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &shotResp); err != nil || shotResp.Result.IsError {
		t.Fatalf("phone_screenshot failed: %v %s", err, string(body))
	}
	imgBytes, err := base64.StdEncoding.DecodeString(shotResp.Result.Content[0].Data)
	if err != nil {
		t.Fatalf("decode jpeg base64: %v", err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(imgBytes)); err != nil {
		t.Fatalf("invalid jpeg bytes: %v", err)
	}

	// Tap in image coords (270, 600) on 540x1200 image -> physical (540, 1200)
	_, body = postMCP(t, ts, tok, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "phone_tap",
			"arguments": map[string]any{"x": 270, "y": 600, "coord_space": "image"},
		},
	})
	if strings.Contains(string(body), `"isError":true`) {
		t.Fatalf("phone_tap failed: %s", string(body))
	}
	be.mu.Lock()
	gotTap := be.lastTap
	be.mu.Unlock()
	if gotTap != [2]int{540, 1200} {
		t.Fatalf("expected scaled tap (540,1200), got %v", gotTap)
	}

	// 4. UI tree + tap_and_type by node_id
	_, body = postMCP(t, ts, tok, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      5,
		"method":  "tools/call",
		"params":  map[string]any{"name": "phone_ui_tree", "arguments": map[string]any{"full": true}},
	})
	if !strings.Contains(string(body), "[2] EditText: 搜索") {
		t.Fatalf("unexpected ui_tree response: %s", string(body))
	}
	_, body = postMCP(t, ts, tok, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      6,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "phone_tap_and_type",
			"arguments": map[string]any{"node_id": 2, "text": "你好世界", "wait_ms": 0},
		},
	})
	if strings.Contains(string(body), `"isError":true`) {
		t.Fatalf("phone_tap_and_type failed: %s", string(body))
	}
	be.mu.Lock()
	gotText := be.lastText
	be.mu.Unlock()
	if gotText != "你好世界" {
		t.Fatalf("expected text 你好世界, got %q", gotText)
	}

	// 5. Annotated + cropped screenshot + cropped image-coordinate tap offset
	_, body = postMCP(t, ts, tok, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      7,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "phone_screenshot",
			"arguments": map[string]any{"annotate": true, "crop": []int{100, 200, 640, 800}, "width": 270},
		},
	})
	if strings.Contains(string(body), `"isError":true`) || !strings.Contains(string(body), `\"annotated_count\":1`) || !strings.Contains(string(body), "[1] Button: 确认") {
		t.Fatalf("annotated/cropped screenshot failed: %s", string(body))
	}
	// Tap (135, 150) on 270x300 cropped image (scale 2x, offset 100,200) -> physical (370, 500)
	_, body = postMCP(t, ts, tok, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      8,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "phone_double_tap",
			"arguments": map[string]any{"x": 135, "y": 150, "coord_space": "image"},
		},
	})
	if strings.Contains(string(body), `"isError":true`) {
		t.Fatalf("phone_double_tap failed: %s", string(body))
	}
	be.mu.Lock()
	gotTap, dtCount := be.lastTap, be.doubleTaps
	be.mu.Unlock()
	if gotTap != [2]int{370, 500} || dtCount != 1 {
		t.Fatalf("expected cropped double-tap at (370,500) count=1, got %v count=%d", gotTap, dtCount)
	}

	// 6. WaitFor, ListApps, Notifications (default redaction), StopApp (blocks guarded)
	_, body = postMCP(t, ts, tok, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      9,
		"method":  "tools/call",
		"params":  map[string]any{"name": "phone_wait_for", "arguments": map[string]any{"text": "Claim"}},
	})
	if !strings.Contains(string(body), `\"matched\":true`) {
		t.Fatalf("phone_wait_for failed: %s", string(body))
	}
	_, body = postMCP(t, ts, tok, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      10,
		"method":  "tools/call",
		"params":  map[string]any{"name": "phone_list_apps", "arguments": map[string]any{"query": "microsoft"}},
	})
	if !strings.Contains(string(body), `\"count\":2`) {
		t.Fatalf("phone_list_apps failed: %s", string(body))
	}
	_, body = postMCP(t, ts, tok, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      11,
		"method":  "tools/call",
		"params":  map[string]any{"name": "phone_notifications_list"},
	})
	if strings.Contains(string(body), "123456") || !strings.Contains(string(body), "[REDACTED_OTP]") {
		t.Fatalf("phone_notifications_list default redaction failed: %s", string(body))
	}
	_, body = postMCP(t, ts, tok, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      12,
		"method":  "tools/call",
		"params":  map[string]any{"name": "phone_stop_app", "arguments": map[string]any{"package": "com.android.bankabc"}},
	})
	if !strings.Contains(string(body), `"isError":true`) {
		t.Fatalf("expected guarded stop_app to fail: %s", string(body))
	}

	// 7. Offscreen VirtualDisplay lifecycle + independent display_id coordinate scaling
	_, body = postMCP(t, ts, tok, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      13,
		"method":  "tools/call",
		"params":  map[string]any{"name": "phone_vdisplay_create", "arguments": map[string]any{"width": 720, "height": 1600, "dpi": 320}},
	})
	if !strings.Contains(string(body), `\"display_id\":5`) {
		t.Fatalf("phone_vdisplay_create failed: %s", string(body))
	}
	_, body = postMCP(t, ts, tok, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      14,
		"method":  "tools/call",
		"params":  map[string]any{"name": "phone_screenshot", "arguments": map[string]any{"display_id": 5, "width": 360}},
	})
	if strings.Contains(string(body), `"isError":true`) || !strings.Contains(string(body), `\"display_id\":5`) {
		t.Fatalf("offscreen screenshot failed: %s", string(body))
	}
	// Tap (180, 400) on 360x800 image of display 5 (720x1600) -> physical (360, 800) on display 5
	_, body = postMCP(t, ts, tok, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      15,
		"method":  "tools/call",
		"params":  map[string]any{"name": "phone_tap", "arguments": map[string]any{"display_id": 5, "x": 180, "y": 400, "coord_space": "image"}},
	})
	if strings.Contains(string(body), `"isError":true`) {
		t.Fatalf("offscreen tap failed: %s", string(body))
	}
	be.mu.Lock()
	vdID, vdTap := be.lastDisplayID, be.lastTap
	be.mu.Unlock()
	if vdID != 5 || vdTap != [2]int{360, 800} {
		t.Fatalf("expected display=5 tap (360,800), got display=%d tap=%v", vdID, vdTap)
	}
	_, body = postMCP(t, ts, tok, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      16,
		"method":  "tools/call",
		"params":  map[string]any{"name": "phone_vdisplay_destroy"},
	})
	if strings.Contains(string(body), `"isError":true`) || !strings.Contains(string(body), `\"active\":false`) {
		t.Fatalf("phone_vdisplay_destroy failed: %s", string(body))
	}

	// 8. phone_net_capture (works for normal app, blocks guarded banking app)
	_, body = postMCP(t, ts, tok, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      17,
		"method":  "tools/call",
		"params":  map[string]any{"name": "phone_net_capture", "arguments": map[string]any{"package": "com.microsoft.emmx", "duration_sec": 3}},
	})
	if strings.Contains(string(body), `"isError":true`) || !strings.Contains(string(body), `api.example.com`) {
		t.Fatalf("phone_net_capture failed: %s", string(body))
	}
	_, body = postMCP(t, ts, tok, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      18,
		"method":  "tools/call",
		"params":  map[string]any{"name": "phone_net_capture", "arguments": map[string]any{"package": "com.android.bankabc"}},
	})
	if !strings.Contains(string(body), `"isError":true`) {
		t.Fatalf("expected guarded phone_net_capture to fail: %s", string(body))
	}
}

func TestGuardBlocksActionsAndProtectedPackages(t *testing.T) {
	_, _, _, ts := newTestServer(t)
	tok := "test-secret-token-123456"

	// Guarded package cannot be launched even when active
	_, body := postMCP(t, ts, tok, "", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": "phone_launch_app", "arguments": map[string]any{"package": "com.android.bankabc"}},
	})
	if !strings.Contains(string(body), `"isError":true`) {
		t.Fatalf("expected error launching guarded package, got %s", string(body))
	}

	// Manual pause blocks actions, resume unblocks
	_, body = postMCP(t, ts, tok, "", map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params":  map[string]any{"name": "agent_pause", "arguments": map[string]any{"reason": "test"}},
	})
	if strings.Contains(string(body), `"isError":true`) {
		t.Fatalf("agent_pause failed: %s", string(body))
	}
	_, body = postMCP(t, ts, tok, "", map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params":  map[string]any{"name": "phone_tap", "arguments": map[string]any{"x": 100, "y": 100}},
	})
	if !strings.Contains(string(body), `"isError":true`) {
		t.Fatalf("expected phone_tap blocked while paused, got %s", string(body))
	}
	_, body = postMCP(t, ts, tok, "", map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "tools/call",
		"params":  map[string]any{"name": "agent_resume"},
	})
	if strings.Contains(string(body), `"isError":true`) {
		t.Fatalf("agent_resume failed: %s", string(body))
	}
}

func TestHostAndOriginProtection(t *testing.T) {
	_, _, _, ts := newTestServer(t)

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/health", nil)
	req.Host = "evil.example.com"
	req.Header.Set("Authorization", "Bearer test-secret-token-123456")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for evil Host header, got %d", resp.StatusCode)
	}

	req2, _ := http.NewRequest(http.MethodGet, ts.URL+"/health", nil)
	req2.Header.Set("Origin", "http://evil.example.com")
	req2.Header.Set("Authorization", "Bearer test-secret-token-123456")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin header, got %d", resp2.StatusCode)
	}
}

func TestVirtualDisplayCDPAutoThaw(t *testing.T) {
	srv, be, _, _ := newTestServer(t)
	frozenErr := fmt.Errorf("%w: @webview_devtools_remote_999999 (pid=999999)", cdp.ErrTargetFrozen)

	// 1. No active VirtualDisplay -> must NOT call LaunchAppOnDisplay
	if srv.tryThawCDPOnVirtualDisplay(context.Background(), "com.microsoft.bing", frozenErr) {
		t.Fatalf("expected no thaw when virtual display is inactive")
	}
	if be.lastLaunchedPkg != "" {
		t.Fatalf("expected no launch when virtual display is inactive, got %q", be.lastLaunchedPkg)
	}

	// 2. Active VirtualDisplay + guarded package -> must NOT thaw
	if _, err := be.CreateVirtualDisplay(context.Background(), 720, 1600, 300); err != nil {
		t.Fatalf("CreateVirtualDisplay failed: %v", err)
	}
	if srv.tryThawCDPOnVirtualDisplay(context.Background(), "com.android.bankabc", frozenErr) {
		t.Fatalf("expected guarded package not to be auto-thawed")
	}

	// 3. Active VirtualDisplay + normal package -> thaws strictly via LaunchAppOnDisplay(pkg, vd.DisplayID)
	if !srv.tryThawCDPOnVirtualDisplay(context.Background(), "com.microsoft.bing", frozenErr) {
		t.Fatalf("expected virtual display auto-thaw to succeed for com.microsoft.bing")
	}
	if be.lastLaunchedPkg != "com.microsoft.bing" || be.lastDisplayID != 5 {
		t.Fatalf("expected LaunchAppOnDisplay(com.microsoft.bing, 5), got (%q, %d)", be.lastLaunchedPkg, be.lastDisplayID)
	}

	// 4. Non-frozen error -> must NOT thaw
	be.lastLaunchedPkg = ""
	if srv.tryThawCDPOnVirtualDisplay(context.Background(), "com.microsoft.bing", cdp.ErrUnavailable) {
		t.Fatalf("expected non-frozen error not to trigger thaw")
	}
	if pid := cdp.ExtractFrozenPID(frozenErr); pid != 999999 {
		t.Fatalf("expected ExtractFrozenPID=999999, got %d", pid)
	}
}

type toolEnvelope struct {
	Result struct {
		Content []map[string]any `json:"content"`
		IsError bool             `json:"isError"`
	} `json:"result"`
}

func decodeToolEnvelope(t *testing.T, body []byte) toolEnvelope {
	t.Helper()
	var env toolEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode tool envelope: %v (%s)", err, string(body))
	}
	return env
}

func textMeta(t *testing.T, env toolEnvelope) map[string]any {
	t.Helper()
	for _, block := range env.Result.Content {
		if block["type"] != "text" {
			continue
		}
		text, _ := block["text"].(string)
		var meta map[string]any
		if json.Unmarshal([]byte(text), &meta) == nil {
			return meta
		}
	}
	t.Fatalf("no JSON text metadata block found in %+v", env.Result.Content)
	return nil
}

func callToolInTest(t *testing.T, ts *httptest.Server, tok string, id int, name string, args map[string]any) (toolEnvelope, []byte) {
	t.Helper()
	_, body := postMCP(t, ts, tok, "", map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "tools/call",
		"params":  map[string]any{"name": name, "arguments": args},
	})
	return decodeToolEnvelope(t, body), body
}

func TestNorm1000CoordinatesAllDisplaysAndTapMarker(t *testing.T) {
	_, be, _, ts := newTestServer(t)
	tok := "test-secret-token-123456"

	// Default coord_space is norm1000: 500,500 on 1080x2400 => 540,1200.
	env, body := callToolInTest(t, ts, tok, 1, "phone_tap", map[string]any{"x": 500, "y": 500, "return_state": "none"})
	if env.Result.IsError {
		t.Fatalf("norm1000 tap failed: %s", body)
	}
	be.mu.Lock()
	got := be.lastTap
	be.mu.Unlock()
	if got != [2]int{540, 1200} {
		t.Fatalf("portrait norm1000 tap = %v, want [540 1200]", got)
	}

	// phone_screenshot marks the latest tap by default and reports it.
	env, body = callToolInTest(t, ts, tok, 2, "phone_screenshot", map[string]any{"width": 360})
	if env.Result.IsError {
		t.Fatalf("screenshot with marker failed: %s", body)
	}
	meta := textMeta(t, env)
	if marked, _ := meta["tap_marked"].(bool); !marked {
		t.Fatalf("expected tap_marked=true in screenshot metadata: %+v", meta)
	}
	if lastTap, ok := meta["last_tap"].(map[string]any); !ok || lastTap["x"].(float64) != 540 || lastTap["y"].(float64) != 1200 {
		t.Fatalf("expected last_tap 540,1200 in metadata, got %+v", meta["last_tap"])
	}
	env, body = callToolInTest(t, ts, tok, 3, "phone_screenshot", map[string]any{"width": 360, "mark_last_tap": false})
	if env.Result.IsError {
		t.Fatalf("screenshot without marker failed: %s", body)
	}
	if meta := textMeta(t, env); meta["tap_marked"] == true {
		t.Fatalf("expected tap_marked=false when mark_last_tap=false: %+v", meta)
	}

	// Landscape rotation swaps the logical target dims: 500,500 => 1200,540.
	be.mu.Lock()
	be.rotation = 1
	be.mu.Unlock()
	env, body = callToolInTest(t, ts, tok, 4, "phone_tap", map[string]any{"x": 500, "y": 500, "return_state": "none"})
	if env.Result.IsError {
		t.Fatalf("landscape tap failed: %s", body)
	}
	be.mu.Lock()
	got = be.lastTap
	be.rotation = 0
	be.mu.Unlock()
	if got != [2]int{1200, 540} {
		t.Fatalf("landscape norm1000 tap = %v, want [1200 540]", got)
	}

	// Virtual display: 500,500 on 720x1600 => 360,800; 1000,1000 clamps to last pixel.
	env, body = callToolInTest(t, ts, tok, 5, "phone_vdisplay_create", map[string]any{"width": 720, "height": 1600, "dpi": 300})
	if env.Result.IsError {
		t.Fatalf("vdisplay create failed: %s", body)
	}
	env, body = callToolInTest(t, ts, tok, 6, "phone_tap", map[string]any{"display_id": 5, "x": 500, "y": 500, "return_state": "none"})
	if env.Result.IsError {
		t.Fatalf("vdisplay norm1000 tap failed: %s", body)
	}
	be.mu.Lock()
	gotDisplay, gotTap := be.lastDisplayID, be.lastTap
	be.mu.Unlock()
	if gotDisplay != 5 || gotTap != [2]int{360, 800} {
		t.Fatalf("vdisplay norm1000 tap = display %d tap %v, want 5 [360 800]", gotDisplay, gotTap)
	}
	vdMeta := textMeta(t, env)
	if vdMeta["injected"] != true || vdMeta["input_method"] != "vdisplay-helper" {
		t.Fatalf("expected injected:true input_method:vdisplay-helper for vdisplay tap, got %+v", vdMeta)
	}
	env, body = callToolInTest(t, ts, tok, 7, "phone_tap", map[string]any{"display_id": 5, "x": 1000, "y": 1000, "coord_space": "norm1000", "return_state": "none"})
	if env.Result.IsError {
		t.Fatalf("vdisplay max norm1000 tap failed: %s", body)
	}
	be.mu.Lock()
	gotTap = be.lastTap
	be.mu.Unlock()
	if gotTap != [2]int{719, 1599} {
		t.Fatalf("vdisplay max norm1000 tap = %v, want [719 1599]", gotTap)
	}

	env, body = callToolInTest(t, ts, tok, 8, "phone_tap", map[string]any{"x": 1001, "y": 500, "return_state": "none"})
	if !env.Result.IsError || !strings.Contains(string(body), "0..1000") {
		t.Fatalf("expected norm1000 range error, got %s", body)
	}
}

func TestActionReturnStateAndVerifiedInput(t *testing.T) {
	_, be, _, ts := newTestServer(t)
	tok := "test-secret-token-123456"

	env, body := callToolInTest(t, ts, tok, 1, "phone_tap", map[string]any{"x": 500, "y": 500, "return_state": "diff", "settle_ms": 0})
	if env.Result.IsError {
		t.Fatalf("phone_tap with default return_state failed: %s", body)
	}
	if len(env.Result.Content) < 2 {
		t.Fatalf("expected action metadata plus post-action state, got %+v", env.Result.Content)
	}
	meta := textMeta(t, env)
	if meta["state_kind"] != "diff" || meta["return_state"] != "diff" {
		t.Fatalf("unexpected return_state metadata: %+v", meta)
	}
	stateText, _ := env.Result.Content[len(env.Result.Content)-1]["text"].(string)
	if !strings.Contains(stateText, "Post-action state") || !strings.Contains(stateText, "[1] Button") {
		t.Fatalf("expected first-frame full state in post-action state, got %q", stateText)
	}

	env, body = callToolInTest(t, ts, tok, 2, "phone_tap_and_type", map[string]any{"node_id": 2, "text": "你好世界", "wait_ms": 0, "return_state": "diff", "settle_ms": 0})
	if env.Result.IsError {
		t.Fatalf("phone_tap_and_type failed: %s", body)
	}
	meta = textMeta(t, env)
	if verified, _ := meta["verified"].(bool); !verified {
		t.Fatalf("expected verified=true after node readback, meta=%+v", meta)
	}
	if meta["state_kind"] != "diff" {
		t.Fatalf("expected attached post-action diff state, meta=%+v", meta)
	}
	be.mu.Lock()
	gotText := be.lastText
	be.mu.Unlock()
	if gotText != "你好世界" {
		t.Fatalf("unexpected input text %q", gotText)
	}

	env, body = callToolInTest(t, ts, tok, 3, "phone_key", map[string]any{"keycode": "BACK", "settle_ms": 0, "return_state": "none"})
	if env.Result.IsError {
		t.Fatalf("phone_key alias failed: %s", body)
	}
	be.mu.Lock()
	gotKey := be.lastKey
	be.mu.Unlock()
	if gotKey != "BACK" {
		t.Fatalf("phone_key alias sent key %q, want BACK", gotKey)
	}
	env, body = callToolInTest(t, ts, tok, 4, "phone_device_info", nil)
	if env.Result.IsError || !strings.Contains(string(body), "version") || !strings.Contains(string(body), "guard") {
		t.Fatalf("phone_device_info alias failed: %s", body)
	}
}

// Opt-in auto: a stable changed tree returns early instead of waiting the old
// fixed 350ms settle (or the 800ms max window).
func TestAutoAdaptiveEarlyReturnOnChange(t *testing.T) {
	_, be, _, ts := newTestServer(t)
	tok := "test-secret-token-123456"
	if env, body := callToolInTest(t, ts, tok, 1, "phone_ui_tree", map[string]any{"full": true}); env.Result.IsError {
		t.Fatalf("baseline ui_tree failed: %s", body)
	}
	be.mu.Lock()
	be.afterTapTree = &backend.UITreeResult{
		Package: "com.microsoft.emmx", Activity: ".Main",
		Nodes: []backend.UINode{
			{ID: 1, Type: "Button", Label: "确认", Bounds: [4]int{100, 200, 300, 280}},
			{ID: 2, Type: "EditText", Label: "搜索", Bounds: [4]int{50, 100, 950, 180}},
			{ID: 3, Type: "Button", Label: "新增按钮", Bounds: [4]int{400, 500, 700, 580}},
		},
		NodeCount: 3, RawCount: 20, ScreenWidth: 1080, ScreenHeight: 2400,
		Text: "[1] Button: 确认\n[2] EditText: 搜索\n[3] Button: 新增按钮",
	}
	be.mu.Unlock()

	start := time.Now()
	env, body := callToolInTest(t, ts, tok, 2, "phone_tap", map[string]any{"x": 500, "y": 500, "return_state": "auto"})
	elapsed := time.Since(start)
	if env.Result.IsError {
		t.Fatalf("default auto phone_tap failed: %s", body)
	}
	meta := textMeta(t, env)
	if meta["return_state"] != "auto" || meta["state_kind"] != "diff" || meta["state_mode"] != "diff" {
		t.Fatalf("expected auto diff state, got %+v", meta)
	}
	if meta["state_degraded"] == true || meta["state_auto"] != true || meta["state_no_change"] == true {
		t.Fatalf("expected adaptive changed state, got %+v", meta)
	}
	if !strings.Contains(string(body), "Post-action state") || !strings.Contains(string(body), "+ [3]") {
		t.Fatalf("expected incremental post-action state, got: %s", body)
	}
	if elapsed > 700*time.Millisecond {
		t.Fatalf("default auto did not early-exit on changed state: elapsed=%v meta=%+v", elapsed, meta)
	}
	if w, _ := meta["state_wait_ms"].(float64); w <= 0 || w > 650 {
		t.Fatalf("unexpected adaptive wait time: %v", meta["state_wait_ms"])
	}
}

// Default return_state is none: inject-only, settle_ms 0, one metadata block,
// no post-action UI tree read even when the action changed the screen.
func TestDefaultReturnStateIsFastNone(t *testing.T) {
	_, be, _, ts := newTestServer(t)
	tok := "test-secret-token-123456"
	if env, body := callToolInTest(t, ts, tok, 1, "phone_ui_tree", map[string]any{"full": true}); env.Result.IsError {
		t.Fatalf("baseline ui_tree failed: %s", body)
	}
	be.mu.Lock()
	be.afterTapTree = &backend.UITreeResult{
		Package: "com.microsoft.emmx", Activity: ".Main",
		Nodes:     []backend.UINode{{ID: 1, Type: "Button", Label: "确认", Bounds: [4]int{100, 200, 300, 280}}},
		NodeCount: 1, ScreenWidth: 1080, ScreenHeight: 2400, Text: "[1] Button: 确认",
	}
	callsBefore := be.uiTreeCalls
	be.mu.Unlock()

	start := time.Now()
	env, body := callToolInTest(t, ts, tok, 2, "phone_tap", map[string]any{"x": 500, "y": 500})
	elapsed := time.Since(start)
	if env.Result.IsError {
		t.Fatalf("default none phone_tap failed: %s", body)
	}
	meta := textMeta(t, env)
	if meta["return_state"] != "none" || meta["settle_ms"] != float64(0) || meta["state_kind"] != "none" {
		t.Fatalf("expected fast none metadata, got %+v", meta)
	}
	if len(env.Result.Content) != 1 || strings.Contains(string(body), "Post-action state") {
		t.Fatalf("default none must not attach post-action state: %+v", env.Result.Content)
	}
	be.mu.Lock()
	callsAfter := be.uiTreeCalls
	be.mu.Unlock()
	if callsAfter != callsBefore {
		t.Fatalf("default none fetched %d extra UI tree(s)", callsAfter-callsBefore)
	}
	if elapsed > 400*time.Millisecond {
		t.Fatalf("default none should be fast, elapsed=%v", elapsed)
	}
}

// auto waits through an empty page-transition tree and returns the slow new
// tree once it is usable, instead of degrading at the old 350ms mark.
func TestAutoReturnStateWaitsThroughSlowTransition(t *testing.T) {
	_, be, _, ts := newTestServer(t)
	tok := "test-secret-token-123456"
	if env, body := callToolInTest(t, ts, tok, 1, "phone_ui_tree", map[string]any{"full": true}); env.Result.IsError {
		t.Fatalf("baseline ui_tree failed: %s", body)
	}
	transitionTree := &backend.UITreeResult{
		Package: "com.microsoft.emmx", Activity: ".Main",
		Nodes: []backend.UINode{
			{ID: 1, Type: "Button", Label: "确认", Bounds: [4]int{100, 200, 300, 280}},
			{ID: 2, Type: "EditText", Label: "搜索", Bounds: [4]int{50, 100, 950, 180}},
			{ID: 3, Type: "Button", Label: "新增按钮", Bounds: [4]int{400, 500, 700, 580}},
		},
		NodeCount: 3, RawCount: 20, ScreenWidth: 1080, ScreenHeight: 2400,
		Text: "[1] Button: 确认\n[2] EditText: 搜索\n[3] Button: 新增按钮",
	}
	be.mu.Lock()
	be.uiTreeFunc = func(call int) (*backend.UITreeResult, error) {
		if call == 2 {
			return &backend.UITreeResult{Package: "com.microsoft.emmx", Activity: ".Main", Empty: true}, nil
		}
		return transitionTree, nil
	}
	be.mu.Unlock()

	start := time.Now()
	env, body := callToolInTest(t, ts, tok, 2, "phone_tap", map[string]any{"x": 500, "y": 500, "return_state": "auto"})
	elapsed := time.Since(start)
	if env.Result.IsError {
		t.Fatalf("auto tap across slow transition failed: %s", body)
	}
	meta := textMeta(t, env)
	if meta["state_degraded"] == true || meta["state_kind"] != "diff" || meta["state_mode"] != "diff" {
		t.Fatalf("expected usable diff after slow transition, got %+v", meta)
	}
	if meta["state_nodes"] != float64(3) || meta["state_added"] != float64(1) || meta["state_auto"] != true {
		t.Fatalf("unexpected slow-transition state metadata: %+v", meta)
	}
	if elapsed > 750*time.Millisecond {
		t.Fatalf("slow transition auto did not stabilize early enough: elapsed=%v meta=%+v", elapsed, meta)
	}
	be.mu.Lock()
	calls := be.uiTreeCalls
	be.mu.Unlock()
	if calls != 4 {
		t.Fatalf("expected 1 baseline + empty + changed + stable polls = 4 tree calls, got %d", calls)
	}
}

func TestAutoReturnStateNoChangeAndDegraded(t *testing.T) {
	tok := "test-secret-token-123456"

	// Stable unchanged tree: auto confirms no-change within the explicit window.
	_, _, _, ts := newTestServer(t)
	if env, body := callToolInTest(t, ts, tok, 1, "phone_ui_tree", map[string]any{"full": true}); env.Result.IsError {
		t.Fatalf("baseline ui_tree failed: %s", body)
	}
	start := time.Now()
	env, body := callToolInTest(t, ts, tok, 2, "phone_tap", map[string]any{"x": 500, "y": 500, "return_state": "auto", "settle_ms": 150})
	elapsed := time.Since(start)
	if env.Result.IsError {
		t.Fatalf("auto no-change tap failed: %s", body)
	}
	meta := textMeta(t, env)
	if meta["state_degraded"] == true || meta["state_kind"] != "diff" || meta["state_no_change"] != true || meta["state_auto"] != true {
		t.Fatalf("expected confirmed no-change state, got %+v", meta)
	}
	if !strings.Contains(string(body), "no changes") {
		t.Fatalf("expected no-change diff text, got: %s", body)
	}
	if elapsed < 100*time.Millisecond || elapsed > 600*time.Millisecond {
		t.Fatalf("unexpected no-change auto elapsed=%v meta=%+v", elapsed, meta)
	}
	// Empty/error trees throughout the adaptive window degrade as before, but
	// only after the max window (150ms explicit here) rather than immediately.
	srv2, be2, _, ts2 := newTestServer(t)
	be2.mu.Lock()
	be2.uiTreeErr = fmt.Errorf("ui tree down")
	be2.mu.Unlock()
	start = time.Now()
	env, body = callToolInTest(t, ts2, tok, 1, "phone_tap", map[string]any{"x": 500, "y": 500, "return_state": "auto", "settle_ms": 150})
	elapsed = time.Since(start)
	if env.Result.IsError {
		t.Fatalf("degraded auto tap failed unexpectedly: %s", body)
	}
	meta = textMeta(t, env)
	if meta["state_degraded"] != true || meta["state_kind"] != "none" || meta["state_requested"] != "auto" || meta["return_state"] != "auto" {
		t.Fatalf("expected degraded auto metadata, got %+v", meta)
	}
	if elapsed < 120*time.Millisecond || elapsed > 650*time.Millisecond {
		t.Fatalf("unexpected degraded auto elapsed=%v meta=%+v", elapsed, meta)
	}
	if got := srv2.getScreenHash(0); got != "" {
		t.Fatalf("degraded auto should clear stale screen hash, got %q", got)
	}
}

func TestBatchReadOnlyConcurrencyAndWriteSerialization(t *testing.T) {
	_, be, _, ts := newTestServer(t)
	tok := "test-secret-token-123456"
	be.mu.Lock()
	be.uiTreeDelay = 260 * time.Millisecond
	be.mu.Unlock()
	batch := []map[string]any{
		{"jsonrpc": "2.0", "id": 101, "method": "tools/call", "params": map[string]any{"name": "phone_ui_tree", "arguments": map[string]any{"full": true, "max_tokens": 400}}},
		{"jsonrpc": "2.0", "id": 102, "method": "tools/call", "params": map[string]any{"name": "phone_ui_tree", "arguments": map[string]any{"full": true, "max_tokens": 401}}},
	}
	start := time.Now()
	_, body := postMCP(t, ts, tok, "", batch)
	elapsed := time.Since(start)
	if elapsed < 240*time.Millisecond || elapsed > 450*time.Millisecond {
		t.Fatalf("expected two 260ms read-only calls to run concurrently (elapsed=%v): %s", elapsed, body)
	}
	var batchResp []struct {
		ID     int `json:"id"`
		Result struct {
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &batchResp); err != nil {
		t.Fatalf("decode batch response: %v (%s)", err, body)
	}
	if len(batchResp) != 2 || batchResp[0].ID != 101 || batchResp[1].ID != 102 || batchResp[0].Result.IsError || batchResp[1].Result.IsError {
		t.Fatalf("unexpected batch response: %s", body)
	}

	// State-changing calls in a batch stay serialized in input order.
	_, be2, _, ts2 := newTestServer(t)
	be2.mu.Lock()
	be2.tapDelay = 80 * time.Millisecond
	be2.mu.Unlock()
	writeBatch := []map[string]any{
		{"jsonrpc": "2.0", "id": 201, "method": "tools/call", "params": map[string]any{"name": "phone_tap", "arguments": map[string]any{"x": 100, "y": 100, "return_state": "none"}}},
		{"jsonrpc": "2.0", "id": 202, "method": "tools/call", "params": map[string]any{"name": "phone_tap", "arguments": map[string]any{"x": 200, "y": 200, "return_state": "none"}}},
	}
	start = time.Now()
	_, body = postMCP(t, ts2, tok, "", writeBatch)
	elapsed = time.Since(start)
	if elapsed < 150*time.Millisecond {
		t.Fatalf("expected two delayed writes to serialize (elapsed=%v): %s", elapsed, body)
	}
	if err := json.Unmarshal(body, &batchResp); err != nil || len(batchResp) != 2 || batchResp[0].ID != 201 || batchResp[1].ID != 202 {
		t.Fatalf("unexpected write batch response: %v %s", err, body)
	}
}

func TestScreenDiffLoopGuardAndProfiles(t *testing.T) {
	_, be, _, ts := newTestServer(t)
	tok := "test-secret-token-123456"
	_, body := callToolInTest(t, ts, tok, 1, "phone_ui_tree", map[string]any{"full": true})
	if !strings.Contains(string(body), "[2] EditText") {
		t.Fatalf("first full UI tree missing expected node: %s", body)
	}
	_, body = callToolInTest(t, ts, tok, 2, "phone_ui_tree", map[string]any{})
	if !strings.Contains(string(body), "ScreenDiff: no changes (2 nodes)") {
		t.Fatalf("expected no-change ScreenDiff, got: %s", body)
	}
	be.mu.Lock()
	be.customTree = &backend.UITreeResult{
		Package: "com.microsoft.emmx", Activity: ".Main",
		Nodes: []backend.UINode{
			{ID: 1, Type: "Button", Label: "确认", Bounds: [4]int{100, 200, 300, 280}},
			{ID: 2, Type: "EditText", Label: "搜索", Bounds: [4]int{50, 100, 950, 180}},
			{ID: 3, Type: "Button", Label: "新增按钮", Bounds: [4]int{400, 500, 700, 580}},
		},
		NodeCount: 3, RawCount: 20, ScreenWidth: 1080, ScreenHeight: 2400,
		Text: "[1] Button: 确认\n[2] EditText: 搜索\n[3] Button: 新增按钮",
	}
	be.mu.Unlock()
	_, body = callToolInTest(t, ts, tok, 3, "phone_ui_tree", map[string]any{})
	if !strings.Contains(string(body), "ScreenDiff: diff") || !strings.Contains(string(body), "+ [3]") {
		t.Fatalf("expected added-node increment, got: %s", body)
	}

	// LoopGuard: third identical ineffective tap warns; sixth is blocked.
	_, _, _, ts2 := newTestServer(t)
	repeatArgs := map[string]any{"x": 500, "y": 500, "return_state": "none"}
	for i := 0; i < 5; i++ {
		env, body := callToolInTest(t, ts2, tok, 10+i, "phone_tap", repeatArgs)
		if env.Result.IsError {
			t.Fatalf("call %d unexpectedly failed: %s", i+1, body)
		}
		if i >= 2 && !strings.Contains(string(body), "LoopGuard:") {
			t.Fatalf("call %d expected LoopGuard warning, got: %s", i+1, body)
		}
	}
	env, body := callToolInTest(t, ts2, tok, 20, "phone_tap", repeatArgs)
	if !env.Result.IsError || !strings.Contains(string(body), "LoopGuard: blocked") {
		t.Fatalf("expected sixth identical call to be blocked by LoopGuard, got: %s", body)
	}

	// Compact GUI profile: 12 tools, no capture/low-level tools, annotations present.
	_, _, _, guiTS := newTestServerWithProfile(t, "gui")
	_, body = postMCP(t, guiTS, tok, "", map[string]any{"jsonrpc": "2.0", "id": 30, "method": "tools/list"})
	var guiList struct {
		Result struct {
			Tools []struct {
				Name        string         `json:"name"`
				Annotations map[string]any `json:"annotations"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &guiList); err != nil {
		t.Fatalf("decode gui tools: %v", err)
	}
	if len(guiList.Result.Tools) != 12 {
		t.Fatalf("expected 12 gui profile tools, got %d", len(guiList.Result.Tools))
	}
	guiNames := map[string]bool{}
	for _, td := range guiList.Result.Tools {
		guiNames[td.Name] = true
		if td.Annotations == nil {
			t.Fatalf("tool %s missing annotations", td.Name)
		}
	}
	if guiNames["phone_net_capture"] || !guiNames["phone_tap"] || !guiNames["phone_vdisplay_create"] {
		t.Fatalf("unexpected gui profile tool set: %v", guiNames)
	}
	_, _, _, fullTS := newTestServer(t)
	_, body = postMCP(t, fullTS, tok, "", map[string]any{"jsonrpc": "2.0", "id": 31, "method": "tools/list"})
	var fullList struct {
		Result struct {
			Tools []struct {
				Name        string         `json:"name"`
				Annotations map[string]any `json:"annotations"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &fullList); err != nil {
		t.Fatalf("decode full tools: %v", err)
	}
	fullNames := map[string]map[string]any{}
	for _, td := range fullList.Result.Tools {
		fullNames[td.Name] = td.Annotations
	}
	if len(fullList.Result.Tools) != 33 || fullNames["phone_key"] == nil || fullNames["phone_device_info"] == nil || fullNames["phone_net_capture"] == nil {
		t.Fatalf("unexpected full tool set (%d tools)", len(fullList.Result.Tools))
	}
	if fullNames["phone_status"]["readOnlyHint"] != true || fullNames["phone_net_capture"]["readOnlyHint"] != false {
		t.Fatalf("unexpected readOnly annotations: status=%v netcap=%v", fullNames["phone_status"], fullNames["phone_net_capture"])
	}
}

func TestProtectedScreenResponse(t *testing.T) {
	_, be, _, ts := newTestServer(t)
	tok := "test-secret-token-123456"
	be.mu.Lock()
	be.blackShot = true
	be.mu.Unlock()
	env, body := callToolInTest(t, ts, tok, 1, "phone_screenshot", map[string]any{"width": 360})
	if env.Result.IsError {
		t.Fatalf("protected screenshot should return structured flags, not a hard error: %s", body)
	}
	found := false
	for _, block := range env.Result.Content {
		if block["type"] != "text" {
			continue
		}
		text, _ := block["text"].(string)
		var meta map[string]any
		if json.Unmarshal([]byte(text), &meta) == nil && meta["protected_screen"] == true && meta["need_user_takeover"] == true {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing protected_screen/need_user_takeover flags: %+v", env.Result.Content)
	}
	for _, block := range env.Result.Content {
		if block["type"] == "image" {
			t.Fatalf("protected screenshot should not attach an image block: %+v", env.Result.Content)
		}
	}

	// Action tool with return_state=screenshot propagates the same flags.
	env, body = callToolInTest(t, ts, tok, 2, "phone_tap", map[string]any{"x": 500, "y": 500, "return_state": "screenshot"})
	if env.Result.IsError {
		t.Fatalf("tap with screenshot state failed: %s", body)
	}
	meta := textMeta(t, env)
	if meta["protected_screen"] != true || meta["need_user_takeover"] != true {
		t.Fatalf("expected protected flags on action screenshot, got %+v", meta)
	}
}

// return_state="none" must not fetch a tree or advance the ScreenDiff baseline.
func TestReturnStateNoneDoesNotRefreshOrConsumeDiffBaseline(t *testing.T) {
	_, be, _, ts := newTestServer(t)
	tok := "test-secret-token-123456"
	if env, body := callToolInTest(t, ts, tok, 1, "phone_ui_tree", map[string]any{"full": true}); env.Result.IsError {
		t.Fatalf("baseline ui_tree failed: %s", body)
	}
	be.mu.Lock()
	callsBefore := be.uiTreeCalls
	be.customTree = &backend.UITreeResult{
		Package: "com.microsoft.emmx", Activity: ".Main",
		Nodes: []backend.UINode{
			{ID: 1, Type: "Button", Label: "确认", Bounds: [4]int{100, 200, 300, 280}},
			{ID: 2, Type: "EditText", Label: "搜索", Bounds: [4]int{50, 100, 950, 180}},
			{ID: 3, Type: "Button", Label: "新增按钮", Bounds: [4]int{400, 500, 700, 580}},
		},
		NodeCount: 3, RawCount: 20, ScreenWidth: 1080, ScreenHeight: 2400,
		Text: "[1] Button: 确认\n[2] EditText: 搜索\n[3] Button: 新增按钮",
	}
	be.mu.Unlock()

	env, body := callToolInTest(t, ts, tok, 2, "phone_tap", map[string]any{
		"x": 500, "y": 500, "return_state": "none",
	})
	if env.Result.IsError {
		t.Fatalf("phone_tap(return_state=none) failed: %s", body)
	}
	noneMeta := textMeta(t, env)
	if noneMeta["settle_ms"] != float64(0) || noneMeta["return_state"] != "none" || noneMeta["state_kind"] != "none" {
		t.Fatalf("return_state=none should default to settle_ms=0 and state_kind=none, got %+v", noneMeta)
	}
	be.mu.Lock()
	callsAfter := be.uiTreeCalls
	be.mu.Unlock()
	if callsAfter != callsBefore {
		t.Fatalf("return_state=none triggered %d extra UI tree call(s)", callsAfter-callsBefore)
	}

	// The next explicit observation must diff against the original baseline (A),
	// not against a hidden baseline pushed by the no-state tap.
	_, body = callToolInTest(t, ts, tok, 3, "phone_ui_tree", map[string]any{})
	if !strings.Contains(string(body), "ScreenDiff: diff") || !strings.Contains(string(body), "+ [3]") {
		t.Fatalf("expected diff against original baseline, got: %s", body)
	}
}

// When finishAction already reported state_degraded (tree read failed/empty),
// callTool must not issue another refreshScreenHash tree read.
func TestDegradedActionStateDoesNotRetryUITree(t *testing.T) {
	srv, be, _, ts := newTestServer(t)
	tok := "test-secret-token-123456"
	if env, body := callToolInTest(t, ts, tok, 1, "phone_ui_tree", map[string]any{"full": true}); env.Result.IsError {
		t.Fatalf("baseline ui_tree failed: %s", body)
	}
	be.mu.Lock()
	callsBefore := be.uiTreeCalls
	be.uiTreeErr = fmt.Errorf("tree unavailable for test")
	be.mu.Unlock()

	env, body := callToolInTest(t, ts, tok, 2, "phone_tap", map[string]any{
		"x": 500, "y": 500, "return_state": "diff", "settle_ms": 0,
	})
	if env.Result.IsError {
		t.Fatalf("tap with degraded state should still succeed: %s", body)
	}
	if !strings.Contains(string(body), "state_degraded") {
		t.Fatalf("expected state_degraded=true metadata, got: %s", body)
	}
	be.mu.Lock()
	callsAfter := be.uiTreeCalls
	be.mu.Unlock()
	if callsAfter-callsBefore != 1 {
		t.Fatalf("expected exactly one tree read (finishAction), got %d", callsAfter-callsBefore)
	}
	if got := srv.getScreenHash(0); got != "" {
		t.Fatalf("degraded state should clear stale screen hash, got %q", got)
	}
}

// In a virtual-display screenshot state with no UI tree, LoopGuard must use the
// JPEG bytes' SHA-256 so identical frames can be recognized as noEffect.
func TestScreenshotStateUsesJPEGHashWhenNoUITree(t *testing.T) {
	srv, be, _, ts := newTestServer(t)
	tok := "test-secret-token-123456"
	be.mu.Lock()
	be.uiTreeErr = fmt.Errorf("ui tree unavailable for test")
	be.mu.Unlock()
	args := map[string]any{"x": 500, "y": 500, "return_state": "screenshot", "settle_ms": 0}

	var jpegBytes []byte
	for i := 0; i < 5; i++ {
		env, body := callToolInTest(t, ts, tok, 10+i, "phone_tap", args)
		if env.Result.IsError {
			t.Fatalf("screenshot-state tap %d failed: %s", i+1, body)
		}
		for _, block := range env.Result.Content {
			if block["type"] == "image" {
				data, _ := block["data"].(string)
				decoded, err := base64.StdEncoding.DecodeString(data)
				if err != nil {
					t.Fatalf("decode screenshot image: %v", err)
				}
				jpegBytes = decoded
			}
		}
		if i == 0 {
			meta := textMeta(t, env)
			if meta["state_hash_source"] != "screenshot" {
				t.Fatalf("expected screenshot hash source, got %+v", meta)
			}
		}
		if i == 4 && !strings.Contains(string(body), "consecutive actions produced no screen change") {
			t.Fatalf("expected LoopGuard noEffect warning based on screenshot hashes, got: %s", body)
		}
	}
	if len(jpegBytes) == 0 {
		t.Fatal("no screenshot JPEG bytes captured")
	}
	wantHash := sha256.Sum256(jpegBytes)
	if got := srv.getScreenHash(0); got != hex.EncodeToString(wantHash[:]) {
		t.Fatalf("screen hash = %q, want JPEG sha256 %q", got, hex.EncodeToString(wantHash[:]))
	}
}

func TestLoopGuardIsolatedByDisplayID(t *testing.T) {
	_, _, _, ts := newTestServer(t)
	tok := "test-secret-token-123456"
	if env, body := callToolInTest(t, ts, tok, 1, "phone_vdisplay_create", map[string]any{"width": 720, "height": 1600, "dpi": 300}); env.Result.IsError {
		t.Fatalf("vdisplay create failed: %s", body)
	}
	mainArgs := map[string]any{"x": 500, "y": 500, "return_state": "none", "settle_ms": 0}
	for i := 0; i < 5; i++ {
		env, body := callToolInTest(t, ts, tok, 10+i, "phone_tap", mainArgs)
		if env.Result.IsError {
			t.Fatalf("main display tap %d failed: %s", i+1, body)
		}
		if i >= 2 && !strings.Contains(string(body), "LoopGuard:") {
			t.Fatalf("main display tap %d expected LoopGuard warning, got: %s", i+1, body)
		}
	}

	// A first identical tap on the virtual display must start with a fresh guard.
	vdArgs := map[string]any{"display_id": 5, "x": 500, "y": 500, "return_state": "none", "settle_ms": 0}
	env, body := callToolInTest(t, ts, tok, 20, "phone_tap", vdArgs)
	if env.Result.IsError || strings.Contains(string(body), "LoopGuard:") {
		t.Fatalf("virtual display tap should not inherit main-screen LoopGuard state: %s", body)
	}

	// Main display still reaches its own repeat trip on the next identical call.
	env, body = callToolInTest(t, ts, tok, 21, "phone_tap", mainArgs)
	if !env.Result.IsError || !strings.Contains(string(body), "LoopGuard: blocked") {
		t.Fatalf("expected main display repeat trip to stay latched, got: %s", body)
	}
}
