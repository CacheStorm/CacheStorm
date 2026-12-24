package command

import (
	"strconv"
	"testing"
)

// The values are Redis 8.12's, but for QUANTILE, which is exact here.
func TestReducersOver600Rows(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "rd", "SCHEMA", "n", "NUMERIC", "s", "TAG")
	for i := 1; i <= 600; i++ {
		h.expect(":2\r\n", "HSET", "d"+strconv.Itoa(i), "n", strconv.Itoa(i*37%601), "s", "w"+strconv.Itoa(i%90))
	}
	for _, c := range []struct {
		want   string
		reduce []string
	}{
		{"600", []string{"COUNT", "0"}},
		{"180300", []string{"SUM", "1", "@n"}},
		{"300.5", []string{"AVG", "1", "@n"}},
		{"1", []string{"MIN", "1", "@n"}},
		{"600", []string{"MAX", "1", "@n"}},
		{"173.349358234", []string{"STDDEV", "1", "@n"}},
		{"90", []string{"COUNT_DISTINCT", "1", "@s"}},
		{"90", []string{"COUNT_DISTINCTISH", "1", "@s"}},
		{"566", []string{"COUNT_DISTINCTISH", "1", "@n"}},
		{"nan", []string{"SUM", "1", "@s"}},
		{"inf", []string{"MIN", "1", "@s"}},
		{"w86", []string{"FIRST_VALUE", "4", "@s", "BY", "@n", "DESC"}},
		{"325", []string{"FIRST_VALUE", "4", "@n", "BY", "@s", "ASC"}},
		{"300", []string{"QUANTILE", "2", "@n", "0.5"}},
		{"594", []string{"QUANTILE", "2", "@n", "0.99"}},
	} {
		args := append([]string{"FT.AGGREGATE", "rd", "*", "LOAD", "2", "@n", "@s", "GROUPBY", "0", "REDUCE"}, c.reduce...)
		h.expect("*2\r\n:1\r\n*2\r\n$1\r\nr\r\n$"+strconv.Itoa(len(c.want))+"\r\n"+c.want+"\r\n", append(args, "AS", "r")...)
	}
}

// Redis keeps the number 7 apart from the string "7" too, in an order of its
// own.
func TestToListKeepsTheOrderOfTheRows(t *testing.T) {
	h := newSearchHarness(t)
	RegisterJSONCommands(h.router)
	h.expect("+OK\r\n", "FT.CREATE", "tl", "ON", "JSON", "SCHEMA", "$.g", "AS", "g", "NUMERIC")
	for i, y := range []string{"9", "7", `"7"`, "9", "1"} {
		h.expect("+OK\r\n", "JSON.SET", "d"+strconv.Itoa(i), "$", `{"y":`+y+`}`)
	}
	h.expect("*2\r\n:1\r\n*2\r\n$1\r\nl\r\n*4\r\n$1\r\n9\r\n$1\r\n7\r\n$1\r\n7\r\n$1\r\n1\r\n",
		"FT.AGGREGATE", "tl", "*", "LOAD", "3", "$.y", "AS", "y", "GROUPBY", "0", "REDUCE", "TOLIST", "1", "@y", "AS", "l")
}
