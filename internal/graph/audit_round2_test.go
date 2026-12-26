package graph

import "testing"

func TestMultiMatchEdgeReuseAndBoundRel(t *testing.T) {
	g := sample()
	r1, err := Query(g, "MATCH (a:Person)-[r:KNOWS]->(b:Person) MATCH (a)-[r]->(b) RETURN a.name, b.name")
	if err != nil || len(r1.Rows) != 2 {
		t.Fatalf("bound rel across MATCH: err=%v rows=%d", err, len(r1.Rows))
	}
	r2, err := Query(g, "MATCH (a:Person)-[:KNOWS]->(b:Person) MATCH (a)-[:KNOWS]->(c:Person) RETURN a.name, b.name, c.name")
	if err != nil || len(r2.Rows) != 2 {
		t.Fatalf("re-traverse across MATCH: err=%v rows=%d", err, len(r2.Rows))
	}
	r3, err := Query(g, "MATCH (a:Person)-[:KNOWS]->(b:Person), (a)-[:KNOWS]->(c:Person) RETURN a.name, b.name, c.name")
	if err != nil || len(r3.Rows) != 0 {
		t.Fatalf("same MATCH uniqueness: err=%v rows=%d", err, len(r3.Rows))
	}
}

func TestNaNComparisonsAndOrderBy(t *testing.T) {
	g := sample()
	r1, err := Query(g, "MATCH (n:Person {name: 'Alice'}) RETURN (0.0/0.0) <= 5, (0.0/0.0) >= 5, (0.0/0.0) <= 0 AND (0.0/0.0) >= 100")
	if err != nil {
		t.Fatal(err)
	}
	for i, cell := range r1.Rows[0] {
		if cell != false {
			t.Fatalf("cell[%d] = %v, want false", i, cell)
		}
	}
	r2, err := Query(g, "MATCH (p:Person) RETURN p.name, (toFloat(p.age) - 27.0) / (toFloat(p.age) - 27.0) * (100 - toFloat(p.age)) AS s ORDER BY s")
	if err != nil {
		t.Fatal(err)
	}
	if len(r2.Rows) != 3 || r2.Rows[0][0] != "Carol" || r2.Rows[1][0] != "Alice" || r2.Rows[2][0] != "Bob" {
		t.Fatalf("ORDER BY with NaN = %+v", r2.Rows)
	}
}

func TestListEqualityNullDoesNotMaskMismatch(t *testing.T) {
	g := sample()
	r1, err := Query(g, "MATCH (n:Person {name: 'Alice'}) RETURN [null, 1] = [null, 2], [null, 1] <> [null, 2], [null, 1] = [null, 1]")
	if err != nil {
		t.Fatal(err)
	}
	if r1.Rows[0][0] != false || r1.Rows[0][1] != true || r1.Rows[0][2] != nil {
		t.Fatalf("list equality = %+v, want [false true <nil>]", r1.Rows[0])
	}
}
