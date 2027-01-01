package checker

import (
	"testing"
)

// Option patterns (ok/nil/err) require an option-typed subject. A plain value
// (e.g. `x i64 = 5`) has no ok tag, so `x: { ok -> ... }` silently never enters
// the ok arm — a real-world pitfall (nossh B1) that must be a type error.
// Contrast cases guard against false positives on real options, ordinary value
// matches, and enums whose variants happen to be named ok/nil/err.
func TestOptionPatternOnPlainSubject(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantErr bool
	}{
		{
			"plain-i64-ok-arm",
			"f = () {\n    x i64 = 5\n    x: {\n        ok -> print('OK')\n        -> print('FALL')\n    }\n}\n",
			true,
		},
		{
			"plain-i64-nil-arm",
			"f = () {\n    x i64 = 5\n    x: {\n        nil -> print('NIL')\n        -> print('FALL')\n    }\n}\n",
			true,
		},
		{
			"plain-i64-err-arm",
			"f = () {\n    x i64 = 5\n    x: {\n        err -> print('ERR')\n        -> print('FALL')\n    }\n}\n",
			true,
		},
		{
			"typed-option-ok-arm",
			"f = () {\n    x ?i64 = 5\n    x: {\n        ok -> print('OK')\n        -> print('FALL')\n    }\n}\n",
			false,
		},
		{
			// `?=` 重绑定后的变量虽在 sem 表里仍是 plain 型别，但承载的是 option
			// 载荷，写 ok 臂合法（std/yaml.no unescape-double 的真实形状）。
			"unwrap-rebound-plain-typed-ok-arm",
			"f = (a i64) (out ?i64) {\n    j = a + 2\n    #{overflow=wrap}\n    j ?= a + 4\n    out = j: {\n        ok -> it\n\n        -> 0\n    }\n}\n",
			false,
		},
		{
			"plain-value-match-no-option-arms",
			"f = () {\n    x i64 = 5\n    x: {\n        1 -> print('ONE')\n        -> print('FALL')\n    }\n}\n",
			false,
		},
		{
			"enum-variant-named-ok",
			"eres {\n    err(m str),\n    ok,\n}\nshow = (q eres) {\n    q: {\n        ok -> 1\n        err -> 2\n        -> 3\n    }\n}\n",
			false,
		},
		{
			// f64 算術預設 IEEE，結果是 plain f64（不是 ?f64）：`c = a + b` 由
			// 推斷登記為 f64，`c: { ok -> ... }` 必須被 optmism1 擋下，不能靜默
			// 落進 option match 讀垃圾 tag。
			"inferred-f64-arith-ok-arm",
			"f = (a f64, b f64) {\n    c = a + b\n    c: {\n        ok -> print('ok')\n        -> print('fall')\n    }\n}\n",
			true,
		},
		{
			"inferred-f32-arith-ok-arm",
			"f = (a f32, b f32) {\n    c = a + b\n    c: {\n        ok -> print('ok')\n        -> print('fall')\n    }\n}\n",
			true,
		},
		{
			// `#{overflow=error}` 把浮點算術結果變成 ?f64，ok 臂合法。
			"float-overflow-error-ok-arm",
			"f = (a f64, b f64) {\n    #{overflow=error}\n    c = a + b\n    c: {\n        ok -> print('ok')\n        -> print('fall')\n    }\n}\n",
			false,
		},
		{
			// 整數算術的結果本來就是 ?i64，ok 臂合法（對照組）。
			"inferred-int-arith-ok-arm",
			"f = (a i64, b i64) {\n    c = a + b\n    c: {\n        ok -> print('ok')\n        -> print('fall')\n    }\n}\n",
			false,
		},
		{
			// 內聯 f64 算術主語是 plain f64，配 ok 臂同樣得報。
			"inline-f64-arith-ok-arm",
			"f = (a f64, b f64) {\n    (a + b): {\n        ok -> print('ok')\n        -> print('fall')\n    }\n}\n",
			true,
		},
		{
			// 內聯整數算術主語是 ?i64（對照組）。
			"inline-int-arith-ok-arm",
			"f = (a i64, b i64) {\n    (a + b): {\n        ok -> print('ok')\n        -> print('fall')\n    }\n}\n",
			false,
		},
		{
			// option 運算元的算術走 nil/err 傳播，不是 plain 浮點，不猜（不報）。
			"inline-option-float-arith-ok-arm",
			"f = (a ?f64, b ?f64) {\n    (a + b): {\n        ok -> print('ok')\n        -> print('fall')\n    }\n}\n",
			false,
		},
		{
			// 位元運算是 plain 整數（不溢出、不產 option）：直接內聯當主語配 ok 臂要報。
			"inline-bitwise-mask-ok-arm",
			"f = (i i64) {\n    vi = i & 255: {\n        ok -> it\n        -> 0\n    }\n    print(vi)\n}\n",
			true,
		},
		{
			// 括號包裹不改變語義。
			"inline-grouped-bitwise-mask-ok-arm",
			"f = (i i64) {\n    (i & 255): {\n        ok -> print('ok')\n        -> print('fall')\n    }\n}\n",
			true,
		},
		{
			// 移位與其他位元運算同理。
			"inline-shift-ok-arm",
			"f = (i u8) {\n    (i >> 1): {\n        ok -> print('ok')\n        -> print('fall')\n    }\n}\n",
			true,
		},
		{
			// 比較／邏輯運算是 plain bool，配 ok 臂要報。
			"inline-comparison-ok-arm",
			"f = (a i64, b i64) {\n    (a < b): {\n        ok -> print('ok')\n        -> print('fall')\n    }\n}\n",
			true,
		},
		{
			// 運算元之一是 option 時走 nil/err 傳播，不是「確定 plain」，保守不報。
			"inline-option-bitwise-ok-arm",
			"f = (a ?i64, b i64) {\n    (a & b): {\n        ok -> print('ok')\n        -> print('fall')\n    }\n}\n",
			false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			prog := parseProg(t, c.src)
			got := countTrace(ValidateOptionPatternOnPlainSubject(prog), optionPatternPlainSubjectTraceID)
			want := 0
			if c.wantErr {
				want = 1
			}
			if got != want {
				t.Errorf("%s: optmism1 count=%d, want %d", c.name, got, want)
			}
		})
	}
}
