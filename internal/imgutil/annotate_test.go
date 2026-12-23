package imgutil

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

func TestProcessImageCropAndAnnotations(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 1080, 2400))
	for i := 0; i < len(src.Pix); i += 4 {
		src.Pix[i] = 240
		src.Pix[i+1] = 240
		src.Pix[i+2] = 240
		src.Pix[i+3] = 255
	}

	boxes := []AnnotationBox{
		{ID: 1, Bounds: [4]int{100, 200, 500, 360}},
		{ID: 12, Bounds: [4]int{520, 200, 980, 360}},
		{ID: 99, Bounds: [4]int{100, 1800, 500, 2000}}, // outside crop below
	}

	// 1. Full annotated image scaled to width 540
	res, err := ProcessImage(src, ProcessOptions{
		TargetWidth: 540,
		Quality:     75,
		Annotations: boxes,
	})
	if err != nil {
		t.Fatalf("ProcessImage full annotated failed: %v", err)
	}
	if res.Width != 540 || res.Height != 1200 || res.AnnotatedCount != 3 {
		t.Fatalf("unexpected full result: %+v", res)
	}
	dec, err := jpeg.Decode(bytes.NewReader(res.JPEG))
	if err != nil {
		t.Fatalf("decode jpeg: %v", err)
	}
	if dec.Bounds().Dx() != 540 || dec.Bounds().Dy() != 1200 {
		t.Fatalf("decoded bounds mismatch: %v", dec.Bounds())
	}

	// 2. Cropped region [0, 100, 1080, 500] should include only 2 boxes (IDs 1 and 12)
	cropped, err := ProcessImage(src, ProcessOptions{
		TargetWidth: 540,
		Quality:     75,
		Crop:        &CropRect{X1: 0, Y1: 100, X2: 1080, Y2: 500},
		Annotations: boxes,
	})
	if err != nil {
		t.Fatalf("ProcessImage cropped failed: %v", err)
	}
	if cropped.CropY != 100 || cropped.CropWidth != 1080 || cropped.CropHeight != 400 {
		t.Fatalf("unexpected crop metadata: %+v", cropped)
	}
	if cropped.Width != 540 || cropped.Height != 200 {
		t.Fatalf("unexpected cropped output dims: %dx%d", cropped.Width, cropped.Height)
	}
	if cropped.AnnotatedCount != 2 {
		t.Fatalf("expected 2 boxes inside crop, got %d", cropped.AnnotatedCount)
	}

	// Verify colored outline pixels were actually rendered onto the canvas
	canvas := image.NewRGBA(image.Rect(0, 0, 200, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 200; x++ {
			canvas.SetRGBA(x, y, color.RGBA{R: 0, G: 0, B: 0, A: 255})
		}
	}
	n := DrawAnnotations(canvas, []AnnotationBox{{ID: 7, Bounds: [4]int{20, 40, 120, 100}}}, 0, 0, 1, 1)
	if n != 1 {
		t.Fatalf("expected 1 annotation drawn, got %d", n)
	}
	// Border pixel at (20, 40) must match first palette color (red)
	got := canvas.RGBAAt(20, 40)
	if got != somPalette[0] {
		t.Fatalf("expected palette color %v at border, got %v", somPalette[0], got)
	}
}

func solidTestImage(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func decodeTestJPEG(t *testing.T, data []byte) image.Image {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode jpeg: %v", err)
	}
	return img
}

// isTapReddish reports whether c looks like the light red tap crosshair (tolerant of
// JPEG chroma subsampling and blending).
func isTapReddish(c color.RGBA) bool {
	return int(c.R) >= 180 && int(c.R)-int(c.G) >= 35 && int(c.R)-int(c.B) >= 35
}

func absDiff8(a, b uint8) int {
	d := int(a) - int(b)
	if d < 0 {
		d = -d
	}
	return d
}

// diffBBox returns the bounding box of pixels whose channel difference exceeds threshold.
func diffBBox(a, b image.Image, threshold int) (minX, minY, maxX, maxY, count int, ok bool) {
	bb := a.Bounds()
	minX, minY = bb.Max.X, bb.Max.Y
	maxX, maxY = -1, -1
	for y := bb.Min.Y; y < bb.Max.Y; y++ {
		for x := bb.Min.X; x < bb.Max.X; x++ {
			ar, ag, ab, _ := a.At(x, y).RGBA()
			br, bg, bb2, _ := b.At(x, y).RGBA()
			d := absDiff8(uint8(ar>>8), uint8(br>>8))
			if v := absDiff8(uint8(ag>>8), uint8(bg>>8)); v > d {
				d = v
			}
			if v := absDiff8(uint8(ab>>8), uint8(bb2>>8)); v > d {
				d = v
			}
			if d <= threshold {
				continue
			}
			count++
			if x < minX {
				minX = x
			}
			if y < minY {
				minY = y
			}
			if x > maxX {
				maxX = x
			}
			if y > maxY {
				maxY = y
			}
		}
	}
	return minX, minY, maxX, maxY, count, count > 0
}

func TestProcessImageWithoutTapMarkerIsByteIdentical(t *testing.T) {
	src := solidTestImage(400, 800, color.RGBA{R: 235, G: 235, B: 235, A: 255})
	boxes := []AnnotationBox{{ID: 1, Bounds: [4]int{20, 40, 120, 100}}}

	basePlain, err := ProcessImage(src, ProcessOptions{TargetWidth: 200, Quality: 90})
	if err != nil {
		t.Fatalf("baseline plain: %v", err)
	}
	nilMarker, err := ProcessImage(src, ProcessOptions{TargetWidth: 200, Quality: 90, TapMarker: nil})
	if err != nil {
		t.Fatalf("nil marker: %v", err)
	}
	if nilMarker.TapMarked {
		t.Fatalf("nil marker must not set TapMarked")
	}
	if !bytes.Equal(basePlain.JPEG, nilMarker.JPEG) {
		t.Fatalf("nil TapMarker changed the encoded output")
	}

	invisible, err := ProcessImage(src, ProcessOptions{
		TargetWidth: 200, Quality: 90,
		TapMarker: &TapMarker{X: 200, Y: 400, Visible: false},
	})
	if err != nil {
		t.Fatalf("invisible marker: %v", err)
	}
	if invisible.TapMarked {
		t.Fatalf("invisible marker must not set TapMarked")
	}
	if !bytes.Equal(basePlain.JPEG, invisible.JPEG) {
		t.Fatalf("invisible TapMarker changed the encoded output")
	}

	baseAnn, err := ProcessImage(src, ProcessOptions{TargetWidth: 200, Quality: 90, Annotations: boxes})
	if err != nil {
		t.Fatalf("baseline annotated: %v", err)
	}
	annInvisible, err := ProcessImage(src, ProcessOptions{
		TargetWidth: 200, Quality: 90, Annotations: boxes,
		TapMarker: &TapMarker{X: 100, Y: 200, Visible: false},
	})
	if err != nil {
		t.Fatalf("annotated invisible marker: %v", err)
	}
	if annInvisible.TapMarked || annInvisible.AnnotatedCount != baseAnn.AnnotatedCount {
		t.Fatalf("invisible marker changed annotation metadata: %+v", annInvisible)
	}
	if !bytes.Equal(baseAnn.JPEG, annInvisible.JPEG) {
		t.Fatalf("invisible TapMarker changed annotated output")
	}
}

func TestProcessImageTapMarkerScaledMapping(t *testing.T) {
	src := solidTestImage(400, 800, color.RGBA{R: 235, G: 235, B: 235, A: 255})
	base, err := ProcessImage(src, ProcessOptions{TargetWidth: 200, Quality: 100})
	if err != nil {
		t.Fatalf("baseline: %v", err)
	}
	// Physical (200, 400) -> output (100, 200) at 0.5 scale.
	res, err := ProcessImage(src, ProcessOptions{
		TargetWidth: 200, Quality: 100,
		TapMarker: &TapMarker{X: 200, Y: 400, Visible: true},
	})
	if err != nil {
		t.Fatalf("marker: %v", err)
	}
	if !res.TapMarked {
		t.Fatalf("expected TapMarked=true for visible in-bounds marker")
	}
	if res.Width != 200 || res.Height != 400 || res.AnnotatedCount != 0 {
		t.Fatalf("unexpected metadata: %+v", res)
	}
	baseImg := decodeTestJPEG(t, base.JPEG)
	gotImg := decodeTestJPEG(t, res.JPEG)

	// Center and short arm pixels (near the mapped coordinate) must be light red.
	for _, p := range [][2]int{{100, 200}, {101, 200}, {100, 201}, {90, 200}, {100, 190}} {
		c := color.RGBAModel.Convert(gotImg.At(p[0], p[1])).(color.RGBA)
		if !isTapReddish(c) {
			t.Fatalf("expected light red crosshair at %v, got %v", p, c)
		}
	}
	// Outside the short arms the original background must remain visible.
	for _, p := range [][2]int{{100 - tapMarkerArm - 6, 200}, {100 + tapMarkerArm + 6, 200}, {100, 200 + tapMarkerArm + 6}} {
		c := color.RGBAModel.Convert(gotImg.At(p[0], p[1])).(color.RGBA)
		if int(c.R)-int(c.G) > 25 || int(c.R)-int(c.B) > 25 {
			t.Fatalf("crosshair leaked beyond its short arms at %v: %v", p, c)
		}
	}

	// All changed pixels must be localized around the mapped tap coordinate.
	minX, minY, maxX, maxY, n, ok := diffBBox(baseImg, gotImg, 30)
	if !ok {
		t.Fatalf("marker produced no visible pixel differences")
	}
	margin := 14 // JPEG MCU/chroma bleed beyond the 12px arms
	if minX < 100-tapMarkerArm-margin || maxX > 100+tapMarkerArm+tapMarkerThickness+margin ||
		minY < 200-tapMarkerArm-margin || maxY > 200+tapMarkerArm+tapMarkerThickness+margin {
		t.Fatalf("marker diff bbox [%d,%d,%d,%d] (%d px) not localized around mapped (100,200)", minX, minY, maxX, maxY, n)
	}
}

func TestProcessImageTapMarkerCropAndScale(t *testing.T) {
	src := solidTestImage(400, 800, color.RGBA{R: 235, G: 235, B: 235, A: 255})
	crop := &CropRect{X1: 100, Y1: 200, X2: 300, Y2: 600} // 200x400 -> 100x200 at TargetWidth 100
	base, err := ProcessImage(src, ProcessOptions{TargetWidth: 100, Quality: 100, Crop: crop})
	if err != nil {
		t.Fatalf("baseline cropped: %v", err)
	}
	res, err := ProcessImage(src, ProcessOptions{
		TargetWidth: 100, Quality: 100, Crop: crop,
		TapMarker: &TapMarker{X: 200, Y: 300, Visible: true}, // -> ((200-100)*.5, (300-200)*.5) = (50,50)
	})
	if err != nil {
		t.Fatalf("cropped marker: %v", err)
	}
	if !res.TapMarked {
		t.Fatalf("expected TapMarked=true inside crop")
	}
	if res.CropX != 100 || res.CropY != 200 || res.CropWidth != 200 || res.CropHeight != 400 || res.Width != 100 || res.Height != 200 {
		t.Fatalf("unexpected crop metadata: %+v", res)
	}
	baseImg := decodeTestJPEG(t, base.JPEG)
	gotImg := decodeTestJPEG(t, res.JPEG)
	c := color.RGBAModel.Convert(gotImg.At(50, 50)).(color.RGBA)
	if !isTapReddish(c) {
		t.Fatalf("expected light red crosshair at mapped (50,50), got %v", c)
	}
	for _, p := range [][2]int{{42, 50}, {50, 42}, {58, 50}, {50, 58}} {
		c := color.RGBAModel.Convert(gotImg.At(p[0], p[1])).(color.RGBA)
		if !isTapReddish(c) {
			t.Fatalf("expected crosshair arm at %v, got %v", p, c)
		}
	}
	minX, minY, maxX, maxY, n, ok := diffBBox(baseImg, gotImg, 30)
	if !ok {
		t.Fatalf("cropped marker produced no visible pixel differences")
	}
	margin := 14
	if minX < 50-tapMarkerArm-margin || maxX > 50+tapMarkerArm+tapMarkerThickness+margin ||
		minY < 50-tapMarkerArm-margin || maxY > 50+tapMarkerArm+tapMarkerThickness+margin {
		t.Fatalf("cropped marker diff bbox [%d,%d,%d,%d] (%d px) not localized around mapped (50,50)", minX, minY, maxX, maxY, n)
	}

	// Physical points outside the crop must not draw, even when rounding could land on an
	// edge pixel; output stays byte-identical to the no-marker baseline.
	for _, m := range []TapMarker{
		{X: 99, Y: 300, Visible: true},  // left of crop
		{X: 300, Y: 300, Visible: true}, // right edge, exclusive
		{X: 200, Y: 199, Visible: true}, // above crop
		{X: 200, Y: 600, Visible: true}, // bottom edge, exclusive
	} {
		out, err := ProcessImage(src, ProcessOptions{TargetWidth: 100, Quality: 100, Crop: crop, TapMarker: &m})
		if err != nil {
			t.Fatalf("out-of-crop marker %+v: %v", m, err)
		}
		if out.TapMarked {
			t.Fatalf("marker %+v outside crop must not set TapMarked", m)
		}
		if !bytes.Equal(base.JPEG, out.JPEG) {
			t.Fatalf("marker %+v outside crop changed output bytes", m)
		}
	}
}

func TestProcessImageTapMarkerAtCropEdges(t *testing.T) {
	src := solidTestImage(400, 800, color.RGBA{R: 235, G: 235, B: 235, A: 255})
	crop := &CropRect{X1: 100, Y1: 200, X2: 300, Y2: 600}

	// Top-left physical crop pixel maps to output (0,0).
	topLeft, err := ProcessImage(src, ProcessOptions{
		TargetWidth: 100, Quality: 100, Crop: crop,
		TapMarker: &TapMarker{X: 100, Y: 200, Visible: true},
	})
	if err != nil {
		t.Fatalf("top-left marker: %v", err)
	}
	if !topLeft.TapMarked {
		t.Fatalf("marker at crop origin should be drawn")
	}
	c := color.RGBAModel.Convert(decodeTestJPEG(t, topLeft.JPEG).At(0, 0)).(color.RGBA)
	if !isTapReddish(c) {
		t.Fatalf("expected crosshair at output (0,0), got %v", c)
	}

	// Last physical crop pixel maps to (99, 199) after rounding and is clamped in-bounds.
	bottomRight, err := ProcessImage(src, ProcessOptions{
		TargetWidth: 100, Quality: 100, Crop: crop,
		TapMarker: &TapMarker{X: 299, Y: 599, Visible: true},
	})
	if err != nil {
		t.Fatalf("bottom-right marker: %v", err)
	}
	if !bottomRight.TapMarked {
		t.Fatalf("marker at last crop pixel should be drawn")
	}
	c = color.RGBAModel.Convert(decodeTestJPEG(t, bottomRight.JPEG).At(99, 199)).(color.RGBA)
	if !isTapReddish(c) {
		t.Fatalf("expected crosshair at clamped output (99,199), got %v", c)
	}
}

func TestProcessImageTapMarkerDrawnOnTopOfAnnotations(t *testing.T) {
	src := solidTestImage(400, 400, color.RGBA{R: 235, G: 235, B: 235, A: 255})
	boxes := []AnnotationBox{{ID: 1, Bounds: [4]int{20, 40, 120, 100}}}
	annOnly, err := ProcessImage(src, ProcessOptions{Quality: 100, Annotations: boxes})
	if err != nil {
		t.Fatalf("annotation only: %v", err)
	}
	both, err := ProcessImage(src, ProcessOptions{
		Quality: 100, Annotations: boxes,
		TapMarker: &TapMarker{X: 20, Y: 40, Visible: true}, // exactly on the box's top-left border
	})
	if err != nil {
		t.Fatalf("annotation + marker: %v", err)
	}
	if !both.TapMarked || both.AnnotatedCount != 1 {
		t.Fatalf("expected both marker and annotation to be drawn: %+v", both)
	}
	annColor := color.RGBAModel.Convert(decodeTestJPEG(t, annOnly.JPEG).At(20, 40)).(color.RGBA)
	bothColor := color.RGBAModel.Convert(decodeTestJPEG(t, both.JPEG).At(20, 40)).(color.RGBA)
	// Palette red is (239,68,68); the light red tap marker is (255,100,100). If the marker
	// is drawn last the pixel is markedly lighter (higher G/B).
	if int(bothColor.G) <= int(annColor.G)+15 || int(bothColor.B) <= int(annColor.B)+15 {
		t.Fatalf("expected tap marker drawn over annotation border: ann-only=%v both=%v", annColor, bothColor)
	}
	if !isTapReddish(bothColor) {
		t.Fatalf("expected light red marker on top of annotation, got %v", bothColor)
	}
}

func TestDrawTapCrosshairGeometryAndClipping(t *testing.T) {
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	img := solidTestImage(60, 60, white)
	drawTapCrosshair(img, 30, 30)
	red := tapMarkerColor
	for _, p := range [][2]int{
		{30, 30}, {31, 30}, {30, 31}, {31, 31},
		{30 - tapMarkerArm, 30}, {30 + tapMarkerArm + tapMarkerThickness - 1, 30},
		{30, 30 - tapMarkerArm}, {30, 30 + tapMarkerArm + tapMarkerThickness - 1},
	} {
		if got := img.RGBAAt(p[0], p[1]); got != red {
			t.Fatalf("expected marker color at %v, got %v", p, got)
		}
	}
	for _, p := range [][2]int{
		{30 - tapMarkerArm - 1, 30}, {30 + tapMarkerArm + tapMarkerThickness, 30},
		{30, 30 - tapMarkerArm - 1}, {30, 30 + tapMarkerArm + tapMarkerThickness},
		{30 - 3, 30 - 3}, {30 + 5, 30 + 5},
	} {
		if got := img.RGBAAt(p[0], p[1]); got != white {
			t.Fatalf("expected background at %v, got %v", p, got)
		}
	}

	// Clipped at all four borders: must not panic or wrap around.
	img2 := solidTestImage(20, 20, white)
	drawTapCrosshair(img2, 0, 0)
	drawTapCrosshair(img2, 19, 19)
	drawTapCrosshair(img2, -50, -50)
	drawTapCrosshair(img2, 500, 500)
	if img2.RGBAAt(0, 0) != red || img2.RGBAAt(19, 19) != red {
		t.Fatalf("expected clipped crosshairs at corners to still color their visible centers")
	}
}
