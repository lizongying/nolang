package build

import (
	"testing"

	"github.com/lizongying/nolang/parser"
)

// TestResolveMethodCallSkipsUninhabitedOptionReceiver 鎖定 `?no` 接收者的方法
// 攤平禁令。
//
// 攤平（devirtualization）把 `r.m()` 改寫成 `T.m(r, …)`，其中 T 是接收者型別
// 剝掉 option 之後的內層型別 —— 對 `?i64` 是 `i64.pretty`，正確。但 `?no` 的
// 內層型別是無居民的 `no`：它沒有值，因此不可能有任何方法定義在它身上，攤平
// 產出的 `no.pretty` 必然不存在，codegen 收場為
//
//	nolang-codegen: unknown callee no.pretty in func f [m1rc000]
//
// 所以 `?no` 必須保留 DotExpression 原樣，交給 MIR 的 `$option.pretty` 內聯
// 渲染（nil → "nil"、err → boxed err.pretty），與插值 / option.pretty 一致。
func TestResolveMethodCallSkipsUninhabitedOptionReceiver(t *testing.T) {
	call := func(recvType string) (*parser.DotExpression, *parser.CallExpression, bool) {
		dot := &parser.DotExpression{
			Receiver: &parser.Identifier{Value: "r"},
			Property: "pretty",
		}
		ce := &parser.CallExpression{Function: dot}
		varTypes := map[string]string{"r": recvType}
		var newStmts []parser.Statement
		flattened := resolveMethodCall(dot, ce, nil, varTypes, &newStmts, nil, nil)
		return dot, ce, flattened
	}

	// `?no`：不攤平，AST 原樣（DotExpression 仍在 Function 位）。
	dot, ce, flattened := call("?no")
	if flattened {
		callee := ""
		if id, ok := ce.Function.(*parser.Identifier); ok {
			callee = id.Value
		}
		t.Fatalf("`?no` receiver must NOT be flattened; got callee %q", callee)
	}
	if ce.Function != parser.Expression(dot) {
		t.Fatalf("`?no` call must keep its DotExpression, got %T", ce.Function)
	}
	if len(ce.Arguments) != 0 {
		t.Fatalf("`?no` call must not gain a receiver argument, got %d args", len(ce.Arguments))
	}

	// 對照組 `?i64`：仍然照舊剝掉 option 攤平（行為不能被這條禁令波及）。
	_, ce64, flattened64 := call("?i64")
	if !flattened64 {
		t.Fatal("`?i64` receiver must still be flattened")
	}
	id, ok := ce64.Function.(*parser.Identifier)
	if !ok || id.Value == "" {
		t.Fatalf("`?i64` flatten must yield a callee identifier, got %T", ce64.Function)
	}
	if id.Value == "no.pretty" {
		t.Fatalf("`?i64` flattened to the wrong callee %q", id.Value)
	}
}
