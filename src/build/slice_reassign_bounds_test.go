package build

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// TestSliceReassignClearsStaticBounds verifies that a slice first bound to a
// short literal and later reassigned from a value of unknown length does not
// keep the initial literal length for constant-index bounds checking.
//
// Regression: `v = [0]` followed by `v = it` (from a channel) and then `v[1]`
// was rejected with uqby2pvs ("index 1 out of bounds for slice 'v' of size 1")
// because collectSliceSizeMapFromStmt only looked at the initial SliceLiteral.
func TestSliceReassignClearsStaticBounds(t *testing.T) {
	src := `
consumer = () {
    v = [0]
    v = pull()
    e1 = v[1] ?? 0
    print(e1)
}
`
	l := lexer.New(src)
	p := parser.New(l)
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}

	sizeMap := buildSizeMaps(prog)
	validateFuncStrReturns = sizeMap.funcStrReturns
	if err := validateArrayBounds(prog, sizeMap.arraySizes, sizeMap.sliceSizes, sizeMap.stringSizes, map[string]string{}); err != nil {
		t.Fatalf("expected no bounds error after slice reassignment, got: %v", err)
	}
}

// TestSliceLiteralStillChecksBounds guards against weakening the check: a
// slice never reassigned must still report an out-of-bounds constant index.
func TestSliceLiteralStillChecksBounds(t *testing.T) {
	src := `
main = () {
    v = [0]
    e1 = v[1] ?? 0
    print(e1)
}
`
	l := lexer.New(src)
	p := parser.New(l)
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}

	sizeMap := buildSizeMaps(prog)
	validateFuncStrReturns = sizeMap.funcStrReturns
	err := validateArrayBounds(prog, sizeMap.arraySizes, sizeMap.sliceSizes, sizeMap.stringSizes, map[string]string{})
	if err == nil {
		t.Fatal("expected out-of-bounds error for unreassigned slice literal, got none")
	}
	if !strings.Contains(err.Error(), "out of bounds") {
		t.Errorf("expected out-of-bounds error, got: %v", err)
	}
}
