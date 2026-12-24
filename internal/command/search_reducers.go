package command

import (
	"fmt"
	"strings"

	"github.com/cachestorm/cachestorm/internal/search"
)

// maxSampled is the most items a QUANTILE or RANDOM_SAMPLE may keep.
const maxSampled = 1000

// reducerArgs reads the arguments of a REDUCE and settles its reducer.
type reducerArgs struct {
	*search.Arguments
	red   *search.Reducer
	reads *rowReads
	// name is the reducer's as the request wrote it.
	name string
}

// reducerReaders are the reducers there are, each with what it takes after
// the property that all but COUNT start with; nil for nothing.
var reducerReaders = map[string]func(a *reducerArgs) error{
	"COUNT":             nil,
	"COUNT_DISTINCT":    nil,
	"COUNT_DISTINCTISH": nil,
	"SUM":               nil,
	"MIN":               nil,
	"MAX":               nil,
	"AVG":               nil,
	"STDDEV":            nil,
	"TOLIST":            nil,
	"HLL":               nil,
	"HLL_SUM":           nil,
	"QUANTILE":          (*reducerArgs).quantile,
	"FIRST_VALUE":       (*reducerArgs).firstValue,
	"RANDOM_SAMPLE":     (*reducerArgs).randomSample,
}

// settleReducer checks a reducer and looks up the properties it reads.
func settleReducer(red *search.Reducer, reads *rowReads) error {
	a := &reducerArgs{Arguments: search.NewArguments(red.Args), red: red, reads: reads, name: cString(red.Fn)}
	fn := strings.ToUpper(a.name)
	rest, ok := reducerReaders[fn]
	switch {
	case !ok:
		return search.CodedError("SEARCH_REDUCER_NOT_FOUND ", "No such reducer: "+a.name)
	case fn == "COUNT":
		if len(red.Args) != 0 {
			return search.CodedError("SEARCH_ATTR_BAD ", "Count accepts 0 values only")
		}
		return nil
	}
	if err := a.property(); err != nil {
		return err
	}
	if rest == nil {
		return nil
	}
	return rest(a)
}

func (a *reducerArgs) invalid(msg string) error {
	return search.CodedError("SEARCH_PARSE_ARGS ", msg)
}

// property reads a property's name, with or without its '@'.
func (a *reducerArgs) property() error {
	text, wrong := a.Text()
	if wrong != "" {
		return a.invalid("Missing arguments for " + a.name)
	}
	prop := strings.TrimPrefix(cString(text), "@")
	if !a.reads.read(prop, true) {
		return search.CodedError("SEARCH_PROP_NOT_FOUND ", "Property not loaded nor in pipeline: `"+prop+"`")
	}
	return nil
}

// sampled reads how many items to keep, which the errors call what.
func (a *reducerArgs) sampled(what string) (int64, error) {
	n, wrong := a.Count()
	if wrong != "" {
		return 0, badArgs(what, wrong)
	}
	return n, nil
}

func (a *reducerArgs) end() error {
	if a.Left() == 0 {
		return nil
	}
	return search.CodedError("SEARCH_ARG_UNRECOGNIZED ", fmt.Sprint("Unknown argument `", cString(a.Peek()), "` at position ", a.At(), " for ", a.name))
}

// quantile reads the fraction, then how many items to estimate it from.
func (a *reducerArgs) quantile() error {
	at, wrong := a.Number()
	if wrong != "" {
		return badArgs(a.name, wrong)
	}
	if !(at >= 0 && at <= 1) {
		return a.invalid("Percentage must be between 0.0 and 1.0")
	}
	keep := int64(500)
	if a.Left() > 0 {
		var err error
		if keep, err = a.sampled("<resolution>"); err != nil {
			return err
		}
		if keep < 1 || keep > maxSampled {
			return a.invalid("Invalid resolution")
		}
	}
	a.red.Params, a.red.HasParams = [2]float64{at, float64(keep)}, true
	return a.end()
}

// firstValue reads BY and the property to order by, with its direction.
func (a *reducerArgs) firstValue() error {
	if a.Accept("BY") {
		if err := a.property(); err != nil {
			return err
		}
		_ = a.Accept("ASC") || a.Accept("DESC")
	}
	return a.end()
}

func (a *reducerArgs) randomSample() error {
	keep, err := a.sampled("<sample size>")
	if err != nil {
		return err
	}
	if keep > maxSampled {
		return a.invalid("Sample size too large")
	}
	a.red.Params, a.red.HasParams = [2]float64{float64(keep)}, true
	return nil
}
