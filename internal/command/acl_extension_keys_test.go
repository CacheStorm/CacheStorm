package command

import (
	"slices"
	"testing"
)

// Extension commands that name more than one key returned only the first, so
// a user confined to ~user:* read, wrote and deleted any other key through
// BATCH.GET user:1 secret or KEY.COPY secret user:1. The write gate and
// cluster routing take a command's keys from the same place.
func TestCommandKeysOfMultiKeyExtensions(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"BATCH.GET", "a", "b"}, []string{"a", "b"}},
		{[]string{"BATCH.MGET", "a", "b"}, []string{"a", "b"}},
		{[]string{"BATCH.DEL", "a", "b"}, []string{"a", "b"}},
		{[]string{"BATCH.MDEL", "a", "b"}, []string{"a", "b"}},
		{[]string{"WARM.INVALIDATE", "a", "b"}, []string{"a", "b"}},
		{[]string{"BATCH.SET", "a", "1", "b", "2"}, []string{"a", "b"}},
		{[]string{"BATCH.MSET", "a", "1", "b", "2"}, []string{"a", "b"}},
		{[]string{"BATCH.EXEC", "GET", "a", "set", "b", "GET", "DEL", "c", "EXISTS", "d"}, []string{"a", "b", "c", "d"}},
		{[]string{"PIPELINE.EXEC", "SET", "a", "1", "GET", "b"}, []string{"a", "b"}},
		{[]string{"KEY.COPY", "a", "b", "REPLACE"}, []string{"a", "b"}},
		{[]string{"KEY.RENAME", "a", "b"}, []string{"a", "b"}},
		{[]string{"KEY.RENAMENX", "a", "b"}, []string{"a", "b"}},
		{[]string{"KEY.MOVE", "a", "ns"}, []string{"a", "ns:a"}},
		{[]string{"ARRAY.MERGE", "a", "b"}, []string{"a", "b"}},
		{[]string{"ARRAY.INTERSECT", "a", "b"}, []string{"a", "b"}},
		{[]string{"ARRAY.DIFF", "a", "b"}, []string{"a", "b"}},
		{[]string{"OBJECT.MERGE", "a", "b"}, []string{"a", "b"}},
		{[]string{"TENSOR.ADD", "a", "b"}, []string{"a", "b"}},
		{[]string{"VECTOR_CLOCK.MERGE", "a", "b"}, []string{"a", "b"}},
		{[]string{"VECTOR_CLOCK.COMPARE", "a", "b"}, []string{"a", "b"}},
	} {
		if got := CommandKeys(tc.args[0], aclB(tc.args[1:]...)); !slices.Equal(got, tc.want) {
			t.Errorf("%v: keys %v, want %v", tc.args, got, tc.want)
		}
	}
}
