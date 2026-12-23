package parser_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lizongying/nolang/fmt"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// `th` 是上下文关键字，与 `co` / `pr` 一样只有两种匿名形态，且必须在
// `awy { ... }` 组内。本档检查 Surface AST 的 `CoExpression.IsThread`、
// 诊断 ID，以及保留 `th` 作为普通标识符不破坏既有代码（如自举
// compiler/src/h2m.no 的 `th = kk.kind`）。运行期行为另由
// tests/thread-basic.no 覆盖。

func collectThreadCoExprs(v reflect.Value, out *[]*parser.CoExpression) {
	if !v.IsValid() {
		return
	}
	switch v.Kind() {
	case reflect.Ptr, reflect.Interface:
		if v.IsNil() {
			return
		}
		if co, ok := v.Interface().(*parser.CoExpression); ok {
			*out = append(*out, co)
			return
		}
		collectThreadCoExprs(v.Elem(), out)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if v.Field(i).CanInterface() {
				collectThreadCoExprs(v.Field(i), out)
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			collectThreadCoExprs(v.Index(i), out)
		}
	}
}

func TestThreadSpawnTwoForms(t *testing.T) {
	const src = `w = (v i64) {
}

g = () {
    awy {
        th w(1)
        th {
            x = 2
        }
        co {
            x = 3
        }
    }
}
`
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	var cos []*parser.CoExpression
	collectThreadCoExprs(reflect.ValueOf(prog), &cos)
	if len(cos) != 3 {
		t.Fatalf("CoExpression count = %d, want 3", len(cos))
	}
	for i, want := range []bool{true, true, false} {
		if cos[i].IsThread != want {
			t.Errorf("CoExpression[%d].IsThread = %v, want %v", i, cos[i].IsThread, want)
		}
	}
	if _, ok := cos[0].Call.(*parser.CallExpression); !ok {
		t.Errorf("th w(1) Call = %T, want *parser.CallExpression", cos[0].Call)
	}
	if _, ok := cos[1].Call.(*parser.FunctionLiteral); !ok {
		t.Errorf("th { ... } Call = %T, want *parser.FunctionLiteral", cos[1].Call)
	}
}

func TestThreadRemainsOrdinaryIdentifier(t *testing.T) {
	const src = `th = 41
v = th + 1
`
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	var cos []*parser.CoExpression
	collectThreadCoExprs(reflect.ValueOf(prog), &cos)
	if len(cos) != 0 {
		t.Fatalf("ordinary identifier `th` produced %d CoExpression nodes", len(cos))
	}
}

func TestThreadSpawnDiagnostics(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "outside-group-block",
			src:  "th { print('hi') }\n",
			want: "thgrp1aa",
		},
		{
			name: "outside-group-call",
			src:  "w = () {\n}\nth w()\n",
			want: "thgrp1aa",
		},
		{
			name: "named-form-disabled",
			src:  "g = () {\n    awy {\n        th j { print('hi') }\n    }\n}\n",
			want: "thfrm1aa",
		},
		{
			name: "not-a-call",
			src:  "g = () {\n    awy {\n        th w.q\n    }\n}\n",
			want: "thnotcal",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := parser.New(lexer.New(tc.src))
			p.ParseProgram()
			joined := strings.Join(p.Errors(), "\n")
			if !strings.Contains(joined, tc.want) {
				t.Errorf("want diagnostic %q, got: %s", tc.want, joined)
			}
		})
	}
}

func TestFormatPreservesThreadSpawn(t *testing.T) {
	in := "w = (v i64) {\n}\n\ng = () {\n    awy {\n        th w(1)\n        th {\n            x = 2\n        }\n    }\n}\n"
	out, errs := fmt.FormatFileWithErrors(in)
	if len(errs) > 0 {
		t.Fatalf("format errors: %v", errs)
	}
	if strings.Contains(out, "\n    co ") || strings.Contains(out, "\n        co ") {
		t.Errorf("formatter rewrote `th` into `co`:\n%s", out)
	}
	if strings.Count(out, "th ") != 2 {
		t.Errorf("want 2 `th ` spawns, got:\n%s", out)
	}
	again, errs := fmt.FormatFileWithErrors(out)
	if len(errs) > 0 {
		t.Fatalf("second format errors: %v", errs)
	}
	if again != out {
		t.Errorf("format is not idempotent:\nfirst:\n%s\nsecond:\n%s", out, again)
	}
}
