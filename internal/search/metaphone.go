package search

import (
	"strings"
)

// phoneticCode is the index term of a word's sound: "<" and its primary
// Double Metaphone code. RediSearch indexes it for a word of a PHONETIC field
// and adds it to a query term. It is "" when the code is empty.
func phoneticCode(word string) string {
	if code := soundCode(word); code != "" {
		return "<" + code
	}
	return ""
}

// phoneticIn reports whether mask holds a PHONETIC field.
func (idx *Index) phoneticIn(mask uint64) bool {
	for i := range idx.Fields {
		if idx.Fields[i].Phonetic && mask&fieldBit(i) != 0 {
			return true
		}
	}
	return false
}

// soundLength is the most characters a code has.
const soundLength = 4

// A soundRule gives the code of some letters where a word has them. Its texts
// hold alternatives between spaces, in which # is a vowel (Y is one), ~ any
// other letter, . any letter, ^ and $ the start and the end of the word, and _
// the end or a space.
type soundRule struct {
	prev string // what comes before the letters, if it matters
	next string // the letters and what follows
	code string
	take int // how many letters the code is for
	when func(word string) bool
}

func startsWith(starts ...string) func(string) bool {
	return func(word string) bool {
		for _, start := range starts {
			if strings.HasPrefix(word, start) {
				return true
			}
		}
		return false
	}
}

var (
	soundsGerman = startsWith("VAN ", "VON ", "SCH")
	soundsSlavic = func(word string) bool { return strings.ContainsAny(word, "WK") || strings.Contains(word, "CZ") }
	notSlavic    = func(word string) bool { return !soundsSlavic(word) }
)

// soundRules are the rules of Lawrence Philips' Double Metaphone ("The Double
// Metaphone Search Algorithm", C/C++ Users Journal, June 2000) as far as they
// decide its first code, by the letter they start at. The first one that fits
// counts, and a letter none fits is silent.
var soundRules = compileSounds(map[byte][]soundRule{
	'B': {{next: "BB", code: "P", take: 2}, {next: "B", code: "P", take: 1}},
	'C': {
		{next: "CH", code: "K", take: 2, when: startsWith("VAN ", "VON ", "SCH", "MC")},
		{prev: "BA MA", next: "CHER", code: "K", take: 2}, // Bacher
		{next: "CHIA", code: "K", take: 2},                // Chianti
		{prev: "~A", next: "CHI CHE", code: "X", take: 2},
		{prev: "~A", next: "CH", code: "K", take: 2}, // Bach
		{prev: "^", next: "CAESAR", code: "S", take: 2},
		{prev: ".", next: "CHAE", code: "K", take: 2},
		{prev: "^", next: "CHORE", code: "X", take: 2},
		{prev: "^", next: "CHARAC CHARIS CHOR CHYM CHEM", code: "K", take: 2},
		{prev: "OR", next: "CHES CHID", code: "K", take: 2},
		{prev: "AR", next: "CHIT", code: "K", take: 2},
		{next: "CHT CHS", code: "K", take: 2},
		{prev: "^ A O U E", next: "CHL CHR CHN CHM CHB CHH CHF CHV CHW CH_", code: "K", take: 2},
		{next: "CH", code: "X", take: 2},
		{prev: "WI", next: "CZ", code: "K", take: 1},
		{next: "CZ", code: "S", take: 2},
		{next: "CCIA", code: "X", take: 3}, // focaccia
		{prev: "^M", next: "CCE CCI", code: "K", take: 1},
		{prev: "^M", next: "CC", code: "K", take: 2},
		{next: "CCHU", code: "K", take: 2},
		{prev: "^A", next: "CCI CCE CCH", code: "KS", take: 3}, // accident
		{prev: "U", next: "CCEE CCES", code: "KS", take: 3},    // succeed
		{next: "CCI CCE CCH", code: "X", take: 3},
		{next: "CC CK CG CQ", code: "K", take: 2},
		{next: "CI CE CY", code: "S", take: 2},
		{next: "C_C C_G C_Q", code: "K", take: 3}, // Mac Gregor
		{next: "C", code: "K", take: 1},
	},
	'D': {
		{next: "DGI DGE DGY", code: "J", take: 3}, // edge
		{next: "DG", code: "TK", take: 2},
		{next: "DT DD", code: "T", take: 2},
		{next: "D", code: "T", take: 1},
	},
	'F': {{next: "FF", code: "F", take: 2}, {next: "F", code: "F", take: 1}},
	'G': {
		{prev: "~", next: "GH", code: "K", take: 2},
		{prev: "^", next: "GHI", code: "J", take: 2},
		{prev: "^", next: "GH", code: "K", take: 2},
		{prev: "B. H. D. B.. H.. D.. B... H...", next: "GH", take: 2}, // bough
		{prev: "C.U G.U L.U R.U T.U", next: "GH", code: "F", take: 2}, // laugh
		{prev: "I", next: "GH", take: 2},
		{next: "GH", code: "K", take: 2},
		{prev: "^#", next: "GN", code: "KN", take: 2},
		{next: "GNEY", code: "KN", take: 2},
		{next: "GN", code: "KN", take: 2, when: soundsSlavic},
		{next: "GN", code: "N", take: 2},
		{prev: "^", next: "GY GES GEP GEB GEL GEY GIB GIL GIN GIE GEI GER", code: "K", take: 2},
		{next: "GE GI GY", code: "K", take: 2, when: soundsGerman},
		{prev: "A O", next: "GGI", code: "K", take: 2, when: soundsGerman},
		{next: "GET", code: "K", take: 2},
		{prev: "E I", next: "GER GY", code: "J", take: 2},
		{prev: "R O", next: "GY", code: "J", take: 2},
		{next: "GER GY", code: "J", take: 2, when: startsWith("DANGER", "RANGER", "MANGER")},
		{next: "GER GY", code: "K", take: 2},
		{next: "GE GI GY", code: "J", take: 2},
		{prev: "A O", next: "GGI", code: "J", take: 2},
		{next: "GG", code: "K", take: 2},
		{next: "G", code: "K", take: 1},
	},
	'H': {{prev: "^ #", next: "H#", code: "H", take: 2}},
	'J': {
		{prev: "^", next: "JOSE_", code: "H", take: 1},
		{next: "J", code: "H", take: 1, when: startsWith("SAN ")},
		{next: "JOSE", code: "J", take: 1},
		{prev: "^", next: "JJ", code: "J", take: 2},
		{prev: "^", next: "J", code: "J", take: 1},
		{prev: "#", next: "JA JO", code: "J", take: 1, when: notSlavic},
		{next: "J$", code: "J", take: 1},
		{prev: "S K L", next: "JJ", take: 2},
		{prev: "S K L", next: "J", take: 1},
		{next: "JL JT JK JS JN JM JB JZ", take: 1},
		{next: "JJ", code: "J", take: 2},
		{next: "J", code: "J", take: 1},
	},
	'K': {{next: "KK", code: "K", take: 2}, {next: "K", code: "K", take: 1}},
	'L': {{next: "LL", code: "L", take: 2}, {next: "L", code: "L", take: 1}},
	'M': {
		{prev: "U", next: "MB$ MBER", code: "M", take: 2}, // thumb
		{next: "MM", code: "M", take: 2},
		{next: "M", code: "M", take: 1},
	},
	'N': {{next: "NN", code: "N", take: 2}, {next: "N", code: "N", take: 1}},
	'P': {
		{next: "PH", code: "F", take: 2},
		{next: "PP PB", code: "P", take: 2},
		{next: "P", code: "P", take: 1},
	},
	'Q': {{next: "QQ", code: "K", take: 2}, {next: "Q", code: "K", take: 1}},
	'R': {
		{prev: "MEIE MAIE", next: "R$", code: "R", take: 1},
		{prev: "IE", next: "R$", take: 1, when: notSlavic}, // Rogier
		{next: "RR", code: "R", take: 2},
		{next: "R", code: "R", take: 1},
	},
	'S': {
		{prev: "I Y", next: "SL", take: 1}, // island
		{prev: "^", next: "SUGAR", code: "X", take: 1},
		{next: "SHEIM SHOEK SHOLM SHOLZ", code: "S", take: 2},
		{next: "SH", code: "X", take: 2},
		{next: "SIO SIA", code: "S", take: 3},
		{next: "SCHOO SCHUY SCHED SCHEM", code: "SK", take: 3}, // school
		{next: "SCH", code: "X", take: 3},
		{next: "SCI SCE SCY", code: "S", take: 3},
		{next: "SC", code: "SK", take: 3},
		{prev: "AI OI", next: "S$", take: 1}, // Artois
		{next: "SS SZ", code: "S", take: 2},
		{next: "S", code: "S", take: 1},
	},
	'T': {
		{next: "TION TIA TCH", code: "X", take: 3},
		{next: "THOM THAM", code: "T", take: 2},
		{next: "TH TTH", code: "T", take: 2, when: soundsGerman},
		{next: "TH TTH", code: "0", take: 2},
		{next: "TT TD", code: "T", take: 2},
		{next: "T", code: "T", take: 1},
	},
	'V': {{next: "VV", code: "F", take: 2}, {next: "V", code: "F", take: 1}},
	'W': {
		{next: "WR", code: "R", take: 2},
		{prev: "^", next: "WICZ WITZ", code: "ATS", take: 4},
		{prev: "^", next: "W# WH", code: "A", take: 1},
		{next: "W", take: 1, when: startsWith("SCH")},
		{next: "WICZ WITZ", code: "TS", take: 4}, // Filipowicz
	},
	'X': {
		{prev: "^", next: "X", code: "S", take: 1},
		{prev: "AU OU", next: "X$", take: 1}, // Breaux
		{next: "XC XX", code: "KS", take: 2},
		{next: "X", code: "KS", take: 1},
	},
	'Z': {
		{next: "ZH", code: "J", take: 2},
		{next: "ZZ", code: "S", take: 2},
		{next: "Z", code: "S", take: 1},
	},
	// Ç and Ñ as Latin-1 has them.
	0xC7: {{next: "\xc7", code: "S", take: 1}},
	0xD1: {{next: "\xd1", code: "N", take: 1}},
})

// compiledSound is a soundRule with its alternatives apart.
type compiledSound struct {
	soundRule
	prevs, nexts []string
}

func compileSounds(rules map[byte][]soundRule) *[256][]compiledSound {
	table := new([256][]compiledSound)
	vowels := []soundRule{{prev: "^", next: "#", code: "A", take: 1}}
	for _, vowel := range []byte("AEIOUY") {
		rules[vowel] = vowels
	}
	for letter, list := range rules {
		for _, rule := range list {
			table[letter] = append(table[letter], compiledSound{rule, strings.Fields(rule.prev), strings.Fields(rule.next)})
		}
	}
	return table
}

// silentStarts are the letters a word may start with without the first
// sounding.
var silentStarts = startsWith("GN", "KN", "PN", "WR", "PS")

// soundCode is the first Double Metaphone code of a word. It reads bytes and
// takes only the ASCII letters for the same in either case.
func soundCode(word string) string {
	letters := []byte(word)
	for i, c := range letters {
		if c >= 'a' && c <= 'z' {
			letters[i] = c - 'a' + 'A'
		}
	}
	word = string(letters)
	code := make([]byte, 0, soundLength+2)
	at := 0
	if silentStarts(word) {
		at = 1
	}
	for at < len(word) && len(code) < soundLength {
		take := 1
		for i := range soundRules[word[at]] {
			if rule := &soundRules[word[at]][i]; rule.fits(word, at) {
				code = append(code, rule.code...)
				take = rule.take
				break
			}
		}
		at += take
	}
	return string(code[:min(len(code), soundLength)])
}

func (rule *compiledSound) fits(word string, at int) bool {
	return anySound(rule.nexts, func(text string) bool { return soundsAt(text, word, at) }) &&
		(len(rule.prevs) == 0 || anySound(rule.prevs, func(text string) bool {
			return soundsAt(text, word, at-len(strings.TrimPrefix(text, "^")))
		})) &&
		(rule.when == nil || rule.when(word))
}

func anySound(texts []string, fits func(string) bool) bool {
	for _, text := range texts {
		if fits(text) {
			return true
		}
	}
	return false
}

// soundsAt reports whether a rule's text fits the word at a place.
func soundsAt(text, word string, at int) bool {
	if strings.HasPrefix(text, "^") {
		if at != 0 {
			return false
		}
		text = text[1:]
	}
	if at < 0 {
		return false
	}
	for i := 0; i < len(text); i++ {
		if at+i >= len(word) {
			return i == len(text)-1 && at+i == len(word) && (text[i] == '$' || text[i] == '_')
		}
		c := word[at+i]
		fits := c == text[i]
		switch text[i] {
		case '#':
			fits = isSoundVowel(c)
		case '~':
			fits = !isSoundVowel(c)
		case '.':
			fits = true
		case '_':
			fits = c == ' '
		case '$':
			fits = false
		}
		if !fits {
			return false
		}
	}
	return true
}

func isSoundVowel(c byte) bool { return strings.IndexByte("AEIOUY", c) >= 0 }

// phoneticAttribute reads a $phonetic attribute, 1 for on and 2 for off, and
// false when it is neither.
func phoneticAttribute(v string) (int8, bool) {
	switch strings.ToLower(v) {
	case "1", "true":
		return 1, true
	case "0", "false":
		return 2, true
	}
	return 0, false
}
