//go:build !amd64 && (!arm64 || !cgo)

package passages

func products(a, b *Codes) (dot, aa, bb int32) {
	for i, v := range a {
		x, y := int32(v), int32(b[i])
		dot += x * y
		aa += x * x
		bb += y * y
	}
	return
}
