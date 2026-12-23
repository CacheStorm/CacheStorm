package search

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// FT.CONFIG's options, with RediSearch's names, help texts, defaults and
// validation (config_table.go). Like RediSearch's, they belong to the
// process. The ones that change behaviour here are read through the
// accessors below.

type configKind int

const (
	configImmutable configKind = iota
	configGe0
	configGe1
	configUnlimited
	configBool
	configFlag
	configStemlen
	configDialect
	configOntimeout
	configScorer
	configRangeparents
	configOnOOM
)

type configOption struct {
	value *string
	name  string
	help  string
	kind  configKind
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

// FT.CONFIG SET's errors, with RediSearch 8.12's codes.
var (
	errConfigInvalid   = CodedError("SEARCH_OPTION_INVALID ", "Invalid option")
	errConfigImmutable = CodedError("SEARCH_OPTION_BAD ", "Not modifiable at runtime")
	errConfigType      = CodedError("SEARCH_PARSE_ARGS ", "Could not convert argument to expected type")
	errConfigBounds    = CodedError("SEARCH_PARSE_ARGS ", "Value is outside acceptable bounds")
	errConfigNoArg     = CodedError("SEARCH_PARSE_ARGS ", "Expected an argument, but none provided")
)

// ConfigSet sets an option from args; excess reports arguments it did not
// use, which RediSearch answers with EXCESSARGS after setting the option.
func ConfigSet(name string, args []string) (excess bool, err error) {
	var opt *configOption
	for i := range configOptions {
		if strings.EqualFold(name, configOptions[i].name) {
			opt = &configOptions[i]
		}
	}
	if opt == nil {
		return false, errConfigInvalid
	}
	if opt.name == "OSS_GLOBAL_PASSWORD" {
		// Deprecated: RediSearch takes and drops its argument.
		return len(args) > 1, nil
	}
	if opt.kind == configImmutable {
		return false, errConfigImmutable
	}
	if opt.kind == configFlag {
		setConfig(opt.name, "true")
		return len(args) > 0, nil
	}
	if len(args) == 0 {
		return false, errConfigNoArg
	}
	v, err := opt.parse(args[0])
	if err != nil {
		return false, err
	}
	setConfig(opt.name, v)
	switch opt.name {
	case "MAXEXPANSIONS":
		setConfig("MAXPREFIXEXPANSIONS", v)
	case "MAXPREFIXEXPANSIONS":
		setConfig("MAXEXPANSIONS", v)
	}
	return len(args) > 1, nil
}

// ConfigValue returns an FT.CONFIG option's value, false when it has none.
func ConfigValue(name string) (string, bool) {
	if v := configValue(name); v != nil {
		return *v, true
	}
	return "", false
}

// SetConfigValue sets an FT.CONFIG option, which the caller has checked.
func SetConfigValue(name, v string) { setConfig(name, v) }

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

func (o *configOption) parse(arg string) (string, error) {
	if spec, ok := configInts[o.name]; ok {
		v, err := spec.parse(o.name, arg)
		if err != nil {
			return "", err
		}
		// Negative is unlimited, and so is the ceiling a larger value
		// is clamped to.
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && o.kind == configUnlimited && (n < 0 || n >= 1<<31) {
			return "unlimited", nil
		}
		return v, nil
	}
	switch o.kind {
	case configBool:
		switch strings.ToLower(arg) {
		case "true", "false":
			return strings.ToLower(arg), nil
		}
		return "", errConfigType
	case configOnOOM:
		switch strings.ToLower(arg) {
		case "return", "fail", "ignore":
			return strings.ToLower(arg), nil
		}
		return "", errors.New("Invalid ON_OOM value") //nolint:staticcheck // RediSearch's reply text
	case configOntimeout:
		switch strings.ToLower(arg) {
		case "return", "fail", "return-strict":
			return strings.ToLower(arg), nil
		}
		return "", errors.New("Invalid ON_TIMEOUT value") //nolint:staticcheck // RediSearch's reply text
	case configScorer:
		// A scorer is named exactly as it is registered.
		if !slices.Contains(scorerNames, arg) {
			return "", CodedError("SEARCH_VALUE_BAD ", "Invalid default scorer value")
		}
		return arg, nil
	case configDialect:
		n, err := strconv.ParseUint(arg, 10, 32)
		if err != nil || n < 1 || n > 4 {
			return "", errors.New("Default dialect version cannot be higher than 4") //nolint:staticcheck // RediSearch's reply text
		}
		return arg, nil
	case configRangeparents:
		n, err := strconv.ParseUint(arg, 10, 64)
		if err != nil || n > 2 {
			return "", errors.New("Max depth for range cannot be higher than max depth for balance") //nolint:staticcheck // RediSearch's reply text
		}
		return strconv.FormatUint(n, 10), nil
	}
	n, err := strconv.ParseInt(arg, 10, 64)
	if err != nil {
		return "", errConfigType
	}
	switch o.kind {
	case configUnlimited:
		// Negative is unlimited, and so is the ceiling a larger value
		// is clamped to.
		if n < 0 || n >= 1<<31 {
			return "unlimited", nil
		}
	case configGe0:
		if n < 0 {
			return "", errConfigBounds
		}
	case configGe1, configStemlen:
		if n < 1 {
			return "", errConfigBounds
		}
		if o.kind == configStemlen && n < 2 {
			return "", CodedError("SEARCH_SYNTAX ", "Minimum stem length cannot be lower than 2")
		}
	}
	return strconv.FormatInt(n, 10), nil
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
