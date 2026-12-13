package parser

import (
	"bytes"
	"encoding/gob"
	"testing"

	"github.com/lizongying/nolang/lexer"
)

// 方法定義的簽名必須在 self 接收者槽補齊之後重算。
//
// `=` 形式方法的 parseFunctionBody 執行時 IsMethodDef 仍為 false，
// DeclaredResults 會把顯式 self（當時 Type 為 nil）算進結果列表，
// 登記成 funcSignatures["reader.bytes"] = ["", "?[]byte"]。
// returnTypeFromCallExpr 只接受長度為 1 的回傳列表，於是 fresh parse 下
// `raw ?= .bytes()` 推不出元素型別，後續 `first-opt = raw[0]` 的 `?byte`
// 推斷丟失；MIR 把 option 的 ok 標記折成常量，冷 AST cache 首次解析時
// 私鑰解析讀到錯誤資料（nossh openssh-keys 的 CI 失敗）。
//
// cache 命中路徑由 rebuildLocalSignatures 在 self 補齊後重算，一直正確。
// 本測試對拍兩條路徑，確保 fresh parse 不再落後。
func TestMethodSignatureFreshMatchesCacheRebuild(t *testing.T) {
	const src = `reader.bytes = (max-len i64) (self, out ?[]byte) {
    raw ?= .bytes(max-len)
    first-opt = raw[0]
}
`
	cfg := SemRebuildConfig{Filename: "method-sig.no"}

	p := New(lexer.New(src))
	cfg.Apply(p)
	fresh := p.ParseProgram()
	if fresh == nil || len(p.Errors()) > 0 {
		t.Fatalf("fresh parse errors: %v", p.Errors())
	}
	if got := fresh.Sem.InferredType(findFreshLetByName(fresh, "first-opt")); got != "?byte" {
		t.Fatalf("fresh parse: first-opt inferred %q, want ?byte", got)
	}
	wantHIR := ASTToHIR(fresh).Dump()

	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(&CachedProgram{Prog: fresh}); err != nil {
		t.Fatal(err)
	}
	var decoded CachedProgram
	if err := gob.NewDecoder(bytes.NewReader(buf.Bytes())).Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	BuildSemViews(decoded.Prog, cfg)

	if got := ASTToHIR(decoded.Prog).Dump(); got != wantHIR {
		t.Fatalf("HIR from rebuilt AST differs from fresh parse (%d vs %d bytes)", len(got), len(wantHIR))
	}
}

func findFreshLetByName(prog *Program, name string) Node {
	var found Node
	walkProgramNodes(prog, func(n Node) {
		if found != nil {
			return
		}
		if ls, ok := n.(*LetStatement); ok && ls.Name != nil && ls.Name.Value == name {
			found = n
		}
	})
	return found
}
