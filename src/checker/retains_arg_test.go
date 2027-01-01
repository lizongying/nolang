package checker

import (
	"testing"
)

// P2 extern lifetime contract: `#{c, retains='p'}` declares that C keeps the
// pointer after the call. Passing a frame-local value would leave C holding a
// dangling pointer; only persistent storage is accepted.

func TestRetainsArgRejectsLocal(t *testing.T) {
	src := `#{native}

#{c, retains='p'}
_reg = (p *byte) (r i64)

f = () (r i64) {
    a = [7, 8, 9]
    r = _reg(a as *byte)
}
`
	got := ValidateFuncArgs(parseExternArgTestProgram(t, src), "")
	if n := countTrace(got, "ipi61fjj"); n != 1 {
		t.Fatalf("expected 1 ipi61fjj for local buffer, got %d: %+v", n, got)
	}
}

func TestRetainsArgAcceptsPersistentForms(t *testing.T) {
	src := `#{native}

BUF []i64 = with-len(3)

#{c, retains='p'}
_reg = (p *byte) (r i64)

f = () (r i64) {
    a = _reg(BUF as *byte)
    b = _reg('static' as *byte)
    c = _reg(nil)
    r = a + b + c
}
`
	got := ValidateFuncArgs(parseExternArgTestProgram(t, src), "")
	if n := countTrace(got, "ipi61fjj"); n != 0 {
		t.Fatalf("expected 0 ipi61fjj for persistent args, got %d: %+v", n, got)
	}
}

func TestRetainsArgStandaloneModule(t *testing.T) {
	src := `#{native}

#{c, retains='userdata'}
_set = (userdata *byte, cb fn(*byte, **byte, i32) ()) ()

f = () {
    local []i64 = with-len(3)
    _set(local as *byte, nil)
}
`
	got := ValidateExternCallArgs(parseExternArgTestProgram(t, src))
	if n := countTrace(got, "ipi61fjj"); n != 1 {
		t.Fatalf("expected 1 ipi61fjj from ValidateExternCallArgs, got %d: %+v", n, got)
	}
}

func TestRetainsArgViaImportedSigTable(t *testing.T) {
	src := `#{native}

# some/mod
f = () (r i64) {
    local []i64 = with-len(3)
    r = mod.reg(local as *byte)
}
`
	extra := map[string]FuncSigTable{
		"mod.reg": {
			Params:     []string{"*byte"},
			ParamNames: []string{"p"},
			Results:    []string{"i64"},
			Retains:    []string{"p"},
		},
	}
	got := ValidateFuncArgsWithImports(parseExternArgTestProgram(t, src), "", nil, extra, nil)
	if n := countTrace(got, "ipi61fjj"); n != 1 {
		t.Fatalf("expected 1 ipi61fjj via imported sig table, got %d: %+v", n, got)
	}
}

// Covers the noui SDL dialog pattern: a #{cstruct} global passed by address
// together with a module-level callback thunk, both retained across an async
// C callback.
func TestRetainsArgAcceptsCStructAndThunk(t *testing.T) {
	src := `#{native}

#{cstruct, size=16, align=8}
dialog-filter {
    name *byte #{offset=0}
    pattern *byte #{offset=8}
}

#{cstruct, size=32, align=8}
dialog-filters {
    f0 dialog-filter #{offset=0}
    f1 dialog-filter #{offset=16}
}

FILTERS = make-filters()

make-filters = () (flt dialog-filters) {
    n = 'Images' as *byte
    p = '*.png' as *byte
    flt = dialog-filters{ f0: dialog-filter{ name: n, pattern: p }, f1: dialog-filter{ name: n, pattern: p } }
}

cb = (userdata *byte, filelist **byte, filter i32) {}

#{c, retains=['cb', 'userdata', 'filters']}
_show = (cb fn(*byte, **byte, i32) (), userdata *byte, filters *dialog-filters) ()

f = () {
    _show(cb, nil, FILTERS as *dialog-filters)
}
`
	got := ValidateFuncArgs(parseExternArgTestProgram(t, src), "")
	if n := countTrace(got, "ipi61fjj"); n != 0 {
		t.Fatalf("expected 0 ipi61fjj for cstruct global + thunk, got %d: %+v", n, got)
	}
}
