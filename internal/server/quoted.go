package server

// quotedEscapes are the bytes MONITOR shows as a backslash and one character.
var quotedEscapes = [256]byte{'"': '"', '\\': '\\', '\n': 'n', '\r': 'r', '\t': 't', '\a': 'a', '\b': 'b'}

// appendQuoted appends s in double quotes, with what is not printable ASCII
// escaped.
func appendQuoted(out, s []byte) []byte {
	const hexDigits = "0123456789abcdef"
	out = append(out, '"')
	done := 0
	for i, c := range s {
		if c >= ' ' && c <= '~' && c != '"' && c != '\\' {
			continue
		}
		out = append(out, s[done:i]...)
		done = i + 1
		if short := quotedEscapes[c]; short != 0 {
			out = append(out, '\\', short)
		} else {
			out = append(out, '\\', 'x', hexDigits[c>>4], hexDigits[c&15])
		}
	}
	return append(append(out, s[done:]...), '"')
}
