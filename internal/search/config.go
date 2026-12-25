package search

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// FT.CONFIG's options, with the names, help texts and defaults Redis 8.12 lists
// (config_table.go); configRules says what they take. They belong to the
// process. The ones that change behaviour here are read through the accessors
// below.

type configOption struct {
	value *string
	name  string
	help  string
}

func ptr(s string) *string { return &s }

var (
	configMu     sync.RWMutex
	configValues map[string]*string
)

func configValue(name string) *string {
	configMu.RLock()
	defer configMu.RUnlock()
	if configValues == nil {
		return configDefault(name)
	}
	return configValues[name]
}

func configDefault(name string) *string {
	for _, o := range configOptions {
		if o.name == name {
			return o.value
		}
	}
	return nil
}

func configInt(name string, fallback int64) int64 {
	if v := configValue(name); v != nil {
		if n, err := strconv.ParseInt(*v, 10, 64); err == nil {
			return n
		}
	}
	return fallback
}

// ConfigOption is one option as FT.CONFIG GET and HELP show it.
type ConfigOption struct {
	Value *string
	Name  string
	Help  string
}

// ConfigGet returns the option name names (any case), or all for "*".
func ConfigGet(name string) []ConfigOption {
	configMu.RLock()
	defer configMu.RUnlock()
	var out []ConfigOption
	for _, o := range configOptions {
		if name == "*" || strings.EqualFold(name, o.name) {
			v := o.value
			if configValues != nil {
				v = configValues[o.name]
			}
			out = append(out, ConfigOption{Name: o.name, Help: o.help, Value: v})
		}
	}
	return out
}

// FT.CONFIG SET's errors.
var (
	errConfigInvalid   = CodedError("SEARCH_OPTION_INVALID ", "Invalid option")
	errConfigImmutable = CodedError("SEARCH_OPTION_BAD ", "Not modifiable at runtime")
	errConfigType      = CodedError("SEARCH_PARSE_ARGS ", "Could not convert argument to expected type")
	errConfigBounds    = CodedError("SEARCH_PARSE_ARGS ", "Value is outside acceptable bounds")
	errConfigNoArg     = CodedError("SEARCH_PARSE_ARGS ", "Expected an argument, but none provided")
)

// ConfigSet sets an option from args; excess reports that some were left over,
// though the option is set.
func ConfigSet(name string, args []string) (excess bool, err error) {
	at := slices.IndexFunc(configOptions, func(o configOption) bool { return strings.EqualFold(o.name, name) })
	if at < 0 {
		return false, errConfigInvalid
	}
	name = configOptions[at].name
	taken, arg := 1, ""
	switch configRules[name].(type) {
	case nil:
		return false, errConfigImmutable
	case switchOption:
		taken = 0
	case droppedOption:
		return len(args) > 1, nil
	default:
		if len(args) == 0 {
			return false, errConfigNoArg
		}
		arg = args[0]
	}
	v, err := configRules[name].read(arg)
	if err != nil {
		return false, err
	}
	SetConfigValue(name, v)
	return len(args) > taken, nil
}

// ConfigValue returns an FT.CONFIG option's value, false when it has none.
func ConfigValue(name string) (string, bool) {
	if v := configValue(name); v != nil {
		return *v, true
	}
	return "", false
}

// SetConfigValue sets an FT.CONFIG option, which the caller has checked.
func SetConfigValue(name, v string) {
	setConfig(name, v)
	// Two names of one option.
	switch name {
	case "MAXEXPANSIONS":
		setConfig("MAXPREFIXEXPANSIONS", v)
	case "MAXPREFIXEXPANSIONS":
		setConfig("MAXEXPANSIONS", v)
	}
}

func setConfig(name, v string) {
	configMu.Lock()
	defer configMu.Unlock()
	if configValues == nil {
		configValues = make(map[string]*string, len(configOptions))
		for _, o := range configOptions {
			configValues[o.name] = o.value
		}
	}
	configValues[name] = &v
}

// DefaultDialect is the dialect of queries that name none.
func DefaultDialect() int { return int(configInt("DEFAULT_DIALECT", 1)) }

func minPrefixLength() int     { return int(configInt("MINPREFIX", 2)) }
func maxPrefixExpansions() int { return int(configInt("MAXPREFIXEXPANSIONS", 200)) }
func minStemLength() int       { return int(configInt("MINSTEMLEN", 4)) }
func minPhoneticLength() int   { return int(configInt("MIN_PHONETIC_TERM_LEN", 3)) }
func unionHeapMin() int        { return int(configInt("UNION_ITERATOR_HEAP", 20)) }
func multiTextSlop() int       { return int(configInt("MULTI_TEXT_SLOP", 100)) }

func prioritizeUnionChildren() bool {
	v := configValue("_PRIORITIZE_INTERSECT_UNION_CHILDREN")
	return v != nil && *v == "true"
}

// CursorMaxIdle is the longest MAXIDLE a cursor may have.
func CursorMaxIdle() time.Duration {
	return time.Duration(configInt("CURSOR_MAX_IDLE", 300000)) * time.Millisecond
}

// IndexCursorLimit is how many cursors an index may hold.
func IndexCursorLimit() int { return int(configInt("INDEX_CURSOR_LIMIT", 128)) }

// MaxSearchResults is FT.SEARCH's largest LIMIT, negative for unlimited.
func MaxSearchResults() int64 { return configInt("MAXSEARCHRESULTS", -1) }

// MaxAggregateResults is FT.AGGREGATE's largest LIMIT, negative for none.
func MaxAggregateResults() int64 { return configInt("MAXAGGREGATERESULTS", -1) }
