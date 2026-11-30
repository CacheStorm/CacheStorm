package command

import "testing"

// A suffix trie files a document's terms in the order RediSearch's forward
// index iterates them (the replies are a new Redis 8.2 process's): a hash
// table of FNV-1a hashes whose buckets a term goes to the head of, sized
// for the process's first document and grown by the documents since. The
// order decides the term of a *suffix union a document scores by.
func TestSearchSuffixTrieOrder(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "x", "ON", "HASH", "PREFIX", "1", "a:", "SCHEMA", "title", "TEXT", "WITHSUFFIXTRIE", "body", "TEXT")
	// the suffix trie holds a document's terms in its forward index's order, a hash table's: "jumping" before "running" here, so *ing scores jumping
	h.expect(":2\r\n", "HSET", "a:1", "title", "of quick running jumping", "body", "naive")
	h.expect(":2\r\n", "HSET", "a:2", "body", "jumping running red apple lazy", "title", "hello lazy run lazy")
	h.expect(":1\r\n", "HSET", "a:3", "title", "walking talking singing ringing")
	h.expect(":1\r\n", "HSET", "a:4", "body", "singing walking talking ringing")
	h.expect("*9\r\n:4\r\n$3\r\na:1\r\n$18\r\n0.7679472375128897\r\n$3\r\na:3\r\n$18\r\n0.7679472375128897\r\n$3\r\na:4\r\n$18\r\n0.7679472375128897\r\n$3\r\na:2\r\n$18\r\n0.5364053536193283\r\n", "FT.SEARCH", "x", "*ing", "WITHSCORES", "NOCONTENT")
	h.expect("*7\r\n:2\r\n$3\r\na:4\r\n*2\r\n$18\r\n0.7679472375128897\r\n*2\r\n+Final BM25 : words BM25 0.77 * document score 1.00\r\n*1\r\n*2\r\n+(Weight 1.00 * children BM25 0.77)\r\n*2\r\n+Irrelevant token -> score is 0\r\n*2\r\n+(Weight 1.00 * children BM25 0.77)\r\n*1\r\n+talking: (0.77 = Weight 1.00 * IDF 0.69 * (F 1.00 * (k1 1.2 + 1)) / (F 1.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 4 / Average Doc Len 5.25)))\r\n*2\r\n$4\r\nbody\r\n$31\r\nsinging walking talking ringing\r\n$3\r\na:2\r\n*2\r\n$18\r\n0.5364053536193283\r\n*2\r\n+Final BM25 : words BM25 0.54 * document score 1.00\r\n*1\r\n*2\r\n+(Weight 1.00 * children BM25 0.54)\r\n*2\r\n+Irrelevant token -> score is 0\r\n*2\r\n+(Weight 1.00 * children BM25 0.54)\r\n*1\r\n+jumping: (0.54 = Weight 1.00 * IDF 0.69 * (F 1.00 * (k1 1.2 + 1)) / (F 1.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 9 / Average Doc Len 5.25)))\r\n*4\r\n$4\r\nbody\r\n$30\r\njumping running red apple lazy\r\n$5\r\ntitle\r\n$19\r\nhello lazy run lazy\r\n", "FT.SEARCH", "x", "*ing", "WITHSCORES", "EXPLAINSCORE", "INKEYS", "2", "a:2", "a:4")
	h.expect("*5\r\n:2\r\n$3\r\na:3\r\n$18\r\n0.7679472375128897\r\n$3\r\na:4\r\n$18\r\n0.7679472375128897\r\n", "FT.SEARCH", "x", "*alk*", "WITHSCORES", "NOCONTENT")
	h.expect("*9\r\n:4\r\n$3\r\na:1\r\n$18\r\n0.7679472375128897\r\n$3\r\na:3\r\n$18\r\n0.7679472375128897\r\n$3\r\na:4\r\n$18\r\n0.7679472375128897\r\n$3\r\na:2\r\n$18\r\n0.5364053536193283\r\n", "FT.SEARCH", "x", "w'*in?'", "WITHSCORES", "NOCONTENT", "DIALECT", "2")
}
