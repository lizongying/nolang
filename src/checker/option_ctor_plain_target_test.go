package checker

import (
	"strings"
	"testing"
)

// 本檔是「裸 ok(...)/err(...) 賦給非 option 目標」的靜默降級回歸釘（2026-12-05）。
//
// 背景：`ok(x)` / `err(x)` 是語法層構造器，不在 inferExprType 查的 Go builtin
// 表、std 簽名表、funcTypes 這三張表裡，於是它對構造器一律回 ""。兩個賦值檢查
// 點（LetStatement 與 AssignExpression）的 15w45dqk 都掛在 `inferredType != ""`
// 守衛後面，整段被跳過；MIR 再把整值 option 的 {tag, data} 按 plain 槽寫下去。
//
// 實測（v0.4.56）：
//
//	x i64 = ok(42)                    → 編譯通過，x == 42
//	x i64 = err('zzz', code.index-out)→ 編譯通過，x == 8（code 的枚舉數字）
//
// 兩者都沒有任何診斷，是「錯誤被靜默降級成數字」。修法見 checker.go 的
// bareOptionCtorPayload 與兩個賦值檢查點新增的獨立判斷。
func TestBareOptionCtorRejectedOnPlainTarget(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "let_ok_into_i64",
			src: `f = () (out i64) {
    x i64 = ok(42)
    out = x
}`,
		},
		{
			name: "let_err_into_i64",
			src: `f = () (out i64) {
    x i64 = err('m')
    out = x
}`,
		},
		{
			name: "result_param_ok",
			src: `f = () (out i64) {
    out = ok(1)
}`,
		},
		{
			name: "result_param_err",
			src: `f = () (out i64) {
    out = err('m')
}`,
		},
		{
			name: "rebind_plain_ok",
			src: `f = () (out i64) {
    x i64 = 0
    x = ok(7)
    out = x
}`,
		},
		{
			name: "ok_into_str",
			src: `f = () (out i64) {
    s str = ok('a')
    out = 0
}`,
		},
		{
			name: "field_ok",
			src: `pt {
    x i64
}
f = () (out i64) {
    p pt = pt{x: 0}
    p.x = ok(5)
    out = p.x
}`,
		},
		{
			name: "field_err",
			src: `pt {
    x i64
}
f = () (out i64) {
    p pt = pt{x: 0}
    p.x = err('m')
    out = p.x
}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			results := ValidateTypes(parseProg(t, c.src))
			if n := countTrace(results, "15w45dqk"); n == 0 {
				t.Fatalf("a bare ok()/err() constructor on a plain target must be rejected, got 0; all: %v", results)
			}
		})
	}
}

// TestBareOptionCtorLegalShapes 是反向守衛：option 目標、顯式捨棄與新綁定推斷
// 都不得被誤報。少了這組，把守衛寫成「只要看到 ok/err 就報」也能讓上面的測試全綠。
func TestBareOptionCtorLegalShapes(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "let_ok_into_option",
			src: `f = () (out i64) {
    x ?i64 = ok(42)
    out = 0
    x: {
        ok -> {
            out = it
        }
        -> {
            out = 0
        }
    }
}`,
		},
		{
			name: "let_err_into_option",
			src: `f = () (out i64) {
    x ?i64 = err('m')
    out = 0
    x: {
        ok -> {
            out = it
        }
        -> {
            out = 0
        }
    }
}`,
		},
		{
			name: "result_param_option_ok",
			src: `f = () (out ?i64) {
    out = ok(1)
}`,
		},
		{
			name: "result_param_option_err",
			src: `f = () (out ?i64) {
    out = err('m')
}`,
		},
		{
			name: "plain_literal",
			src: `f = () (out i64) {
    x i64 = 42
    out = x
}`,
		},
		{
			// `ok`/`err` 是重載的：對同名 tagged enum 而言它們是**變體建構器**，
			// 不是 option 建構器。tests/tagged-enum.no 的 `p a-res = ok(5)` 就是
			// 這個形狀 —— 收窄到純量目標才不會把它們全部打成編譯錯誤。
			name: "tagged_enum_variant_ok",
			src: `res {
    ok(v i64),
    fail,
}
f = () (out i64) {
    p res = ok(5)
    out = 0
    p: {
        ok(v) -> {
            out = 1
        }
        fail -> {
            out = 2
        }
    }
}`,
		},
		{
			name: "tagged_enum_variant_err",
			src: `eres {
    err(m str),
    ok,
}
f = () (out i64) {
    q eres = err('x')
    out = 0
    q: {
        err(m) -> {
            out = 1
        }
        ok -> {
            out = 0
        }
    }
}`,
		},
		{
			name: "field_option_target",
			src: `pt {
    x ?i64
}
f = () (out i64) {
    p pt = pt{x: nil}
    p.x = ok(5)
    out = 0
    v = p.x
    v: {
        ok -> {
            out = it
        }
        -> {
            out = 0
        }
    }
}`,
		},
		{
			name: "explicit_discard",
			src: `f = () (out i64) {
    _ = ok(1)
    out = 0
}`,
		},
		{
			name: "fresh_binding_inferred",
			src: `f = () (out i64) {
    x = ok(1)
    out = 0
    x: {
        ok -> {
            out = it
        }
        -> {
            out = 0
        }
    }
}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			results := ValidateTypes(parseProg(t, c.src))
			if n := countTrace(results, "15w45dqk"); n != 0 {
				t.Fatalf("legal shape must not be rejected, got %d: %v", n, results)
			}
		})
	}
}

// TestBareOptionCtorMessage 釘住診斷內容：使用者要看到「為什麼錯」與「怎麼改」，
// 不是一句型別不符。訊息沿用 15w45dqk 的既有管道（含兩段式解包／match／`?=`／`_ =`）。
func TestBareOptionCtorMessage(t *testing.T) {
	results := ValidateTypes(parseProg(t, `f = () (out i64) {
    out = ok(1)
}`))
	var msg string
	for _, r := range results {
		if r.TraceID == "15w45dqk" {
			msg = r.Message
			break
		}
	}
	if msg == "" {
		t.Fatalf("expected a 15w45dqk diagnostic, got: %v", results)
	}
	for _, want := range []string{
		"cannot assign ?i64 value to i64 variable 'out'",
		"option cannot be unwrapped implicitly",
		"two-step unwrap",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("diagnostic must mention %q, got: %s", want, msg)
		}
	}
}

// 實參位置走的是 ValidateFuncArgs（funcargs.go 的獨立通道），不是 ValidateTypes
// ——後者只跑陳述式與綁定的型別檢查，看不到呼叫實參。搞錯入口會讓測試永遠綠。
func TestBareOptionCtorRejectedAsFunctionArgument(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "ok_into_i64_param",
			src: `take = (k i64) {
    print(k)
}
take(ok(1))`,
		},
		{
			name: "err_into_i64_param",
			src: `take = (k i64) {
    print(k)
}
take(err('m'))`,
		},
		{
			// 結果參數呼叫同樣不得把 option 當 plain 實參傳進去。
			name: "ok_into_result_param_fn",
			src: `take = (k i64) (out i64) {
    out = k
}
f = () (out i64) {
    out = take(ok(1))
}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			results := ValidateFuncArgs(parseProg(t, c.src), "")
			if n := countTrace(results, "6fgg3htw"); n == 0 {
				t.Fatalf("a bare ok()/err() argument on a plain parameter must be rejected, got 0; all: %v", results)
			}
		})
	}
}

// 反向守衛：形參本身是 option 時，ok(...) 必須照常可傳。
func TestBareOptionCtorAsArgumentLegal(t *testing.T) {
	results := ValidateFuncArgs(parseProg(t, `take = (k ?i64) {
    print(k)
}
take(ok(1))`), "")
	if n := countTrace(results, "6fgg3htw"); n != 0 {
		t.Fatalf("an option parameter must accept ok(...), got %d: %v", n, results)
	}
}
