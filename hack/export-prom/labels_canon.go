package main

import (
	"strings"
	"unicode/utf8"
)

// maximalInvalidSubpart returns the length of the maximal subpart of an
// ill-formed UTF-8 sequence at the start of s, following the Unicode rule
// Python's decoder implements with errors="replace".
func maximalInvalidSubpart(s string) int {
	c := s[0]
	var need int
	switch {
	case c >= 0xC2 && c <= 0xDF:
		need = 2
	case c == 0xE0:
		need = 3
		if len(s) < 2 || s[1] < 0xA0 || s[1] > 0xBF {
			return 1
		}
	case (c >= 0xE1 && c <= 0xEC) || c == 0xEE || c == 0xEF:
		need = 3
		if len(s) < 2 || s[1] < 0x80 || s[1] > 0xBF {
			return 1
		}
	case c == 0xED:
		need = 3
		if len(s) < 2 || s[1] < 0x80 || s[1] > 0x9F {
			return 1
		}
	case c == 0xF0:
		need = 4
		if len(s) < 2 || s[1] < 0x90 || s[1] > 0xBF {
			return 1
		}
	case c >= 0xF1 && c <= 0xF3:
		need = 4
		if len(s) < 2 || s[1] < 0x80 || s[1] > 0xBF {
			return 1
		}
	case c == 0xF4:
		need = 4
		if len(s) < 2 || s[1] < 0x80 || s[1] > 0x8F {
			return 1
		}
	default:
		return 1
	}
	n := 2
	for n < need && n < len(s) {
		if s[n] < 0x80 || s[n] > 0xBF {
			break
		}
		n++
	}
	return n
}

// replaceInvalidUTF8 replaces ill-formed UTF-8 sequences with U+FFFD the way
// Python's open(..., encoding="utf-8", errors="replace") does, returning the
// normalized string and the number of replacements.
func replaceInvalidUTF8(s string) (string, int) {
	if utf8.ValidString(s) {
		return s, 0
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	n := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r != utf8.RuneError || size != 1 {
			b.WriteString(s[i : i+size])
			i += size
			continue
		}
		length := maximalInvalidSubpart(s[i:])
		b.WriteRune(utf8.RuneError)
		n++
		i += length
	}
	return b.String(), n
}
