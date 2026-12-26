package persistence

import (
	"encoding/hex"
	"errors"
	"strings"
)

var errWordQuotes = errors.New("unbalanced quotes")

// splitWords splits a line of an AOF manifest at its blanks. A word that begins
// with a quote goes to the closing one, which only a blank may follow. In double
// quotes a backslash makes \n, \r, \t, \b, \a and \xHH a byte and stands before
// any other to take it as it is; in single quotes it only does so before a
// single quote.
func splitWords(line string) ([]string, error) {
	const blanks = " \t\n\r"
	var words []string
	for {
		line = strings.TrimLeft(line, blanks)
		if line == "" {
			return words, nil
		}
		var word string
		if quote := line[0]; quote == '"' || quote == '\'' {
			var ok bool
			word, line, ok = quotedText(line[1:], quote)
			if !ok || line != "" && !strings.Contains(blanks, line[:1]) {
				return nil, errWordQuotes
			}
		} else if end := strings.IndexAny(line, blanks); end >= 0 {
			word, line = line[:end], line[end:]
		} else {
			word, line = line, ""
		}
		words = append(words, word)
	}
}

// quotedText reads up to the closing quote and returns what is behind it.
func quotedText(s string, quote byte) (text, rest string, ok bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == quote {
			return b.String(), s[i+1:], true
		}
		if c == '\\' && i+1 < len(s) && (quote == '"' || s[i+1] == quote) {
			i++
			c = s[i]
			if quote == '"' {
				if at := strings.IndexByte("nrtba", c); at >= 0 {
					c = "\n\r\t\b\a"[at]
				} else if c == 'x' && i+2 < len(s) {
					if v, err := hex.DecodeString(s[i+1 : i+3]); err == nil {
						c = v[0]
						i += 2
					}
				}
			}
		}
		b.WriteByte(c)
	}
	return "", "", false
}
