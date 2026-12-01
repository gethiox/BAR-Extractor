package vfs

import "errors"

// bcj2Decode reverses the x86 BCJ2 branch converter (7-Zip, public
// domain algorithm from Bcj2Dec.c, 9.20 layout): main stream, call
// stream, jump stream and a range-coded selector stream.
func bcj2Decode(buf0, buf1, buf2, buf3 []byte, outSize int) ([]byte, error) {
	const (
		kTopValue = 1 << 24
		kBitTotal = 1 << 11
		kMoveBits = 5
	)
	out := make([]byte, outSize)
	var p [258]uint32
	for i := range p {
		p[i] = kBitTotal >> 1
	}
	pos3 := 0
	readRC := func() (byte, error) {
		if pos3 >= len(buf3) {
			return 0, errors.New("bcj2: range coder stream truncated")
		}
		b := buf3[pos3]
		pos3++
		return b, nil
	}
	var code uint32
	rng := uint32(0xFFFFFFFF)
	for i := 0; i < 5; i++ {
		b, err := readRC()
		if err != nil {
			return nil, err
		}
		code = code<<8 | uint32(b)
	}
	if outSize == 0 {
		return out, nil
	}
	inPos, outPos := 0, 0
	var prev byte
	isJ := func(b0, b1 byte) bool { return (b1&0xFE) == 0xE8 || (b0 == 0x0F && (b1&0xF0) == 0x80) }
	for {
		limit := len(buf0) - inPos
		if outSize-outPos < limit {
			limit = outSize - outPos
		}
		for limit != 0 {
			b := buf0[inPos]
			out[outPos] = b
			outPos++
			if isJ(prev, b) {
				break
			}
			inPos++
			prev = b
			limit--
		}
		if limit == 0 || outPos == outSize {
			break
		}
		b := buf0[inPos]
		inPos++
		var idx int
		switch b {
		case 0xE8:
			idx = int(prev)
		case 0xE9:
			idx = 256
		default:
			idx = 257
		}
		ttt := p[idx]
		bound := (rng >> 11) * ttt
		if code < bound {
			rng = bound
			p[idx] = ttt + ((kBitTotal - ttt) >> kMoveBits)
			if rng < kTopValue {
				c, err := readRC()
				if err != nil {
					return nil, err
				}
				rng <<= 8
				code = code<<8 | uint32(c)
			}
			prev = b
			continue
		}
		rng -= bound
		code -= bound
		p[idx] = ttt - (ttt >> kMoveBits)
		if rng < kTopValue {
			c, err := readRC()
			if err != nil {
				return nil, err
			}
			rng <<= 8
			code = code<<8 | uint32(c)
		}
		var v []byte
		if b == 0xE8 {
			if len(buf1) < 4 {
				return nil, errors.New("bcj2: call stream truncated")
			}
			v, buf1 = buf1[:4], buf1[4:]
		} else {
			if len(buf2) < 4 {
				return nil, errors.New("bcj2: jump stream truncated")
			}
			v, buf2 = buf2[:4], buf2[4:]
		}
		dest := (uint32(v[0])<<24 | uint32(v[1])<<16 | uint32(v[2])<<8 | uint32(v[3])) - uint32(outPos+4)
		for k := 0; k < 4; k++ {
			out[outPos] = byte(dest >> (8 * k))
			outPos++
			if k == 3 {
				prev = byte(dest >> 24)
			}
			if outPos == outSize {
				return out, nil
			}
		}
	}
	if outPos != outSize {
		return nil, errors.New("bcj2: output size mismatch")
	}
	return out, nil
}

// bcjX86Decode reverses the single-stream x86 BCJ filter.
func bcjX86Decode(data []byte) []byte {
	// port of 7-Zip's x86_Convert (decoding), ip = 0
	maskToAllowed := [8]bool{true, true, true, false, true, false, false, false}
	maskToBitNumber := [8]uint32{0, 1, 2, 2, 3, 3, 3, 3}
	var prevMask uint32
	prevPos := -5
	size := len(data)
	if size < 5 {
		return data
	}
	bufferPos := 0
	test86 := func(b byte) bool { return b == 0 || b == 0xFF }
	for bufferPos <= size-5 {
		b := data[bufferPos]
		if b != 0xE8 && b != 0xE9 {
			bufferPos++
			continue
		}
		offset := bufferPos - prevPos
		prevPos = bufferPos
		if offset > 5 {
			prevMask = 0
		} else {
			for i := 0; i < offset; i++ {
				prevMask &= 0x77
				prevMask <<= 1
			}
		}
		b4 := data[bufferPos+4]
		if test86(b4) && maskToAllowed[(prevMask>>1)&7] && (prevMask>>1) < 0x10 {
			src := uint32(b4)<<24 | uint32(data[bufferPos+3])<<16 | uint32(data[bufferPos+2])<<8 | uint32(data[bufferPos+1])
			var dest uint32
			for {
				dest = src - uint32(bufferPos+5)
				if prevMask == 0 {
					break
				}
				idx := maskToBitNumber[prevMask>>1] * 8
				bb := byte(dest >> (24 - idx))
				if !test86(bb) {
					break
				}
				src = dest ^ ((1 << (32 - idx)) - 1)
			}
			b4 = ^byte(((dest >> 24) & 1) - 1)
			data[bufferPos+4] = b4
			data[bufferPos+3] = byte(dest >> 16)
			data[bufferPos+2] = byte(dest >> 8)
			data[bufferPos+1] = byte(dest)
			bufferPos += 5
			prevMask = 0
		} else {
			bufferPos++
			prevMask |= 1
			if test86(b4) {
				prevMask |= 0x10
			}
		}
	}
	return data
}
