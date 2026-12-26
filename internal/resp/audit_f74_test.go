package resp

import (
	"bytes"
	"testing"
)

func TestUintValuePastAnInteger(t *testing.T) {
	for _, c := range []struct {
		resp3 bool
		want  string
	}{
		{false, "*2\r\n$19\r\n9223372036854775808\r\n:9223372036854775807\r\n"},
		{true, "*2\r\n(9223372036854775808\r\n:9223372036854775807\r\n"},
	} {
		var b bytes.Buffer
		w := NewWriter(&b)
		w.SetRESP3(c.resp3)
		if err := w.WriteValue(ArrayValue([]*Value{UintValue(1 << 63), UintValue(1<<63 - 1)})); err != nil {
			t.Fatal(err)
		}
		if b.String() != c.want {
			t.Errorf("RESP3 %v: %q, want %q", c.resp3, b.String(), c.want)
		}
	}
	if got := UintValue(1 << 63).String(); got != "9223372036854775808" {
		t.Errorf("String() = %q", got)
	}
}
