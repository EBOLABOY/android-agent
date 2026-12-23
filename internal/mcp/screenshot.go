package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"android-agent/internal/backend"
	"android-agent/internal/imgutil"
)

type screenshotRequest struct {
	Width       int
	Quality     int
	Annotate    bool
	DisplayID   int
	Crop        *imgutil.CropRect
	MarkLastTap bool
}

// takeScreenshot captures a display, updates screenshot metadata, and builds
// the standard MCP content blocks (image + metadata text + optional UI nodes).
// It is shared by phone_screenshot and post-action return_state=screenshot.
func (s *Server) takeScreenshot(ctx context.Context, req screenshotRequest) (map[string]any, []map[string]any, error) {
	width := req.Width
	if width <= 0 {
		width = s.cfg.ScreenshotWidth
	}
	quality := req.Quality
	if quality <= 0 {
		quality = s.cfg.ScreenshotJPEGQuality
	}
	var marker *imgutil.TapMarker
	if req.MarkLastTap {
		marker = s.lastTapMarker(req.DisplayID)
	}
	res, err := s.backend.ScreenshotWithOptions(ctx, backend.ScreenshotOptions{
		TargetWidth: width,
		Quality:     quality,
		Crop:        req.Crop,
		Annotate:    req.Annotate,
		DisplayID:   req.DisplayID,
		TapMarker:   marker,
	})
	if err != nil {
		return nil, nil, err
	}
	cropW, cropH := res.CropWidth, res.CropHeight
	if cropW <= 0 {
		cropW = res.OrigWidth
	}
	if cropH <= 0 {
		cropH = res.OrigHeight
	}
	if res.OrigWidth > 0 && res.OrigHeight > 0 && res.Width > 0 && res.Height > 0 {
		st := s.backend.DeviceState(ctx)
		s.shotMu.Lock()
		s.lastShot[req.DisplayID] = screenshotMeta{
			origWidth:   res.OrigWidth,
			origHeight:  res.OrigHeight,
			cropX:       res.CropX,
			cropY:       res.CropY,
			cropWidth:   cropW,
			cropHeight:  cropH,
			width:       res.Width,
			height:      res.Height,
			capturedAt:  time.Now(),
			rotation:    st.Rotation,
			rotationSet: true,
		}
		s.shotMu.Unlock()
	}
	scaleX, scaleY := 1.0, 1.0
	if res.Width > 0 && cropW > 0 {
		scaleX = float64(cropW) / float64(res.Width)
	}
	if res.Height > 0 && cropH > 0 {
		scaleY = float64(cropH) / float64(res.Height)
	}
	jpegDigest := sha256.Sum256(res.JPEG)
	metaObj := map[string]any{
		"display_id":      req.DisplayID,
		"screen_width":    res.OrigWidth,
		"screen_height":   res.OrigHeight,
		"image_width":     res.Width,
		"image_height":    res.Height,
		"jpeg_bytes":      len(res.JPEG),
		"quality":         quality,
		"capture_method":  res.CaptureMethod,
		"elapsed_ms":      res.ElapsedMs,
		"scale_x":         scaleX,
		"scale_y":         scaleY,
		"annotated":       req.Annotate,
		"annotated_count": res.AnnotatedCount,
		"mark_last_tap":   req.MarkLastTap,
		"tap_marked":      res.TapMarked,
		"jpeg_sha256":     hex.EncodeToString(jpegDigest[:]),
	}
	if marker != nil {
		metaObj["last_tap"] = map[string]int{"x": marker.X, "y": marker.Y}
	}
	if req.Crop != nil {
		metaObj["crop"] = [4]int{res.CropX, res.CropY, res.CropX + cropW, res.CropY + cropH}
	}
	protected := imgutil.ProtectedScreenResult{
		Protected:        res.ProtectedScreen,
		NeedUserTakeover: res.ProtectedScreen,
	}
	if res.ProtectedScreen {
		protected.Reason = res.ProtectedReason
		if protected.Reason == "" {
			protected.Reason = "raw captured frame is entirely black (possible secure/FLAG_SECURE window); ask the user to take over"
		}
		protected.GridBlackSamples = 32 * 32
	} else if marker == nil && !req.Annotate {
		// Legacy/fake backends may not populate ProtectedScreen; fall back to
		// sampling the JPEG when no overlay could mask a secure frame.
		protected = imgutil.DetectProtectedScreenJPEG(res.JPEG)
	}
	metaObj["protected_screen"] = protected.Protected
	metaObj["need_user_takeover"] = protected.NeedUserTakeover
	if protected.Reason != "" {
		metaObj["protected_reason"] = protected.Reason
	}
	if protected.GridBlackSamples > 0 {
		metaObj["grid_black_samples"] = protected.GridBlackSamples
	}
	meta, _ := json.Marshal(metaObj)
	if protected.Protected {
		s.resetLoopGuard(req.DisplayID)
		content := []map[string]any{
			{"type": "text", "text": string(meta)},
			{"type": "text", "text": "PROTECTED_SCREEN: the capture is entirely black or blocked by a secure window. Stop automation and ask the user to take over."},
		}
		return metaObj, content, nil
	}
	content := []map[string]any{
		{
			"type":     "image",
			"data":     base64.StdEncoding.EncodeToString(res.JPEG),
			"mimeType": "image/jpeg",
		},
		{
			"type": "text",
			"text": string(meta),
		},
	}
	if req.Annotate && strings.TrimSpace(res.UITreeText) != "" {
		content = append(content, map[string]any{
			"type": "text",
			"text": "UI Nodes (matched to numbered boxes on image):\n" + res.UITreeText,
		})
	}
	return metaObj, content, nil
}
