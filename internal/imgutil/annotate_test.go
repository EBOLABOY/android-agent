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
