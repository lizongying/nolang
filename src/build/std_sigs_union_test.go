package build

import (
	"reflect"
	"testing"

	"github.com/lizongying/nolang/checker"
)

// TestStdMethodSigsUnionMembersExpanded pins the parser-facing std method table:
// a method declared on a union alias (`int.div`, one key) must ALSO be findable
// under every concrete member (`i64.div`, `u128.div`, …) with the union atom
// rewritten to that member.
//
// Why this matters (the regression it guards): the parser resolves a call's
// return type by `<receiverType>.<prop>`. `a.div(3)` with `a : i64` looked up
// `i64.div`, missed, and returned "", so `r` never entered the type side table.
// Every later inference step then degraded silently — `k = r: { ok -> it }` had
// no type, `nv = 0 + k` lost its `?i64` wrapping (bare `add i64`, no overflow
// check), and the next `nv: { ok -> it }` had its condition folded to a literal
// `false`, so the ok arm never ran and the program produced 0 instead of 3.
// That failure was a wrong VALUE, not a compile error — exactly the kind that
// needs a test rather than a bug report.
func TestStdMethodSigsUnionMembersExpanded(t *testing.T) {
	sigs := stdMethodSigsForParser()

	// 1. The declared union key stays as-is (`?int`), so existing lookups that
	//    really do carry a union receiver keep their exact return type.
	if got := sigs["int.div"]; !reflect.DeepEqual(got, []string{"?int"}) {
		t.Fatalf("int.div = %v, want [?int] (declared key must be untouched)", got)
	}

	// 2. Member keys are derived with the union atom rewritten. `int` =
	//    i8|…|u128, so every member must be present, narrow and wide alike.
	for _, want := range []struct{ key, ret string }{
		{"i64.div", "?i64"},
		{"u128.div", "?u128"},
		{"i128.mod", "?i128"},
		{"i64.to-str", "str"},
	} {
		got := sigs[want.key]
		if len(got) != 1 || got[0] != want.ret {
			t.Errorf("%s = %v, want [%s]", want.key, got, want.ret)
		}
	}

	// 3. Nested unions flatten to leaf members: `num = int | float`, so
	//    `num.clamp` must reach `i64.clamp` / `f64.clamp` too, not just `num`.
	if got := sigs["i64.clamp"]; len(got) != 1 || got[0] != "i64" {
		t.Errorf("i64.clamp = %v, want [i64] (nested union num = int | float)", got)
	}
	if got := sigs["f64.clamp"]; len(got) != 1 || got[0] != "f64" {
		t.Errorf("f64.clamp = %v, want [f64] (nested union num = int | float)", got)
	}

	// 4. Determinism: two builds of the table must be identical. Union names and
	//    member names are sorted precisely so a shared member (`i64` belongs to
	//    both int and num) cannot be resolved by map iteration order.
	if again := stdMethodSigsForParser(); !reflect.DeepEqual(sigs, again) {
		t.Fatal("stdMethodSigsForParser is not deterministic across calls")
	}

	// 5. The result must be a COPY. checker.CollectStdMethodSigs returns the
	//    process-wide cache; deriving into it in place would silently rewire
	//    every other consumer (arg validation, vet, fmt).
	if _, poisoned := checker.CollectStdMethodSigs()["i64.div"]; poisoned {
		t.Fatal("expansion leaked into checker's global stdMethodResultsCache")
	}
	sigs["i64.div"] = []string{"poisoned"}
	if again := stdMethodSigsForParser(); !reflect.DeepEqual(again["i64.div"], []string{"?i64"}) {
		t.Fatal("mutating the returned table affected a later call (shared cache)")
	}
}
