// Package snowball holds the Snowball 2.1.0 stemmers RediSearch 8.2
// stems text with (its deps/snowball libstemmer), translated to Go from
// the C the Snowball compiler generated for them, and a port of the C
// runtime that code runs on.
//
// Snowball is copyright (c) 2001 Dr Martin Porter, (c) 2002 Richard
// Boulton, (c) 2004-2021 Olly Betts and others, under the BSD 3-clause
// licence; see LICENSE in this directory.
package snowball

import "bytes"

// env is Snowball's SN_env: the word being stemmed (p, of length l), the
// cursor c with its backward limit lb, the slice bra..ket, and the
// stemmer's integer and string variables.
type env struct {
	p        []byte
	c, l, lb int
	bra, ket int
	I        []int
	S        [][]byte
}

// among is an entry of a Snowball among table: a string, the index of the
// longest entry that is a substring of it, the result, and the routine
// that must also succeed.
type among struct {
	sSize      int
	s          []byte
	substringI int
	result     int
	function   func(*env) int
}

func newEnv(word string, sSize, iSize int) *env {
	z := &env{p: []byte(word), I: make([]int, iSize)}
	z.l = len(z.p)
	for i := 0; i < sSize; i++ {
		z.S = append(z.S, []byte{})
	}
	return z
}

func skip_utf8(p []byte, c, limit, n int) int {
	if n < 0 {
		return -1
	}
	for ; n > 0; n-- {
		if c >= limit {
			return -1
		}
		b := p[c]
		c++
		if b >= 0xC0 {
			for c < limit {
				b = p[c]
				if b >= 0xC0 || b < 0x80 {
					break
				}
				c++
			}
		}
	}
	return c
}

func skip_b_utf8(p []byte, c, limit, n int) int {
	if n < 0 {
		return -1
	}
	for ; n > 0; n-- {
		if c <= limit {
			return -1
		}
		c--
		b := p[c]
		if b >= 0x80 {
			for c > limit {
				b = p[c]
				if b >= 0xC0 {
					break
				}
				c--
			}
		}
	}
	return c
}

// getUTF8 decodes the character at c as Snowball does, returning its width
// (0 at l).
func getUTF8(p []byte, c, l int) (w, ch int) {
	if c >= l {
		return 0, 0
	}
	b0 := int(p[c])
	c++
	if b0 < 0xC0 || c == l {
		return 1, b0
	}
	b1 := int(p[c]) & 0x3F
	c++
	if b0 < 0xE0 || c == l {
		return 2, (b0&0x1F)<<6 | b1
	}
	b2 := int(p[c]) & 0x3F
	c++
	if b0 < 0xF0 || c == l {
		return 3, (b0&0xF)<<12 | b1<<6 | b2
	}
	return 4, (b0&0x7)<<18 | b1<<12 | b2<<6 | int(p[c])&0x3F
}

// getBUTF8 decodes the character before c as Snowball does.
func getBUTF8(p []byte, c, lb int) (w, ch int) {
	if c <= lb {
		return 0, 0
	}
	c--
	b := int(p[c])
	if b < 0x80 || c == lb {
		return 1, b
	}
	a := b & 0x3F
	c--
	b = int(p[c])
	if b >= 0xC0 || c == lb {
		return 2, (b&0x1F)<<6 | a
	}
	a |= (b & 0x3F) << 6
	c--
	b = int(p[c])
	if b >= 0xE0 || c == lb {
		return 3, (b&0xF)<<12 | a
	}
	c--
	return 4, (int(p[c])&0x7)<<18 | (b&0x3F)<<12 | a
}

// inGrouping reports whether ch is in the grouping s of characters from
// min to max.
func inGrouping(s []byte, min, max, ch int) bool {
	if ch > max {
		return false
	}
	ch -= min
	if ch < 0 {
		return false
	}
	return s[ch>>3]&(1<<(ch&7)) != 0
}

func in_grouping_U(z *env, s []byte, min, max int, repeat int) int {
	for {
		w, ch := getUTF8(z.p, z.c, z.l)
		if w == 0 {
			return -1
		}
		if !inGrouping(s, min, max, ch) {
			return w
		}
		z.c += w
		if repeat == 0 {
			return 0
		}
	}
}

func in_grouping_b_U(z *env, s []byte, min, max int, repeat int) int {
	for {
		w, ch := getBUTF8(z.p, z.c, z.lb)
		if w == 0 {
			return -1
		}
		if !inGrouping(s, min, max, ch) {
			return w
		}
		z.c -= w
		if repeat == 0 {
			return 0
		}
	}
}

func out_grouping_U(z *env, s []byte, min, max int, repeat int) int {
	for {
		w, ch := getUTF8(z.p, z.c, z.l)
		if w == 0 {
			return -1
		}
		if inGrouping(s, min, max, ch) {
			return w
		}
		z.c += w
		if repeat == 0 {
			return 0
		}
	}
}

func out_grouping_b_U(z *env, s []byte, min, max int, repeat int) int {
	for {
		w, ch := getBUTF8(z.p, z.c, z.lb)
		if w == 0 {
			return -1
		}
		if inGrouping(s, min, max, ch) {
			return w
		}
		z.c -= w
		if repeat == 0 {
			return 0
		}
	}
}

func eq_s(z *env, sSize int, s []byte) int {
	if z.l-z.c < sSize || !bytes.Equal(z.p[z.c:z.c+sSize], s[:sSize]) {
		return 0
	}
	z.c += sSize
	return 1
}

func eq_s_b(z *env, sSize int, s []byte) int {
	if z.c-z.lb < sSize || !bytes.Equal(z.p[z.c-sSize:z.c], s[:sSize]) {
		return 0
	}
	z.c -= sSize
	return 1
}

func eq_v_b(z *env, p []byte) int { return eq_s_b(z, len(p), p) }

func find_among(z *env, v []among, vSize int) int {
	i, j := 0, vSize
	c, l := z.c, z.l
	commonI, commonJ := 0, 0
	firstKeyInspected := false
	for {
		k := i + ((j - i) >> 1)
		diff := 0
		common := min(commonI, commonJ)
		w := &v[k]
		for i2 := common; i2 < w.sSize; i2++ {
			if c+common == l {
				diff = -1
				break
			}
			diff = int(z.p[c+common]) - int(w.s[i2])
			if diff != 0 {
				break
			}
			common++
		}
		if diff < 0 {
			j, commonJ = k, common
		} else {
			i, commonI = k, common
		}
		if j-i <= 1 {
			if i > 0 || j == i || firstKeyInspected {
				break
			}
			firstKeyInspected = true
		}
	}
	for {
		w := &v[i]
		if commonI >= w.sSize {
			z.c = c + w.sSize
			if w.function == nil {
				return w.result
			}
			res := w.function(z)
			z.c = c + w.sSize
			if res != 0 {
				return w.result
			}
		}
		i = w.substringI
		if i < 0 {
			return 0
		}
	}
}

func find_among_b(z *env, v []among, vSize int) int {
	i, j := 0, vSize
	c, lb := z.c, z.lb
	commonI, commonJ := 0, 0
	firstKeyInspected := false
	for {
		k := i + ((j - i) >> 1)
		diff := 0
		common := min(commonI, commonJ)
		w := &v[k]
		for i2 := w.sSize - 1 - common; i2 >= 0; i2-- {
			if c-common == lb {
				diff = -1
				break
			}
			diff = int(z.p[c-1-common]) - int(w.s[i2])
			if diff != 0 {
				break
			}
			common++
		}
		if diff < 0 {
			j, commonJ = k, common
		} else {
			i, commonI = k, common
		}
		if j-i <= 1 {
			if i > 0 || j == i || firstKeyInspected {
				break
			}
			firstKeyInspected = true
		}
	}
	for {
		w := &v[i]
		if commonI >= w.sSize {
			z.c = c - w.sSize
			if w.function == nil {
				return w.result
			}
			res := w.function(z)
			z.c = c - w.sSize
			if res != 0 {
				return w.result
			}
		}
		i = w.substringI
		if i < 0 {
			return 0
		}
	}
}

// replace_s replaces p[cBra:cKet] with s, moving the cursor as Snowball
// does, and returns the change in length.
func replace_s(z *env, cBra, cKet int, s []byte) int {
	adjustment := len(s) - (cKet - cBra)
	if adjustment != 0 {
		np := make([]byte, 0, len(z.p)+adjustment)
		np = append(np, z.p[:cBra]...)
		np = append(np, s...)
		np = append(np, z.p[cKet:]...)
		z.p = np
		z.l += adjustment
		if z.c >= cKet {
			z.c += adjustment
		} else if z.c > cBra {
			z.c = cBra
		}
	} else {
		copy(z.p[cBra:], s)
	}
	return adjustment
}

func slice_check(z *env) bool {
	return z.bra < 0 || z.bra > z.ket || z.ket > z.l || z.l > len(z.p)
}

func slice_from_s(z *env, sSize int, s []byte) int {
	if slice_check(z) {
		return -1
	}
	replace_s(z, z.bra, z.ket, s[:sSize])
	return 0
}

func slice_del(z *env) int { return slice_from_s(z, 0, nil) }

func insert_s(z *env, bra, ket int, sSize int, s []byte) int {
	adjustment := replace_s(z, bra, ket, s[:sSize])
	if bra <= z.bra {
		z.bra += adjustment
	}
	if bra <= z.ket {
		z.ket += adjustment
	}
	return 0
}

func slice_to(z *env, p []byte) []byte {
	if slice_check(z) {
		return nil
	}
	return append(p[:0], z.p[z.bra:z.ket]...)
}

func len_utf8(p []byte) int {
	n := 0
	for _, b := range p {
		if b >= 0xC0 || b < 0x80 {
			n++
		}
	}
	return n
}
