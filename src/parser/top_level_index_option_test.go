package parser

import (
	"testing"

	"github.com/lizongying/nolang/hir"
	"github.com/lizongying/nolang/lexer"
)

// TestTopLevelIndexLetInfersOption pins that a top-level `v = BUF[0]` is typed
// `?elem` in HIR (not parser-inferred plain `elem`).
//
// parseLetStatement's *IndexExpression branch infers a plain element type only
// when the base is in the global VarTypes — i.e. at top level (inside a
// function the base lives in FuncVarTypes and the branch is skipped). D11 says
// every index read yields `?elem`; lowering records that in the InferredType
// side-table, but ASTToHIR used to prefer the parser-inferred plain s.Type,
// so top-level `v = BUF[0]` lowered as plain byte and `v: { ok -> ... nil ->
// ... }` degenerated to a value comparison (`v === nil` matched 0 → fake nil).
func TestTopLevelIndexLetInfersOption(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "module byte slice",
			src:  "BUF []byte = with-len(4)\nv = BUF[0]\n0\n",
			want: "?byte",
		},
		{
			name: "module i64 slice",
			src:  "BUF []i64 = with-len(4)\nv = BUF[0]\n0\n",
			want: "?i64",
		},
		{
			name: "top-level local byte slice",
			src:  "buf []byte = with-len(4)\nv = buf[0]\n0\n",
			want: "?byte",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := New(lexer.New(tc.src))
			prog := p.ParseProgram()
			if errs := p.Errors(); len(errs) > 0 {
				t.Fatalf("parse errors: %v", errs)
			}
			pkg, _ := ASTToHIRWithMap(prog)
			var walk func(int32)
			found := false
			walk = func(id int32) {
				if id <= hir.NoID {
					return
				}
				n := pkg.Node(id)
				if n == nil {
					return
				}
				if n.Kind == hir.KLet && pkg.Str(n.S) == "v" {
					found = true
					if got := pkg.Type(n.Type); got != tc.want {
						t.Errorf("v KLet type = %q, want %q", got, tc.want)
					}
				}
				for _, child := range pkg.Children(id) {
					walk(child)
				}
			}
			for _, id := range pkg.Top {
				walk(id)
			}
			if !found {
				t.Fatal("v KLet not found in HIR")
			}
		})
	}
}
