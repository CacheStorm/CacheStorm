package store

import "testing"

// BenchmarkParseJSONPath parses without the cache.
func BenchmarkParseJSONPath(b *testing.B) {
	for _, p := range []string{"$", ".", "$.a.b[0]", "a.b", "$..[?(@.price < 10 && @.tag == 'x')]"} {
		b.Run(p, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := parseJSONPath(p); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
