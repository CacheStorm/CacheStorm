package command

import (
	"strings"
	"testing"
)

// Found by comparing FT.CREATE and FT.ALTER with Redis 8.2 (a scratch
// fuzzer of index definitions); the replies are Redis 8.2's but for
// FT.INFO's memory figures, which are CacheStorm's estimates.

// FT.CREATE reads its arguments as RediSearch's IndexSpec parser does:
// the index options in any order (the last ON and PREFIX count), the
// rule's values (a score from 0 to 1 read as fast_float reads its start,
// a known language, a FILTER expression), then SCHEMA and each field's
// type with that type's options, SORTABLE [UNF] and NOINDEX; numbers as
// Redis' strict string2ll and string2d read them. FT.INFO shows the
// options and the rule as Redis does; a SORTABLE JSON field is UNF and a
// JSON TAG has no separator.
func TestCreateArgumentsAsRediSearchReadsThem(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for weight: Could not convert argument to expected type\r\n", "FT.CREATE", "c1", "SCHEMA", "t", "TEXT", "WEIGHT", "x")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for weight: Could not convert argument to expected type\r\n", "FT.CREATE", "c1", "SCHEMA", "t", "TEXT", "WEIGHT", " 2")
	h.expect("-SEARCH_PARSE_ARGS SEPARATOR requires an argument\r\n", "FT.CREATE", "c1", "SCHEMA", "t", "TAG", "SEPARATOR")
	h.expect("-SEARCH_PARSE_ARGS Tag separator must be a single character. Got `%s`ab\r\n", "FT.CREATE", "c1", "SCHEMA", "t", "TAG", "SEPARATOR", "ab")
	h.expect("-SEARCH_ADD_ARGS Invalid rule type: FOO\r\n", "FT.CREATE", "c1", "ON", "FOO", "SCHEMA", "t", "TEXT")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for PREFIX: Could not convert argument to expected type\r\n", "FT.CREATE", "c1", "PREFIX", "x", "SCHEMA", "t", "TEXT")
	h.expect("-SEARCH_ARG_UNRECOGNIZED Unknown argument `t`\r\n", "FT.CREATE", "c1", "PREFIX", "2", "a", "SCHEMA", "t", "TEXT")
	h.expect("-SEARCH_EXPR Unknown symbol 'SCHEMA'\r\n", "FT.CREATE", "c1", "FILTER", "SCHEMA", "t", "TEXT")
	h.expect("-SEARCH_ADD_ARGS Invalid language\r\n", "FT.CREATE", "c1", "LANGUAGE", "xx", "SCHEMA", "t", "TEXT")
	h.expect("-SEARCH_ADD_ARGS Invalid score\r\n", "FT.CREATE", "c1", "SCORE", "2", "SCHEMA", "t", "TEXT")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for TEMPORARY: Could not convert argument to expected type\r\n", "FT.CREATE", "c1", "TEMPORARY", "x", "SCHEMA", "t", "TEXT")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for STOPWORDS: Could not convert argument to expected type\r\n", "FT.CREATE", "c1", "STOPWORDS", "x", "SCHEMA", "t", "TEXT")
	h.expect("-SEARCH_ARG_UNRECOGNIZED Unknown argument `FOO`\r\n", "FT.CREATE", "c1", "FOO", "SCHEMA", "t", "TEXT")
	h.expect("-SEARCH_ADD_ARGS Invalid argument for `INDEXALL`, use ENABLE/DISABLE\r\n", "FT.CREATE", "c1", "INDEXALL", "x", "SCHEMA", "t", "TEXT")
	h.expect("-SEARCH_QUERY_BAD MAXTEXTFIELDS cannot be used with NOFIELDS\r\n", "FT.CREATE", "c1", "MAXTEXTFIELDS", "NOFIELDS", "SCHEMA", "t", "TEXT")
	h.expect("-SEARCH_PARSE_ARGS Field `INDEXEMPTY` does not have a type\r\n", "FT.CREATE", "c1", "SCHEMA", "t", "NUMERIC", "INDEXEMPTY")
	h.expect("-SEARCH_PARSE_ARGS Field `INDEXMISSING` does not have a type\r\n", "FT.CREATE", "c1", "SCHEMA", "t", "TEXT", "NOINDEX", "INDEXMISSING")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for vector similarity HNSW index `M`: Could not convert argument to expected type\r\n", "FT.CREATE", "c1", "SCHEMA", "t", "VECTOR", "HNSW", "8", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2", "M", "x")
	h.expect("-SEARCH_PARSE_ARGS Missing mandatory parameter: cannot create FLAT index without specifying DISTANCE_METRIC argument\r\n", "FT.CREATE", "c1", "SCHEMA", "t", "VECTOR", "FLAT", "4", "TYPE", "FLOAT32", "DIM", "2")
	h.expect("-SEARCH_PARSE_ARGS Bad number of arguments for vector similarity index: got 5 but expected even number as algorithm parameters (should be submitted as named arguments)\r\n", "FT.CREATE", "c1", "SCHEMA", "t", "VECTOR", "FLAT", "5", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2")
	h.expect("-SEARCH_PATH_BAD Invalid JSONPath 'g' in attribute 'g' in index 'c1'\r\n", "FT.CREATE", "c1", "ON", "JSON", "SCHEMA", "g", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2")
	h.expect("+OK\r\n", "FT.CREATE", "c1", "SCHEMA", "t", "VECTOR", "HNSW", "8", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "IP", "M", "8", "NOINDEX", "TEXT", "SORTABLE")
	h.expect("*70\r\n+index_name\r\n+c1\r\n+index_options\r\n*0\r\n+index_definition\r\n*8\r\n+key_type\r\n+HASH\r\n+prefixes\r\n*1\r\n+\r\n+default_score\r\n$1\r\n1\r\n+indexes_all\r\n+false\r\n+attributes\r\n*2\r\n*20\r\n+identifier\r\n+t\r\n+attribute\r\n+t\r\n+type\r\n+VECTOR\r\n+algorithm\r\n+HNSW\r\n+data_type\r\n+FLOAT32\r\n+dim\r\n:2\r\n+distance_metric\r\n+IP\r\n+M\r\n:8\r\n+ef_construction\r\n:200\r\n+ef_runtime\r\n:10\r\n*9\r\n+identifier\r\n+NOINDEX\r\n+attribute\r\n+NOINDEX\r\n+type\r\n+TEXT\r\n+WEIGHT\r\n$1\r\n1\r\n+SORTABLE\r\n+num_docs\r\n:0\r\n+max_doc_id\r\n:0\r\n+num_terms\r\n:0\r\n+num_records\r\n:0\r\n+inverted_sz_mb\r\n$1\r\n0\r\n+vector_index_sz_mb\r\n$1\r\n0\r\n+total_inverted_index_blocks\r\n:0\r\n+offset_vectors_sz_mb\r\n$1\r\n0\r\n+doc_table_size_mb\r\n$8\r\n0.015625\r\n+sortable_values_size_mb\r\n$1\r\n0\r\n+key_table_size_mb\r\n$1\r\n0\r\n+tag_overhead_sz_mb\r\n$1\r\n0\r\n+text_overhead_sz_mb\r\n$1\r\n0\r\n+total_index_memory_sz_mb\r\n$8\r\n0.015625\r\n+geoshapes_sz_mb\r\n$1\r\n0\r\n+records_per_doc_avg\r\n$3\r\nnan\r\n+bytes_per_record_avg\r\n$3\r\nnan\r\n+offsets_per_term_avg\r\n$3\r\nnan\r\n+offset_bits_per_record_avg\r\n$3\r\nnan\r\n+hash_indexing_failures\r\n:0\r\n+total_indexing_time\r\n$1\r\n0\r\n+indexing\r\n:0\r\n+percent_indexed\r\n$1\r\n1\r\n+number_of_uses\r\n:0\r\n+number_of_admin_ops\r\n:1\r\n+cleaning\r\n:0\r\n+gc_stats\r\n*14\r\n+bytes_collected\r\n$1\r\n0\r\n+total_ms_run\r\n$1\r\n0\r\n+total_cycles\r\n$1\r\n0\r\n+average_cycle_time_ms\r\n$3\r\nnan\r\n+last_run_time_ms\r\n$1\r\n0\r\n+gc_numeric_trees_missed\r\n$1\r\n0\r\n+gc_blocks_denied\r\n$1\r\n0\r\n+cursor_stats\r\n*10\r\n+global_idle\r\n:0\r\n+global_total\r\n:0\r\n+index_capacity\r\n:128\r\n+index_total\r\n:0\r\n+index_total_internal\r\n:0\r\n+dialect_stats\r\n*8\r\n+dialect_1\r\n:0\r\n+dialect_2\r\n:0\r\n+dialect_3\r\n:0\r\n+dialect_4\r\n:0\r\n+Index Errors\r\n*8\r\n+indexing failures\r\n:0\r\n+last indexing error\r\n+N/A\r\n+last indexing error key\r\n$3\r\nN/A\r\n+background indexing status\r\n+OK\r\n+field statistics\r\n*2\r\n*14\r\n+identifier\r\n+t\r\n+attribute\r\n+t\r\n+Index Errors\r\n*6\r\n+indexing failures\r\n:0\r\n+last indexing error\r\n+N/A\r\n+last indexing error key\r\n$3\r\nN/A\r\n+memory\r\n:0\r\n+marked_deleted\r\n:0\r\n+direct_hnsw_insertions\r\n:0\r\n+flat_buffer_size\r\n:0\r\n*6\r\n+identifier\r\n+NOINDEX\r\n+attribute\r\n+NOINDEX\r\n+Index Errors\r\n*6\r\n+indexing failures\r\n:0\r\n+last indexing error\r\n+N/A\r\n+last indexing error key\r\n$3\r\nN/A\r\n", "FT.INFO", "c1")
	h.expect("+OK\r\n", "FT.DROPINDEX", "c1")
	h.expect("+OK\r\n", "FT.CREATE", "c2", "ON", "x", "ON", "HASH", "PREFIX", "1", "a:", "PREFIX", "1", "b:", "LANGUAGE", "german", "LANGUAGE_FIELD", "lf", "SCORE", "0.5x", "SCORE_FIELD", "sf", "PAYLOAD_FIELD", "", "FILTER", "@n>1", "INDEXALL", "ENABLE", "NOOFFSETS", "NOFREQS", "SCHEMA", "t", "TEXT", "n", "NUMERIC", "SORTABLE")
	h.expect("*70\r\n+index_name\r\n+c2\r\n+index_options\r\n*3\r\n+NOFREQS\r\n+NOOFFSETS\r\n+NOHL\r\n+index_definition\r\n*18\r\n+key_type\r\n+HASH\r\n+prefixes\r\n*1\r\n+b:\r\n+filter\r\n+@n>1\r\n+default_language\r\n+german\r\n+language_field\r\n+lf\r\n+default_score\r\n$3\r\n0.5\r\n+score_field\r\n+sf\r\n+payload_field\r\n+\r\n+indexes_all\r\n+true\r\n+attributes\r\n*2\r\n*8\r\n+identifier\r\n+t\r\n+attribute\r\n+t\r\n+type\r\n+TEXT\r\n+WEIGHT\r\n$1\r\n1\r\n*8\r\n+identifier\r\n+n\r\n+attribute\r\n+n\r\n+type\r\n+NUMERIC\r\n+SORTABLE\r\n+UNF\r\n+num_docs\r\n:0\r\n+max_doc_id\r\n:0\r\n+num_terms\r\n:0\r\n+num_records\r\n:0\r\n+inverted_sz_mb\r\n$1\r\n0\r\n+vector_index_sz_mb\r\n$1\r\n0\r\n+total_inverted_index_blocks\r\n:0\r\n+offset_vectors_sz_mb\r\n$1\r\n0\r\n+doc_table_size_mb\r\n$8\r\n0.015625\r\n+sortable_values_size_mb\r\n$1\r\n0\r\n+key_table_size_mb\r\n$1\r\n0\r\n+tag_overhead_sz_mb\r\n$1\r\n0\r\n+text_overhead_sz_mb\r\n$1\r\n0\r\n+total_index_memory_sz_mb\r\n$8\r\n0.015625\r\n+geoshapes_sz_mb\r\n$1\r\n0\r\n+records_per_doc_avg\r\n$3\r\nnan\r\n+bytes_per_record_avg\r\n$3\r\nnan\r\n+offsets_per_term_avg\r\n$3\r\nnan\r\n+offset_bits_per_record_avg\r\n$3\r\nnan\r\n+hash_indexing_failures\r\n:0\r\n+total_indexing_time\r\n$1\r\n0\r\n+indexing\r\n:0\r\n+percent_indexed\r\n$1\r\n1\r\n+number_of_uses\r\n:0\r\n+number_of_admin_ops\r\n:1\r\n+cleaning\r\n:0\r\n+gc_stats\r\n*14\r\n+bytes_collected\r\n$1\r\n0\r\n+total_ms_run\r\n$1\r\n0\r\n+total_cycles\r\n$1\r\n0\r\n+average_cycle_time_ms\r\n$3\r\nnan\r\n+last_run_time_ms\r\n$1\r\n0\r\n+gc_numeric_trees_missed\r\n$1\r\n0\r\n+gc_blocks_denied\r\n$1\r\n0\r\n+cursor_stats\r\n*10\r\n+global_idle\r\n:0\r\n+global_total\r\n:0\r\n+index_capacity\r\n:128\r\n+index_total\r\n:0\r\n+index_total_internal\r\n:0\r\n+dialect_stats\r\n*8\r\n+dialect_1\r\n:0\r\n+dialect_2\r\n:0\r\n+dialect_3\r\n:0\r\n+dialect_4\r\n:0\r\n+Index Errors\r\n*8\r\n+indexing failures\r\n:0\r\n+last indexing error\r\n+N/A\r\n+last indexing error key\r\n$3\r\nN/A\r\n+background indexing status\r\n+OK\r\n+field statistics\r\n*2\r\n*6\r\n+identifier\r\n+t\r\n+attribute\r\n+t\r\n+Index Errors\r\n*6\r\n+indexing failures\r\n:0\r\n+last indexing error\r\n+N/A\r\n+last indexing error key\r\n$3\r\nN/A\r\n*6\r\n+identifier\r\n+n\r\n+attribute\r\n+n\r\n+Index Errors\r\n*6\r\n+indexing failures\r\n:0\r\n+last indexing error\r\n+N/A\r\n+last indexing error key\r\n$3\r\nN/A\r\n", "FT.INFO", "c2")
	h.expect("+OK\r\n", "FT.CREATE", "c3", "ON", "JSON", "SCHEMA", "$.t", "AS", "t", "TEXT", "SORTABLE", "$.g", "AS", "g", "TAG", "SORTABLE")
	h.expect("*70\r\n+index_name\r\n+c3\r\n+index_options\r\n*0\r\n+index_definition\r\n*8\r\n+key_type\r\n+JSON\r\n+prefixes\r\n*1\r\n+\r\n+default_score\r\n$1\r\n1\r\n+indexes_all\r\n+false\r\n+attributes\r\n*2\r\n*10\r\n+identifier\r\n+$.t\r\n+attribute\r\n+t\r\n+type\r\n+TEXT\r\n+WEIGHT\r\n$1\r\n1\r\n+SORTABLE\r\n+UNF\r\n*10\r\n+identifier\r\n+$.g\r\n+attribute\r\n+g\r\n+type\r\n+TAG\r\n+SEPARATOR\r\n+\r\n+SORTABLE\r\n+UNF\r\n+num_docs\r\n:0\r\n+max_doc_id\r\n:0\r\n+num_terms\r\n:0\r\n+num_records\r\n:0\r\n+inverted_sz_mb\r\n$1\r\n0\r\n+vector_index_sz_mb\r\n$1\r\n0\r\n+total_inverted_index_blocks\r\n:0\r\n+offset_vectors_sz_mb\r\n$1\r\n0\r\n+doc_table_size_mb\r\n$8\r\n0.015625\r\n+sortable_values_size_mb\r\n$1\r\n0\r\n+key_table_size_mb\r\n$1\r\n0\r\n+tag_overhead_sz_mb\r\n$1\r\n0\r\n+text_overhead_sz_mb\r\n$1\r\n0\r\n+total_index_memory_sz_mb\r\n$8\r\n0.015625\r\n+geoshapes_sz_mb\r\n$1\r\n0\r\n+records_per_doc_avg\r\n$3\r\nnan\r\n+bytes_per_record_avg\r\n$3\r\nnan\r\n+offsets_per_term_avg\r\n$3\r\nnan\r\n+offset_bits_per_record_avg\r\n$3\r\nnan\r\n+hash_indexing_failures\r\n:0\r\n+total_indexing_time\r\n$1\r\n0\r\n+indexing\r\n:0\r\n+percent_indexed\r\n$1\r\n1\r\n+number_of_uses\r\n:0\r\n+number_of_admin_ops\r\n:1\r\n+cleaning\r\n:0\r\n+gc_stats\r\n*14\r\n+bytes_collected\r\n$1\r\n0\r\n+total_ms_run\r\n$1\r\n0\r\n+total_cycles\r\n$1\r\n0\r\n+average_cycle_time_ms\r\n$3\r\nnan\r\n+last_run_time_ms\r\n$1\r\n0\r\n+gc_numeric_trees_missed\r\n$1\r\n0\r\n+gc_blocks_denied\r\n$1\r\n0\r\n+cursor_stats\r\n*10\r\n+global_idle\r\n:0\r\n+global_total\r\n:0\r\n+index_capacity\r\n:128\r\n+index_total\r\n:0\r\n+index_total_internal\r\n:0\r\n+dialect_stats\r\n*8\r\n+dialect_1\r\n:0\r\n+dialect_2\r\n:0\r\n+dialect_3\r\n:0\r\n+dialect_4\r\n:0\r\n+Index Errors\r\n*8\r\n+indexing failures\r\n:0\r\n+last indexing error\r\n+N/A\r\n+last indexing error key\r\n$3\r\nN/A\r\n+background indexing status\r\n+OK\r\n+field statistics\r\n*2\r\n*6\r\n+identifier\r\n+$.t\r\n+attribute\r\n+t\r\n+Index Errors\r\n*6\r\n+indexing failures\r\n:0\r\n+last indexing error\r\n+N/A\r\n+last indexing error key\r\n$3\r\nN/A\r\n*6\r\n+identifier\r\n+$.g\r\n+attribute\r\n+g\r\n+Index Errors\r\n*6\r\n+indexing failures\r\n:0\r\n+last indexing error\r\n+N/A\r\n+last indexing error key\r\n$3\r\nN/A\r\n", "FT.INFO", "c3")
	h.expect("-SEARCH_INDEX_EXISTS Index already exists\r\n", "FT.CREATE", "c2", "SCHEMA", "t", "TEXT")
	h.expect("-SEARCH_PARSE_ARGS Field `y` does not have a type\r\n", "FT.ALTER", "c2", "SCHEMA", "ADD", "x", "TEXT", "y")
	h.expect("-SEARCH_PARSE_ARGS Tag separator must be a single character. Got `%s`ab\r\n", "FT.ALTER", "c2", "SCHEMA", "ADD", "x", "TAG", "SEPARATOR", "ab")
	h.expect("-ERR wrong number of arguments for 'FT.CREATE' command\r\n", "FT.CREATE")
	h.expect("-ERR wrong number of arguments for 'FT.ALTER' command\r\n", "FT.ALTER")
	h.expect("-ERR wrong number of arguments for 'FT.DICTADD' command\r\n", "FT.DICTADD")
}

// An index's FILTER decides which documents it holds, SCORE_FIELD gives
// each document its score (a value Redis cannot read as a number leaves
// the index's), PAYLOAD_FIELD its payload (WITHPAYLOADS, the HAMMING
// scorer against the query's PAYLOAD) and LANGUAGE_FIELD its language: a
// document in another language than English is not stemmed as English.
func TestCreateRuleFields(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "sc", "PREFIX", "1", "sc:", "SCORE_FIELD", "sf", "LANGUAGE_FIELD", "lf", "PAYLOAD_FIELD", "pf", "FILTER", "@n>1 || startswith(@__key, \"sc:x\")", "SCHEMA", "t", "TEXT", "n", "NUMERIC")
	h.expect(":4\r\n", "HSET", "sc:1", "t", "hello", "n", "5", "sf", "0.5", "pf", "abc")
	h.expect(":4\r\n", "HSET", "sc:2", "t", "hello", "n", "7", "sf", "2", "pf", "abd")
	h.expect(":2\r\n", "HSET", "sc:3", "t", "hello", "n", "0")
	h.expect(":3\r\n", "HSET", "sc:x4", "t", "hello", "n", "0", "sf", "x")
	h.expect(":3\r\n", "HSET", "sc:5", "t", "running", "n", "9", "lf", "german")
	h.expect(":3\r\n", "HSET", "sc:6", "t", "running", "n", "9", "lf", "english")
	h.expect("*7\r\n:3\r\n$4\r\nsc:2\r\n$1\r\n2\r\n$5\r\nsc:x4\r\n$1\r\n1\r\n$4\r\nsc:1\r\n$3\r\n0.5\r\n", "FT.SEARCH", "sc", "hello", "WITHSCORES", "NOCONTENT", "SCORER", "DOCSCORE")
	h.expect("*7\r\n:3\r\n$4\r\nsc:2\r\n$3\r\nabd\r\n$5\r\nsc:x4\r\n$-1\r\n$4\r\nsc:1\r\n$3\r\nabc\r\n", "FT.SEARCH", "sc", "hello", "WITHPAYLOADS", "NOCONTENT")
	h.expect("*7\r\n:3\r\n$4\r\nsc:1\r\n*2\r\n$1\r\n1\r\n+String length is 3. Bit count is 0. Result is (1 / count + 1) = 1.00\r\n$4\r\nsc:2\r\n*2\r\n$4\r\n0.25\r\n+String length is 3. Bit count is 3. Result is (1 / count + 1) = 0.25\r\n$5\r\nsc:x4\r\n*2\r\n$1\r\n0\r\n+Payloads provided to scorer vary in length\r\n", "FT.SEARCH", "sc", "hello", "WITHSCORES", "EXPLAINSCORE", "NOCONTENT", "SCORER", "HAMMING", "PAYLOAD", "abc")
	h.expect("*2\r\n:1\r\n$4\r\nsc:6\r\n", "FT.SEARCH", "sc", "run", "NOCONTENT")
	h.expect(":0\r\n", "HSET", "sc:3", "n", "3")
	h.expect("*5\r\n:4\r\n$4\r\nsc:2\r\n$5\r\nsc:x4\r\n$4\r\nsc:3\r\n$4\r\nsc:1\r\n", "FT.SEARCH", "sc", "hello", "NOCONTENT")
	h.expect("*5\r\n:4\r\n*2\r\n$7\r\n__score\r\n$3\r\n0.5\r\n*2\r\n$7\r\n__score\r\n$1\r\n1\r\n*2\r\n$7\r\n__score\r\n$1\r\n1\r\n*2\r\n$7\r\n__score\r\n$1\r\n2\r\n", "FT.AGGREGATE", "sc", "hello", "ADDSCORES", "SCORER", "DOCSCORE", "SORTBY", "1", "@__score")
}

// Replies of Redis 8.12.
func TestCreateDefinitionRules(t *testing.T) {
	h := newSearchHarness(t)
	vector := strings.Fields("TYPE FLOAT32 DIM 2 DISTANCE_METRIC L2")
	for _, c := range []struct{ args, reply string }{
		// Which of several errors is given.
		{"NOFIELDS MAXTEXTFIELDS ON x SCHEMA t TEXT", "-SEARCH_QUERY_BAD MAXTEXTFIELDS cannot be used with NOFIELDS"},
		{"SCORE 5 ON x SCHEMA t TEXT", "-SEARCH_ADD_ARGS Invalid rule type: x"},
		{"LANGUAGE x SCORE 5 SCHEMA t TEXT", "-SEARCH_ADD_ARGS Invalid score"},
		{"FILTER @a> LANGUAGE x SCHEMA t TEXT", "-SEARCH_ADD_ARGS Invalid language"},
		{"INDEXALL x FILTER @a> SCHEMA t TEXT", "-SEARCH_EXPR Syntax error at offset 2 near 'a'"},
		{"INDEXALL ENABLE FILTER @a> FOO", "-SEARCH_EXPR Syntax error at offset 2 near 'a'"},
		{"SCHEMA t TEXT t FOO", "-SEARCH_QUERY_BAD Duplicate field in schema - t"},
		{"SCHEMA t TEXT u AS", "-SEARCH_PARSE_ARGS AS requires an argument"},
		{"SCHEMA t\x00z TEXT", "-SEARCH_QUERY_BAD Field name cannot contain null bytes"},
		{"LANGUAGE chinese SCHEMA\x00z t TEXT", "+OK"},
		{"LANGUAGE polish SCHEMA t TEXT", "-SEARCH_ADD_ARGS Invalid language"},
		// Only TEXT fields among aliases, and vectors, need a JSONPath.
		{"ON JSON SCHEMA .x TEXT", "+OK"},
		{"ON JSON SCHEMA .x AS u TEXT", "-SEARCH_PATH_BAD Invalid JSONPath '.x' in attribute 'u' in index 'i'"},
		{"ON JSON SCHEMA $.a AS u TAG .x TEXT", "-SEARCH_PATH_BAD Invalid JSONPath '.x' in attribute '.x' in index 'i'"},
		{"ON JSON SCHEMA .x AS u TEXT NOINDEX", "+OK"},
		{"ON JSON NOOFFSETS SCHEMA .x AS u TEXT", "+OK"},
		{"ON JSON SCHEMA .x AS u TEXT WEIGHT x", "-SEARCH_PARSE_ARGS Bad arguments for weight: Could not convert argument to expected type"},
		{"ON JSON SCHEMA .v VECTOR FOO", "-SEARCH_PATH_BAD Invalid JSONPath '.v' in attribute '.v' in index 'i'"},
		{"SCHEMA v VECTOR FLAT 8 V INITIAL_CAP", "-SEARCH_PARSE_ARGS Bad arguments for vector similarity FLAT index `INITIAL_CAP`: Expected an argument, but none provided"},
		{"SCHEMA v VECTOR FLAT 8 DIM 2 TYPE FLOAT32", "-SEARCH_PARSE_ARGS Expected 8 parameters but got 4"},
		{"SCHEMA v VECTOR HNSW 8 DIM 2 TYPE FLOAT32", "-SEARCH_PARSE_ARGS Bad arguments for vector similarity: not enough arguments"},
		{"SCHEMA v VECTOR HNSW 8 V RERANK TRUE", "-SEARCH_QUERY_BAD RERANK is only supported for disk-based vector indexes"},
		{"SCHEMA v VECTOR FLAT 8 V RERANK TRUE", "-SEARCH_PARSE_ARGS Bad arguments for algorithm FLAT: RERANK"},
		{"SCHEMA v VECTOR HNSW 8 V EPSILON -1", "-SEARCH_PARSE_ARGS Bad arguments for vector similarity HNSW index `EPSILON`: Value is outside acceptable bounds"},
		{"SCHEMA v VECTOR SVS-VAMANA 10 TYPE FLOAT64 DIM x DISTANCE_METRIC L2 COMPRESSION x", "-SEARCH_PARSE_ARGS Not supported data type is given. Expected: FLOAT16, FLOAT32"},
		{"SCHEMA v VECTOR SVS-VAMANA 10 V TRAINING_THRESHOLD 5 COMPRESSION x", "-SEARCH_PARSE_ARGS Invalid TRAINING_THRESHOLD: cannot be lower than DEFAULT_BLOCK_SIZE (1024)"},
		{"SCHEMA v VECTOR SVS-VAMANA 8 V TRAINING_THRESHOLD 5000", "-SEARCH_PARSE_ARGS TRAINING_THRESHOLD is irrelevant when compression was not requested"},
		{"SCHEMA v VECTOR SVS-VAMANA 10 V COMPRESSION lvq8 REDUCE 1", "-SEARCH_PARSE_ARGS REDUCE is irrelevant when compression is not of type LeanVec"},
		{"SCHEMA v VECTOR SVS-VAMANA 10 V COMPRESSION LeanVec4x8 REDUCE 1", "+OK"},
	} {
		args := []string{"FT.CREATE", "i"}
		for _, a := range strings.Split(c.args, " ") {
			if a == "V" {
				args = append(args, vector...)
			} else {
				args = append(args, a)
			}
		}
		h.expect(c.reply+"\r\n", args...)
		if c.reply == "+OK" {
			h.expect("+OK\r\n", "FT.DROPINDEX", "i")
		}
	}
	// No parameter can lack its value and be read beyond the end.
	h.expect("-SEARCH_PARSE_ARGS Expected 12 parameters but got 6\r\n", append(strings.Fields("FT.CREATE i SCHEMA v VECTOR SVS-VAMANA 12"), vector...)...)
}

// An attribute can be added again under another name, and a field whose
// path is wrong is in no document.
func TestAlterNamesAndWrongPaths(t *testing.T) {
	h := newSearchHarness(t)
	RegisterJSONCommands(h.router)
	h.expect("+OK\r\n", "FT.CREATE", "a", "PREFIX", "1", "a:", "SCHEMA", "n", "AS", "z", "NUMERIC")
	h.expect("+OK\r\n", "FT.ALTER", "a", "SCHEMA", "ADD", "n", "TAG", "n", "AS", "q", "TEXT")
	h.expect("-SEARCH_QUERY_BAD Duplicate field in schema - z\r\n", "FT.ALTER", "a", "SCHEMA", "ADD", "z", "TAG")
	h.expect(":1\r\n", "HSET", "a:1", "n", "5")
	for _, q := range []string{"@z:[5 5]", "@n:{5}", "@q:5"} {
		h.expect("*2\r\n:1\r\n$3\r\na:1\r\n", "FT.SEARCH", "a", q, "NOCONTENT")
	}
	for _, typ := range []string{"TAG", "NUMERIC SORTABLE", "TEXT", "GEO", "GEOSHAPE"} {
		h.expect("+OK\r\n", append(append(strings.Fields("FT.CREATE j ON JSON PREFIX 1 j: SCHEMA $.["), strings.Fields(typ)...), "$.b", "AS", "b", "NUMERIC")...)
		h.expect("+OK\r\n", "JSON.SET", "j:1", "$", `{"b":1}`)
		h.expect("*2\r\n:1\r\n$3\r\nj:1\r\n", "FT.SEARCH", "j", "@b:[1 1]", "NOCONTENT")
		h.expect("*3\r\n:1\r\n$3\r\nj:1\r\n*0\r\n", "FT.SEARCH", "j", "*", "RETURN", "1", "$.[")
		h.expect("*2\r\n:1\r\n*0\r\n", "FT.AGGREGATE", "j", "*", "LOAD", "1", "@$.[")
		h.expect("+OK\r\n", "FT.DROPINDEX", "j")
	}
}
