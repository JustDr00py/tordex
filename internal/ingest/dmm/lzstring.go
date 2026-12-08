package dmm

import (
	"errors"
	"strings"
	"unicode/utf16"
)

// uriAlphabet is lz-string's compressToEncodedURIComponent alphabet.
const uriAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+-$"

var uriValue = func() (v [256]int8) {
	for i := range v {
		v[i] = -1
	}
	for i := range len(uriAlphabet) {
		v[uriAlphabet[i]] = int8(i)
	}
	return v
}()

var errCorrupt = errors.New("lz-string: corrupt input")

// DecompressURI is lz-string's decompressFromEncodedURIComponent: it decodes
// what DMM puts in a hashlist page's URL fragment.
func DecompressURI(in string) (string, error) {
	in = strings.ReplaceAll(strings.TrimSpace(in), " ", "+")
	vals := make([]int, len(in))
	for i := range len(in) {
		v := uriValue[in[i]]
		if v < 0 {
			return "", errCorrupt
		}
		vals[i] = int(v)
	}
	out, err := decompress(vals, 32)
	if err != nil {
		return "", err
	}
	return string(utf16.Decode(out)), nil
}

// decompress is lz-string's _decompress over 6-bit values (resetValue 32),
// returning UTF-16 code units.
func decompress(vals []int, resetValue int) ([]uint16, error) {
	if len(vals) == 0 {
		return nil, nil
	}
	next := func(i int) int {
		if i < len(vals) {
			return vals[i]
		}
		return 0 // JS reads past the end as 0
	}
	val, pos, idx := next(0), resetValue, 1
	read := func(n int) int {
		bits := 0
		for p := 0; p < n; p++ {
			if val&pos != 0 {
				bits |= 1 << p
			}
			pos >>= 1
			if pos == 0 {
				pos = resetValue
				val = next(idx)
				idx++
			}
		}
		return bits
	}

	dict := [][]uint16{nil, nil, nil} // codes 0–2 are control codes
	enlargeIn, numBits := 4, 3
	var c uint16
	switch read(2) {
	case 0:
		c = uint16(read(8))
	case 1:
		c = uint16(read(16))
	default:
		return nil, nil
	}
	dict = append(dict, []uint16{c})
	w := []uint16{c}
	result := []uint16{c}
	for {
		if idx > len(vals)+1 {
			return nil, errCorrupt // ran out of input without an end marker
		}
		code := read(numBits)
		switch code {
		case 0, 1:
			width := 8
			if code == 1 {
				width = 16
			}
			dict = append(dict, []uint16{uint16(read(width))})
			code = len(dict) - 1
			enlargeIn--
		case 2:
			return result, nil
		}
		if enlargeIn == 0 {
			enlargeIn = 1 << numBits
			numBits++
		}
		var entry []uint16
		switch {
		case code < len(dict):
			entry = dict[code]
		case code == len(dict):
			entry = append(append(make([]uint16, 0, len(w)+1), w...), w[0])
		default:
			return nil, errCorrupt
		}
		result = append(result, entry...)
		dict = append(dict, append(append(make([]uint16, 0, len(w)+1), w...), entry[0]))
		enlargeIn--
		w = entry
		if enlargeIn == 0 {
			enlargeIn = 1 << numBits
			numBits++
		}
	}
}
