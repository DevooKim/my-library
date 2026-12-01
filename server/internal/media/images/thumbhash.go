package images

import (
	"image"
	"math"
)

// thumbHash encodes an opaque image of at most 100x100 pixels. It follows the
// reference ThumbHash algorithm (without the alpha channel).
func thumbHash(img *image.RGBA) []byte {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	n := w * h
	l, p, q := make([]float64, n), make([]float64, n), make([]float64, n)
	for i := 0; i < n; i++ {
		px := img.Pix[(i/w)*img.Stride+(i%w)*4:]
		r, g, b := float64(px[0])/255, float64(px[1])/255, float64(px[2])/255
		l[i] = (r + g + b) / 3
		p[i] = (r+g)/2 - b
		q[i] = r - g
	}
	m := max(w, h)
	lx := max(1, int(math.Round(7*float64(w)/float64(m))))
	ly := max(1, int(math.Round(7*float64(h)/float64(m))))
	lDC, lAC, lScale := thumbChannel(l, w, h, max(3, lx), max(3, ly))
	pDC, pAC, pScale := thumbChannel(p, w, h, 3, 3)
	qDC, qAC, qScale := thumbChannel(q, w, h, 3, 3)

	landscape := w > h
	header24 := int(math.Round(63*lDC)) | int(math.Round(31.5+31.5*pDC))<<6 |
		int(math.Round(31.5+31.5*qDC))<<12 | int(math.Round(31*lScale))<<18
	lSide := lx
	if landscape {
		lSide = ly
	}
	header16 := lSide | int(math.Round(63*pScale))<<3 | int(math.Round(63*qScale))<<9
	if landscape {
		header16 |= 1 << 15
	}
	acCount := len(lAC) + len(pAC) + len(qAC)
	hash := make([]byte, 5+(acCount+1)/2)
	hash[0], hash[1], hash[2] = byte(header24), byte(header24>>8), byte(header24>>16)
	hash[3], hash[4] = byte(header16), byte(header16>>8)
	idx := 0
	for _, ac := range [][]float64{lAC, pAC, qAC} {
		for _, f := range ac {
			hash[5+idx>>1] |= byte(int(math.Round(15*f)) << ((idx & 1) << 2))
			idx++
		}
	}
	return hash
}

func thumbChannel(ch []float64, w, h, nx, ny int) (dc float64, ac []float64, scale float64) {
	fx := make([]float64, w)
	for cy := 0; cy < ny; cy++ {
		for cx := 0; cx*ny < nx*(ny-cy); cx++ {
			for x := 0; x < w; x++ {
				fx[x] = math.Cos(math.Pi / float64(w) * float64(cx) * (float64(x) + 0.5))
			}
			var f float64
			for y := 0; y < h; y++ {
				fy := math.Cos(math.Pi / float64(h) * float64(cy) * (float64(y) + 0.5))
				for x := 0; x < w; x++ {
					f += ch[x+y*w] * fx[x] * fy
				}
			}
			f /= float64(w * h)
			if cx > 0 || cy > 0 {
				ac = append(ac, f)
				scale = math.Max(scale, math.Abs(f))
			} else {
				dc = f
			}
		}
	}
	if scale > 0 {
		for i := range ac {
			ac[i] = 0.5 + 0.5/scale*ac[i]
		}
	}
	return dc, ac, scale
}
