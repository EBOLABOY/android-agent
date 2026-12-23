package backend

import (
	"context"

	"android-agent/internal/imgutil"
)

type ScreenshotOptions struct {
	TargetWidth int
	Quality     int
	Crop        *imgutil.CropRect
	Annotate    bool
	DisplayID   int
	// TapMarker, when non-nil, draws a small crosshair at the last tap position
	// (in original display coordinates) on the final screenshot.
	TapMarker *imgutil.TapMarker
}

type ScreenshotResult struct {
	JPEG           []byte
	Width          int
	Height         int
	OrigWidth      int
	OrigHeight     int
	CropX          int
	CropY          int
	CropWidth      int
	CropHeight     int
	AnnotatedCount int
	TapMarked      bool
	// ProtectedScreen is true when the raw captured frame (BEFORE annotations or the
	// tap marker are drawn) is entirely black / a secure surface. Callers should stop
	// automation and ask the user to take over.
	ProtectedScreen bool
	ProtectedReason string
	UITreeText      string
	DisplayID       int
	CaptureMethod   string
	ElapsedMs       int64
}

type ForegroundInfo struct {
	Package  string `json:"package"`
	Activity string `json:"activity"`
}

type ScreenInfo struct {
	Width   int `json:"width"`
	Height  int `json:"height"`
	Density int `json:"density"`
}

type DeviceState struct {
	BatteryPercent int     `json:"battery_percent"`
	BatteryStatus  string  `json:"battery_status,omitempty"`
	BatteryTempC   float64 `json:"battery_temp_c,omitempty"`
	ScreenOn       bool    `json:"screen_on"`
	Rotation       int     `json:"rotation"`
	Orientation    string  `json:"orientation"`
	WifiUp         bool    `json:"wifi_up"`
}

type NotificationItem struct {
	Package string `json:"package"`
	ID      string `json:"id,omitempty"`
	Tag     string `json:"tag,omitempty"`
	Title   string `json:"title,omitempty"`
	Text    string `json:"text,omitempty"`
	Ongoing bool   `json:"ongoing,omitempty"`
}

type WaitOptions struct {
	Text      string
	GoneText  string
	Package   string
	UIChanged bool
	TimeoutMs int
	PollMs    int
	// DisplayID selects the target display (0 = main screen, >0 = virtual display).
	DisplayID int
}

type WaitResult struct {
	Matched   bool          `json:"matched"`
	Reason    string        `json:"reason"`
	ElapsedMs int64         `json:"elapsed_ms"`
	Polls     int           `json:"polls"`
	Package   string        `json:"package,omitempty"`
	UITree    *UITreeResult `json:"-"`
}

// DisplayUITreeBackend is an optional capability for backends that can traverse
// and tap UI nodes on a specific display (0 = main screen, >0 = virtual display).
// It is intentionally separate from DeviceBackend so existing fakes keep compiling.
type DisplayUITreeBackend interface {
	UITreeForDisplay(ctx context.Context, displayID int, opts UITreeOptions) (*UITreeResult, error)
	TapNodeForDisplay(ctx context.Context, displayID, id int) (*UINode, int, int, error)
}

// DisplayScrollBackend is an optional capability for backends that can scroll a
// cached node on a specific display (0 = main screen, >0 = virtual display).
type DisplayScrollBackend interface {
	ScrollNodeForDisplay(ctx context.Context, displayID, id int, direction string, distance float64, durationMs int) ([4]int, [4]int, error)
}

// InputTextVerifier is an optional capability for backends that can verify text
// actually landed in a UI node after input (e.g. after clipboard paste settled).
type InputTextVerifier interface {
	VerifyInputTextOnDisplay(ctx context.Context, displayID, nodeID int, expected string) (verified bool, actual string)
}

// DeviceBackend abstracts low-level Android operations so the MCP scaffold stays decoupled from OS mechanics.
type DeviceBackend interface {
	Name() string
	ScreenInfo(ctx context.Context) (ScreenInfo, error)
	DeviceState(ctx context.Context) DeviceState
	Screenshot(ctx context.Context, targetWidth, quality int) (*ScreenshotResult, error)
	ScreenshotWithOptions(ctx context.Context, opts ScreenshotOptions) (*ScreenshotResult, error)
	Tap(ctx context.Context, x, y int) error
	TapOnDisplay(ctx context.Context, displayID, x, y int) error
	DoubleTap(ctx context.Context, x, y int) error
	DoubleTapOnDisplay(ctx context.Context, displayID, x, y int) error
	LongPress(ctx context.Context, x, y, durationMs int) error
	LongPressOnDisplay(ctx context.Context, displayID, x, y, durationMs int) error
	Swipe(ctx context.Context, x1, y1, x2, y2, durationMs int) error
	SwipeOnDisplay(ctx context.Context, displayID, x1, y1, x2, y2, durationMs int) error
	KeyEvent(ctx context.Context, keycode string) error
	KeyEventOnDisplay(ctx context.Context, displayID int, keycode string) error
	InputText(ctx context.Context, text string, method string, submit bool) (string, error)
	InputTextOnDisplay(ctx context.Context, displayID int, text, method string, submit bool) (string, error)
	SetClipboard(ctx context.Context, text string) error
	GetClipboard(ctx context.Context) (string, error)
	ForegroundApp(ctx context.Context) (ForegroundInfo, error)
	ForegroundAppOnDisplay(ctx context.Context, displayID int) (ForegroundInfo, error)
	LaunchApp(ctx context.Context, pkg string) error
	LaunchAppOnDisplay(ctx context.Context, pkg string, displayID int) error
	StopApp(ctx context.Context, pkg string) error
	ListApps(ctx context.Context, query string, thirdPartyOnly bool, limit int) ([]string, error)
	OpenDeepLink(ctx context.Context, uri, pkg string) error
	OpenDeepLinkOnDisplay(ctx context.Context, uri, pkg string, displayID int) error
	PostNotification(ctx context.Context, tag, title, text string) error
	ListNotifications(ctx context.Context, limit int, includeOngoing bool, redact bool) ([]NotificationItem, error)
	UITree(ctx context.Context, opts UITreeOptions) (*UITreeResult, error)
	TapNode(ctx context.Context, id int) (*UINode, int, int, error)
	ScrollNode(ctx context.Context, id int, direction string, distance float64, durationMs int) ([4]int, [4]int, error)
	WaitFor(ctx context.Context, opts WaitOptions, isBlocked func() (bool, string)) (*WaitResult, error)
	NetCapture(ctx context.Context, opts NetCaptureOptions, isBlocked func() (bool, string)) (*NetCaptureResult, error)
	CreateVirtualDisplay(ctx context.Context, width, height, dpi int) (VirtualDisplayInfo, error)
	DestroyVirtualDisplay(ctx context.Context) error
	VirtualDisplayStatus() VirtualDisplayInfo
	StopMicroKernel(reason string)
	MicroKernelRunning() bool
	TouchStatus() TouchStatusInfo
}
