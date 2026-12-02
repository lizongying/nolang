package parser

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
)

func TestExplicitSelfResultParameter(t *testing.T) {
	const src = `point {
    x i64
}
point.bump = () (self) {
    .x = 1
}
point.bump2 = (d i64) (self, out i64) {
    .x = d
    out = .x
}
point.getx = () (out i64) {
    out = .x
}
`
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}

	want := map[string]struct {
		selfMutable bool
		results     []string
	}{
		"point.bump":  {true, []string{"self"}},
		"point.bump2": {true, []string{"self", "out"}},
		"point.getx":  {false, []string{"self", "out"}},
	}
	for _, st := range prog.Statements {
		fd, ok := st.(*FunctionDefinition)
		if !ok {
			continue
		}
		if _, found := want[fd.Name]; !found {
			continue
		}
		expected, found := want[fd.Name]
		if !found {
			continue
		}
		if fd.SelfMutable != expected.selfMutable {
			t.Errorf("%s: SelfMutable = %v, want %v", fd.Name, fd.SelfMutable, expected.selfMutable)
		}
		if len(fd.Results) != len(expected.results) {
			t.Errorf("%s: len(Results) = %d, want %d", fd.Name, len(fd.Results), len(expected.results))
			continue
		}
		for i, name := range expected.results {
			if fd.Results[i] == nil || fd.Results[i].Name != name {
				t.Errorf("%s: Results[%d].Name = %v, want %q", fd.Name, i, fd.Results[i], name)
			}
		}
		if fd.Results[0] == nil || fd.Results[0].Type == nil || fd.Results[0].Type.String() != "point" {
			t.Errorf("%s: receiver type = %v, want point", fd.Name, fd.Results[0])
		}
		delete(want, fd.Name)
	}
	if len(want) > 0 {
		t.Fatalf("methods not found: %v", want)
	}
}
