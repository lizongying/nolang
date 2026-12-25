package parser

import "testing"

// r28: `v ?= make-slice()[0]` 的基底是 CallExpression；indexBaseContainerRaw
// 只认变量/字段，读侧 ?= 降糖必须靠 inferIndexElemType 从调用签名推出元素类型，
// 才能把 __unwrap_N 标成 ?T、预声明局部目标 v。
func TestInferIndexElemTypeFromCallBase(t *testing.T) {
	p := &Parser{sem: NewSemanticContext(), funcSignatures: map[string][]string{
		"repro-mod-slice.make-slice": {"[]i64"},
		"repro-mod-slice.make-words": {"[]str"},
	}}
	cases := []struct {
		name   string
		callee Expression
		want   string
	}{
		{
			name: "qualified dot callee (post-lowering)",
			callee: &DotExpression{
				Receiver: &Identifier{Value: "repro-mod-slice"},
				Property: "make-slice",
			},
			want: "i64",
		},
		{
			name:   "fully qualified identifier callee",
			callee: &Identifier{Value: "repro-mod-slice.make-words"},
			want:   "str",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			idx := &IndexExpression{
				Left:  &CallExpression{Function: tc.callee},
				Index: &IntegerLiteral{Value: 0},
			}
			if got := p.inferIndexElemType(idx); got != tc.want {
				t.Fatalf("inferIndexElemType = %q, want %q", got, tc.want)
			}
		})
	}
}

// `s = make-slice(); v ?= s[0]` 与 r28 同源：collectLocalTypes 跑在降糖前，
// callee 仍是裸名，而签名表键为「模块.函数」。仅在唯一后缀匹配时补
// idxLocalTypes（安全索引专用，不动 sem.VarTypes）；多候选则不猜。
func TestIdxLocalTypeFromCrossModuleCall(t *testing.T) {
	newFunc := func(name string) *FunctionDefinition {
		return &FunctionDefinition{
			Name: name,
			Body: &BlockStatement{Statements: []Statement{
				&LetStatement{
					Name:  &Identifier{Value: "s"},
					Value: &CallExpression{Function: &Identifier{Value: "make-slice"}},
				},
			}},
		}
	}
	tests := []struct {
		name    string
		sigs    map[string][]string
		wantRaw string
	}{
		{
			name:    "unique cross-module suffix match",
			sigs:    map[string][]string{"repro-mod-slice.make-slice": {"[]i64"}},
			wantRaw: "[]i64",
		},
		{
			name: "ambiguous suffix is not guessed",
			sigs: map[string][]string{
				"repro-mod-slice.make-slice": {"[]i64"},
				"other-mod.make-slice":       {"[]str"},
			},
			wantRaw: "",
		},
		{
			name:    "non-container result not registered",
			sigs:    map[string][]string{"repro-mod-slice.make-slice": {"i64"}},
			wantRaw: "",
		},
		{
			name:    "option container unwraps to positional container",
			sigs:    map[string][]string{"repro-mod-slice.make-slice": {"?[]i64"}},
			wantRaw: "[]i64",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fd := newFunc("f")
			prog := &Program{Sem: NewSemanticContext(), Statements: []Statement{fd}}
			p := &Parser{sem: prog.Sem, funcSignatures: tc.sigs}
			p.precomputeIdxLocalTypes(prog)
			got := ""
			if typ := p.idxLocalTypes["f"]["s"]; typ != nil {
				got = typ.Raw()
			}
			if got != tc.wantRaw {
				t.Fatalf("idxLocalTypes[f][s] = %q, want %q", got, tc.wantRaw)
			}
			if tc.wantRaw != "" && prog.Sem.VarTypes["s"] != nil {
				t.Fatalf("collectLocalTypes must not pollute sem.VarTypes")
			}
		})
	}
}
