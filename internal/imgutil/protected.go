package imgutil

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png" // tolerate PNG bytes in addition to JPEG (generic decoder fallback)
	"strings"
)

const (
	// ProtectedScreenGridSize is the number of sample columns/rows used to probe a frame.
	ProtectedScreenGridSize = 32
	// ProtectedScreenMaxBlackSum is the inclusive R+G+B ceiling for a sample to count as
	// near-black. A frame is treated as a protected screen only when every grid sample is
	// near-black, which avoids false positives for mostly-dark UIs with any visible content.
	ProtectedScreenMaxBlackSum = 6
)

// ProtectedScreenResult describes whether a captured frame / error indicates a protected
// (FLAG_SECURE / secure-window) surface that the agent cannot read.
type ProtectedScreenResult struct {
	Protected        bool   `json:"protected_screen"`
	NeedUserTakeover bool   `json:"need_user_takeover"`
	Reason           string `json:"reason,omitempty"`
	GridBlackSamples int    `json:"grid_black_samples,omitempty"`
}

// DetectProtectedScreenImage samples a 32x32 grid across img (inclusive of the first and last
// pixel on both axes) and reports Protected=true when every sampled pixel has R+G+B <= 6.
// GridBlackSamples is the number of near-black grid samples (1024 for a fully protected
// frame). Nil or empty images are never reported as protected.
func DetectProtectedScreenImage(img image.Image) ProtectedScreenResult {
	if img == nil {
		return ProtectedScreenResult{}
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return ProtectedScreenResult{}
	}
	black := 0
	for row := 0; row < ProtectedScreenGridSize; row++ {
		y := b.Min.Y
		if h > 1 {
			y += row * (h - 1) / (ProtectedScreenGridSize - 1)
		}
		for col := 0; col < ProtectedScreenGridSize; col++ {
			x := b.Min.X
			if w > 1 {
				x += col * (w - 1) / (ProtectedScreenGridSize - 1)
			}
			r, g, bl, _ := img.At(x, y).RGBA()
			// RGBA() returns 16-bit values; >>8 converts each channel back to 8-bit.
			if int(r>>8)+int(g>>8)+int(bl>>8) <= ProtectedScreenMaxBlackSum {
				black++
			}
		}
	}
	if black == ProtectedScreenGridSize*ProtectedScreenGridSize {
		return ProtectedScreenResult{
			Protected:        true,
			NeedUserTakeover: true,
			Reason:           "screen appears entirely black (possible secure/FLAG_SECURE window); ask the user to take over",
			GridBlackSamples: black,
		}
	}
	return ProtectedScreenResult{GridBlackSamples: black}
}

// DetectProtectedScreenJPEG decodes JPEG bytes (with a tolerant generic-decoder fallback for
// PNG screenshots) and runs DetectProtectedScreenImage. Empty, corrupt, or otherwise
// undecodable input returns the zero result: not protected.
func DetectProtectedScreenJPEG(data []byte) ProtectedScreenResult {
	if len(data) == 0 {
		return ProtectedScreenResult{}
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		img, _, err = image.Decode(bytes.NewReader(data))
		if err != nil {
			return ProtectedScreenResult{}
		}
	}
	return DetectProtectedScreenImage(img)
}

// protectedScreenErrorPatterns are lowercase substrings (English and Chinese) that indicate
// the device refused a screenshot because the foreground window is secure.
var protectedScreenErrorPatterns = []string{
	"flag_secure", "flag secure", "secure window", "secure surface", "secure screen",
	"secure display", "secure layer", "secure flag", "issecure", "is_secure", "is secure",
	"screen is secure", "window is secure", "screenshot blocked by secure",
	"protected content", "content is protected", "protected window", "protected surface",
	"protected screen", "protected display", "protected page", "protected app",
	"screen is protected", "screenshot is protected", "screenshot protected",
	"screenshot not allowed", "screenshots not allowed", "screenshot is not allowed",
	"screen capture not allowed", "screen capture is not allowed", "screen capture blocked",
	"capture is blocked", "capture blocked", "screenshot blocked", "filtered screenshot",
	"cannot capture screen", "cannot take screenshot", "cannot capture screenshot",
	"not allowed to take screenshot", "not allowed to capture", "disallow_screenshot",
	"disallow screenshot", "disallowed screenshot", "prevent screenshot", "prevent_screenshot",
	"sensitive content", "privacy mode", "privacy protection", "drm protected",
	"drm-protected", "protected by drm", "screenshot is blocked",
	"安全窗口", "安全界面", "安全页面", "安全防护", "受保护", "保护窗口", "禁止截屏", "禁止截图",
	"禁止屏幕截图", "不允许截屏", "不允许截图", "无法截屏", "无法截图", "截屏受限", "截图受限",
	"屏幕截图受限", "隐私保护", "防截屏", "防截图", "敏感页面", "加密窗口",
}

// DetectProtectedScreenError inspects an error/log message for secure-window indicators
// (e.g. FLAG_SECURE, isSecure, secure surface, 安全窗口, 禁止截屏). When detected it returns
// true and a user-facing reason suggesting takeover; otherwise (false, ""). Generic
// "insecure" messages are explicitly not treated as secure-window errors.
func DetectProtectedScreenError(msg string) (bool, string) {
	if strings.TrimSpace(msg) == "" {
		return false, ""
	}
	low := strings.ToLower(msg)
	for _, pat := range protectedScreenErrorPatterns {
		if strings.Contains(low, pat) {
			return true, fmt.Sprintf("screenshot blocked by a secure window (matched %q); ask the user to take over", pat)
		}
	}
	// Catch bare "secure"/"SECURE"/"isSecure" without matching "insecure" or "security".
	sanitized := strings.ReplaceAll(low, "insecure", " ")
	if strings.Contains(sanitized, "secure") {
		return true, "screenshot blocked by a secure window (matched \"secure\"); ask the user to take over"
	}
	return false, ""
}
