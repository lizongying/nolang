package mir

import (
	"strings"
	"testing"
)

// TestNestedCondKeepsBothArmsConnectedToMerge pins the MIR lowering of nested
// ternaries (`a ? (b ? x : y) : z`). lowerCond must terminate the block it is
// LEFT in after lowering an arm — which for a nested ternary is the inner
// `cond.merge` block, not the outer `cond.then`/`cond.else` block. Checking the
// outer block's Term instead left the inner merge without a branch to the
// outer merge; finalization then sealed it with `return`, so control fell off
// the end of the function and statements after the ternary silently
// disappeared from the generated binary (exit 0, no output / stale result
// parameter) with no compile error.
//
// Conditions come from parameters and NOLANG_COMPTIME=0 so the comptime folder
// cannot fold the ternary away — the runtime branch structure is under test.
func TestNestedCondKeepsBothArmsConnectedToMerge(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "nested-in-consequence",
			body: `r = a ? (b ? x : y) : z
print(r)
`,
		},
		{
			name: "nested-in-alternative",
			body: `r = a ? x : (b ? y : z)
print(r)
`,
		},
		{
			name: "nested-in-both-arms",
			body: `r = a ? (b ? x : y) : (c ? x : z)
print(r)
`,
		},
		{
			name: "nested-in-condition",
			body: `r = (a ? b : c) ? x : z
print(r)
`,
		},
		{
			name: "triple-nesting",
			body: `r = a ? (b ? (c ? x : y) : z) : x
print(r)
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("NOLANG_COMPTIME", "0")
			src := `f = (a i64, b i64, c i64, x i64, y i64, z i64) (r i64) {
` + tc.body + `}
print(f(1, 1, 0, 10, 20, 30))
`
			m := lowerSrc(t, src)
			fid, ok := m.FuncByName["f"]
			if !ok {
				t.Fatal("function f not found in lowered module")
			}
			f := m.Func(fid)
			// The statement after the ternary lives in the outermost cond.merge.
			// Every other ternary block must be able to reach it.
			var sentinel BlockID
			for _, bid := range f.Blocks {
				for _, iid := range m.Block(bid).Insts {
					inst := m.Inst(iid)
					if inst != nil && inst.Op == OpCall && inst.Sym == "print" {
						sentinel = bid
					}
				}
			}
			if sentinel == NoBlock {
				t.Fatalf("statement after nested ternary was dropped: no print call in f\n%s", m.String())
			}
			var stranded []string
			for _, bid := range f.Blocks {
				b := m.Block(bid)
				if b == nil || bid == sentinel || !strings.HasPrefix(b.Name, "cond.") {
					continue
				}
				seen := map[BlockID]bool{}
				queue := []BlockID{bid}
				reached := false
				for len(queue) > 0 {
					cur := queue[0]
					queue = queue[1:]
					if cur == sentinel {
						reached = true
						break
					}
					if seen[cur] {
						continue
					}
					seen[cur] = true
					if bb := m.Block(cur); bb != nil && bb.Term != nil {
						queue = append(queue, bb.Term.Targets...)
					}
				}
				if !reached {
					stranded = append(stranded, b.Name)
				}
			}
			if len(stranded) > 0 {
				t.Errorf("ternary block(s) %v cannot reach the statement after the nested ternary: inner merge never branches to the outer merge and finalization seals it with return\n%s",
					stranded, m.String())
			}
		})
	}
}
