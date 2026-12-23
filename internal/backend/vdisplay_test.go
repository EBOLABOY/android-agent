package backend

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"android-agent/internal/imgutil"
)

func TestParseForegroundForDisplay(t *testing.T) {
	dump := `
  Display #0 (activities from top to bottom):
    * Task{111 #5459 type=standard mode=freeform}
      topResumedActivity=ActivityRecord{555 u0 com.server.auditor.ssh.client/.ssh.terminal.TerminalActivity t5459}
    * Task{222 #5472 type=standard mode=fullscreen}
      topResumedActivity=ActivityRecord{222 u0 ai.x.grok/.main.GrokActivity t99}
    Resumed: ActivityRecord{555 u0 com.server.auditor.ssh.client/.ssh.terminal.TerminalActivity t5459}
  Display #3 (activities from top to bottom):
    mResumedActivity: ActivityRecord{111 u0 com.android.settings/.Settings t12}
  Display #8 (activities from top to bottom):
  ResumedActivity: ActivityRecord{555 u0 com.server.auditor.ssh.client/.ssh.terminal.TerminalActivity t5459}
`
	d3, ok := parseForegroundForDisplay(dump, 3)
	if !ok || d3.Package != "com.android.settings" || d3.Activity != ".Settings" {
		t.Fatalf("unexpected display 3 fg: ok=%v info=%+v", ok, d3)
	}
	d0, ok := parseForegroundForDisplay(dump, 0)
	if !ok || d0.Package != "ai.x.grok" || d0.Activity != ".main.GrokActivity" {
		t.Fatalf("unexpected display 0 fg: ok=%v info=%+v", ok, d0)
	}
	if d8, ok := parseForegroundForDisplay(dump, 8); ok {
		t.Fatalf("expected empty display 8 not to inherit global ResumedActivity, got %+v", d8)
	}
	if _, ok := parseForegroundForDisplay(dump, 9); ok {
		t.Fatal("expected display 9 not found")
	}
}

// makeTestJPEG builds a small valid JPEG fixture (base64 of this is what
// VDisplayHelper returns in jpeg_b64).
func makeTestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 6))
	for y := 0; y < 6; y++ {
		for x := 0; x < 8; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(30 + x*10), G: uint8(60 + y*15), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode jpeg fixture: %v", err)
	}
	return buf.Bytes()
}

func makeTestCaptureJSON(t *testing.T, jpegBytes []byte, quality int) string {
	t.Helper()
	b64 := base64.StdEncoding.EncodeToString(jpegBytes)
	blank := imgutil.DetectProtectedScreenJPEG(jpegBytes).Protected
	return `{"ok":true,"display_id":7,"w":8,"h":6,"quality":` + strconv.Itoa(quality) + `,"bytes":` + strconv.Itoa(len(jpegBytes)) + `,"blank":` + strconv.FormatBool(blank) + `,"jpeg_b64":"` + b64 + `"}`
}

// newVDisplayFakeHelper starts a fake VDisplayHelper shell loop. captureResponse
// is returned verbatim for `capture`; inputReply is returned for `input`.
// readLog returns every parsed request line received by the helper.
func newVDisplayFakeHelper(t *testing.T, captureResponse string, inputReply string) (*vdisplayManager, func() []map[string]any) {
	t.Helper()
	tmpDir := t.TempDir()
	fakeJar := filepath.Join(tmpDir, "helper.jar")
	if err := os.WriteFile(fakeJar, []byte("jar"), 0o600); err != nil {
		t.Fatalf("write fake jar: %v", err)
	}
	respFile := filepath.Join(tmpDir, "capture_response.json")
	if err := os.WriteFile(respFile, []byte(captureResponse+"\n"), 0o600); err != nil {
		t.Fatalf("write capture response fixture: %v", err)
	}
	logFile := filepath.Join(tmpDir, "requests.log")

	script := `
log='` + logFile + `'
resp='` + respFile + `'
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$log"
  case "$line" in
    *'"cmd":"create"'*)
      printf '{"ok":true,"display_id":7,"w":720,"h":1600,"dpi":320}\n'
      ;;
    *'"cmd":"ping"'*)
      printf '{"ok":true,"display_id":7,"w":720,"h":1600,"dpi":320}\n'
      ;;
    *'"cmd":"capture"'*)
      cat "$resp"
      ;;
    *'"cmd":"input"'*)
      printf '` + inputReply + `\n'
      ;;
    *'"cmd":"destroy"'*)
      printf '{"ok":true}\n'
      exit 0
      ;;
    *)
      printf '{"ok":false,"error":"unknown cmd"}\n'
      ;;
  esac
done
`
	mgr := newVDisplayManager(func() (string, error) { return fakeJar, nil })
	mgr.cmdFactory = func(_ string) *exec.Cmd {
		return exec.Command("/bin/sh", "-c", script)
	}
	t.Cleanup(mgr.Stop)

	readLog := func() []map[string]any {
		data, err := os.ReadFile(logFile)
		if err != nil {
			return nil
		}
		var out []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("bad helper request line %q: %v", line, err)
			}
			out = append(out, m)
		}
		return out
	}
	return mgr, readLog
}

func TestVDisplayManagerCreateCaptureDestroy(t *testing.T) {
	jpegBytes := makeTestJPEG(t)
	mgr, readLog := newVDisplayFakeHelper(t, makeTestCaptureJSON(t, jpegBytes, 78), `{"ok":true,"injected":true}`)

	ctx := context.Background()
	info, err := mgr.Create(ctx, 720, 1600, 320)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if !info.Active || info.DisplayID != 7 || info.Width != 720 || info.Height != 1600 {
		t.Fatalf("unexpected info: %+v", info)
	}

	// Default quality -> 78; decoded bytes must match the base64 JPEG fixture exactly.
	got, err := mgr.CaptureJPEG(ctx, 7, 0)
	if err != nil {
		t.Fatalf("CaptureJPEG failed: %v", err)
	}
	if !bytes.Equal(got, jpegBytes) {
		t.Fatalf("CaptureJPEG bytes mismatch: got %d bytes, want %d", len(got), len(jpegBytes))
	}
	if _, err := jpeg.Decode(bytes.NewReader(got)); err != nil {
		t.Fatalf("CaptureJPEG payload is not a decodable JPEG: %v", err)
	}

	// Explicit quality is forwarded to the helper.
	if _, err := mgr.CaptureJPEG(ctx, 7, 55); err != nil {
		t.Fatalf("CaptureJPEG(quality=55) failed: %v", err)
	}
	if _, err := mgr.CaptureJPEG(ctx, 99, 0); err == nil {
		t.Fatal("expected error for mismatched display_id")
	}

	// No file-based protocol: capture requests carry quality only (no path).
	var captureQualities []int
	for _, req := range readLog() {
		if req["cmd"] != "capture" {
			continue
		}
		if _, hasPath := req["path"]; hasPath {
			t.Fatalf("capture request must not carry a file path: %v", req)
		}
		q, _ := req["quality"].(float64)
		captureQualities = append(captureQualities, int(q))
	}
	if len(captureQualities) != 2 || captureQualities[0] != 78 || captureQualities[1] != 55 {
		t.Fatalf("expected capture qualities [78 55], got %v", captureQualities)
	}

	if err := mgr.Destroy(ctx); err != nil {
		t.Fatalf("Destroy failed: %v", err)
	}
	if mgr.Status().Active {
		t.Fatal("expected virtual display inactive after Destroy")
	}
	if _, err := mgr.CaptureJPEG(ctx, 7, 0); err == nil {
		t.Fatal("expected CaptureJPEG to fail after Destroy")
	}
}

func TestVDisplayJPEGProtocolErrors(t *testing.T) {
	ctx := context.Background()

	inactive := newVDisplayManager(nil)
	if _, err := inactive.CaptureJPEG(ctx, 7, 0); err == nil || !strings.Contains(err.Error(), "no active virtual display") {
		t.Fatalf("expected inactive error, got %v", err)
	}

	jpegBytes := makeTestJPEG(t)
	cases := []struct {
		name    string
		payload string
		wantErr string
	}{
		{"ok_false", `{"ok":false,"error":"capture boom"}`, "capture boom"},
		{"empty_jpeg", `{"ok":true,"display_id":7,"w":8,"h":6}`, "empty jpeg_b64"},
		{"bad_base64", `{"ok":true,"display_id":7,"w":8,"h":6,"jpeg_b64":"@@@notb64@@@"}`, "decode virtual display jpeg_b64"},
		{"not_jpeg", `{"ok":true,"display_id":7,"w":8,"h":6,"jpeg_b64":"` + base64.StdEncoding.EncodeToString([]byte("hello")) + `"}`, "invalid JPEG"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr, _ := newVDisplayFakeHelper(t, tc.payload, `{"ok":true,"injected":true}`)
			if _, err := mgr.Create(ctx, 720, 1600, 320); err != nil {
				t.Fatalf("Create failed: %v", err)
			}
			_, err := mgr.CaptureJPEG(ctx, 7, 0)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}

	// Whitespace-wrapped base64 is tolerated.
	b64 := base64.StdEncoding.EncodeToString(jpegBytes)
	wrapped := " \n" + b64[:12] + "\r\n\t" + b64[12:] + " \n"
	got, err := decodeVDisplayJPEG(wrapped)
	if err != nil || !bytes.Equal(got, jpegBytes) {
		t.Fatalf("whitespace-wrapped base64 failed: err=%v len=%d", err, len(got))
	}
}

// When a virtual-display capture needs no crop/annotation/tap marker and the
// helper JPEG is already <= TargetWidth, Go must pass its bytes through unchanged
// (no jpeg.Decode / ProcessImage re-encode).
func TestVDisplayScreenshotJPEGPassthrough(t *testing.T) {
	ctx := context.Background()
	jpegBytes := makeTestJPEG(t)
	mgr, _ := newVDisplayFakeHelper(t, makeTestCaptureJSON(t, jpegBytes, 78), `{"ok":true,"injected":true}`)
	be := NewShellBackend(filepath.Join(t.TempDir(), ".ag_cache", "helper.jar"), 2*time.Second)
	defer be.Close()
	be.vdisp = mgr
	if _, err := mgr.Create(ctx, 720, 1600, 320); err != nil {
		t.Fatalf("vdisplay Create failed: %v", err)
	}

	res, err := be.ScreenshotWithOptions(ctx, ScreenshotOptions{
		TargetWidth: 720,
		Quality:     78,
		DisplayID:   7,
	})
	if err != nil {
		t.Fatalf("ScreenshotWithOptions passthrough failed: %v", err)
	}
	if !bytes.Equal(res.JPEG, jpegBytes) {
		t.Fatalf("expected raw JPEG passthrough (%d bytes), got re-encoded %d bytes", len(jpegBytes), len(res.JPEG))
	}
	if res.Width != 8 || res.Height != 6 || res.OrigWidth != 8 || res.OrigHeight != 6 {
		t.Fatalf("unexpected passthrough dims: %dx%d orig %dx%d", res.Width, res.Height, res.OrigWidth, res.OrigHeight)
	}
	if !strings.Contains(res.CaptureMethod, "passthrough") {
		t.Fatalf("expected passthrough capture method, got %q", res.CaptureMethod)
	}
	if res.ProtectedScreen {
		t.Fatal("normal passthrough frame must not be protected")
	}

	// TargetWidth smaller than the helper JPEG width still uses the pixel pipeline.
	shrunk, err := be.ScreenshotWithOptions(ctx, ScreenshotOptions{
		TargetWidth: 4,
		Quality:     78,
		DisplayID:   7,
	})
	if err != nil {
		t.Fatalf("ScreenshotWithOptions shrink failed: %v", err)
	}
	if bytes.Equal(shrunk.JPEG, jpegBytes) {
		t.Fatal("expected re-encoding when TargetWidth < source width")
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(shrunk.JPEG))
	if err != nil || cfg.Width != 4 {
		t.Fatalf("expected shrunk jpeg width 4, got cfg=%+v err=%v", cfg, err)
	}
}

// The helper computes `blank` on the raw RGBA grid before JPEG compression; Go
// trusts that field for both passthrough and processed virtual captures.
func TestVDisplayBlankFlagFromHelper(t *testing.T) {
	ctx := context.Background()
	blackJPEG := makeSolidJPEG(t, 16, 16, 0, 0, 0)
	mgr, _ := newVDisplayFakeHelper(t, makeTestCaptureJSON(t, blackJPEG, 78), `{"ok":true,"injected":true}`)
	be := NewShellBackend(filepath.Join(t.TempDir(), ".ag_cache", "helper.jar"), 2*time.Second)
	defer be.Close()
	be.vdisp = mgr
	if _, err := mgr.Create(ctx, 720, 1600, 320); err != nil {
		t.Fatalf("vdisplay Create failed: %v", err)
	}
	cap, err := mgr.Capture(ctx, 7, 78)
	if err != nil {
		t.Fatalf("Capture failed: %v", err)
	}
	if !cap.Blank || cap.Width != 8 || cap.Height != 6 || cap.Quality != 78 {
		t.Fatalf("unexpected capture metadata: %+v", cap)
	}
	res, err := be.ScreenshotWithOptions(ctx, ScreenshotOptions{TargetWidth: 720, Quality: 78, DisplayID: 7})
	if err != nil {
		t.Fatalf("black passthrough screenshot failed: %v", err)
	}
	if !res.ProtectedScreen || res.ProtectedReason == "" {
		t.Fatalf("expected protected screen from helper blank, got %+v", res)
	}
}

func makeSolidJPEG(t *testing.T, w, h int, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatalf("encode solid jpeg: %v", err)
	}
	return buf.Bytes()
}

// Protected-screen detection must run on the raw captured frame BEFORE Set-of-Mark
// annotations / the tap crosshair are drawn; otherwise an all-black FLAG_SECURE
// frame would look non-black once the overlay is painted.
func TestScreenshotProtectedScreenDetectedBeforeOverlay(t *testing.T) {
	ctx := context.Background()

	blackJPEG := makeSolidJPEG(t, 16, 16, 0, 0, 0)
	mgr, _ := newVDisplayFakeHelper(t, makeTestCaptureJSON(t, blackJPEG, 78), `{"ok":true,"injected":true}`)
	be := NewShellBackend(filepath.Join(t.TempDir(), ".ag_cache", "helper.jar"), 2*time.Second)
	defer be.Close()
	be.vdisp = mgr
	if _, err := mgr.Create(ctx, 720, 1600, 320); err != nil {
		t.Fatalf("vdisplay Create failed: %v", err)
	}
	res, err := be.ScreenshotWithOptions(ctx, ScreenshotOptions{
		TargetWidth: 8,
		Quality:     78,
		DisplayID:   7,
		TapMarker:   &imgutil.TapMarker{X: 8, Y: 8, Visible: true},
	})
	if err != nil {
		t.Fatalf("ScreenshotWithOptions failed: %v", err)
	}
	if !res.ProtectedScreen || res.ProtectedReason == "" {
		t.Fatalf("expected protected screen from all-black raw frame, got protected=%v reason=%q", res.ProtectedScreen, res.ProtectedReason)
	}
	if !res.TapMarked {
		t.Fatal("expected the tap marker to be drawn on the output JPEG")
	}

	// A normal (non-black) frame is not protected, even with a tap marker drawn.
	mgr2, _ := newVDisplayFakeHelper(t, makeTestCaptureJSON(t, makeTestJPEG(t), 78), `{"ok":true,"injected":true}`)
	be2 := NewShellBackend(filepath.Join(t.TempDir(), ".ag_cache", "helper.jar"), 2*time.Second)
	defer be2.Close()
	be2.vdisp = mgr2
	if _, err := mgr2.Create(ctx, 720, 1600, 320); err != nil {
		t.Fatalf("vdisplay Create (2) failed: %v", err)
	}
	res2, err := be2.ScreenshotWithOptions(ctx, ScreenshotOptions{
		TargetWidth: 8,
		Quality:     78,
		DisplayID:   7,
		TapMarker:   &imgutil.TapMarker{X: 4, Y: 3, Visible: true},
	})
	if err != nil {
		t.Fatalf("ScreenshotWithOptions (2) failed: %v", err)
	}
	if res2.ProtectedScreen {
		t.Fatalf("normal frame wrongly reported protected: %q", res2.ProtectedReason)
	}
	if !res2.TapMarked {
		t.Fatal("expected tap marker on normal frame")
	}
}

func TestVDisplayQualityAndKeycodeHelpers(t *testing.T) {
	if got := normalizeVDisplayQuality(0); got != DefaultVDisplayJPEGQuality {
		t.Fatalf("quality default = %d, want DefaultVDisplayJPEGQuality %d", got, DefaultVDisplayJPEGQuality)
	}
	if DefaultVDisplayJPEGQuality != 78 {
		t.Fatalf("DefaultVDisplayJPEGQuality = %d, want 78", DefaultVDisplayJPEGQuality)
	}
	for _, q := range []int{-5, 101, 999} {
		if got := normalizeVDisplayQuality(q); got != 78 {
			t.Fatalf("normalizeVDisplayQuality(%d) = %d, want 78", q, got)
		}
	}
	for _, q := range []int{1, 55, 100} {
		if got := normalizeVDisplayQuality(q); got != q {
			t.Fatalf("normalizeVDisplayQuality(%d) = %d, want unchanged", q, got)
		}
	}

	keyCases := map[string]string{
		"ENTER":         "KEYCODE_ENTER",
		"enter":         "KEYCODE_ENTER",
		"BACK":          "KEYCODE_BACK",
		"VOLUME_UP":     "KEYCODE_VOLUME_UP",
		"keycode_home":  "KEYCODE_HOME",
		"KEYCODE_PASTE": "KEYCODE_PASTE",
		"279":           "279",
	}
	for in, want := range keyCases {
		if got := normalizeDisplayKeycode(in); got != want {
			t.Fatalf("normalizeDisplayKeycode(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestVDisplayInputProtocol verifies that display input methods go through
// VDisplayHelper's {"cmd":"input",...} round-trip (no `/system/bin/cmd` fork) and
// send the exact tap/swipe/key payloads the Java helper expects.
func TestVDisplayInputProtocol(t *testing.T) {
	jpegBytes := makeTestJPEG(t)
	mgr, readLog := newVDisplayFakeHelper(t, makeTestCaptureJSON(t, jpegBytes, 78), `{"ok":true,"injected":true}`)

	be := NewShellBackend("", 2*time.Second)
	defer be.Close()
	be.vdisp = mgr

	ctx := context.Background()
	info, err := mgr.Create(ctx, 720, 1600, 320)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	if err := be.TapOnDisplay(ctx, info.DisplayID, 11, 22); err != nil {
		t.Fatalf("TapOnDisplay via helper failed: %v", err)
	}
	if err := be.SwipeOnDisplay(ctx, info.DisplayID, 10, 20, 30, 40, 350); err != nil {
		t.Fatalf("SwipeOnDisplay via helper failed: %v", err)
	}
	if err := be.KeyEventOnDisplay(ctx, info.DisplayID, "ENTER"); err != nil {
		t.Fatalf("KeyEventOnDisplay via helper failed: %v", err)
	}
	if err := be.LongPressOnDisplay(ctx, info.DisplayID, 50, 60, 650); err != nil {
		t.Fatalf("LongPressOnDisplay via helper failed: %v", err)
	}
	if err := be.DoubleTapOnDisplay(ctx, info.DisplayID, 70, 80); err != nil {
		t.Fatalf("DoubleTapOnDisplay via helper failed: %v", err)
	}
	be.touchMethodMu.RLock()
	lastMethod := be.lastTouchMeth
	be.touchMethodMu.RUnlock()
	if lastMethod != "vdisplay-helper" {
		t.Fatalf("last touch method = %q, want vdisplay-helper after helper injection", lastMethod)
	}

	var taps, swipes, keys int
	var sawSwipe350, sawSwipe650, sawEnter bool
	for _, req := range readLog() {
		if req["cmd"] != "input" {
			continue
		}
		switch req["action"] {
		case "tap":
			taps++
			x, _ := req["x"].(float64)
			y, _ := req["y"].(float64)
			switch {
			case x == 11 && y == 22:
			case x == 70 && y == 80:
			default:
				t.Fatalf("unexpected tap payload: %v", req)
			}
		case "swipe":
			swipes++
			x1, _ := req["x1"].(float64)
			y1, _ := req["y1"].(float64)
			x2, _ := req["x2"].(float64)
			y2, _ := req["y2"].(float64)
			dur, _ := req["duration_ms"].(float64)
			switch {
			case x1 == 10 && y1 == 20 && x2 == 30 && y2 == 40 && dur == 350:
				sawSwipe350 = true
			case x1 == 50 && y1 == 60 && x2 == 50 && y2 == 60 && dur == 650:
				sawSwipe650 = true
			default:
				t.Fatalf("unexpected swipe payload: %v", req)
			}
		case "key":
			keys++
			if req["keycode"] == "KEYCODE_ENTER" {
				sawEnter = true
			} else {
				t.Fatalf("unexpected key payload: %v", req)
			}
		default:
			t.Fatalf("unexpected input action: %v", req)
		}
	}
	if taps != 3 || swipes != 2 || keys != 1 {
		t.Fatalf("expected 3 taps, 2 swipes, 1 key; got taps=%d swipes=%d keys=%d", taps, swipes, keys)
	}
	if !sawSwipe350 || !sawSwipe650 || !sawEnter {
		t.Fatalf("missing expected input payloads: swipe350=%v swipe650=%v enter=%v", sawSwipe350, sawSwipe650, sawEnter)
	}

	// Helper input errors are returned to the caller so ShellBackend can fall back.
	if err := mgr.Tap(ctx, 99, 1, 2); err == nil {
		t.Fatal("expected error for wrong display id")
	}
	if err := mgr.Tap(ctx, 0, 1, 2); err == nil {
		t.Fatal("expected error for display 0 on vdisplay manager")
	}
}

func TestVDisplayInputHelperFailure(t *testing.T) {
	jpegBytes := makeTestJPEG(t)
	mgr, _ := newVDisplayFakeHelper(t, makeTestCaptureJSON(t, jpegBytes, 78), `{"ok":false,"error":"inject denied"}`)
	ctx := context.Background()
	if _, err := mgr.Create(ctx, 720, 1600, 320); err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	for name, fn := range map[string]func() error{
		"tap":   func() error { return mgr.Tap(ctx, 7, 1, 2) },
		"swipe": func() error { return mgr.Swipe(ctx, 7, 1, 2, 3, 4, 300) },
		"key":   func() error { return mgr.Key(ctx, 7, "KEYCODE_HOME") },
	} {
		err := fn()
		if err == nil || !strings.Contains(err.Error(), "inject denied") {
			t.Fatalf("%s: expected helper ok=false error, got %v", name, err)
		}
	}
}

func TestVDisplayInputRequiresInjectedTrue(t *testing.T) {
	jpegBytes := makeTestJPEG(t)
	mgr, _ := newVDisplayFakeHelper(t, makeTestCaptureJSON(t, jpegBytes, 78), `{"ok":true}`)
	ctx := context.Background()
	if _, err := mgr.Create(ctx, 720, 1600, 320); err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if err := mgr.Tap(ctx, 7, 1, 2); err == nil || !strings.Contains(err.Error(), "injected=false") {
		t.Fatalf("expected ok-without-injected to be rejected, got %v", err)
	}
}

func TestInputTextMatchesAndVerificationNodeMatching(t *testing.T) {
	// inputTextMatches: collapsed exact/contained match, masked fields never verify.
	if !inputTextMatches("hello", "hello") {
		t.Fatal("exact match should verify")
	}
	if !inputTextMatches("  hello   world ", "hello world") {
		t.Fatal("whitespace-normalized match should verify")
	}
	if !inputTextMatches("prefix hello suffix", "hello") {
		t.Fatal("contained text (field had existing content) should verify")
	}
	for _, tc := range [][2]string{{"***", "secret"}, {"", "hello"}, {"hello", ""}, {"hello", "goodbye"}} {
		if inputTextMatches(tc[0], tc[1]) {
			t.Fatalf("inputTextMatches(%q, %q) should be false", tc[0], tc[1])
		}
	}

	oldEditable := UINode{ID: 1, Type: "Input", ResourceID: "et_search", Bounds: [4]int{100, 200, 900, 280}, Editable: true}
	fresh := []UINode{
		{ID: 1, Type: "Item", Label: "Parent card", Bounds: [4]int{0, 150, 1080, 350}},
		{ID: 2, Type: "Input", Label: "hello", ResourceID: "et_search", Bounds: [4]int{100, 200, 900, 280}, Editable: true},
		{ID: 3, Type: "Input", Label: "other", ResourceID: "et_other", Bounds: [4]int{100, 500, 900, 580}, Editable: true},
	}
	// Resource id wins over bounds overlap.
	if n, ok := matchVerificationNode(oldEditable, fresh); !ok || n.Label != "hello" || n.ResourceID != "et_search" {
		t.Fatalf("resource-id match failed: ok=%v node=%+v", ok, n)
	}

	// Without a resource id, the exact input beats the larger parent container (IoU).
	oldNoID := UINode{ID: 5, Bounds: [4]int{100, 200, 900, 280}, Editable: true}
	if n, ok := matchVerificationNode(oldNoID, fresh); !ok || n.Label != "hello" {
		t.Fatalf("editable IoU match failed: ok=%v node=%+v", ok, n)
	}
	oldNoIDNonEdit := UINode{ID: 5, Bounds: [4]int{100, 200, 900, 280}}
	if n, ok := matchVerificationNode(oldNoIDNonEdit, fresh); !ok || n.Label != "hello" {
		t.Fatalf("non-editable IoU match failed: ok=%v node=%+v", ok, n)
	}

	// Keyboard/inset shift: nearest editable node is used when nothing overlaps.
	shifted := []UINode{
		{ID: 2, Type: "Input", Label: "moved", ResourceID: "et_x", Bounds: [4]int{100, 100, 900, 180}, Editable: true},
		{ID: 3, Type: "Input", Label: "far", ResourceID: "et_y", Bounds: [4]int{100, 900, 900, 980}, Editable: true},
	}
	if n, ok := matchVerificationNode(UINode{ID: 9, Bounds: [4]int{100, 200, 900, 280}, Editable: true}, shifted); !ok || n.Label != "moved" {
		t.Fatalf("nearest-editable fallback failed: ok=%v node=%+v", ok, n)
	}

	// Same resource id but relocated wins over an identical-bounds node with another id.
	freshRelocated := []UINode{
		{ID: 1, Type: "Input", Label: "relocated", ResourceID: "et_search", Bounds: [4]int{100, 700, 900, 780}, Editable: true},
		{ID: 2, Type: "Input", Label: "wrong-id-same-bounds", ResourceID: "et_other", Bounds: [4]int{100, 200, 900, 280}, Editable: true},
	}
	if n, ok := matchVerificationNode(oldEditable, freshRelocated); !ok || n.Label != "relocated" {
		t.Fatalf("relocated resource-id match failed: ok=%v node=%+v", ok, n)
	}

	// Nothing resembling the target -> not found.
	if n, ok := matchVerificationNode(UINode{ID: 9, Bounds: [4]int{100, 200, 900, 280}, Editable: true},
		[]UINode{{ID: 1, Type: "Text", Label: "Other", Bounds: [4]int{0, 0, 50, 50}}}); ok {
		t.Fatalf("expected no match, got %+v", n)
	}
}

func TestUITreeForDisplayPerDisplayCacheAndTap(t *testing.T) {
	tmpDir := t.TempDir()
	be := NewShellBackend(filepath.Join(tmpDir, ".ag_cache", "helper.jar"), 2*time.Second)
	defer be.Close()

	jpegBytes := makeTestJPEG(t)
	mgr, readLog := newVDisplayFakeHelper(t, makeTestCaptureJSON(t, jpegBytes, 78), `{"ok":true,"injected":true}`)
	be.vdisp = mgr

	kernelScript := `
while IFS= read -r line; do
  case "$line" in
    *'"display_id":7'*)
      printf '{"ok":true,"pkg":"com.vd.app","w":720,"h":1600,"rot":0,"raw":9,"nodes":[{"cls":"android.widget.Button","t":"VD Button","b":[100,200,300,280],"f":"C"}]}\n'
      ;;
    *)
      printf '{"ok":true,"pkg":"com.main.app","w":1080,"h":2400,"rot":0,"raw":9,"nodes":[{"cls":"android.widget.Button","t":"Main Button","b":[100,200,500,320],"f":"C"}]}\n'
      ;;
  esac
done
`
	be.kernel.cmdFactory = func(_ string, _ bool) *exec.Cmd {
		return exec.Command("/bin/sh", "-c", kernelScript)
	}

	ctx := context.Background()
	if _, err := mgr.Create(ctx, 720, 1600, 320); err != nil {
		t.Fatalf("vdisplay Create failed: %v", err)
	}

	tree0, err := be.UITree(ctx, UITreeOptions{})
	if err != nil {
		t.Fatalf("UITree(display 0) failed: %v", err)
	}
	if tree0.DisplayID != 0 || tree0.Package != "com.main.app" || tree0.ScreenWidth != 1080 || tree0.ScreenHeight != 2400 {
		t.Fatalf("unexpected display-0 tree: %+v", tree0)
	}
	if len(tree0.Nodes) != 1 || tree0.Nodes[0].Label != "Main Button" {
		t.Fatalf("unexpected display-0 nodes: %+v", tree0.Nodes)
	}

	tree7, err := be.UITreeForDisplay(ctx, 7, UITreeOptions{})
	if err != nil {
		t.Fatalf("UITreeForDisplay(7) failed: %v", err)
	}
	if tree7.DisplayID != 7 || tree7.Package != "com.vd.app" || tree7.ScreenWidth != 720 || tree7.ScreenHeight != 1600 {
		t.Fatalf("unexpected display-7 tree: %+v", tree7)
	}
	if len(tree7.Nodes) != 1 || tree7.Nodes[0].Label != "VD Button" {
		t.Fatalf("unexpected display-7 nodes: %+v", tree7.Nodes)
	}

	// Both displays number their nodes from 1, but caches are per-display.
	cache0, ok := be.uiCacheForDisplay(0)
	if !ok || cache0.nodes[1].Label != "Main Button" {
		t.Fatalf("display-0 cache wrong: ok=%v cache=%+v", ok, cache0)
	}
	cache7, ok := be.uiCacheForDisplay(7)
	if !ok || cache7.nodes[1].Label != "VD Button" {
		t.Fatalf("display-7 cache wrong: ok=%v cache=%+v", ok, cache7)
	}

	// Tapping node 1 on display 7 must inject via VDisplayHelper at the display-7
	// node center (200,240) plus bounded jitter, never touching the display-0 cache.
	node, x, y, err := be.TapNodeForDisplay(ctx, 7, 1)
	if err != nil {
		t.Fatalf("TapNodeForDisplay failed: %v", err)
	}
	if node == nil || node.Label != "VD Button" {
		t.Fatalf("unexpected tapped node: %+v", node)
	}
	if x < 188 || x > 212 || y < 228 || y > 252 {
		t.Fatalf("tap point (%d,%d) not within jitter of node center (200,240)", x, y)
	}
	var sawTap bool
	for _, req := range readLog() {
		if req["cmd"] == "input" && req["action"] == "tap" {
			sawTap = true
			if rx, _ := req["x"].(float64); int(rx) != x {
				t.Fatalf("helper tap x=%v, want %d", req["x"], x)
			}
			if ry, _ := req["y"].(float64); int(ry) != y {
				t.Fatalf("helper tap y=%v, want %d", req["y"], y)
			}
		}
	}
	if !sawTap {
		t.Fatal("expected VDisplayHelper input tap request")
	}

	// Cache misses are clear and never inject.
	if _, _, _, err := be.TapNodeForDisplay(ctx, 7, 99); err == nil || !strings.Contains(err.Error(), "display 7") {
		t.Fatalf("expected display-7 cache miss error, got %v", err)
	}
	if _, _, _, err := be.TapNodeForDisplay(ctx, 8, 1); err == nil || !strings.Contains(err.Error(), "display 8") {
		t.Fatalf("expected display-8 cache miss error, got %v", err)
	}
	if _, _, _, err := be.TapNodeForDisplay(ctx, 0, 99); err == nil || !strings.Contains(err.Error(), "phone_ui_tree first") {
		t.Fatalf("expected display-0 cache miss error, got %v", err)
	}

	// WaitFor on the virtual display polls that display's tree, not display 0.
	waitRes, err := be.WaitFor(ctx, WaitOptions{Text: "VD Button", DisplayID: 7, TimeoutMs: 800, PollMs: 100}, nil)
	if err != nil {
		t.Fatalf("WaitFor(display 7) failed: %v", err)
	}
	if !waitRes.Matched || waitRes.UITree == nil || waitRes.UITree.DisplayID != 7 || waitRes.UITree.Package != "com.vd.app" {
		t.Fatalf("WaitFor(display 7) used wrong display tree: %+v tree=%+v", waitRes, waitRes.UITree)
	}
}

func TestVerifyInputTextOnDisplay(t *testing.T) {
	tmpDir := t.TempDir()
	be := NewShellBackend(filepath.Join(tmpDir, ".ag_cache", "helper.jar"), 2*time.Second)
	defer be.StopMicroKernel("test cleanup")

	modeFile := filepath.Join(tmpDir, "kernel_mode")
	if err := os.WriteFile(modeFile, []byte("input"), 0o600); err != nil {
		t.Fatalf("write mode file: %v", err)
	}
	kernelScript := `
while IFS= read -r line; do
  mode=$(cat '` + modeFile + `' 2>/dev/null)
  case "$mode" in
    empty)
      printf '{"ok":true,"pkg":"com.vd.app","w":720,"h":1600,"rot":0,"nodes":[{"cls":"android.widget.TextView","t":"Other","b":[0,0,50,50],"f":"V"}]}\n'
      ;;
    *)
      printf '{"ok":true,"pkg":"com.vd.app","w":720,"h":1600,"rot":0,"nodes":[{"cls":"android.widget.EditText","id":"com.vd.app:id/et_search","t":"hello","b":[100,200,900,280],"f":"EC"}]}\n'
      ;;
  esac
done
`
	be.kernel.cmdFactory = func(_ string, _ bool) *exec.Cmd {
		return exec.Command("/bin/sh", "-c", kernelScript)
	}
	ctx := context.Background()

	// Pre-input cache: an empty editable search field on display 7.
	preInput := &UITreeResult{
		Package:      "com.vd.app",
		DisplayID:    7,
		ScreenWidth:  720,
		ScreenHeight: 1600,
		Nodes: []UINode{{
			ID: 1, Type: "Input", Label: "", ResourceID: "et_search",
			Bounds: [4]int{100, 200, 900, 280}, Editable: true, Clickable: true,
		}},
	}
	be.storeUICache(7, preInput)

	// Fresh tree (after typing) contains "hello" in the same-resource-id field.
	verified, actual := be.VerifyInputTextOnDisplay(ctx, 7, 1, "hello")
	if !verified || actual != "hello" {
		t.Fatalf("expected verified hello, got verified=%v actual=%q", verified, actual)
	}
	// Wrong expectation reports the actual text, not verified.
	verified, actual = be.VerifyInputTextOnDisplay(ctx, 7, 1, "goodbye")
	if verified || actual != "hello" {
		t.Fatalf("expected verified=false actual=hello, got verified=%v actual=%q", verified, actual)
	}
	// Unknown node id -> verified=false with a clear note, never an error.
	verified, actual = be.VerifyInputTextOnDisplay(ctx, 7, 42, "hello")
	if verified || !strings.Contains(actual, "not found in cache") {
		t.Fatalf("expected cache-miss note, got verified=%v actual=%q", verified, actual)
	}

	// Node id 0: no anchor, accept when any node in the refreshed tree carries the text.
	verified, actual = be.VerifyInputTextOnDisplay(ctx, 7, 0, "hello")
	if !verified || actual != "hello" {
		t.Fatalf("expected node-less verification=true actual=hello, got verified=%v actual=%q", verified, actual)
	}
	verified, actual = be.VerifyInputTextOnDisplay(ctx, 7, 0, "not-present")
	if verified || !strings.Contains(actual, "no node") {
		t.Fatalf("expected no-node note, got verified=%v actual=%q", verified, actual)
	}

	// Target node disappeared from the refreshed tree (different, non-editable node).
	if err := os.WriteFile(modeFile, []byte("empty"), 0o600); err != nil {
		t.Fatalf("switch mode file: %v", err)
	}
	be.storeUICache(7, preInput)
	verified, actual = be.VerifyInputTextOnDisplay(ctx, 7, 1, "hello")
	if verified || !strings.Contains(actual, "not found in refreshed UI tree") {
		t.Fatalf("expected target-missing note, got verified=%v actual=%q", verified, actual)
	}
}
