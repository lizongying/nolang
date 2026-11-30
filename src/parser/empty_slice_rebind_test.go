package parser

import (
	"testing"

	"github.com/lizongying/nolang/hir"
	"github.com/lizongying/nolang/lexer"
)

func TestEmptySliceRebindInheritsExistingSliceType(t *testing.T) {
	const src = `build = (flag bool) (out []byte) {
    frame []byte = with-cap(1)
    flag -> {
        frame = []
    }
    out = frame
}
`
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}

	var lets []*LetStatement
	collectLets(prog.Statements, &lets)
	var rebound *LetStatement
	for _, ls := range lets {
		if ls.Name == nil || ls.Name.Value != "frame" {
			continue
		}
		if slice, ok := ls.Value.(*SliceLiteral); ok && len(slice.Elements) == 0 {
			rebound = ls
			break
		}
	}
	if rebound == nil {
		t.Fatal("empty slice rebound not found")
	}
	if rebound.Type == nil || rebound.Type.String() != "[]byte" {
		t.Fatalf("empty rebound type = %v, want []byte", rebound.Type)
	}
	if got, ok := p.sem.FuncVarType("build", "frame"); !ok || got != "[]byte" {
		t.Fatalf("frame semantic type = (%q, %v), want ([]byte, true)", got, ok)
	}

	pkg, _ := ASTToHIRWithMap(prog)
	var walk func(int32)
	walk = func(id int32) {
		if id <= hir.NoID {
			return
		}
		n := pkg.Node(id)
		if n == nil {
			return
		}
		if n.Kind == hir.KLet && pkg.Str(n.S) == "frame" {
			if got := pkg.Type(n.Type); got != "[]byte" {
				t.Errorf("frame KLet type = %q, want []byte", got)
			}
		}
		for _, child := range pkg.Children(id) {
			walk(child)
		}
	}
	for _, id := range pkg.Top {
		walk(id)
	}
}

func TestEmptySliceDeclarationKeepsDefaultType(t *testing.T) {
	const src = `build = () (out []i64) {
    frame = []
    out = frame
}
`
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}

	var lets []*LetStatement
	collectLets(prog.Statements, &lets)
	for _, ls := range lets {
		if ls.Name == nil || ls.Name.Value != "frame" {
			continue
		}
		if ls.Type == nil || ls.Type.String() != "[]i64" {
			t.Fatalf("new empty slice type = %v, want []i64", ls.Type)
		}
		return
	}
	t.Fatal("empty slice declaration not found")
}
