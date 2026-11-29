package mir

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/hir"
)

// Imported arm patterns are normalized by the parser into constructor equality
// tests. Unlike the local positional form, they have no explicit payload extract
// in the arm body. Every receiver read must therefore reuse the active arm's
// payload projection instead of treating the binding name as a module namespace.
func TestImportedEnumArmPayloadMethodReceiver(t *testing.T) {
	for _, tc := range []struct {
		name       string
		variant    string
		ctor       string
		pattern    string
		body       string
		wantFields int
		wantLength int
		wantIndex  int
	}{
		{
			name:       "single-field-renamed",
			variant:    "valid(data []byte)",
			ctor:       "valid([1, 2])",
			pattern:    "valid(payload)",
			body:       "payload.len() + payload.len()",
			wantFields: 1,
			wantLength: 2,
		},
		{
			name:       "multi-field-renamed",
			variant:    "valid(values []i64, next i64)",
			ctor:       "valid([1, 2], 3)",
			pattern:    "valid(values, next)",
			body:       "values.len() + values.len() + next",
			wantFields: 2,
			wantLength: 2,
		},
		{
			name:       "single-field-nested-safe-index",
			variant:    "valid(data []byte)",
			ctor:       "valid([1, 2])",
			pattern:    "valid(payload)",
			body:       "payload[0]: {\n    ok -> it\n\n    -> 0\n}",
			wantFields: 1,
			wantIndex:  1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pkg := parseHIR(t, `decode-result {
    `+tc.variant+`,
    failure,
}
make-result = () (out decode-result) {
    out = `+tc.ctor+`
}
run = () (out i64) {
    result = make-result()
    result: {
        `+tc.pattern+` -> out = `+tc.body+`

        failure -> out = 0

        -> out = -1
    }
}
main = () {
    print(run())
}
`)
			for _, rename := range [][2]string{
				{"decode-result", "codec.decode-result"},
				{"make-result", "codec.make-result"},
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
				if pkg.Str(n.S) == "codec.make-result" {
					pkg.Owners[id] = "codec"
					pkg.FuncOwners["codec.make-result"] = "codec"
				}
			}
			// The merged consumer sees the imported enum only after its own match
			// was normalized. Reproduce that boundary: the call-inferred subject has
			// no checker type, the condition retains the constructor's payload names,
			// and the arm carries only the shared `it` binding.
			var payloadNames []string
			for i := range pkg.Nodes {
				n := &pkg.Nodes[i]
				if n.Kind == hir.KLet && pkg.Str(n.S) == "result" {
					n.Type = hir.NoID
					delete(pkg.Inferred, n.Id)
				}
				if n.Kind != hir.KBlock {
					continue
				}
				prev := hir.NoID
				for child := n.First; child != hir.NoID; {
					next := pkg.Nodes[child].Next
					cn := &pkg.Nodes[child]
					if cn.Kind == hir.KLet && cn.Has(hir.FlagArmBinding) && pkg.Str(cn.S) != "it" {
						payloadNames = append(payloadNames, pkg.Str(cn.S))
						if prev == hir.NoID {
							n.First = next
						} else {
							pkg.Nodes[prev].Next = next
						}
					} else {
						prev = child
					}
					child = next
				}
			}
			if len(payloadNames) > 0 {
				intern := func(s string) int32 {
					for i, existing := range pkg.Strings {
						if existing == s {
							return int32(i)
						}
					}
					pkg.Strings = append(pkg.Strings, s)
					return int32(len(pkg.Strings) - 1)
				}
				add := func(n hir.Node) int32 {
					id := int32(len(pkg.Nodes))
					pkg.Nodes = append(pkg.Nodes, n)
					pkg.NodeFiles = append(pkg.NodeFiles, hir.NoID)
					pkg.Types = append(pkg.Types, nil)
					return id
				}
				for i := range pkg.Nodes {
					n := &pkg.Nodes[i]
					if n.Kind != hir.KInfix || pkg.Str(n.S) != "==" {
						continue
					}
					children := pkg.Children(n.Id)
					if len(children) != 2 {
						continue
					}
					pattern := pkg.Node(children[1])
					if pattern == nil || pattern.Kind != hir.KIdent || pkg.Str(pattern.S) != "valid" {
						continue
					}
					fn := add(hir.Node{Kind: hir.KIdent, S: pattern.S})
					first := add(hir.Node{Kind: hir.KSlot, S: intern("fn"), First: fn})
					last := first
					for _, name := range payloadNames {
						arg := add(hir.Node{Kind: hir.KIdent, S: intern(name)})
						slot := add(hir.Node{Kind: hir.KSlot, S: intern("arg"), First: arg})
						pkg.Nodes[last].Next = slot
						last = slot
					}
					pattern.Kind = hir.KCall
					pattern.Type = hir.NoID
					pattern.Flags = 0
					pattern.First = first
				}
			}

			mod, _, diags := LowerHIR(pkg, nil)
			if mod == nil {
				t.Fatalf("LowerHIR returned nil: %v", diags)
			}
			for _, d := range diags {
				if strings.Contains(d.Msg, "unresolved identifier") {
					t.Fatalf("imported arm payload did not resolve: %s/%s: %s", d.Func, d.Kind, d.Msg)
				}
			}

			fid, ok := mod.FuncByName["run"]
			if !ok {
				t.Fatal("run not found")
			}
			lengthCalls := 0
			indexReads := 0
			fieldExtractions := 0
			for _, bid := range mod.Func(fid).Blocks {
				for _, iid := range mod.Block(bid).Insts {
					inst := mod.Inst(iid)
					if inst == nil {
						continue
					}
					if inst.Op == OpEnumField {
						fieldExtractions++
					}
					if inst.Op == OpIndex {
						indexReads++
						if len(inst.Args) == 0 {
							t.Fatalf("enum payload index lost its receiver:\n%s", mod.DumpAnnotated())
						}
						if typ := mod.Type(mod.Value(inst.Args[0]).Type); typ == nil || typ.Kind == KindVoid {
							t.Fatalf("enum payload index receiver is not typed:\n%s", mod.DumpAnnotated())
						}
					}
					if inst.Op != OpCall {
						continue
					}
					if inst.Sym == "payload.len" || inst.Sym == "values.len" || inst.Sym == "str.len" || inst.Sym == "vec.len" || inst.Sym == "len" {
						lengthCalls++
						if len(inst.Args) == 0 {
							t.Fatalf("enum payload length call lost its receiver:\n%s", mod.DumpAnnotated())
						}
						if typ := mod.Type(mod.Value(inst.Args[0]).Type); typ == nil {
							t.Fatalf("enum payload length receiver is untyped:\n%s", mod.DumpAnnotated())
						}
					}
				}
			}
			if lengthCalls != tc.wantLength {
				t.Fatalf("got %d payload length calls, want %d:\n%s", lengthCalls, tc.wantLength, mod.DumpAnnotated())
			}
			if indexReads != tc.wantIndex {
				t.Fatalf("got %d payload index reads, want %d:\n%s", indexReads, tc.wantIndex, mod.DumpAnnotated())
			}
			if fieldExtractions != tc.wantFields {
				t.Fatalf("got %d payload extractions, want one per bound field (%d):\n%s",
					fieldExtractions, tc.wantFields, mod.DumpAnnotated())
			}
			if _, err := mod.EmitLLVM(); err != nil {
				t.Fatalf("EmitLLVM failed: %v\n%s", err, mod.DumpAnnotated())
			}
		})
	}
}
