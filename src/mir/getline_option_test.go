package mir

// R9 regression: fs.get-line() is declared `(line ?str)` in std/fs.no, so the
// builtin table must expose a single ?str result and the fgets success flag
// must become the option discriminant. Before the fix the table declared
// `(str, bool)`, lowering bound a plain %str-long and a later implicit option
// wrap hard-coded tag 0 — EOF surfaced as some('') and `while line != nil`
// never terminated.

import (
	"strings"
	"testing"
)

func TestGetLineEOFTagComesFromFgets(t *testing.T) {
	src := `main = () () {
  line ?str = get-line()
  line: {
    ok -> print('ok')
    nil -> print('eof')
    err -> print('err')
  }
}
`
	ir, err := lowerSourceForTest(t, src).EmitLLVM()
	if err != nil {
		t.Fatalf("single-value get-line must lower: %v", err)
	}
	// storeOptionFromPairStr selects tag 0/1 from the fgets ok flag. A fixed
	// `store %option { i8 0, ... }` with no runtime select is the old defect.
	if !strings.Contains(ir, "select i1 %gl.ok") {
		t.Errorf("get-line option tag must be selected from the fgets ok flag; IR:\n%s", ir)
	}
	// The 4096-byte fgets buffer is released on EOF. A nil option's drop skips
	// its payload, so leaving the buffer inside it leaks once per EOF.
	if !strings.Contains(ir, "call void @nolang_free(i8* %gl.free") {
		t.Errorf("get-line must release the fgets buffer on EOF; IR:\n%s", ir)
	}
	// The result slot is a ?str option, never a bare %str-long.
	if !strings.Contains(ir, "%option__x25str_x2dlong") {
		t.Errorf("get-line result must be a ?str option slot; IR:\n%s", ir)
	}
}
