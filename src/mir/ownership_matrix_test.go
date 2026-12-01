package mir

import (
	"fmt"
	"strings"
	"testing"
)

// TestOwnershipMatrix is a small property matrix over the ownership shapes that
// historically drifted between analysis and codegen:
//
//   - owned leaf: str, []byte, []str, ?str, and a struct carrying an owned str leaf
//   - container: a slice of the struct, and an option of the struct
//   - read site: inline in main, or inside a helper function
//
// Each generated program is lowered once per layout. The Go-side drop count is
// asserted here; the emitted-binary side (stdout + peak RSS under both layouts)
// is covered by scripts/ownership_gate.sh.
func TestOwnershipMatrix(t *testing.T) {
	fields := []struct {
		name  string
		typ   string
		value string
	}{
		{name: "str", typ: "str", value: "'x'"},
		{name: "bytes", typ: "[]byte", value: "[0x41]"},
		{name: "str-slice", typ: "[]str", value: "['x']"},
		{name: "opt-str", typ: "?str", value: "'x'"},
		{name: "leaf", typ: "nest", value: "nest{data:'x'}"},
	}
	shapes := []string{"slice", "option"}
	crosses := []bool{false, true}

	for _, f := range fields {
		for _, shape := range shapes {
			for _, cross := range crosses {
				name := fmt.Sprintf("%s/%s/cross=%v", f.name, shape, cross)
				t.Run(name, func(t *testing.T) {
					src := ownershipMatrixSrc(f.typ, f.value, shape, cross)
					modDefault := lowerForTest(t, src)
					modBoxed := lowerForTest(t, src)
					modBoxed.OptionPayloadInlineThreshold = 8

					dropsDefault := countOp(modDefault, OpDrop)
					dropsBoxed := countOp(modBoxed, OpDrop)
					if dropsDefault == 0 || dropsDefault != dropsBoxed {
						t.Fatalf("drop counts = %d (default) / %d (boxed), want equal and non-zero\n%s",
							dropsDefault, dropsBoxed, modDefault.String())
					}
					for layout, mod := range map[string]*Module{"default": modDefault, "boxed": modBoxed} {
						if _, err := mod.EmitLLVM(); err != nil {
							t.Fatalf("%s layout codegen failed: %v\n%s", layout, err, mod.String())
						}
					}
				})
			}
		}
	}
}

func countOp(mod *Module, op Op) int {
	n := 0
	for _, f := range mod.Funcs {
		for _, bid := range f.Blocks {
			for _, iid := range mod.Block(bid).Insts {
				if inst := mod.Inst(iid); inst != nil && inst.Op == op {
					n++
				}
			}
		}
	}
	return n
}

func ownershipMatrixSrc(fieldType, fieldValue, shape string, cross bool) string {
	var b strings.Builder
	b.WriteString("nest {\n    data str\n}\n\n")
	b.WriteString("item {\n    data " + fieldType + "\n}\n\n")
	b.WriteString("make-item = () (out item) {\n    one item\n    one.data = " + fieldValue + "\n    out = one\n}\n\n")

	if shape == "slice" {
		b.WriteString("read-items = (xs []item) {\n    x <- xs: {\n        v = x: {\n            ok -> it\n\n            -> continue\n        }\n        print('read')\n    }\n}\n\n")
		b.WriteString("main = () {\n    xs []item = []\n    xs.push(make-item())\n")
		if cross {
			b.WriteString("    read-items(xs)\n")
		} else {
			b.WriteString("    x <- xs: {\n        v = x: {\n            ok -> it\n\n            -> continue\n        }\n        print('read')\n    }\n")
		}
		b.WriteString("}\n")
		return b.String()
	}

	b.WriteString("read-one = (o ?item) {\n    v = o: {\n        ok -> it\n\n        -> continue\n    }\n    print('read')\n}\n\n")
	b.WriteString("main = () {\n    o ?item = make-item()\n")
	if cross {
		b.WriteString("    read-one(o)\n")
	} else {
		b.WriteString("    v = o: {\n        ok -> it\n\n        -> continue\n    }\n    print('read')\n")
	}
	b.WriteString("}\n")
	return b.String()
}
