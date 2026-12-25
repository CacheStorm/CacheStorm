package search

import (
	"math"
	"strconv"
	"strings"
)

// setAttribute gives a clause one of its => {$name: value} attributes.
func (n *qnode) setAttribute(name, value string) error {
	value = CString(value)
	invalid := CodedError("SEARCH_SYNTAX ", "Invalid value ("+value+") for `"+name+"`")
	if value == "" {
		return invalid
	}
	switch strings.ToLower(name) {
	case "weight":
		w, ok := attributeNumber(value)
		if !ok || w < 0 {
			return invalid
		}
		n.weight, n.weighted = w, true
		return nil
	case "slop":
		slop, err := strconv.ParseInt(trimSpaceLeft(value), 10, 64)
		if err != nil || slop < -1 {
			return invalid
		}
		// An int32 holds it; -1 is as if there were none.
		n.slop = int(int32(slop))
		n.slopAttr, n.hasSlop = n.slop != -1, n.slop >= 0
		return nil
	case "inorder":
		on, ok := attributeSwitch(value)
		if !ok {
			return invalid
		}
		n.inOrder, n.attrInOrder, n.inOrderSet = on, on, true
		return nil
	case "phonetic":
		on, ok := attributeSwitch(value)
		if !ok {
			return invalid
		}
		n.sounds = soundsOff
		if on {
			n.sounds = soundsOn
		}
		return nil
	}
	if n.typ == qVector {
		switch strings.ToLower(name) {
		case "yield_distance_as":
			if n.yieldGiven {
				return CodedError("SEARCH_FIELD_DUP ", "Distance field was specified twice for vector query: "+n.yield+" and "+value)
			}
			n.yield = value
			return nil
		case "shard_k_ratio":
			// It is for shards; a server alone only checks it.
			return checkShardRatio(value)
		case "ef_runtime", "epsilon", "hybrid_policy", "batch_size", "rerank":
			// They are checked once the field is known to have vectors.
			n.vecAttrs = append(n.vecAttrs, [2]string{name, value})
			return nil
		}
	}
	return CodedError("SEARCH_OPTION_INVALID ", "Invalid attribute "+name)
}

// soundsAttr is what a clause's $phonetic says.
type soundsAttr uint8

const (
	soundsUnset soundsAttr = iota
	soundsOn
	soundsOff
)

func attributeSwitch(value string) (on, ok bool) {
	switch strings.ToLower(value) {
	case "true", "1":
		return true, true
	case "false", "0":
		return false, true
	}
	return false, false
}

// attributeNumber reads a decimal number, an infinity or a NaN, which spaces
// may precede.
func attributeNumber(value string) (float64, bool) {
	value = trimSpaceLeft(value)
	unsigned := strings.TrimLeft(value, "+-")
	if len(value)-len(unsigned) < 2 && strings.EqualFold(unsigned, "nan") {
		if value[0] == '-' {
			return wrongNaN, true
		}
		return math.NaN(), true
	}
	if strings.ContainsAny(value, "xX") {
		return 0, false
	}
	return ParseNumber(value)
}

func checkShardRatio(value string) error {
	ratio, ok := attributeNumber(value)
	switch {
	case !ok:
		return CodedError("SEARCH_QUERY_BAD ", "Invalid shard k ratio value '"+value+"'")
	case ratio <= 0 || ratio > 1:
		return CodedError("SEARCH_QUERY_BAD ", "Invalid shard k ratio value: Shard k ratio must be greater than 0 and at most 1 (got "+FormatCG(ratio)+")")
	}
	return nil
}
