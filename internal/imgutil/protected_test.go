package imgutil

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
)

func makeSolidRGBA(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func encodeTestJPEG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func encodeTestPNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestDetectProtectedScreenImageBlack(t *testing.T) {
	const gridSamples = ProtectedScreenGridSize * ProtectedScreenGridSize
	black := color.RGBA{R: 0, G: 0, B: 0, A: 255}
	for _, size := range [][2]int{{64, 64}, {1080, 2400}, {32, 32}, {4, 4}, {1, 1}} {
		img := makeSolidRGBA(size[0], size[1], black)
		res := DetectProtectedScreenImage(img)
		if !res.Protected || !res.NeedUserTakeover {
			t.Fatalf("size %dx%d: expected protected + need_user_takeover, got %+v", size[0], size[1], res)
		}
		if res.GridBlackSamples != gridSamples {
			t.Fatalf("size %dx%d: expected %d grid black samples, got %d", size[0], size[1], gridSamples, res.GridBlackSamples)
		}
		if strings.TrimSpace(res.Reason) == "" {
			t.Fatalf("size %dx%d: protected result must include a reason", size[0], size[1])
		}
	}

	// Gray/YCbCr-style sources follow the same R+G+B rule.
	grayBlack := image.NewGray(image.Rect(0, 0, 64, 64))
	res := DetectProtectedScreenImage(grayBlack)
	if !res.Protected || !res.NeedUserTakeover || res.GridBlackSamples != gridSamples {
		t.Fatalf("black gray image should be protected, got %+v", res)
	}
}

func TestDetectProtectedScreenImageNonBlack(t *testing.T) {
	const gridSamples = ProtectedScreenGridSize * ProtectedScreenGridSize
	res := DetectProtectedScreenImage(makeSolidRGBA(1080, 2400, color.RGBA{R: 255, G: 255, B: 255, A: 255}))
	if res.Protected || res.NeedUserTakeover || res.Reason != "" || res.GridBlackSamples != 0 {
		t.Fatalf("white image must not be protected, got %+v", res)
	}

	// A mostly black screen with a single non-black sampled pixel is NOT protected.
	img := makeSolidRGBA(100, 100, color.RGBA{R: 0, G: 0, B: 0, A: 255})
	img.SetRGBA(99, 99, color.RGBA{R: 255, G: 255, B: 255, A: 255})
	res = DetectProtectedScreenImage(img)
	if res.Protected || res.NeedUserTakeover || res.Reason != "" {
		t.Fatalf("mostly black image with visible content must not be protected, got %+v", res)
	}
	if res.GridBlackSamples != gridSamples-1 {
		t.Fatalf("expected %d black grid samples, got %d", gridSamples-1, res.GridBlackSamples)
	}

	// A dark-but-visible UI (channel values above the tiny threshold) is not protected.
	dark := makeSolidRGBA(64, 64, color.RGBA{R: 20, G: 20, B: 20, A: 255})
	res = DetectProtectedScreenImage(dark)
	if res.Protected || res.GridBlackSamples != 0 {
		t.Fatalf("dark gray UI must not be protected, got %+v", res)
	}
}

func TestDetectProtectedScreenImageThresholdBoundary(t *testing.T) {
	const gridSamples = ProtectedScreenGridSize * ProtectedScreenGridSize
	// 32x32 image: the 32x32 inclusive grid maps 1:1 onto every pixel.
	img := makeSolidRGBA(32, 32, color.RGBA{R: 2, G: 2, B: 2, A: 255}) // sum = 6 -> near-black
	res := DetectProtectedScreenImage(img)
	if !res.Protected || res.GridBlackSamples != gridSamples {
		t.Fatalf("R+G+B == 6 must count as near-black, got %+v", res)
	}

	// One pixel with sum 7 breaks the all-black condition.
	img.SetRGBA(5, 7, color.RGBA{R: 3, G: 2, B: 2, A: 255}) // sum = 7 -> not black
	res = DetectProtectedScreenImage(img)
	if res.Protected || res.NeedUserTakeover || res.Reason != "" {
		t.Fatalf("a single sampled pixel with R+G+B == 7 must clear protected, got %+v", res)
	}
	if res.GridBlackSamples != gridSamples-1 {
		t.Fatalf("expected %d black samples after one non-black pixel, got %d", gridSamples-1, res.GridBlackSamples)
	}

	// Boundary pixel (0,0) is sampled by the inclusive grid.
	img2 := makeSolidRGBA(32, 32, color.RGBA{R: 2, G: 2, B: 2, A: 255})
	img2.SetRGBA(0, 0, color.RGBA{R: 3, G: 2, B: 2, A: 255})
	if res := DetectProtectedScreenImage(img2); res.Protected || res.GridBlackSamples != gridSamples-1 {
		t.Fatalf("first pixel must be sampled by the inclusive 32x32 grid, got %+v", res)
	}
}

func TestDetectProtectedScreenImageSmallAndEmpty(t *testing.T) {
	res := DetectProtectedScreenImage(makeSolidRGBA(1, 1, color.RGBA{R: 0, G: 0, B: 0, A: 255}))
	if !res.Protected || !res.NeedUserTakeover {
		t.Fatalf("1x1 black image must be protected, got %+v", res)
	}
	res = DetectProtectedScreenImage(makeSolidRGBA(1, 1, color.RGBA{R: 255, G: 255, B: 255, A: 255}))
	if res.Protected || res.GridBlackSamples != 0 {
		t.Fatalf("1x1 white image must not be protected, got %+v", res)
	}
	res = DetectProtectedScreenImage(makeSolidRGBA(2, 3, color.RGBA{R: 0, G: 0, B: 0, A: 255}))
	if !res.Protected || res.GridBlackSamples != ProtectedScreenGridSize*ProtectedScreenGridSize {
		t.Fatalf("2x3 black image must be protected with a full grid count, got %+v", res)
	}

	// Nil and zero-sized images are never protected.
	if res := DetectProtectedScreenImage(nil); res.Protected || res.NeedUserTakeover || res.GridBlackSamples != 0 || res.Reason != "" {
		t.Fatalf("nil image must return zero result, got %+v", res)
	}
	if res := DetectProtectedScreenImage(image.NewRGBA(image.Rect(0, 0, 0, 0))); res.Protected || res.NeedUserTakeover || res.GridBlackSamples != 0 {
		t.Fatalf("empty image must return zero result, got %+v", res)
	}
}

func TestDetectProtectedScreenImageNonZeroBounds(t *testing.T) {
	// A black sub-image whose Bounds().Min is non-zero must still be sampled correctly.
	canvas := makeSolidRGBA(64, 64, color.RGBA{R: 255, G: 255, B: 255, A: 255})
	black := makeSolidRGBA(64, 64, color.RGBA{R: 0, G: 0, B: 0, A: 255})
	for y := 16; y < 48; y++ {
		for x := 16; x < 48; x++ {
			canvas.SetRGBA(x, y, black.RGBAAt(x, y))
		}
	}
	sub := canvas.SubImage(image.Rect(16, 16, 48, 48))
	if b := sub.Bounds(); b.Min.X == 0 || b.Min.Y == 0 {
		t.Fatalf("test setup: expected non-zero sub-image origin, got %v", b)
	}
	res := DetectProtectedScreenImage(sub)
	if !res.Protected || res.GridBlackSamples != ProtectedScreenGridSize*ProtectedScreenGridSize {
		t.Fatalf("black sub-image with non-zero bounds should be protected, got %+v", res)
	}

	// A sub-image spanning black and white must not be protected.
	sub2 := canvas.SubImage(image.Rect(0, 0, 32, 32))
	if res := DetectProtectedScreenImage(sub2); res.Protected {
		t.Fatalf("half-black sub-image must not be protected, got %+v", res)
	}
}

func TestDetectProtectedScreenJPEG(t *testing.T) {
	blackJPEG := encodeTestJPEG(t, makeSolidRGBA(320, 240, color.RGBA{R: 0, G: 0, B: 0, A: 255}))
	res := DetectProtectedScreenJPEG(blackJPEG)
	if !res.Protected || !res.NeedUserTakeover || res.GridBlackSamples != ProtectedScreenGridSize*ProtectedScreenGridSize || res.Reason == "" {
		t.Fatalf("black JPEG must be protected, got %+v", res)
	}

	whiteJPEG := encodeTestJPEG(t, makeSolidRGBA(320, 240, color.RGBA{R: 255, G: 255, B: 255, A: 255}))
	res = DetectProtectedScreenJPEG(whiteJPEG)
	if res.Protected || res.NeedUserTakeover || res.GridBlackSamples != 0 {
		t.Fatalf("white JPEG must not be protected, got %+v", res)
	}

	// A normal colorful screenshot with black status/navigation bars must not be flagged.
	colorful := makeSolidRGBA(320, 240, color.RGBA{R: 40, G: 120, B: 200, A: 255})
	for x := 0; x < 320; x++ {
		colorful.SetRGBA(x, 0, color.RGBA{R: 0, G: 0, B: 0, A: 255})
	}
	res = DetectProtectedScreenJPEG(encodeTestJPEG(t, colorful))
	if res.Protected {
		t.Fatalf("colorful screenshot with black bar must not be protected, got %+v", res)
	}

	// Decode tolerance: nil/empty/corrupt/garbage input returns the zero, not-protected result.
	for _, data := range [][]byte{nil, {}, []byte("not a jpeg at all"), {0xff, 0xd8, 0xff, 0x00, 0x01, 0x02}} {
		res := DetectProtectedScreenJPEG(data)
		if res.Protected || res.NeedUserTakeover || res.GridBlackSamples != 0 || res.Reason != "" {
			t.Fatalf("undecodable input %q must return zero result, got %+v", data, res)
		}
	}

	// Tolerant fallback: PNG bytes are accepted by the generic decoder.
	blackPNG := encodeTestPNG(t, makeSolidRGBA(64, 64, color.RGBA{R: 0, G: 0, B: 0, A: 255}))
	if res := DetectProtectedScreenJPEG(blackPNG); !res.Protected {
		t.Fatalf("black PNG fallback should be detected as protected, got %+v", res)
	}
	whitePNG := encodeTestPNG(t, makeSolidRGBA(64, 64, color.RGBA{R: 255, G: 255, B: 255, A: 255}))
	if res := DetectProtectedScreenJPEG(whitePNG); res.Protected {
		t.Fatalf("white PNG fallback must not be protected, got %+v", res)
	}
}

func TestDetectProtectedScreenError(t *testing.T) {
	cases := []struct {
		name string
		msg  string
		want bool
	}{
		{"flag_secure", "screenshot failed: FLAG_SECURE set on window", true},
		{"isSecure", "java.lang.SecurityException: isSecure=true", true},
		{"secure phrase", "Window is secure; capture rejected", true},
		{"secure surface", "capture error: secure surface", true},
		{"screenshot not allowed", "screenshot not allowed for this window", true},
		{"permission denial", "Permission Denial: not allowed to take screenshot", true},
		{"protected content", "DRM protected content cannot be captured", true},
		{"chinese safe window", "截图失败：当前页面为安全窗口，请手动操作", true},
		{"chinese forbidden", "截图失败：禁止截屏", true},
		{"chinese protected", "当前页面受保护，无法截取", true},
		{"chinese cannot capture", "无法截图：系统限制", true},
		{"bare secure", "capture rejected (SECURE)", true},
		{"insecure is not secure", "insecure TLS connection reset", false},
		{"generic security exception", "java.lang.SecurityException: permission denied", false},
		{"connection reset", "connection reset by peer", false},
		{"timeout", "screenshot failed: timeout", false},
		{"empty", "", false},
		{"whitespace", "   \n\t", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := DetectProtectedScreenError(tc.msg)
			if got != tc.want {
				t.Fatalf("DetectProtectedScreenError(%q) = %v, want %v (reason %q)", tc.msg, got, tc.want, reason)
			}
			if tc.want {
				if strings.TrimSpace(reason) == "" {
					t.Fatalf("protected error must include a reason")
				}
				if !strings.Contains(strings.ToLower(reason), "take over") {
					t.Fatalf("reason should suggest user takeover, got %q", reason)
				}
				if !strings.Contains(strings.ToLower(reason), "secure") {
					t.Fatalf("reason should mention secure window, got %q", reason)
				}
			} else if reason != "" {
				t.Fatalf("non-protected error must have empty reason, got %q", reason)
			}
		})
	}
}
