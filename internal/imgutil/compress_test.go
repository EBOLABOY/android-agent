package imgutil

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func TestCompressRawScreencap1080x2400(t *testing.T) {
	w, h := 1080, 2400
	raw := make([]byte, 16+w*h*4)
	binary.LittleEndian.PutUint32(raw[0:4], uint32(w))
	binary.LittleEndian.PutUint32(raw[4:8], uint32(h))
	binary.LittleEndian.PutUint32(raw[8:12], 1) // RGBA_8888
	binary.LittleEndian.PutUint32(raw[12:16], 1)

	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			off := 16 + (y*w+x)*4
			raw[off] = uint8(x % 256)
			raw[off+1] = uint8(y % 256)
			raw[off+2] = 128
			raw[off+3] = 255
		}
	}

	res, err := CompressRawScreencap(raw, 720, 70)
	if err != nil {
		t.Fatalf("CompressRawScreencap failed: %v", err)
	}
	if res.OrigWidth != 1080 || res.OrigHeight != 2400 {
		t.Fatalf("unexpected orig dims: %dx%d", res.OrigWidth, res.OrigHeight)
	}
	if res.Width != 720 || res.Height != 1600 {
		t.Fatalf("expected 720x1600, got %dx%d", res.Width, res.Height)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(res.JPEG))
	if err != nil {
		t.Fatalf("invalid jpeg output: %v", err)
	}
	if cfg.Width != 720 || cfg.Height != 1600 {
		t.Fatalf("jpeg header dims mismatch: %dx%d", cfg.Width, cfg.Height)
	}
}

func TestCompressPNGFallbackLandscape(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 2400, 1080))
	for y := 0; y < 1080; y++ {
		for x := 0; x < 2400; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: 40, G: 120, B: 220, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, src); err != nil {
		t.Fatalf("encode png: %v", err)
	}

	res, err := CompressPNG(pngBuf.Bytes(), 720, 70)
	if err != nil {
		t.Fatalf("CompressPNG failed: %v", err)
	}
	if res.Width != 720 || res.Height != 324 {
		t.Fatalf("expected 720x324, got %dx%d", res.Width, res.Height)
	}
}

func makeRawScreencap(w, h int, r, g, b uint8) []byte {
	raw := make([]byte, 16+w*h*4)
	binary.LittleEndian.PutUint32(raw[0:4], uint32(w))
	binary.LittleEndian.PutUint32(raw[4:8], uint32(h))
	binary.LittleEndian.PutUint32(raw[8:12], 1) // RGBA_8888
	binary.LittleEndian.PutUint32(raw[12:16], 1)
	for off := 16; off+3 < len(raw); off += 4 {
		raw[off], raw[off+1], raw[off+2], raw[off+3] = r, g, b, 255
	}
	return raw
}

// CompressRawScreencap now returns the pre-compression protected-screen decision
// so ShellBackend does not need a second DecodeRawScreencap call.
func TestCompressRawScreencapProtectedFields(t *testing.T) {
	black, err := CompressRawScreencap(makeRawScreencap(64, 64, 0, 0, 0), 720, 78)
	if err != nil {
		t.Fatalf("CompressRawScreencap black failed: %v", err)
	}
	if !black.ProtectedScreen || black.ProtectedReason == "" {
		t.Fatalf("expected protected screen on all-black raw frame, got protected=%v reason=%q", black.ProtectedScreen, black.ProtectedReason)
	}
	if _, err := jpeg.Decode(bytes.NewReader(black.JPEG)); err != nil {
		t.Fatalf("protected raw frame still must produce a valid JPEG: %v", err)
	}

	visible, err := CompressRawScreencap(makeRawScreencap(64, 64, 20, 40, 80), 720, 78)
	if err != nil {
		t.Fatalf("CompressRawScreencap visible failed: %v", err)
	}
	if visible.ProtectedScreen || visible.ProtectedReason != "" {
		t.Fatalf("visible frame wrongly marked protected: %+v", visible)
	}

	// Boundary: RGB sum 6 is still blank, sum 7 is not.
	sum6, err := CompressRawScreencap(makeRawScreencap(8, 8, 2, 2, 2), 720, 78)
	if err != nil || !sum6.ProtectedScreen {
		t.Fatalf("RGB sum 6 should be protected: err=%v result=%+v", err, sum6)
	}
	sum7, err := CompressRawScreencap(makeRawScreencap(8, 8, 3, 2, 2), 720, 78)
	if err != nil || sum7.ProtectedScreen {
		t.Fatalf("RGB sum 7 should not be protected: err=%v result=%+v", err, sum7)
	}
}

func TestCompressPNGProtectedFields(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	var buf bytes.Buffer
	if err := png.Encode(&buf, src); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	res, err := CompressPNG(buf.Bytes(), 720, 78)
	if err != nil {
		t.Fatalf("CompressPNG black failed: %v", err)
	}
	if !res.ProtectedScreen || res.ProtectedReason == "" {
		t.Fatalf("expected protected screen on black PNG, got %+v", res)
	}
}
