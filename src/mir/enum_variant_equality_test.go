package mir

import (
	"testing"

	"github.com/lizongying/nolang/hir"
)

// An explicit comparison against a bare plain-enum variant must resolve the
// variant from the sibling operand's declared enum type. Plain enum values are
// i64 in MIR, so the enum name must be recovered before that type is flattened.
// A global name scan is insufficient when unrelated enums reuse a variant name.
func TestExplicitEnumComparisonResolvesSiblingType(t *testing.T) {
	for _, tc := range []struct {
		name string
		expr string
	}{
		{name: "equal", expr: "value == unknown"},
		{name: "not-equal", expr: "value != unknown"},
		{name: "variant-left", expr: "unknown == value"},
		{name: "variant-left-not-equal", expr: "unknown != value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := `state {
    off,
    on,
    unknown,
}
other {
    unknown,
}
is-on = (value state) (out bool) {
    out = ` + tc.expr + `
}
main = () () {
    value state = on
    result = is-on(value)
    print(result)
}
`
			mod, _, _ := LowerHIR(parseHIR(t, src), nil)
			assertStateUnknownComparison(t, mod)
		})
	}
}

func TestExplicitEnumComparisonResolvesInferredLocalType(t *testing.T) {
	for _, tc := range []struct {
		name string
		init string
	}{
		{name: "declared", init: "value state = on"},
		{name: "call-inferred", init: "value = make-state()"},
		{name: "method-inferred", init: "source = state-source{value: on}\n    value = source.get-state()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := `state {
    off,
    on,
    unknown,
}
other {
    unknown,
}
state-source {
    value state
}
state-source.get-state = () (out state) {
    out = .value
}
make-state = () (out state) {
    out = on
}
main = () () {
    ` + tc.init + `
    result = value == unknown
    print(result)
}
`
			mod, _, _ := LowerHIR(parseHIR(t, src), nil)
			assertStateUnknownComparison(t, mod)
		})
	}
}

// A merged module keeps the callee's result spelling qualified even when the
// consumer infers a local from the call. The consumer's own module cannot resolve
// an ambiguous bare variant from that i64 value unless the callee provenance is
// preserved.
func TestExplicitEnumComparisonResolvesImportedMethodResult(t *testing.T) {
	pkg := parseHIR(t, `state {
    off,
    on,
    unknown,
}
other {
    unknown,
}
state-source {
    value state
}
state-source.get-state = () (out state) {
    out = unknown
}
check = () (out bool) {
    source = state-source{value: on}
    value = source.get-state()
    out = value == unknown
}
main = () () {
    print(check())
}
`)
	for _, rename := range [][2]string{
		{"state", "value.state"},
		{"other", "err.code"},
		{"state-source", "value.state-source"},
		{"state-source.get-state", "value.state-source.get-state"},
		{"check", "ops.check"},
	} {
		for i := range pkg.Strings {
			if pkg.Strings[i] == rename[0] {
				pkg.Strings[i] = rename[1]
			}
		}
	}
	for _, id := range pkg.Top {
		n := pkg.Node(id)
		if n == nil || n.Kind != hir.KFuncDef {
			continue
		}
		switch pkg.Str(n.S) {
		case "value.state-source.get-state":
			pkg.Owners[id] = "value"
			pkg.FuncOwners[pkg.Str(n.S)] = "value"
		case "ops.check":
			pkg.Owners[id] = "ops"
			pkg.FuncOwners[pkg.Str(n.S)] = "ops"
		}
	}
	// The real merged HIR has no checker-provided type on this inferred local.
	// Remove the single-file parser's placeholder so only callee provenance can
	// identify the enum.
	for i := range pkg.Nodes {
		n := &pkg.Nodes[i]
		if n.Kind == hir.KLet && pkg.Str(n.S) == "value" {
			n.Type = hir.NoID
			delete(pkg.Inferred, n.Id)
		}
	}

	mod, _, diags := LowerHIR(pkg, nil)
	if mod == nil {
		t.Fatalf("LowerHIR returned nil: %v", diags)
	}
	assertStateUnknownComparison(t, mod)
}

func assertStateUnknownComparison(t *testing.T, mod *Module) {
	t.Helper()
	foundComparison := false
	foundVariant := false
	for _, inst := range mod.Insts {
		if inst.Op != OpEq && inst.Op != OpNe {
			continue
		}
		foundComparison = true
		if len(inst.Args) != 2 {
			t.Fatalf("enum comparison must have two operands:\n%s", mod.DumpAnnotated())
		}
		for _, arg := range inst.Args {
			value := mod.Value(arg)
			if value == nil || value.Type == NoType {
				t.Fatalf("enum comparison has an untyped operand:\n%s", mod.DumpAnnotated())
			}
			if typ := mod.Type(value.Type); typ == nil || typ.Raw != "i64" {
				t.Fatalf("plain enum comparison operand has type %v, want i64:\n%s", value.Type, mod.DumpAnnotated())
			}
			for _, producer := range mod.Insts {
				if producer.Dst == arg && producer.Op == OpConst && producer.Int == 2 {
					foundVariant = true
				}
			}
		}
	}
	if !foundComparison || !foundVariant {
		t.Fatalf("bare variant did not resolve to state.unknown (tag 2):\n%s", mod.DumpAnnotated())
	}
}
