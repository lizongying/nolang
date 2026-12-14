package checker

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// 迴歸釘：?f64 / ?f32 參與算術時，ovf-int-default（xmicjezl）不得把它誤判為
// 有號整數。option 的包裝不改變載荷的整數性：?f64 是浮點，其 `*` 不回傳
// option<int>，沒有整數溢位可宣告。
//
// 缺陷：operandIntKind 的 Identifier 分支查 declared[id.Value] 得到 "?f64"，
// 未剝 option 前綴 → 四個型別集合都不命中 → 落到保守 "signed" → 回報
// xmicjezl；而同一站点的浮點路徑 floatOperandKind 已用 ty.StripOptionRaw
// 正確判為 f64，於是同一算式同時得到「整數」與「浮點」兩條提示。
//
// 對照組確保收斂條件：?i64 載荷仍是整數，必須被報告；未知型別維持保守。
func TestQF64ArithNotReportedAsIntOverflow(t *testing.T) {
	count := func(src string) int {
		t.Helper()
		p := parser.New(lexer.New(src))
		prog := p.ParseProgram()
		if errs := p.Errors(); len(errs) > 0 {
			t.Fatalf("parse errors: %v", errs)
		}
		n := 0
		for _, r := range ValidateIntOverflow(prog) {
			if r.TraceID == "xmicjezl" {
				n++
			}
		}
		return n
	}
	cases := []struct {
		name, src string
		want      int
	}{
		{
			"both-operands-qf64",
			"f1 ?f64 = 1.0\nf2 ?f64 = 2.0\nx = f1 * f2\n",
			0,
		},
		{
			"qf32-mixed",
			"f1 ?f32 = 1.0\nx = f1 + f1\n",
			0,
		},
		{
			"function-param-qf64",
			"f = (a ?f64, b ?f64) (out str) {\n    x = a * b\n    out = x.to-str()\n}\n",
			0,
		},
		{
			// 控制組：?i64 載荷是整數，仍須報告，避免修法把整條走查關掉。
			"control-qi64-still-reported",
			"a ?i64 = 1\nb ?i64 = 2\nx = a * b\n",
			1,
		},
		{
			// 控制組：?byte 不得被當浮點 option 一併剝前綴。codegen 對 byte
			// 算術仍產生 option，注解有效；若誤判非整會讓 0cccc2ei 誤刪注解。
			"control-qbyte-still-reported",
			"a ?byte = 1\nb ?byte = 2\nx = a - b\n",
			1,
		},
		{
			// 控制組：未知型別維持保守舊行為。
			"control-unknown-still-reported",
			"x = unknown-a * unknown-b\n",
			1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n := count(tc.src)
			if !strings.Contains(tc.name, "control") && n != tc.want {
				t.Fatalf("xmicjezl = %d, want %d (option payload must decide integer-ness)", n, tc.want)
			}
			if strings.Contains(tc.name, "control") && n == 0 {
				t.Fatalf("xmicjezl = 0, want >0 (conservative control lost)")
			}
		})
	}
}

// 迴歸釘：?byte 算術上的 #{overflow=...} 注解不得因本次「浮點 option 剝前綴」
// 改動而被 0cccc2ei（nolang-overflow-ineffective）誤判為無效。
//
// 背景：str.to-upper/to-lower 等用 `c = .byte(i)`（回 ?byte）後接
// `#{overflow=wrap}` + `c - 32`。codegen 對 byte 算術仍產生 option，注解有效；
// 若把 ?byte 也 StripOptionRaw → byte → nonIntTypeNames → relevant 集合不收錄
// → 注解被誤判無效。 tightening 前（一律剝前綴）實測 src/std 新增 5 個
// 0cccc2ei警告，本釘防止該回歸復發。
func TestQF64FixDoesNotStripByteOptionAnnotation(t *testing.T) {
	src := `f = () (c byte) {
    b ?byte = 97
    #{overflow=wrap}
    c = b - 32
}
`
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	for _, l := range RunAllLints(prog, LintOptions{SourcePath: "src/app.no"}) {
		if l.TraceID == "0cccc2ei" {
			t.Fatalf("?byte arithmetic annotation must stay effective, got 0cccc2ei at %d:%d", l.Line, l.Column)
		}
	}
}
