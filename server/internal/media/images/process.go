package images

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg" // registers the decoder; encoding is in store.go
	"math"
)

type imageSource = image.Image

type box struct{ w, h int }

var (
	posterBox   = box{600, 900}
	backdropBox = box{1280, 720}
	logoBox     = box{184, 184}
)

// flatten converts to opaque RGBA, compositing transparency onto white.
func flatten(src image.Image) *image.RGBA {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Over)
	return dst
}

type weight struct {
	start int
	w     []float32
}

// axisWeights maps each destination index to a fractional box of source pixels.
func axisWeights(srcN, dstN int) []weight {
	out := make([]weight, dstN)
	scale := float64(srcN) / float64(dstN)
	for i := range out {
		lo, hi := float64(i)*scale, float64(i+1)*scale
		first, last := int(math.Floor(lo)), int(math.Ceil(hi))
		if last > srcN {
			last = srcN
		}
		ws := make([]float32, 0, last-first)
		var sum float64
		for s := first; s < last; s++ {
			c := math.Min(hi, float64(s+1)) - math.Max(lo, float64(s))
			sum += c
			ws = append(ws, float32(c))
		}
		for k := range ws {
			ws[k] = float32(float64(ws[k]) / sum)
		}
		out[i] = weight{first, ws}
	}
	return out
}

// resizeFit shrinks src to fit the box with area averaging. It never upscales.
func resizeFit(src *image.RGBA, maxW, maxH int) *image.RGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	scale := math.Min(1, math.Min(float64(maxW)/float64(w), float64(maxH)/float64(h)))
	if scale == 1 {
		return src
	}
	dw := max(1, int(math.Round(float64(w)*scale)))
	dh := max(1, int(math.Round(float64(h)*scale)))
	xs, ys := axisWeights(w, dw), axisWeights(h, dh)
	tmp := make([]float32, dw*h*3)
	for y := 0; y < h; y++ {
		row := src.Pix[y*src.Stride:]
		for x, wt := range xs {
			var r, g, b float32
			for k, c := range wt.w {
				p := row[(wt.start+k)*4:]
				r += c * float32(p[0])
				g += c * float32(p[1])
				b += c * float32(p[2])
			}
			o := (y*dw + x) * 3
			tmp[o], tmp[o+1], tmp[o+2] = r, g, b
		}
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y, wt := range ys {
		for x := 0; x < dw; x++ {
			var r, g, b float32
			for k, c := range wt.w {
				o := ((wt.start+k)*dw + x) * 3
				r += c * tmp[o]
				g += c * tmp[o+1]
				b += c * tmp[o+2]
			}
			p := dst.Pix[y*dst.Stride+x*4:]
			p[0], p[1], p[2], p[3] = clamp8(r), clamp8(g), clamp8(b), 255
		}
	}
	return dst
}

func clamp8(v float32) uint8 {
	switch {
	case v <= 0:
		return 0
	case v >= 255:
		return 255
	}
	return uint8(v + 0.5)
}

// dominantColor picks the most saturated popular colour from a small image so
// that mostly-white or mostly-black artwork still gets a usable accent.
func dominantColor(img *image.RGBA) string {
	type bucket struct {
		n       int
		r, g, b int
	}
	var buckets [4096]bucket
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			p := img.Pix[(y-b.Min.Y)*img.Stride+(x-b.Min.X)*4:]
			i := int(p[0]>>4)<<8 | int(p[1]>>4)<<4 | int(p[2]>>4)
			bk := &buckets[i]
			bk.n++
			bk.r += int(p[0])
			bk.g += int(p[1])
			bk.b += int(p[2])
		}
	}
	best, bestScore := -1, -1.0
	for i, bk := range buckets {
		if bk.n == 0 {
			continue
		}
		r, g, bl := float64(bk.r)/float64(bk.n), float64(bk.g)/float64(bk.n), float64(bk.b)/float64(bk.n)
		hi, lo := math.Max(r, math.Max(g, bl)), math.Min(r, math.Min(g, bl))
		sat := 0.0
		if hi > 0 {
			sat = (hi - lo) / hi
		}
		score := float64(bk.n) * (0.15 + sat)
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	if best < 0 {
		return "#000000"
	}
	bk := buckets[best]
	return fmt.Sprintf("#%02x%02x%02x", bk.r/bk.n, bk.g/bk.n, bk.b/bk.n)
}
