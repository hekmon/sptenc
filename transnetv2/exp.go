package transnetv2

import "math"

// sigmoid returns 1/(1+e^-z) computed in float64 and rounded to float32, the exponential by exp.
func sigmoid(z float32) float32 {
	return float32(1 / (1 + exp(-float64(z))))
}

// exp returns e^x: the pure Go implementation of the standard library (math/exp.go, from FreeBSD's
// e_exp.c), with every product that is then added or subtracted rounded first by an explicit
// conversion. math.Exp has assembly implementations on amd64 and arm64 (math/exp_asm.go), and its
// Go code is itself open to the compiler's fusion of multiply-adds: neither is sure to give the
// same bits on every platform (see WHY EVERY PRODUCT IS ROUNDED BEFORE IT IS ADDED in the package
// documentation). math.Ldexp is Go code on every platform but s390x (math/stubs.go), operations on
// the bits of its argument and a product by a power of two added to nothing (math/ldexp.go).
func exp(x float64) float64 {
	const (
		ln2Hi = 6.93147180369123816490e-01
		ln2Lo = 1.90821492927058770002e-10
		log2e = 1.44269504088896338700e+00

		overflow  = 7.09782712893383973096e+02
		underflow = -7.45133219101941108420e+02
		nearZero  = 1.0 / (1 << 28) // 2**-28
	)
	// special cases
	switch {
	case math.IsNaN(x):
		return x
	case x > overflow: // handles case where x is +∞
		return math.Inf(1)
	case x < underflow: // handles case where x is -∞
		return 0
	case -nearZero < x && x < nearZero:
		return 1 + x
	}
	// reduce; computed as r = hi - lo for extra precision.
	var k int
	switch {
	case x < 0:
		k = int(float64(log2e*x) - 0.5)
	case x > 0:
		k = int(float64(log2e*x) + 0.5)
	}
	hi := x - float64(float64(k)*ln2Hi)
	lo := float64(float64(k) * ln2Lo)
	return expmulti(hi, lo, k)
}

// expmulti returns e^r * 2^k where r = hi - lo and |r| <= ln(2)/2 (math/exp.go's).
func expmulti(hi, lo float64, k int) float64 {
	const (
		p1 = 1.66666666666666657415e-01  /* 0x3FC55555; 0x55555555 */
		p2 = -2.77777777770155933842e-03 /* 0xBF66C16C; 0x16BEBD93 */
		p3 = 6.61375632143793436117e-05  /* 0x3F11566A; 0xAF25DE2C */
		p4 = -1.65339022054652515390e-06 /* 0xBEBBBD41; 0xC5D26BF1 */
		p5 = 4.13813679705723846039e-08  /* 0x3E663769; 0x72BEA4D0 */
	)
	r := hi - lo
	t := float64(r * r)
	// c := r - t*(p1+t*(p2+t*(p3+t*(p4+t*p5)))), each product rounded before its sum
	poly := p4 + float64(t*p5)
	poly = p3 + float64(t*poly)
	poly = p2 + float64(t*poly)
	poly = p1 + float64(t*poly)
	c := r - float64(t*poly)
	y := 1 - ((lo - float64(r*c)/(2-c)) - hi)
	return math.Ldexp(y, k)
}
