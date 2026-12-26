package command

import (
	"strconv"
	"strings"
)

// commandKeyRef is a key in a command line and what the command does to it.
type commandKeyRef struct {
	name  string
	flags []string
}

// commandHasKeys reports whether some argument of a command can be a key;
// the channel of SPUBLISH, which only picks a slot, is none.
func commandHasKeys(m *commandMeta) bool {
	for i := range m.keySpecs {
		if !m.keySpecs[i].hasFlag("not_key") {
			return true
		}
	}
	return false
}

// keysFromSpecs finds the keys of argv, which begins with the command's name,
// from the command's key specifications. It is not ok when those do not tell
// the whole truth about argv, and the arguments have to be read for it.
func keysFromSpecs(m *commandMeta, argv []string) (keys []commandKeyRef, ok bool) {
	for i := range m.keySpecs {
		spec := &m.keySpecs[i]
		if spec.hasFlag("not_key") {
			continue
		}
		found, ok := spec.keys(argv)
		if !ok || spec.hasFlag("variable_flags") || spec.hasFlag("incomplete") && len(found) > 0 {
			return nil, false
		}
		keys = append(keys, found...)
	}
	return keys, true
}

// keysFromSpecsPartial is keysFromSpecs for a caller content with the keys the
// specifications do tell.
func keysFromSpecsPartial(m *commandMeta, argv []string) []commandKeyRef {
	var keys []commandKeyRef
	for i := range m.keySpecs {
		if spec := &m.keySpecs[i]; !spec.hasFlag("not_key") {
			found, _ := spec.keys(argv)
			keys = append(keys, found...)
		}
	}
	return keys
}

// keys lists the keys one specification finds in argv. It is not ok when the
// specification gives no rule or argv does not follow it; a keyword that is
// missing is no key, not an error.
func (k *keySpec) keys(argv []string) ([]commandKeyRef, bool) {
	start, ok := k.start(argv)
	if !ok || start < 0 {
		return nil, ok
	}
	first, last := start, 0
	switch k.fkType {
	case "range":
		switch {
		case k.lastKey >= 0:
			last = start + k.lastKey
		case k.limit > 1:
			last = start + (len(argv)-start)/k.limit + k.lastKey
		default:
			last = len(argv) + k.lastKey
		}
		if last < first {
			return nil, false
		}
	case "keynum":
		at := start + k.keyNumIdx
		if at >= len(argv) {
			return nil, false
		}
		count, err := strconv.Atoi(argv[at])
		if err != nil || count < 0 || count > len(argv) {
			return nil, false
		}
		first = start + k.firstKey
		last = first + (count-1)*k.keyStep
	default:
		return nil, false
	}
	if last >= len(argv) || k.keyStep < 1 {
		return nil, false
	}
	var keys []commandKeyRef
	for i := first; i <= last; i += k.keyStep {
		keys = append(keys, commandKeyRef{name: argv[i], flags: k.flags})
	}
	return keys, true
}

// start is the argument the search for keys begins at: a fixed one, or the one
// behind a keyword, looked for from a given argument on, or back from one
// counted from the end. It is -1 when the keyword is missing.
func (k *keySpec) start(argv []string) (int, bool) {
	switch k.bsType {
	case "index":
		return k.bsIndex, k.bsIndex < len(argv)
	case "keyword":
		i, step := k.bsStartFrom, 1
		if i < 0 {
			i, step = len(argv)+i, -1
		}
		for ; i > 0 && i < len(argv)-1; i += step {
			if strings.EqualFold(argv[i], k.bsKeyword) {
				return i + 1, true
			}
		}
		return -1, true
	}
	return -1, false
}

// keysFromArguments finds the keys of a command whose specifications leave
// some to its arguments: where a word stands decides whether it is an option,
// and SET and BITFIELD use their key in the way the options say. The
// arguments of any other command are wrong when its specifications fail on
// them, and name no key.
func keysFromArguments(argv []string) []commandKeyRef {
	if len(argv) < 2 {
		return nil
	}
	var keys []commandKeyRef
	add := func(flags []string, names ...string) {
		for _, name := range names {
			keys = append(keys, commandKeyRef{name: name, flags: flags})
		}
	}
	var (
		readFlags    = []string{"RO", "access"}
		replaceFlags = []string{"OW", "update"}
		changeFlags  = []string{"RW", "access", "update"}
	)
	switch strings.ToLower(argv[0]) {
	case "set":
		// A condition on the old value makes SET read it too, and GET also
		// tells it to the client.
		flags := replaceFlags
		for _, option := range argv[min(3, len(argv)):] {
			if strings.EqualFold(option, "get") {
				flags = changeFlags
				break
			}
			if comparesValue(option) {
				flags = []string{"RW", "update"}
			}
		}
		add(flags, argv[1])
	case "delex":
		flags := []string{"RM", "delete"}
		if len(argv) > 2 && comparesValue(argv[2]) {
			flags = []string{"RW", "delete"}
		}
		add(flags, argv[1])
	case "bitfield":
		flags := readFlags
		for i := 2; i < len(argv); {
			switch option := strings.ToLower(argv[i]); {
			case option == "get" && i+2 < len(argv):
				i += 3
			case option == "overflow":
				i += 2
			default:
				flags, i = changeFlags, len(argv)
			}
		}
		add(flags, argv[1])
	case "sort", "sort_ro":
		add(readFlags, argv[1])
		var store []string
		for i := 2; i < len(argv); i++ {
			switch strings.ToLower(argv[i]) {
			case "limit":
				i += 2
			case "by", "get":
				i++
			case "store":
				if i+1 < len(argv) {
					i++
					store = argv[i : i+1]
				}
			}
		}
		if !strings.EqualFold(argv[0], "sort_ro") {
			add(replaceFlags, store...)
		}
	case "georadius", "georadiusbymember":
		add(readFlags, argv[1])
		var store []string
		for i := 5; i < len(argv)-1; i++ {
			if strings.EqualFold(argv[i], "store") || strings.EqualFold(argv[i], "storedist") {
				i++
				store = argv[i : i+1]
			}
		}
		add(replaceFlags, store...)
	case "migrate":
		if len(argv) < 4 {
			return nil
		}
		names := argv[3:4]
		for i := 6; i < len(argv); i++ {
			switch strings.ToLower(argv[i]) {
			case "auth":
				i++
			case "auth2":
				i += 2
			case "keys":
				if argv[3] != "" {
					return nil
				}
				names, i = argv[i+1:], len(argv)
			}
		}
		add([]string{"RW", "access", "delete"}, names...)
	case "xread", "xreadgroup":
		for i := 1; i < len(argv); i++ {
			switch strings.ToLower(argv[i]) {
			case "count", "block", "claim":
				i++
			case "group":
				i += 2
			case "streams":
				if rest := argv[i+1:]; len(rest)%2 == 0 {
					add(readFlags, rest[:len(rest)/2]...)
				}
				i = len(argv)
			case "noack":
			default:
				return nil
			}
		}
	}
	return keys
}

// comparesValue reports whether an option of SET or DELEX is a condition on
// the value the key holds.
func comparesValue(option string) bool {
	switch strings.ToLower(option) {
	case "ifeq", "ifne", "ifdeq", "ifdne":
		return true
	}
	return false
}
