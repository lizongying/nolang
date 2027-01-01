package parser

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
)

func parseNativeProbe(t *testing.T, src string) (*Program, []string) {
	t.Helper()
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if prog == nil {
		t.Fatal("ParseProgram returned nil")
	}
	return prog, p.Errors()
}

func errCodes(errs []string) []string {
	var out []string
	for _, e := range errs {
		for _, id := range []string{"ntvreq01", "ntvpos01", "ntvval01"} {
			if strings.Contains(e, "["+id+"]") {
				out = append(out, id)
				break
			}
		}
	}
	return out
}

func hasCode(errs []string, code string) bool {
	for _, c := range errCodes(errs) {
		if c == code {
			return true
		}
	}
	return false
}

func TestNativeModuleHeaderConsumed(t *testing.T) {
	src := "#{native}\n\nx = 1\nprint(x)\n"
	prog, errs := parseNativeProbe(t, src)
	if len(errs) > 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	if !prog.ModuleNative {
		t.Fatal("expected ModuleNative = true")
	}
	if prog.ModuleNativeLine != 1 {
		t.Fatalf("ModuleNativeLine = %d, want 1", prog.ModuleNativeLine)
	}
	if len(prog.Statements) != 2 {
		t.Fatalf("expected 2 statements after consuming #{native}, got %d", len(prog.Statements))
	}
}

func TestNativeModuleRequiredForFFI(t *testing.T) {
	src := "#{c}\n_puts = (s *byte) (r i32)\nprint(1)\n"
	_, errs := parseNativeProbe(t, src)
	if !hasCode(errs, "ntvreq01") {
		t.Fatalf("expected ntvreq01 for FFI without #{native}, got %v", errs)
	}
	withHeader := "#{native}\n\n" + src
	_, errs = parseNativeProbe(t, withHeader)
	if len(errs) > 0 {
		t.Fatalf("unexpected parse errors with #{native}: %v", errs)
	}
}

func TestNativeModuleRequiredForPointerType(t *testing.T) {
	src := "f = (p *byte) (r i64) {\n    r = 0\n}\n"
	_, errs := parseNativeProbe(t, src)
	if !hasCode(errs, "ntvreq01") {
		t.Fatalf("expected ntvreq01 for *T without #{native}, got %v", errs)
	}
	_, errs = parseNativeProbe(t, "#{native}\n\n"+src)
	if len(errs) > 0 {
		t.Fatalf("unexpected parse errors with #{native}: %v", errs)
	}
}

func TestNativeModuleRequiredForAddressOf(t *testing.T) {
	src := "x = 42\np = &x\nprint(p)\n"
	prog, errs := parseNativeProbe(t, src)
	if !hasCode(errs, "ntvreq01") {
		t.Fatalf("expected ntvreq01 for &x without #{native}, got %v", errs)
	}
	prog, errs = parseNativeProbe(t, "#{native}\n\n"+src)
	if len(errs) > 0 {
		t.Fatalf("unexpected parse errors with #{native}: %v", errs)
	}
	found := false
	for _, s := range prog.Statements {
		ls, ok := s.(*LetStatement)
		if !ok || ls.Name == nil || ls.Name.Value != "p" {
			continue
		}
		pe, ok := ls.Value.(*PrefixExpression)
		if ok && pe.Operator == "&" {
			found = true
		}
	}
	if !found {
		t.Fatal("expected `p = &x` to parse as PrefixExpression with operator '&'")
	}
}

func TestNativeModuleRequiredForViewType(t *testing.T) {
	src := "f = () (v ?&Node) {\n    v = nil\n}\n"
	_, errs := parseNativeProbe(t, src)
	if !hasCode(errs, "ntvreq01") {
		t.Fatalf("expected ntvreq01 for &T without #{native}, got %v", errs)
	}
	_, errs = parseNativeProbe(t, "#{native}\n\n"+src)
	if len(errs) > 0 {
		t.Fatalf("unexpected parse errors with #{native}: %v", errs)
	}
}

func TestNativeModuleHeaderPlacement(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "mid-file annotation",
			src:  "x = 1\n#{native}\nprint(x)\n",
			want: "ntvpos01",
		},
		{
			name: "valued native annotation",
			src:  "#{native=1}\n\nx = 1\n",
			want: "ntvval01",
		},
		{
			name: "no blank line before body",
			src:  "#{native}\nx = 1\n",
			want: "ntvpos01",
		},
		{
			name: "no blank line before FFI annotation",
			src:  "#{native}\n#{c}\n_f = (s *byte) (r i32)\n",
			want: "ntvpos01",
		},
		{
			name: "mixed module and function level",
			src:  "#{native, c}\n_f = (s *byte) (r i32)\n",
			want: "ntvpos01",
		},
		{
			name: "comment without blank line",
			src:  "#{native}\n; doc\nx = 1\n",
			want: "ntvpos01",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, errs := parseNativeProbe(t, tc.src)
			if !hasCode(errs, tc.want) {
				t.Fatalf("expected %s, got %v", tc.want, errs)
			}
		})
	}
}

func TestNativeModuleSeparatedFromFFI(t *testing.T) {
	src := "; header comment\n\n#{native}\n\n#{c}\n_f = (s *byte) (r i32)\n"
	prog, errs := parseNativeProbe(t, src)
	if len(errs) > 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	if !prog.ModuleNative {
		t.Fatal("expected ModuleNative = true")
	}
	if len(prog.Statements) != 1 {
		t.Fatalf("expected 1 statement (the extern), got %d", len(prog.Statements))
	}
	es, ok := prog.Statements[0].(*ExternStatement)
	if !ok || es.Name == nil || es.Name.Value != "_f" {
		t.Fatalf("expected ExternStatement _f, got %#v", prog.Statements[0])
	}
	if prog.Doc != nil {
		t.Fatalf("plain header comment should not be Program.Doc, got %v", prog.Doc)
	}
}
