package checker

import (
	"testing"

	"github.com/lizongying/nolang/parser"
)

// `pr { ... }` 提升出的顶层函数 `__acN` 的形参是子进程私有快照；对它的写入
// 不该再被 inparmut（或 place 版本）当成「写调用方只读借用」重复报错。
func TestInputParamMutSkipsSyntheticPrLiftedFunc(t *testing.T) {
	mutSrc := `t = (v []i64) (r ?i64) {
    v[0] ?= 9
    r = 0
}
`
	placeSrc := `t = (v []i64) (r ?i64) {
    v[1]: {
        ok -> it = it + 1
        -> _
    }
    r = 0
}
`
	renameToSynthetic := func(t *testing.T, src string) *parser.Program {
		t.Helper()
		prog := parseInputMut(t, src, false)
		found := false
		for _, st := range prog.Statements {
			if fd, ok := st.(*parser.FunctionDefinition); ok && fd.Name == "t" {
				fd.Name = "__ac0"
				found = true
			}
		}
		if !found {
			t.Fatal("no function t parsed")
		}
		return prog
	}

	// 非空对照：正常函数名必须被 inparmut 命中。
	if got := ValidateInputParamMutation(parseInputMut(t, mutSrc, false)); len(got) == 0 {
		t.Fatal("baseline: normal function should be reported by ValidateInputParamMutation")
	}
	if got := ValidateInputParamPlaceMutation(parseInputMut(t, placeSrc, false)); len(got) == 0 {
		t.Fatal("baseline: normal function should be reported by ValidateInputParamPlaceMutation")
	}

	if got := ValidateInputParamMutation(renameToSynthetic(t, mutSrc)); len(got) != 0 {
		t.Fatalf("synthetic __ac function must be skipped by ValidateInputParamMutation, got %+v", got)
	}
	if got := ValidateInputParamPlaceMutation(renameToSynthetic(t, placeSrc)); len(got) != 0 {
		t.Fatalf("synthetic __ac function must be skipped by ValidateInputParamPlaceMutation, got %+v", got)
	}
}

// 合并/摊平路径下 `child-reset` / `parent-drop` 可能以裸名出现（full == base），
// dscdcall 的豁免必须两种拼写都认。
func TestSyntheticGroupTailCallMatchesBareName(t *testing.T) {
	cases := []struct {
		full, base string
		want       bool
	}{
		{"ipc.child-reset", "child-reset", true},
		{"ipc.parent-drop", "parent-drop", true},
		{"child-reset", "child-reset", true},
		{"parent-drop", "parent-drop", true},
		{"ipc.send", "send", false},
		{"other", "other", false},
	}
	for _, tc := range cases {
		if got := isSyntheticGroupTailCall(tc.full, tc.base); got != tc.want {
			t.Errorf("isSyntheticGroupTailCall(%q, %q) = %v, want %v", tc.full, tc.base, got, tc.want)
		}
	}
}
