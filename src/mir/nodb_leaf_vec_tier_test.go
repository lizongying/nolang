package mir

import (
	"strings"
	"testing"
)

// TestNodbLeafStructVecLeavesAreOwned pins the tier opt-in for nodb's leaf
// structs (ast.sql-node, token.token). These are the ELEMENT structs stored in
// []sql-node / []token owned by the parser/tokenizer. Their %vec leaves
// (sql-node.literal/kids, token.literal) are deep-cloned when a node/token is
// built and pushed, but were left OUT of the owned-leaf walk — so the struct
// destructor freed only the `text str` field and leaked the two vec buffers,
// one pair per node/token. On `DB.query('SELECT 1')` x5000 that was 600 KB in
// 10000 objects (2 leaked nodes/query).
//
// The assertion walks the same predicate the codegen uses: a struct is only
// safe once its owned-vec leaves appear in StructOwnedLeafFieldIdxs, which both
// emitStructDropHelper (free) and emitLeafFieldsCloneR (clone) consume. Gating
// one without the other is a double free, so this checks both directions via
// the emitted IR of a minimal repro.
const nodbLeafVecSrc = `
ast_sql_node {
    text str
    literal []byte
    kids []i64
}
box {
    nodes []ast_sql_node
}
mk = () (out box) {
    n ast_sql_node = ast_sql_node{ text: 'SELECT', literal: [], kids: [] }
    out.nodes.push(n)
}
main = () {
    b = mk()
    print(b.nodes.len())
}
`

func TestNodbLeafStructVecLeavesAreOwned(t *testing.T) {
	m := lowerForTest(t, nodbLeafVecSrc)
	key := m.StructKeyOf("ast_sql_node")
	if key == "" {
		t.Fatal("struct ast_sql_node not found")
	}
	idxs := m.StructOwnedLeafFieldIdxs(key)
	if len(idxs) < 3 {
		t.Fatalf("ast_sql_node owned-leaf fields = %v, want the str + 2 vec leaves (double-free-safe clone/drop pair)", idxs)
	}
	// The emitted struct destructor must free all three leaves, not just str.
	ir, err := m.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v", err)
	}
	dropBody := irFunc(ir, structDropName("%ast_sql_node"))
	if dropBody == "" {
		t.Fatalf("no struct drop helper emitted for ast_sql_node")
	}
	if c := strings.Count(dropBody, "call void @"); c < 3 {
		t.Errorf("ast_sql_node destructor makes %d free calls, want >= 3 (text/literal/kids):\n%s", c, dropBody)
	}
}
