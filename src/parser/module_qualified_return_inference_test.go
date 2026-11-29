package parser

import (
	"strings"
	"testing"
)

// TestModuleQualifiedMethodReturnEnumSubject models a blob-loaded module whose
// method names and type references are qualified, while its parse-time local
// type table is unavailable. H0 must recover the enum type from the AST before
// lowering a destructuring match; otherwise the variant becomes an aggregate
// equality comparison and its payload binding is left untyped.
func TestModuleQualifiedMethodReturnEnumSubject(t *testing.T) {
	src := `sample {
    sql-null,
    integer(v i64),
}

context {
}

new-context = () (out context) {
    out = context{}
}

context.evaluate = () (out sample) {
    out = integer(1)
}

context.run = () (out i64) {
    row-context = new-context()
    value = row-context.evaluate()
    value: {
        integer(iv) -> out = iv

        -> out = -1
    }
}
`
	prog := parseArmTest(t, src)
	for _, stmt := range prog.Statements {
		switch s := stmt.(type) {
		case *StructDefinition:
			if s.Name == "context" {
				s.Name = "expr.context"
			}
		case *TaggedEnumDefinition:
			if s.Name == "sample" {
				s.Name = "expr.sample"
			}
		case *FunctionDefinition:
			switch s.Name {
			case "context.evaluate":
				s.Name = "expr.context.evaluate"
				s.Results[0].Type = &NamedType{Value: "expr.context"}
				s.Results[1].Type = &NamedType{Value: "expr.sample"}
			case "context.run":
				s.Name = "expr.context.run"
				s.Results[0].Type = &NamedType{Value: "expr.context"}
			case "new-context":
				s.Results[0].Type = &NamedType{Value: "expr.context"}
				for _, ls := range gatherLetsInFuncScope(s.Body) {
					if lit, ok := ls.Value.(*StructLiteral); ok && lit.Type == "context" {
						lit.Type = "expr.context"
					}
				}
			}
		}
	}
	fd := findFuncDef(prog, "expr.context.run")
	if fd == nil {
		t.Fatal("test setup: qualified function not found")
	}
	// Blob replay does not retain these parse-time local facts. Keep the source
	// declarations, but force H0 to use its AST fallback.
	delete(prog.Sem.FuncVarTypes, "context.run")
	// Module prefixing qualifies definitions and signatures, but the merged
	// function-local table can retain the parse-time bare receiver type.
	prog.Sem.SetFuncVarType("context.run", "row-context", "context")
	// Merging modules can leave an empty name-keyed entry from another scope.
	// It is not a usable local type and must not suppress AST recovery.
	prog.Sem.SetVarType("value", "")
	for _, ls := range gatherLetsInFuncScope(fd.Body) {
		if ls.Name.Value == "row-context" || ls.Name.Value == "value" {
			ls.Type = nil
		}
	}
	for _, stmt := range prog.Statements {
		prog.Sem.SetSourceFileDeep(stmt, "expr.no")
	}

	pkg, _ := ASTToHIRWithMap(prog)
	dump := pkg.Dump()
	if !strings.Contains(dump, "let s=iv t=i64") {
		t.Fatalf("module-qualified method return lost its enum payload type:\n%s", dump)
	}
	if strings.Contains(dump, "call integer(iv)") {
		t.Fatalf("enum destructuring remained a constructor equality comparison:\n%s", dump)
	}
}

func TestTypeQualifiedOver(t *testing.T) {
	tests := []struct {
		name string
		a    string
		b    string
		want bool
	}{
		{name: "plain qualified", a: "expr.context", b: "context", want: true},
		{name: "option qualified", a: "?expr.context", b: "?context", want: true},
		{name: "same", a: "expr.context", b: "expr.context"},
		{name: "unrelated", a: "expr.other", b: "context"},
		{name: "option mismatch", a: "?expr.context", b: "context"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := typeQualifiedOver(tt.a, tt.b); got != tt.want {
				t.Fatalf("typeQualifiedOver(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
			}
		})
	}
}
