package checker

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// 本檔是 ValidateInputParamMutation 的回歸測試：輸入參數唯讀
// （docs/docs/lang/syntax.md 的「複合類型傳唯讀引用；禁止寫入輸入參數及其子欄位」）。
// 與 self_mut.go 的分工：selfmut 管方法接收者，inparmut 管普通函數的輸入參數。

func parseInputMut(t *testing.T, src string, skipLowering bool) *parser.Program {
	t.Helper()
	p := parser.New(lexer.New(src))
	p.SkipLowering = skipLowering
	prog := p.ParseProgram()
	if prog == nil {
		t.Fatal("ParseProgram returned nil")
	}
	parser.ResolveProgram(prog)
	return prog
}

func TestInputParamMutationDetected(t *testing.T) {
	cases := []struct {
		name, src, wantKind string
	}{
		{
			"index-write",
			`sort = (v []i64) (r ?i64) {
    v[0] ?= 9
    r = 0
}`, "index-write",
		},
		{
			"mutable-call-push",
			`add = (v []i64) (r ?i64) {
    v.push(9)
    r = 0
}`, "mutable-call",
		},
		{
			"whole-assign",
			`reset = (v []i64) (r ?i64) {
    v = with-cap(10)
    r = 0
}`, "assign",
		},
		{
			"field-write",
			`set = (t cfg) (r ?i64) {
    t.name = 'x'
    r = 0
}`, "field-write",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, skip := range []bool{true, false} {
				vs := ValidateInputParamMutation(parseInputMut(t, c.src, skip))
				found := false
				for _, v := range vs {
					if v.Kind == c.wantKind {
						found = true
					}
				}
				if !found {
					t.Errorf("skipLowering=%v: want %s violation, got %+v", skip, c.wantKind, vs)
				}
			}
		})
	}
}

func TestInputParamMutationExemptsOutputAndReadonly(t *testing.T) {
	cases := []struct {
		name, src string
	}{
		{
			"named-output-inplace",
			`gen = (n i64) (v ?[]i64) {
    v []i64 = with-cap(n)
    v.push(7)
}`,
		},
		{
			"readonly-index-read",
			`sum = (v []i64) (r i64) {
    i <- [0..v.len()): {
        x ?= v[i]
        r = r + x
    }
}`,
		},
		{
			"scalar-reassign-is-by-value",
			`f = (x i64) (r i64) {
    x = x + 1
    r = x
}`,
		},
		{
			"method-self-exempt",
			`[]i64.sort = () (self, r ?i64) {
    .push(7)
    r = 0
}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, skip := range []bool{true, false} {
				vs := ValidateInputParamMutation(parseInputMut(t, c.src, skip))
				if len(vs) != 0 {
					t.Errorf("skipLowering=%v: want no violation, got %+v", skip, vs)
				}
			}
		})
	}
}

// TestInputParamMutDiagnosticHasFix 確保診斷給出可行形態（輸出參數 + 就地構造），
// 而不是空泛的「不許寫」。
func TestInputParamMutDiagnosticHasFix(t *testing.T) {
	prog := parseInputMut(t, `sort = (v []i64) (r ?i64) {
    v[0] ?= 9
    r = 0
}`, true)
	vs := ValidateInputParamMutation(prog)
	if len(vs) == 0 {
		t.Fatal("expected a violation")
	}
	msg := inputParamMutMessage(vs[0])
	for _, frag := range []string{"read-only", "output parameter", "with-cap-len", "(self)"} {
		if !strings.Contains(msg, frag) {
			t.Errorf("diagnostic missing %q: %s", frag, msg)
		}
	}
}

// TestInputParamMutationIndirectCall 驗證跨函式副作用摘要：函式體不直接寫，
// 但呼叫一個會寫該參數的 helper 時，仍須報告間接寫入。
func TestInputParamMutationIndirectCall(t *testing.T) {
	src := `set-coord = (p []i64, off i64, src []i64) {
    {
        p[off] ?= src[0]
    }: {
        err -> _

        -> _
    }
}

ge-add = (r []i64, p []i64) (rr ?i64) {
    x ?= p[0]
    set-coord(r, 0, p)
    rr = 0
}`
	for _, skip := range []bool{true, false} {
		vs := ValidateInputParamMutation(parseInputMut(t, src, skip))
		foundIndirect := false
		for _, v := range vs {
			if v.Function == "ge-add" && v.Param == "r" && v.Kind == "indirect-call" {
				foundIndirect = true
			}
		}
		if !foundIndirect {
			t.Errorf("skipLowering=%v: want indirect-call for ge-add.r, got %+v", skip, vs)
		}
	}
}

// TestInputParamMutationNoFalseIndirect 驗證只讀 helper 不被誤報為間接寫。
func TestInputParamMutationNoFalseIndirect(t *testing.T) {
	src := `get = (v []i64, i i64) (out i64) {
    out ?= v[i]
}

sum = (v []i64) (r i64) {
    i <- [0..v.len()): {
        x ?= get(v, i)
        r = r + x
    }
}`
	for _, skip := range []bool{true, false} {
		vs := ValidateInputParamMutation(parseInputMut(t, src, skip))
		if len(vs) != 0 {
			t.Errorf("skipLowering=%v: read-only helper must not be reported, got %+v", skip, vs)
		}
	}
}
