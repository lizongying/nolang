package checker

// actor_test.go — `actor[T]` 句柄的方法解析守門（P0-c）。
//
// 這裡只釘一條不對稱：
//
//	c.get()  → i64      本地方法，直接就是方法的宣告結果
//	h.get()  → ?i64     跨進程 call，傳輸可能失敗，結果包一層 option
//
// 兩個消費者（resolveCalleeSig 管引數、inferExprType 管回傳推斷）必須
// 同口徑。任何一邊漏了 actor 分支，都會讓 `v ?= h.get()` 這類寫法在
// 「引數查得到、回傳查不到」時靜默拆包——那正是 callee_sig.go 頂註解
// 記錄過的舊病，本檔是它的回歸網。

import (
	"testing"
)

func actorTestSigs() map[string]*funcSig {
	return map[string]*funcSig{
		"counter.inc": {
			ParamTypes: []paramInfo{{Name: "by", Type: "i64"}},
		},
		"counter.get": {
			ResultTypes: []paramInfo{{Name: "v", Type: "i64"}},
		},
	}
}

// 引數側：h.get() 必須解析到 counter.get，且結果被包成 ?i64。
func TestActorHandleCallSigOptionizesResult(t *testing.T) {
	vt := map[string]string{"h": "actor[counter]"}
	got := resolveCalleeSig(testCallMethod("h", "get"), actorTestSigs(), vt, nil, "")
	if got.Key != "counter.get" {
		t.Fatalf("key = %q, want counter.get", got.Key)
	}
	if len(got.Results) != 1 || got.Results[0] != "?i64" {
		t.Fatalf("results = %v, want [?i64]", got.Results)
	}
	if got.ReceiverType != "actor[counter]" {
		t.Fatalf("receiver = %q, want actor[counter]", got.ReceiverType)
	}
}

// 引數側：無結果的方法（cast 形）不能被包出一個 ?void。
func TestActorHandleCastSigHasNoResults(t *testing.T) {
	vt := map[string]string{"h": "actor[counter]"}
	got := resolveCalleeSig(testCallMethod("h", "inc"), actorTestSigs(), vt, nil, "")
	if got.Key != "counter.inc" {
		t.Fatalf("key = %q, want counter.inc", got.Key)
	}
	if len(got.Results) != 0 {
		t.Fatalf("results = %v, want none", got.Results)
	}
	if len(got.Params) != 1 || got.Params[0] != "i64" {
		t.Fatalf("params = %v, want [i64]", got.Params)
	}
}

// 引數側：`?actor[T]` 也要解包——`h: { ok -> it.get() }` 的 it 在某些
// 路徑上會被推斷成 ?actor[T]，不能因此查不到方法。
func TestActorHandleOptionReceiverResolves(t *testing.T) {
	vt := map[string]string{"h": "?actor[counter]"}
	got := resolveCalleeSig(testCallMethod("h", "get"), actorTestSigs(), vt, nil, "")
	if got.Key != "counter.get" || len(got.Results) != 1 || got.Results[0] != "?i64" {
		t.Fatalf("key=%q results=%v", got.Key, got.Results)
	}
}

// 回傳側：inferExprType 必須給出與 calleeSig 相同的 ?i64。
func TestInferActorHandleCallType(t *testing.T) {
	call := testCallMethod("h", "get")
	got := inferExprType(call, map[string]string{"h": "actor[counter]"}, map[string]string{"counter.get": "i64"}, "")
	if got != "?i64" {
		t.Fatalf("inferExprType = %q, want ?i64", got)
	}
}

// 對照組：本地結構體調用不能被 actor 分支污染，仍必須是裸 i64。
func TestLocalStructCallTypeUnchanged(t *testing.T) {
	call := testCallMethod("c", "get")
	got := inferExprType(call, map[string]string{"c": "counter"}, map[string]string{"counter.get": "i64"}, "")
	if got != "i64" {
		t.Fatalf("inferExprType = %q, want i64", got)
	}
	sig := resolveCalleeSig(call, actorTestSigs(), map[string]string{"c": "counter"}, nil, "")
	if len(sig.Results) != 1 || sig.Results[0] != "i64" {
		t.Fatalf("local results = %v, want [i64]", sig.Results)
	}
}

// 對照組：actor 上不存在的方法仍必須解析失敗，不能因為解包就「什麼都查得到」。
func TestActorHandleUnknownMethodStaysUnknown(t *testing.T) {
	vt := map[string]string{"h": "actor[counter]"}
	got := resolveCalleeSig(testCallMethod("h", "nope"), actorTestSigs(), vt, nil, "")
	if got.ok() {
		t.Fatalf("expected unknown callee for h.nope(), got key=%q origin=%s", got.Key, got.Origin)
	}
}

// actorElemRaw 的拼寫邊界：只認 `actor[...]`，其餘一律 false。
func TestActorElemRawSpelling(t *testing.T) {
	cases := []struct {
		in   string
		elem string
		ok   bool
	}{
		{"actor[counter]", "counter", true},
		{"?actor[counter]", "counter", true},
		{" actor[counter] ", "counter", true},
		{"actor[?counter]", "?counter", true},
		{"counter", "", false},
		{"actor[]", "", false},
		{"actorx[counter]", "", false},
		{"chan[counter]", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := actorHandleElem(c.in)
		if ok != c.ok || got != c.elem {
			t.Errorf("actorHandleElem(%q) = (%q,%v), want (%q,%v)", c.in, got, ok, c.elem, c.ok)
		}
	}
}
