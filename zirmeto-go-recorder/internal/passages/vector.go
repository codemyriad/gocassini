package passages

import (
	"math"

	"zirmeto-nc/internal/topics"
)

type Codes [256]int8

func Quantize(row []float32) *Codes {
	if len(row) != topics.Dimensions {
		return nil
	}
	var peak float64
	for i, v := range row {
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil
		}
		if i < 256 {
			peak = max(peak, math.Abs(f))
		}
	}
	if peak == 0 {
		return nil
	}
	var c Codes
	for i := range c {
		c[i] = int8(math.Round(127 * float64(row[i]) / peak))
	}
	return &c
}

func cosine(a, b *Codes) float64 {
	dot, aa, bb := products(a, b)
	return float64(dot) / math.Sqrt(float64(aa)*float64(bb))
}
