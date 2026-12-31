package main

import (
	"encoding/binary"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// digitsEnd is the length of the digits s starts with.
func digitsEnd(s string) int {
	for i, r := range s {
		if !unicode.IsDigit(r) {
			return i
		}
	}
	return len(s)
}

// appendVersionKey appends a key for name whose bytes compare as
// VersionSortComparer compares the names in lower case. Digits become '0' and
// their number in eight bytes, so a comparison reads bytes only.
func appendVersionKey(key []byte, name string) []byte {
	for i := 0; i < len(name); i++ {
		if name[i] >= utf8.RuneSelf {
			name = strings.ToLower(name)
			break
		}
	}
	for i := 0; i < len(name); {
		c := name[i]
		if c < utf8.RuneSelf && c-'0' > 9 {
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			key = append(key, c)
			i++
			continue
		}
		if c >= utf8.RuneSelf {
			if r, n := utf8.DecodeRuneInString(name[i:]); !unicode.IsDigit(r) {
				key = utf8.AppendRune(key, r)
				i += n
				continue
			}
		}
		n := digitsEnd(name[i:])
		v, _ := strconv.Atoi(name[i : i+n])
		key = binary.BigEndian.AppendUint64(append(key, '0'), uint64(v))
		i += n
	}
	return key
}
