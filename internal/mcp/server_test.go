package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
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
	vdisp            backend.VirtualDisplayInfo
	doubleTaps       int
	clip             string
	shotOrigW        int
	shotOrigH        int
	microKernelStops int
	cachedNodes      map[int]backend.UINode
}

func (f *fakeBackend) Name() string { return "fake-test-backend" }
func (f *fakeBackend) ScreenInfo(_ context.Context) (backend.ScreenInfo, error) {
	return backend.ScreenInfo{Width: 1080, Height: 2400, Density: 440}, nil
}
func (f *fakeBackend) Screenshot(_ context.Context, targetWidth, quality int) (*backend.ScreenshotResult, error) {
	f.mu.Lock()
	origW, origH := f.shotOrigW, f.shotOrigH
	f.mu.Unlock()
	if origW <= 0 || origH <= 0 {
		origW, origH = 1080, 2400
	}
	img := image.NewRGBA(image.Rect(0, 0, origW, origH))
	for y := 0; y < 100 && y < origH; y++ {
		for x := 0; x < 100 && x < origW; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 20, G: 180, B: 90, A: 255})
		}
	}
	c, err := imgutil.CompressImage(img, targetWidth, quality)
	if err != nil {
		return nil, err
	}
	return &backend.ScreenshotResult{
		JPEG:          c.JPEG,
		Width:         c.Width,
		Height:        c.Height,
		OrigWidth:     c.OrigWidth,
		OrigHeight:    c.OrigHeight,
		CaptureMethod: "fake",
		ElapsedMs:     5,
	}, nil
}
func (f *fakeBackend) DeviceState(_ context.Context) backend.DeviceState {
	return backend.DeviceState{
		BatteryPercent: 85,
		BatteryStatus:  "Discharging",
		BatteryTempC:   32.5,
		ScreenOn:       true,
		Rotation:       0,
		Orientation:    "portrait",
		WifiUp:         true,
	}
}
func (f *fakeBackend) ScreenshotWithOptions(_ context.Context, opts backend.ScreenshotOptions) (*backend.ScreenshotResult, error) {
	f.mu.Lock()
	origW, origH := f.shotOrigW, f.shotOrigH
	vd := f.vdisp
	f.mu.Unlock()
	if opts.DisplayID > 0 && vd.Active && vd.DisplayID == opts.DisplayID {
		origW, origH = vd.Width, vd.Height
	}
	if origW <= 0 || origH <= 0 {
		origW, origH = 1080, 2400
	}
	img := image.NewRGBA(image.Rect(0, 0, origW, origH))
	for y := 0; y < 100 && y < origH; y++ {
		for x := 0; x < 100 && x < origW; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 20, G: 180, B: 90, A: 255})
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
	})
	if err != nil {
		return nil, err
	}
	return &backend.ScreenshotResult{
		JPEG:           p.JPEG,
		Width:          p.Width,
		Height:         p.Height,
		OrigWidth:      p.OrigWidth,
		OrigHeight:     p.OrigHeight,
		CropX:          p.CropX,
		CropY:          p.CropY,
		CropWidth:      p.CropWidth,
		CropHeight:     p.CropHeight,
		AnnotatedCount: p.AnnotatedCount,
		UITreeText:     uiText,
		DisplayID:      opts.DisplayID,
		CaptureMethod:  "fake",
		ElapsedMs:      5,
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
	f.lastDisplayID = displayID
	f.lastTap = [2]int{x, y}
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) DoubleTapOnDisplay(_ context.Context, displayID, x, y int) error {
	f.mu.Lock()
	f.lastDisplayID = displayID
	f.lastTap = [2]int{x, y}
	f.doubleTaps++
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) LongPressOnDisplay(_ context.Context, displayID, x, y, _ int) error {
	f.mu.Lock()
	f.lastDisplayID = displayID
	f.lastTap = [2]int{x, y}
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) SwipeOnDisplay(_ context.Context, displayID, x1, y1, x2, y2, _ int) error {
	f.mu.Lock()
	f.lastDisplayID = displayID
	f.lastSwipe = [4]int{x1, y1, x2, y2}
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) KeyEventOnDisplay(_ context.Context, displayID int, kc string) error {
	f.mu.Lock()
	f.lastDisplayID = displayID
	f.lastKey = kc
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
	defer f.mu.Unlock()
	f.cachedNodes = map[int]backend.UINode{
		1: {ID: 1, Type: "Button", Label: "确认", Bounds: [4]int{100, 200, 300, 280}},
		2: {ID: 2, Type: "EditText", Label: "搜索", Bounds: [4]int{50, 100, 950, 180}},
	}
	return &backend.UITreeResult{
		Text:      "[1] Button: 确认\n[2] EditText: 搜索",
		RawCount:  12,
		ElapsedMs: 18,
	}, nil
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
	return backend.TouchStatusInfo{}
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
	srv := NewServer(cfg, be, g, cdpCli, nil)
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
		"params":  map[string]any{"name": "phone_ui_tree"},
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
