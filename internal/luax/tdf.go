package luax

import (
	"strings"
)

// ParseTDF parses Spring's TDF format ([section] { key=value; ... }) into
// a Table with lower-cased keys.
func ParseTDF(src string) Table {
	// strip comments
	var b strings.Builder
	for i := 0; i < len(src); i++ {
		if i+1 < len(src) && src[i] == '/' && src[i+1] == '/' {
			for i < len(src) && src[i] != '\n' {
				i++
			}
			b.WriteByte('\n')
			continue
		}
		if i+1 < len(src) && src[i] == '/' && src[i+1] == '*' {
			i += 2
			for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			i++
			continue
		}
		b.WriteByte(src[i])
	}
	s := b.String()
	pos := 0
	var parse func() Table
	parse = func() Table {
		t := Table{}
		for pos < len(s) {
			c := s[pos]
			switch {
			case c == '}':
				pos++
				return t
			case c == '[':
				end := strings.IndexByte(s[pos:], ']')
				if end < 0 {
					pos = len(s)
					return t
				}
				name := strings.ToLower(strings.TrimSpace(s[pos+1 : pos+end]))
				pos += end + 1
				ob := strings.IndexByte(s[pos:], '{')
				if ob < 0 {
					pos = len(s)
					return t
				}
				pos += ob + 1
				t[name] = parse()
			case c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ';':
				pos++
			default:
				// key = value;
				eq := strings.IndexByte(s[pos:], '=')
				semi := strings.IndexByte(s[pos:], ';')
				nl := strings.IndexAny(s[pos:], "\n}")
				if eq < 0 || (semi >= 0 && semi < eq) || (nl >= 0 && nl < eq) {
					// garbage line
					if nl < 0 {
						pos = len(s)
					} else if s[pos+nl] == '}' {
						pos += nl
					} else {
						pos += nl + 1
					}
					continue
				}
				key := strings.ToLower(strings.TrimSpace(s[pos : pos+eq]))
				pos += eq + 1
				end := strings.IndexAny(s[pos:], ";\n")
				var val string
				if end < 0 {
					val = s[pos:]
					pos = len(s)
				} else {
					val = s[pos : pos+end]
					pos += end + 1
				}
				t[key] = strings.TrimSpace(val)
			}
		}
		return t
	}
	return parse()
}
