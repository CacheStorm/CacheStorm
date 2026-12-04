package command

import "testing"

// RediSearch 8.12 keeps a SORTABLE JSON field (always UNF) in the sorting
// vector as JSON_LoadDocumentField stores it: a path's single value as it
// is, whatever the path, and an array or several values as the pair of
// the first value and the matches. From dialect 3 on every read of the
// field comes from there, so a single value replies plain and a null not
// at all; before it only the SORTBY field, returned under its own name,
// does (an array's first value). FORMAT EXPAND replies numbers as RESP3
// integers or doubles. The replies are Redis 8.12's.
func TestSearchJSONSortableValuesAsRediSearch812(t *testing.T) {
	h := newSearchHarness(t)
	RegisterJSONCommands(h.router)
	h.expect("+OK\r\n", "FT.CREATE", "js", "ON", "JSON", "PREFIX", "1", "js:", "SCHEMA", "$.x", "AS", "xs", "TEXT", "SORTABLE", "$.n[*]", "AS", "n", "NUMERIC", "SORTABLE", "$.m", "AS", "m", "NUMERIC", "SORTABLE", "$.x[*]", "AS", "xw", "TEXT", "SORTABLE")
	h.expect("+OK\r\n", "JSON.SET", "js:0", "$", `{"x":["Blue","red dog"],"n":[8],"m":[3,4]}`)
	h.expect("+OK\r\n", "JSON.SET", "js:1", "$", `{"x":"Plain Text","n":[5],"m":7}`)
	h.expect("+OK\r\n", "JSON.SET", "js:2", "$", `{"x":null,"n":[],"m":[]}`)
	h.expect("+OK\r\n", "JSON.SET", "js:3", "$", `{"x":["only"],"n":[1,2],"m":null}`)
	h.expect("*7\r\n:3\r\n$4\r\njs:0\r\n*2\r\n$2\r\nxs\r\n$4\r\nBlue\r\n$4\r\njs:3\r\n*2\r\n$2\r\nxs\r\n$4\r\nonly\r\n$4\r\njs:1\r\n*2\r\n$2\r\nxs\r\n$10\r\nPlain Text\r\n", "FT.SEARCH", "js", "*", "SORTBY", "xs", "RETURN", "1", "xs", "DIALECT", "2")
	h.expect("*7\r\n:3\r\n$4\r\njs:0\r\n*2\r\n$1\r\ny\r\n$18\r\n[\"Blue\",\"red dog\"]\r\n$4\r\njs:3\r\n*2\r\n$1\r\ny\r\n$8\r\n[\"only\"]\r\n$4\r\njs:1\r\n*2\r\n$1\r\ny\r\n$10\r\nPlain Text\r\n", "FT.SEARCH", "js", "*", "SORTBY", "xs", "RETURN", "3", "xs", "AS", "y", "DIALECT", "2")
	h.expect("*7\r\n:3\r\n$4\r\njs:0\r\n*4\r\n$1\r\nm\r\n$1\r\n3\r\n$2\r\nxs\r\n$18\r\n[\"Blue\",\"red dog\"]\r\n$4\r\njs:1\r\n*4\r\n$1\r\nm\r\n$1\r\n7\r\n$2\r\nxs\r\n$10\r\nPlain Text\r\n$4\r\njs:3\r\n*2\r\n$2\r\nxs\r\n$8\r\n[\"only\"]\r\n", "FT.SEARCH", "js", "*", "SORTBY", "m", "RETURN", "2", "m", "xs", "DIALECT", "2")
	h.expect("*7\r\n:3\r\n$4\r\njs:3\r\n*4\r\n$2\r\nxs\r\n$8\r\n[\"only\"]\r\n$1\r\nm\r\n$-1\r\n$4\r\njs:1\r\n*4\r\n$2\r\nxs\r\n$10\r\nPlain Text\r\n$1\r\nm\r\n$1\r\n7\r\n$4\r\njs:0\r\n*4\r\n$2\r\nxs\r\n$18\r\n[\"Blue\",\"red dog\"]\r\n$1\r\nm\r\n$5\r\n[3,4]\r\n", "FT.SEARCH", "js", "*", "SORTBY", "n", "RETURN", "2", "xs", "m", "DIALECT", "2")
	h.expect("*7\r\n:3\r\n$4\r\njs:1\r\n*4\r\n$1\r\nn\r\n$1\r\n5\r\n$1\r\nm\r\n$1\r\n7\r\n$4\r\njs:3\r\n*2\r\n$1\r\nn\r\n$5\r\n[1,2]\r\n$4\r\njs:0\r\n*4\r\n$1\r\nn\r\n$1\r\n8\r\n$1\r\nm\r\n$7\r\n[[3,4]]\r\n", "FT.SEARCH", "js", "*", "RETURN", "2", "n", "m", "DIALECT", "3")
	h.expect("*7\r\n:3\r\n$4\r\njs:0\r\n*4\r\n$1\r\nm\r\n$7\r\n[[3,4]]\r\n$2\r\nxw\r\n$18\r\n[\"Blue\",\"red dog\"]\r\n$4\r\njs:1\r\n*2\r\n$1\r\nm\r\n$1\r\n7\r\n$4\r\njs:3\r\n*2\r\n$2\r\nxw\r\n$4\r\nonly\r\n", "FT.SEARCH", "js", "*", "SORTBY", "m", "RETURN", "2", "m", "xw", "DIALECT", "3")
	h.expect("*4\r\n:3\r\n*6\r\n$1\r\nn\r\n$1\r\n8\r\n$1\r\nm\r\n$7\r\n[[3,4]]\r\n$2\r\nxw\r\n$18\r\n[\"Blue\",\"red dog\"]\r\n*4\r\n$1\r\nn\r\n$1\r\n5\r\n$1\r\nm\r\n$1\r\n7\r\n*4\r\n$1\r\nn\r\n$5\r\n[1,2]\r\n$2\r\nxw\r\n$4\r\nonly\r\n", "FT.AGGREGATE", "js", "*", "LOAD", "3", "@n", "@m", "@xw", "DIALECT", "3")
	h.expect("*4\r\n:3\r\n*2\r\n$1\r\nn\r\n$5\r\n[1,2]\r\n*2\r\n$1\r\nn\r\n$1\r\n5\r\n*2\r\n$1\r\nn\r\n$1\r\n8\r\n", "FT.AGGREGATE", "js", "*", "LOAD", "1", "@n", "SORTBY", "1", "@n", "DIALECT", "3")
	h.resp3 = true
	h.expect("%5\r\n+attributes\r\n*0\r\n+format\r\n+EXPAND\r\n+results\r\n*3\r\n%3\r\n+id\r\n$4\r\njs:1\r\n+extra_attributes\r\n%2\r\n$1\r\nn\r\n:5\r\n$1\r\nm\r\n:7\r\n+values\r\n*0\r\n%3\r\n+id\r\n$4\r\njs:3\r\n+extra_attributes\r\n%2\r\n$1\r\nn\r\n*2\r\n:1\r\n:2\r\n$2\r\nxw\r\n$4\r\nonly\r\n+values\r\n*0\r\n%3\r\n+id\r\n$4\r\njs:0\r\n+extra_attributes\r\n%3\r\n$1\r\nn\r\n:8\r\n$1\r\nm\r\n*1\r\n*2\r\n:3\r\n:4\r\n$2\r\nxw\r\n*2\r\n$4\r\nBlue\r\n$7\r\nred dog\r\n+values\r\n*0\r\n+total_results\r\n:3\r\n+warning\r\n*0\r\n", "FT.SEARCH", "js", "*", "RETURN", "3", "n", "m", "xw", "FORMAT", "EXPAND", "DIALECT", "3")
	h.expect("%5\r\n+attributes\r\n*0\r\n+format\r\n+EXPAND\r\n+results\r\n*3\r\n%2\r\n+extra_attributes\r\n%2\r\n$1\r\nn\r\n:8\r\n$1\r\nm\r\n*1\r\n*2\r\n:3\r\n:4\r\n+values\r\n*0\r\n%2\r\n+extra_attributes\r\n%2\r\n$1\r\nn\r\n:5\r\n$1\r\nm\r\n:7\r\n+values\r\n*0\r\n%2\r\n+extra_attributes\r\n%1\r\n$1\r\nn\r\n*2\r\n:1\r\n:2\r\n+values\r\n*0\r\n+total_results\r\n:3\r\n+warning\r\n*0\r\n", "FT.AGGREGATE", "js", "*", "LOAD", "2", "@n", "@m", "FORMAT", "EXPAND", "DIALECT", "3")
	h.expect("%5\r\n+attributes\r\n*0\r\n+format\r\n+EXPAND\r\n+results\r\n*1\r\n%2\r\n+extra_attributes\r\n%5\r\n$1\r\na\r\n:3\r\n$1\r\nb\r\n,0.25\r\n$1\r\nc\r\n,1e+300\r\n$1\r\nd\r\n:0\r\n$1\r\ne\r\n$1\r\n7\r\n+values\r\n*0\r\n+total_results\r\n:1\r\n+warning\r\n*0\r\n", "FT.AGGREGATE", "js", "*", "APPLY", "2 + 1", "AS", "a", "APPLY", "0.25", "AS", "b", "APPLY", "1e300", "AS", "c", "APPLY", "-0", "AS", "d", "APPLY", "'7'", "AS", "e", "LIMIT", "0", "1", "FORMAT", "EXPAND", "DIALECT", "3")
	h.expect("%5\r\n+attributes\r\n*0\r\n+format\r\n+EXPAND\r\n+results\r\n*1\r\n%2\r\n+extra_attributes\r\n%4\r\n$1\r\nb\r\n,1.5\r\n$3\r\ncnt\r\n:3\r\n$2\r\nav\r\n,1.5\r\n$2\r\ntl\r\n*1\r\n,1.5\r\n+values\r\n*0\r\n+total_results\r\n:1\r\n+warning\r\n*0\r\n", "FT.AGGREGATE", "js", "*", "APPLY", "1.5", "AS", "b", "GROUPBY", "1", "@b", "REDUCE", "COUNT", "0", "AS", "cnt", "REDUCE", "AVG", "1", "@b", "AS", "av", "REDUCE", "TOLIST", "1", "@b", "AS", "tl", "FORMAT", "EXPAND", "DIALECT", "3")
	h.expect("%5\r\n+attributes\r\n*0\r\n+format\r\n+EXPAND\r\n+results\r\n*1\r\n%3\r\n+id\r\n$4\r\njs:1\r\n+extra_attributes\r\n%2\r\n$1\r\na\r\n:3\r\n$1\r\n$\r\n*1\r\n%3\r\n$1\r\nx\r\n$10\r\nPlain Text\r\n$1\r\nn\r\n*1\r\n:5\r\n$1\r\nm\r\n:7\r\n+values\r\n*0\r\n+total_results\r\n:3\r\n+warning\r\n*0\r\n", "FT.SEARCH", "js", "*", "APPLY", "2 + 1", "AS", "a", "LIMIT", "0", "1", "FORMAT", "EXPAND", "DIALECT", "3")
}
