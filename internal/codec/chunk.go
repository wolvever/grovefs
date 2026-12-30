package codec

// GearTable is the deterministic rolling hash lookup table shared by the SDK
// and server chunkers so client-side negotiation matches server recipes exactly.
var GearTable = func() (g [256]uint64) {
	x := uint64(0x61c8864680b583eb)
	for i := range g {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		g[i] = x
	}
	return
}()
