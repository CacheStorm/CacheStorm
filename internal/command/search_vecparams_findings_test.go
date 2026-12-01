package command

import "testing"

// The replies are Redis 8.12's (RediSearch 8.12.1, VectorSimilarity
// 8128922c).

func vecParamsHarness(t *testing.T) *cursorHarness {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "hi", "SCHEMA", "v", "VECTOR", "HNSW", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2", "t", "TEXT", "n", "NUMERIC", "g", "TAG")
	h.expect("+OK\r\n", "FT.CREATE", "fi", "SCHEMA", "v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2", "t", "TEXT")
	h.expect(":4\r\n", "HSET", "d1", "v", "AAAABBBB", "t", "hello", "n", "5", "g", "x")
	return h
}

// A vector iterator resolves its query parameters as the vector library
// does, in order, and the error carries the library's own words after
// RediSearch's: the parameter must suit the index's algorithm and the
// kind of search (a KNN with a filter is a hybrid one; EPSILON is a
// range's), be given once, and be a positive number read whole by C's
// strtoll in base 0 or strtod.
func TestVectorParametersResolveAsVecSim(t *testing.T) {
	h := vecParamsHarness(t)
	q := func(index, query string) []string {
		return []string{"FT.SEARCH", index, query, "PARAMS", "2", "b", "AAAABBBB", "DIALECT", "2", "NOCONTENT"}
	}
	for _, c := range []struct{ index, query, want string }{
		{"hi", "*=>[KNN 2 @v $b EF_RUNTIME 5]", "*2\r\n:1\r\n$2\r\nd1\r\n"},
		{"hi", "*=>[KNN 2 @v $b EF_RUNTIME 0x10]", "*2\r\n:1\r\n$2\r\nd1\r\n"},
		{"hi", "*=>[KNN 2 @v $b EPSILON 0.1]", "-SEARCH_RANGE_ATTR_NON_RANGE range query attributes were sent for a non-range query (EPSILON is only valid for range queries)\r\n"},
		{"hi", "*=>[KNN 2 @v $b EF_RUNTIME 5 EF_RUNTIME 6]", "-SEARCH_PARAM_DUP Parameter was specified twice (EF_RUNTIME was specified more than once)\r\n"},
		{"hi", "*=>[KNN 2 @v $b EF_RUNTIME 0]", "-SEARCH_VALUE_BAD Invalid value was given (EF_RUNTIME must be a positive integer)\r\n"},
		{"hi", "*=>[KNN 2 @v $b EF_RUNTIME 9223372036854775807]", "-SEARCH_VALUE_BAD Invalid value was given (EF_RUNTIME must be a positive integer)\r\n"},
		{"hi", "*=>[KNN 2 @v $b FOO 1]", "-SEARCH_OPTION_INVALID Invalid option (Unknown query parameter: 'FOO')\r\n"},
		{"hi", "*=>[KNN 2 @v $b SHARD_K_RATIO 0.5]", "-SEARCH_OPTION_INVALID Invalid option (Unknown query parameter: 'SHARD_K_RATIO')\r\n"},
		{"hi", "*=>[KNN 2 @v $b BATCH_SIZE 3]", "-SEARCH_HYBRID_ATTR_NON_HYBRID hybrid query attributes were sent for a non-hybrid query (BATCH_SIZE is only valid for hybrid queries)\r\n"},
		{"hi", "hello=>[KNN 2 @v $b HYBRID_POLICY foo]", "-SEARCH_HYBRID_POLICY_BAD invalid hybrid policy was given (invalid value 'foo' for HYBRID_POLICY: expected 'batches' or 'adhoc_bf')\r\n"},
		{"hi", "hello=>[KNN 2 @v $b HYBRID_POLICY ADHOC_BF BATCH_SIZE 3]", "-SEARCH_ADHOC_BATCH_SIZE_IRRELEVANT 'batch size' is irrelevant for the selected policy (BATCH_SIZE is irrelevant for the 'adhoc_bf' hybrid policy)\r\n"},
		{"hi", "hello=>[KNN 2 @v $b HYBRID_POLICY ADHOC_BF EF_RUNTIME 3]", "-SEARCH_ADHOC_EF_RUNTIME_IRRELEVANT 'EF_RUNTIME' is irrelevant for the selected policy (EF_RUNTIME is irrelevant for the 'adhoc_bf' hybrid policy)\r\n"},
		{"hi", "hello=>[KNN 2 @v $b BATCH_SIZE 1 BATCH_SIZE 2]", "-SEARCH_PARAM_DUP Parameter was specified twice (BATCH_SIZE was specified more than once)\r\n"},
		{"hi", "*=>[KNN 2 @v $b RERANK TRUE]", "-SEARCH_OPTION_INVALID Invalid option (RERANK is only valid for disk-based HNSW indexes)\r\n"},
		{"hi", "*=>[KNN 2 @v $b USE_SEARCH_HISTORY ON]", "-SEARCH_OPTION_INVALID Invalid option (USE_SEARCH_HISTORY is only valid for SVS indexes)\r\n"},
		{"hi", "@v:[VECTOR_RANGE 1 $b]=>{$EPSILON:-1}", "-SEARCH_VALUE_BAD Invalid value was given (EPSILON must be a positive number)\r\n"},
		{"hi", "@v:[VECTOR_RANGE 1 $b]=>{$EPSILON:1e400}", "-SEARCH_VALUE_BAD Invalid value was given (EPSILON must be a positive number)\r\n"},
		{"hi", "@v:[VECTOR_RANGE 1 $b]=>{$EPSILON:nan}", "*2\r\n:1\r\n$2\r\nd1\r\n"},
		{"hi", "@v:[VECTOR_RANGE 1 $b]=>{$EF_RUNTIME:3}", "-SEARCH_OPTION_INVALID Invalid option (EF_RUNTIME is not a valid parameter for range queries)\r\n"},
		{"hi", "@v:[VECTOR_RANGE 1 $b]=>{$EPSILON:0.1; $EPSILON:0.2}", "-SEARCH_PARAM_DUP Parameter was specified twice (EPSILON was specified more than once)\r\n"},
		{"hi", "@v:[VECTOR_RANGE -1 $b]", "-SEARCH_QUERY_BAD Error parsing vector similarity query: negative radius (-1) given in a range query\r\n"},
		{"fi", "*=>[KNN 2 @v $b EF_RUNTIME 5]", "-SEARCH_OPTION_INVALID Invalid option (EF_RUNTIME is only valid for HNSW indexes)\r\n"},
		{"fi", "@v:[VECTOR_RANGE 1 $b]=>{$EPSILON:0.1}", "-SEARCH_OPTION_INVALID Invalid option (EPSILON is only valid for HNSW or SVS indexes)\r\n"},
	} {
		h.expect(c.want, q(c.index, c.query)...)
	}
}

// A filter that evaluates to no iterator at all (a numeric range beyond
// the field's values, a tag value no document has, a term without an
// index) builds no vector iterator, so nothing checks the vector clause;
// a filter of words, which the stemmer expands into a union, does.
func TestVectorParametersOfAnEmptyFilterGoUnchecked(t *testing.T) {
	h := vecParamsHarness(t)
	q := func(query string) []string {
		return []string{"FT.SEARCH", "hi", query, "PARAMS", "2", "b", "AAAABBBB", "DIALECT", "2", "NOCONTENT"}
	}
	h.expect("*1\r\n:0\r\n", q("@n:[100 200]=>[KNN 2 @v $b EF_RUNTIME 0]")...)
	h.expect("*1\r\n:0\r\n", q("@g:{y}=>[KNN 2 @v $b EF_RUNTIME 0]")...)
	h.expect("*1\r\n:0\r\n", q("123=>[KNN 2 @v $b EF_RUNTIME 0]")...)
	h.expect("-SEARCH_VALUE_BAD Invalid value was given (EF_RUNTIME must be a positive integer)\r\n", q("zzz=>[KNN 2 @v $b EF_RUNTIME 0]")...)
	h.expect("-SEARCH_VALUE_BAD Invalid value was given (EF_RUNTIME must be a positive integer)\r\n", q("@g:{y|z}=>[KNN 2 @v $b EF_RUNTIME 0]")...)
	h.expect("-SEARCH_VALUE_BAD Invalid value was given (EF_RUNTIME must be a positive integer)\r\n", q("(hello 123)=>[KNN 2 @v $b EF_RUNTIME 0]")...)
}

// A node's attributes are applied as the query is parsed: a vector node
// takes its search parameters, kept for its iterator, and SHARD_K_RATIO,
// checked there; an attribute nothing takes is refused by name.
func TestQueryAttributesAsRediSearch812AppliesThem(t *testing.T) {
	h := vecParamsHarness(t)
	q := func(query string) []string {
		return []string{"FT.SEARCH", "hi", query, "PARAMS", "2", "b", "AAAABBBB", "DIALECT", "2", "NOCONTENT"}
	}
	h.expect("*2\r\n:1\r\n$2\r\nd1\r\n", q("*=>[KNN 2 @v $b]=>{$shard_k_ratio:0.5}")...)
	h.expect("-SEARCH_QUERY_BAD Invalid shard k ratio value: Shard k ratio must be greater than 0 and at most 1 (got 2)\r\n", q("*=>[KNN 2 @v $b]=>{$shard_k_ratio:2}")...)
	h.expect("-SEARCH_QUERY_BAD Invalid shard k ratio value 'x'\r\n", q("*=>[KNN 2 @v $b]=>{$shard_k_ratio:x}")...)
	h.expect("-SEARCH_OPTION_INVALID Invalid attribute foo\r\n", q("*=>[KNN 2 @v $b]=>{$foo:1}")...)
	h.expect("-SEARCH_OPTION_INVALID Invalid attribute foo\r\n", q("hello=>{$foo:1}")...)
	h.expect("-SEARCH_OPTION_INVALID Invalid attribute SEARCH_WINDOW_SIZE\r\n", q("@v:[VECTOR_RANGE 1 $b]=>{$SEARCH_WINDOW_SIZE:3}")...)
	h.expect("-SEARCH_SYNTAX Invalid value (x) for `weight`\r\n", q("hello=>{$weight:x}")...)
	h.expect("-SEARCH_PARAM_DUP Parameter was specified twice (EF_RUNTIME was specified more than once)\r\n", q("*=>[KNN 2 @v $b EF_RUNTIME 5]=>{$ef_runtime:6}")...)
}

// RediSearch 8.12's FT.EXPLAIN builds the query's iterators before it
// describes them, so a vector clause is checked there too; SHARD_K_RATIO
// is no vector parameter and is not shown.
func TestExplainChecksTheVectorClause(t *testing.T) {
	h := vecParamsHarness(t)
	h.expect("-SEARCH_QUERY_BAD Error parsing vector similarity query: query vector blob size (3) does not match index's expected size (8).\r\n",
		"FT.EXPLAIN", "hi", "*=>[KNN 2 @v $b]", "PARAMS", "2", "b", "AAA", "DIALECT", "2")
	h.expect("-SEARCH_VALUE_BAD Invalid value was given (EF_RUNTIME must be a positive integer)\r\n",
		"FT.EXPLAIN", "hi", "*=>[KNN 2 @v $b EF_RUNTIME 0]", "PARAMS", "2", "b", "AAAABBBB", "DIALECT", "2")
	h.expect("-SEARCH_QUERY_BAD Error parsing vector similarity query: negative radius (-1) given in a range query\r\n",
		"FT.EXPLAIN", "hi", "@v:[VECTOR_RANGE -1 $b]", "PARAMS", "2", "b", "AAAABBBB", "DIALECT", "2")
	h.expect("$110\r\nVECTOR {K=2 nearest vectors to `$b` in vector index associated with field @v, yields distance as `__v_score`}\n\r\n",
		"FT.EXPLAIN", "hi", "*=>[KNN 2 @v $b]=>{$shard_k_ratio:0.5}", "PARAMS", "2", "b", "AAAABBBB", "DIALECT", "2")
}
