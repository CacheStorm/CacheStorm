package command

import "testing"

// Text is stemmed in its language, as RediSearch's Snowball 2.1.0 stemmers
// stem it (the replies are Redis 8.2's): a document in its LANGUAGE_FIELD's
// language or the index's LANGUAGE, a query in its LANGUAGE or the
// index's. CacheStorm stemmed English only.
func TestSearchLanguageStemming(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "de", "ON", "HASH", "PREFIX", "1", "de:", "LANGUAGE", "german", "SCHEMA", "t", "TEXT", "u", "TEXT", "NOSTEM")
	h.expect("+OK\r\n", "FT.CREATE", "ml", "ON", "HASH", "PREFIX", "1", "ml:", "LANGUAGE_FIELD", "lang", "SCHEMA", "t", "TEXT")
	h.expect("+OK\r\n", "FT.CREATE", "en", "ON", "HASH", "PREFIX", "1", "en:", "SCHEMA", "t", "TEXT")
	h.expect(":2\r\n", "HSET", "de:1", "t", "Die Kinder laufen schnell", "u", "laufen")
	h.expect(":2\r\n", "HSET", "de:2", "t", "Er läuft nach Hause", "u", "Häuser")
	h.expect(":2\r\n", "HSET", "de:3", "t", "laufende Häuser", "u", "gelaufen")
	h.expect(":2\r\n", "HSET", "ml:1", "t", "kitaplarımızdan biri", "lang", "turkish")
	h.expect(":2\r\n", "HSET", "ml:2", "t", "kitap okuyorum", "lang", "turkish")
	h.expect(":2\r\n", "HSET", "ml:3", "t", "les maisons blanches", "lang", "french")
	h.expect(":2\r\n", "HSET", "ml:4", "t", "maison blanche", "lang", "french")
	h.expect(":2\r\n", "HSET", "ml:5", "t", "running fast", "lang", "english")
	h.expect(":2\r\n", "HSET", "ml:6", "t", "running fast", "lang", "klingon")
	h.expect(":2\r\n", "HSET", "ml:7", "t", "кошками и собаками", "lang", "russian")
	h.expect(":2\r\n", "HSET", "ml:8", "t", "кошка", "lang", "russian")
	h.expect(":1\r\n", "HSET", "en:1", "t", "laufenden kitaplar")
	// stems of the index's language, the query's LANGUAGE, or a document's LANGUAGE_FIELD
	h.expect("*2\r\n:1\r\n$4\r\nde:1\r\n", "FT.SEARCH", "de", "laufen", "NOCONTENT")
	h.expect("*2\r\n:1\r\n$4\r\nde:3\r\n", "FT.SEARCH", "de", "laufend", "NOCONTENT")
	h.expect("*3\r\n:2\r\n$4\r\nde:3\r\n$4\r\nde:2\r\n", "FT.SEARCH", "de", "Haus", "NOCONTENT")
	h.expect("*2\r\n:1\r\n$4\r\nde:1\r\n", "FT.SEARCH", "de", "@u:laufen", "NOCONTENT")
	h.expect("*2\r\n:1\r\n$4\r\nde:3\r\n", "FT.SEARCH", "de", "@u:gelaufen", "NOCONTENT")
	h.expect("*2\r\n:1\r\n$4\r\nde:1\r\n", "FT.SEARCH", "de", "laufen", "NOCONTENT", "LANGUAGE", "english")
	h.expect("*2\r\n:1\r\n$4\r\nde:1\r\n", "FT.SEARCH", "de", "laufen", "NOCONTENT", "VERBATIM")
	h.expect("*3\r\n:1\r\n$4\r\nde:1\r\n$18\r\n2.2154596789190317\r\n", "FT.SEARCH", "de", "laufen", "WITHSCORES", "NOCONTENT")
	h.expect("*3\r\n:1\r\n$4\r\nde:1\r\n*4\r\n$1\r\nt\r\n$32\r\nDie Kinder <b>laufen</b> schnell\r\n$1\r\nu\r\n$13\r\n<b>laufen</b>\r\n", "FT.SEARCH", "de", "laufen", "HIGHLIGHT", "LIMIT", "0", "5")
	h.expect("*3\r\n:2\r\n$4\r\nml:1\r\n$4\r\nml:2\r\n", "FT.SEARCH", "ml", "kitap", "NOCONTENT", "LANGUAGE", "turkish")
	h.expect("*3\r\n:2\r\n$4\r\nml:1\r\n$4\r\nml:2\r\n", "FT.SEARCH", "ml", "kitap", "NOCONTENT")
	h.expect("*3\r\n:2\r\n$4\r\nml:3\r\n$4\r\nml:4\r\n", "FT.SEARCH", "ml", "maisons", "NOCONTENT", "LANGUAGE", "french")
	h.expect("*1\r\n:0\r\n", "FT.SEARCH", "ml", "blanc", "NOCONTENT", "LANGUAGE", "french")
	h.expect("*3\r\n:2\r\n$4\r\nml:5\r\n$4\r\nml:6\r\n", "FT.SEARCH", "ml", "run", "NOCONTENT")
	h.expect("*3\r\n:2\r\n$4\r\nml:8\r\n$4\r\nml:7\r\n", "FT.SEARCH", "ml", "кошка", "NOCONTENT", "LANGUAGE", "russian")
	h.expect("*2\r\n:1\r\n$4\r\nml:7\r\n", "FT.SEARCH", "ml", "собака", "NOCONTENT", "LANGUAGE", "russian")
	h.expect("*1\r\n:0\r\n", "FT.SEARCH", "en", "laufen", "NOCONTENT", "LANGUAGE", "german")
	h.expect("*1\r\n:0\r\n", "FT.SEARCH", "en", "kitap", "NOCONTENT", "LANGUAGE", "turkish")
	h.expect("$159\r\nINTERSECT {\n  UNION {\n    laufenden\n    +laufend(expanded)\n    laufend(expanded)\n  }\n  UNION {\n    schnelle\n    +schnell(expanded)\n    schnell(expanded)\n  }\n}\n\r\n", "FT.EXPLAIN", "de", "laufenden schnelle")
	h.expect("$13\r\n@u:laufenden\n\r\n", "FT.EXPLAIN", "de", "@u:laufenden")
	h.expect("$67\r\nUNION {\n  kitaplarımızdan\n  +kitap(expanded)\n  kitap(expanded)\n}\n\r\n", "FT.EXPLAIN", "en", "kitaplarımızdan", "LANGUAGE", "turkish")
	h.expect("$59\r\nUNION {\n  maisons\n  +maison(expanded)\n  maison(expanded)\n}\n\r\n", "FT.EXPLAIN", "en", "maisons", "LANGUAGE", "French")
	h.expect("$56\r\nUNION {\n  läuft\n  +lauft(expanded)\n  lauft(expanded)\n}\n\r\n", "FT.EXPLAIN", "en", "läuft", "LANGUAGE", "german")
	h.expect("$65\r\nUNION {\n  catalunya\n  +cataluny(expanded)\n  cataluny(expanded)\n}\n\r\n", "FT.EXPLAIN", "en", "catalunya", "LANGUAGE", "catalan")
	h.expect("$76\r\nUNION {\n  ελληνικά\n  +ελλην(expanded)\n  ελλην(expanded)\n}\n\r\n", "FT.EXPLAIN", "en", "ελληνικά", "LANGUAGE", "greek")
	h.expect("*3\r\n:2\r\n$4\r\nml:5\r\n$4\r\nml:6\r\n", "FT.SEARCH", "ml", "fast", "NOCONTENT", "LANGUAGE", "chinese")
}
