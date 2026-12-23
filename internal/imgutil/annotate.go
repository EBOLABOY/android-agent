package imgutil

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"strconv"
)

// AnnotationBox defines a physical-coordinate UI bounding box to draw as a Set-of-Mark overlay.
type AnnotationBox struct {
	ID     int
	Bounds [4]int // [left, top, right, bottom] in original image coordinates
}

// CropRect defines a physical-coordinate crop region [x1, y1, x2, y2].
type CropRect struct {
	X1, Y1, X2, Y2 int
}

// TapMarker defines a physical-coordinate tap location to highlight with a light red
// crosshair on the processed screenshot. Coordinates are in the original image space,
// before crop/resize; Visible=false disables drawing (and leaves output unchanged).
type TapMarker struct {
	X       int
	Y       int
	Visible bool
}

// ProcessOptions controls optional cropping, Set-of-Mark overlay, resizing, and JPEG encoding.
type ProcessOptions struct {
	TargetWidth int
	Quality     int
	Crop        *CropRect
	Annotations []AnnotationBox
	TapMarker   *TapMarker
}

// ProcessedImage contains the encoded JPEG and coordinate mapping metadata.
type ProcessedImage struct {
	JPEG           []byte
	OrigWidth      int
	OrigHeight     int
	CropX          int
	CropY          int
	CropWidth      int
	CropHeight     int
	Width          int
	Height         int
	AnnotatedCount int
	TapMarked      bool
}

// High-contrast colorblind-friendly palette for Set-of-Mark boxes.
var somPalette = []color.RGBA{
	{R: 239, G: 68, B: 68, A: 255},  // red
	{R: 14, G: 165, B: 233, A: 255}, // sky
	{R: 16, G: 185, B: 129, A: 255}, // emerald
	{R: 245, G: 158, B: 11, A: 255}, // amber
	{R: 168, G: 85, B: 247, A: 255}, // purple
	{R: 236, G: 72, B: 153, A: 255}, // pink
}

const (
	tapMarkerArm       = 12
	tapMarkerThickness = 2
)

// tapMarkerColor is a light red, distinct from the darker red in somPalette.
var tapMarkerColor = color.RGBA{R: 255, G: 100, B: 100, A: 255}

// 5x7 pixel bitmap font for ASCII digits '0'..'9' (each row is 5 bits MSB..LSB).
var digitFont5x7 = [10][7]uint8{
	{0b01110, 0b10001, 0b10011, 0b10101, 0b11001, 0b10001, 0b01110}, // 0
	{0b00100, 0b01100, 0b00100, 0b00100, 0b00100, 0b00100, 0b01110}, // 1
	{0b01110, 0b10001, 0b00001, 0b00110, 0b01000, 0b10000, 0b11111}, // 2
	{0b11110, 0b00001, 0b00001, 0b01110, 0b00001, 0b00001, 0b11110}, // 3
	{0b00010, 0b00110, 0b01010, 0b10010, 0b11111, 0b00010, 0b00010}, // 4
	{0b11111, 0b10000, 0b11110, 0b00001, 0b00001, 0b10001, 0b01110}, // 5
	{0b00110, 0b01000, 0b10000, 0b11110, 0b10001, 0b10001, 0b01110}, // 6
	{0b11111, 0b00001, 0b00010, 0b00100, 0b01000, 0b01000, 0b01000}, // 7
	{0b01110, 0b10001, 0b10001, 0b01110, 0b10001, 0b10001, 0b01110}, // 8
	{0b01110, 0b10001, 0b10001, 0b01111, 0b00001, 0b00010, 0b01100}, // 9
}

// ProcessImage optionally crops src, scales proportionally to TargetWidth, draws Set-of-Mark
// numbered bounding boxes directly onto the output RGBA buffer, and encodes as JPEG.
func ProcessImage(src image.Image, opts ProcessOptions) (*ProcessedImage, error) {
	if src == nil {
		return nil, errors.New("nil image")
	}
	sb := src.Bounds()
	origW, origH := sb.Dx(), sb.Dy()
	if origW <= 0 || origH <= 0 {
		return nil, fmt.Errorf("invalid image bounds: %dx%d", origW, origH)
	}
	quality := opts.Quality
	if quality <= 0 || quality > 100 {
		quality = 70
	}

	cropX, cropY, cropW, cropH := 0, 0, origW, origH
	workImg := src
	if opts.Crop != nil {
		x1 := clampCoord(opts.Crop.X1, 0, origW-1)
		y1 := clampCoord(opts.Crop.Y1, 0, origH-1)
		x2 := clampCoord(opts.Crop.X2, 1, origW)
		y2 := clampCoord(opts.Crop.Y2, 1, origH)
		if x2 <= x1 || y2 <= y1 {
			return nil, fmt.Errorf("invalid crop rect [%d,%d,%d,%d] for %dx%d", opts.Crop.X1, opts.Crop.Y1, opts.Crop.X2, opts.Crop.Y2, origW, origH)
		}
		cropX, cropY, cropW, cropH = x1, y1, x2-x1, y2-y1
		workImg = subImage(src, image.Rect(sb.Min.X+x1, sb.Min.Y+y1, sb.Min.X+x2, sb.Min.Y+y2))
	}

	dstW, dstH := cropW, cropH
	if opts.TargetWidth > 0 && cropW > opts.TargetWidth {
		dstW = opts.TargetWidth
		dstH = int(math.Round(float64(cropH) * float64(opts.TargetWidth) / float64(cropW)))
		if dstH < 1 {
			dstH = 1
		}
	}

	scaleX := float64(dstW) / float64(cropW)
	scaleY := float64(dstH) / float64(cropH)
	drawMarker := opts.TapMarker != nil && opts.TapMarker.Visible

	var outImg image.Image
	if dstW == cropW && dstH == cropH {
		if len(opts.Annotations) > 0 || drawMarker {
			outImg = cloneToRGBA(workImg)
		} else {
			outImg = workImg
		}
	} else {
		outImg = resizeBilinear(workImg, dstW, dstH)
	}

	annotated := 0
	tapMarked := false
	if len(opts.Annotations) > 0 {
		rgba, ok := outImg.(*image.RGBA)
		if !ok {
			rgba = cloneToRGBA(outImg)
			outImg = rgba
		}
		annotated = DrawAnnotations(rgba, opts.Annotations, cropX, cropY, scaleX, scaleY)
	}
	// The tap marker is drawn last so the crosshair stays visible on top of any
	// Set-of-Mark boxes/badges, after crop and resize mapping.
	if drawMarker {
		rgba, ok := outImg.(*image.RGBA)
		if !ok {
			rgba = cloneToRGBA(outImg)
			outImg = rgba
		}
		tapMarked = drawTapMarker(rgba, opts.TapMarker, cropX, cropY, cropW, cropH, scaleX, scaleY)
	}

	var buf bytes.Buffer
	buf.Grow(64 * 1024)
	if err := jpeg.Encode(&buf, outImg, &jpeg.Options{Quality: quality}); err != nil {
		return nil, fmt.Errorf("encode jpeg: %w", err)
	}
	return &ProcessedImage{
		JPEG:           buf.Bytes(),
		OrigWidth:      origW,
		OrigHeight:     origH,
		CropX:          cropX,
		CropY:          cropY,
		CropWidth:      cropW,
		CropHeight:     cropH,
		Width:          dstW,
		Height:         dstH,
		AnnotatedCount: annotated,
		TapMarked:      tapMarked,
	}, nil
}

// drawTapMarker maps a physical-coordinate TapMarker into dst (respecting crop and scale)
// and draws a short light red crosshair. It returns false without modifying dst when the
// marker is invisible or lies outside the current crop.
func drawTapMarker(dst *image.RGBA, marker *TapMarker, cropX, cropY, cropW, cropH int, scaleX, scaleY float64) bool {
	if dst == nil || marker == nil || !marker.Visible || cropW <= 0 || cropH <= 0 {
		return false
	}
	// Reject points outside the physical crop before rounding; otherwise a coordinate just
	// outside the crop could round onto the first/last output pixel and falsely draw.
	if marker.X < cropX || marker.X >= cropX+cropW || marker.Y < cropY || marker.Y >= cropY+cropH {
		return false
	}
	b := dst.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return false
	}
	mx := int(math.Round(float64(marker.X-cropX) * scaleX))
	my := int(math.Round(float64(marker.Y-cropY) * scaleY))
	mx = clampCoord(mx, 0, w-1)
	my = clampCoord(my, 0, h-1)
	drawTapCrosshair(dst, b.Min.X+mx, b.Min.Y+my)
	return true
}

// drawTapCrosshair renders a short, light red crosshair centered near (x, y).
func drawTapCrosshair(img *image.RGBA, x, y int) {
	for t := 0; t < tapMarkerThickness; t++ {
		drawHLine(img, x-tapMarkerArm, x+tapMarkerArm+tapMarkerThickness-1, y+t, tapMarkerColor)
		drawVLine(img, x+t, y-tapMarkerArm, y+tapMarkerArm+tapMarkerThickness-1, tapMarkerColor)
	}
}

// DrawAnnotations renders Set-of-Mark bounding boxes and numeric badges directly into dst.
func DrawAnnotations(dst *image.RGBA, boxes []AnnotationBox, cropX, cropY int, scaleX, scaleY float64) int {
	if dst == nil || len(boxes) == 0 {
		return 0
	}
	b := dst.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return 0
	}
	count := 0
	for i, box := range boxes {
		if box.ID <= 0 {
			continue
		}
		x1 := int(math.Round(float64(box.Bounds[0]-cropX) * scaleX))
		y1 := int(math.Round(float64(box.Bounds[1]-cropY) * scaleY))
		x2 := int(math.Round(float64(box.Bounds[2]-cropX) * scaleX))
		y2 := int(math.Round(float64(box.Bounds[3]-cropY) * scaleY))

		// Skip boxes completely outside the current viewport/crop
		if x2 <= 0 || y2 <= 0 || x1 >= w || y1 >= h {
			continue
		}
		x1 = clampCoord(x1, 0, w-1)
		y1 = clampCoord(y1, 0, h-1)
		x2 = clampCoord(x2, 0, w-1)
		y2 = clampCoord(y2, 0, h-1)
		if x2-x1 < 4 || y2-y1 < 4 {
			continue
		}

		c := somPalette[i%len(somPalette)]
		drawRectOutline(dst, x1, y1, x2, y2, 2, c)
		drawBadge(dst, x1, y1, strconv.Itoa(box.ID), c)
		count++
	}
	return count
}

func drawRectOutline(img *image.RGBA, x1, y1, x2, y2, thickness int, c color.RGBA) {
	for t := 0; t < thickness; t++ {
		drawHLine(img, x1, x2, y1+t, c)
		drawHLine(img, x1, x2, y2-t, c)
		drawVLine(img, x1+t, y1, y2, c)
		drawVLine(img, x2-t, y1, y2, c)
	}
}

func drawBadge(img *image.RGBA, x, y int, label string, bg color.RGBA) {
	const (
		scale  = 2
		glyphW = 5 * scale
		glyphH = 7 * scale
		gap    = 2
		padX   = 4
		padY   = 3
	)
	badgeW := len(label)*glyphW + (len(label)-1)*gap + padX*2
	badgeH := glyphH + padY*2
	b := img.Bounds()

	bx := x
	by := y - badgeH
	if by < b.Min.Y {
		by = y
	}
	if bx+badgeW > b.Max.X {
		bx = b.Max.X - badgeW
	}
	if bx < b.Min.X {
		bx = b.Min.X
	}
	if by+badgeH > b.Max.Y {
		by = b.Max.Y - badgeH
	}

	fillRect(img, bx, by, bx+badgeW-1, by+badgeH-1, bg)
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	curX := bx + padX
	curY := by + padY
	for i := 0; i < len(label); i++ {
		ch := label[i]
		if ch < '0' || ch > '9' {
			continue
		}
		rows := digitFont5x7[ch-'0']
		for r := 0; r < 7; r++ {
			bits := rows[r]
			for col := 0; col < 5; col++ {
				if (bits & (1 << uint(4-col))) != 0 {
					fillRect(img, curX+col*scale, curY+r*scale, curX+col*scale+scale-1, curY+r*scale+scale-1, white)
				}
			}
		}
		curX += glyphW + gap
	}
}

func fillRect(img *image.RGBA, x1, y1, x2, y2 int, c color.RGBA) {
	b := img.Bounds()
	if x1 < b.Min.X {
		x1 = b.Min.X
	}
	if y1 < b.Min.Y {
		y1 = b.Min.Y
	}
	if x2 >= b.Max.X {
		x2 = b.Max.X - 1
	}
	if y2 >= b.Max.Y {
		y2 = b.Max.Y - 1
	}
	for y := y1; y <= y2; y++ {
		row := (y - img.Rect.Min.Y) * img.Stride
		for x := x1; x <= x2; x++ {
			i := row + (x-img.Rect.Min.X)*4
			img.Pix[i] = c.R
			img.Pix[i+1] = c.G
			img.Pix[i+2] = c.B
			img.Pix[i+3] = c.A
		}
	}
}

func drawHLine(img *image.RGBA, x1, x2, y int, c color.RGBA) {
	b := img.Bounds()
	if y < b.Min.Y || y >= b.Max.Y {
		return
	}
	if x1 < b.Min.X {
		x1 = b.Min.X
	}
	if x2 >= b.Max.X {
		x2 = b.Max.X - 1
	}
	row := (y - img.Rect.Min.Y) * img.Stride
	for x := x1; x <= x2; x++ {
		i := row + (x-img.Rect.Min.X)*4
		img.Pix[i] = c.R
		img.Pix[i+1] = c.G
		img.Pix[i+2] = c.B
		img.Pix[i+3] = c.A
	}
}

func drawVLine(img *image.RGBA, x, y1, y2 int, c color.RGBA) {
	b := img.Bounds()
	if x < b.Min.X || x >= b.Max.X {
		return
	}
	if y1 < b.Min.Y {
		y1 = b.Min.Y
	}
	if y2 >= b.Max.Y {
		y2 = b.Max.Y - 1
	}
	colOff := (x - img.Rect.Min.X) * 4
	for y := y1; y <= y2; y++ {
		i := (y-img.Rect.Min.Y)*img.Stride + colOff
		img.Pix[i] = c.R
		img.Pix[i+1] = c.G
		img.Pix[i+2] = c.B
		img.Pix[i+3] = c.A
	}
}

func subImage(src image.Image, r image.Rectangle) image.Image {
	type subImager interface {
		SubImage(r image.Rectangle) image.Image
	}
	if si, ok := src.(subImager); ok {
		return si.SubImage(r)
	}
	dst := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	for y := 0; y < r.Dy(); y++ {
		for x := 0; x < r.Dx(); x++ {
			dst.Set(x, y, src.At(r.Min.X+x, r.Min.Y+y))
		}
	}
	return dst
}

func cloneToRGBA(src image.Image) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	if rgba, ok := src.(*image.RGBA); ok {
		for y := 0; y < h; y++ {
			srcOff := (b.Min.Y+y-rgba.Rect.Min.Y)*rgba.Stride + (b.Min.X-rgba.Rect.Min.X)*4
			dstOff := y * dst.Stride
			copy(dst.Pix[dstOff:dstOff+w*4], rgba.Pix[srcOff:srcOff+w*4])
		}
		return dst
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dst.Set(x, y, src.At(b.Min.X+x, b.Min.Y+y))
		}
	}
	return dst
}

func clampCoord(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
