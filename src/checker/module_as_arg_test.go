package checker

import (
	"strings"
	"testing"
)

//  Regression for the nohub build-index crash (2026-12-14).
//
//  `args` is a std module namespace (args.count(), args.get(), ...), not a
//  []str value. Passing the namespace itself where a []str parameter is
//  expected used to slip through the checker: resolveExprType returned ""
//  for the bare identifier, so the type-compat guard skipped the argument.
//  Codegen then lowered the module descriptor as a vector header; len()
//  read 0x42000000 and the program segfaulted on the first index.
//
//  The checker must reject module identifiers used as values, while keeping
//  module-qualified calls and os.args() legal.

func TestModuleIdentifierRejectedAsSliceArgument(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "args_namespace",
			src: `take = (xs []str) {
    print(xs.len())
}

take(args)`,
		},
		{
			name: "os_namespace",
			src: `take = (xs []str) {
    print(xs.len())
}

take(os)`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			results := ValidateFuncArgs(parseProg(t, c.src), "")
			// 模組命名空間當值仍必須被拒。舊文案是 6fgg3htw，現改發專用
			// mdlargsh（點出撞名並給改法）；兩個 ID 都算「已攔下」。
			if n := countTrace(results, "6fgg3htw") + countTrace(results, "mdlargsh"); n == 0 {
				t.Fatalf("module identifier passed as []str must be rejected, got 0; all: %v", results)
			}
		})
	}
}

// TestModuleShadowArgGetsFriendlyRenameHint 回歸 r27（noleetcode defects-repro
// r27-module-name-multiassign）：多目標指派 `ws, _ = f()` 沒向 varTypes 登記
// 目標型別，同名局部 `ws` 撞上 std 模組短名，做為實參時被 resolveArgExprType
// 標成哨兵 "module"。過去報 `got 'module'`（6fgg3htw），用戶無從下手。
// 現在要發 mdlargsh，明確點出撞名並建議改名或加型別標註，但仍維持拒絕。
func TestModuleShadowArgGetsFriendlyRenameHint(t *testing.T) {
	src := `sum-strs = (xs []str) (acc i64, e ?no) {
    acc = 0
}

f = () (out []str, e ?no) {
    out = ['ab', 'c']
}

ws, _ = f()
s, _ = sum-strs(ws)`
	results := ValidateFuncArgs(parseProg(t, src), "")
	diags := make([]ValidateResult, 0)
	for _, r := range results {
		if r.TraceID == "mdlargsh" || r.TraceID == "6fgg3htw" {
			diags = append(diags, r)
		}
	}
	if len(diags) != 1 {
		t.Fatalf("want exactly one module-as-value diagnostic, got %d; all: %v", len(diags), results)
	}
	d := diags[0]
	if d.TraceID != "mdlargsh" {
		t.Fatalf("want friendly trace mdlargsh, got %s: %s", d.TraceID, d.Message)
	}
	for _, want := range []string{"module", "rename", "ws"} {
		if !strings.Contains(d.Message, want) {
			t.Errorf("friendly message %q missing %q hint", d.Message, want)
		}
	}
	if len(d.Fixes) == 0 || !strings.Contains(d.Fixes[0].Description, "rename") {
		t.Errorf("friendly diagnostic must carry a rename fix, got: %+v", d.Fixes)
	}
}

// TestModuleShadowArgStillRejectsWithExplicitType 對照：同名局部若用明確型別
// 宣告（登録 varTypes），就不會被當成模組命名空間，仍舊通過檢查。
func TestModuleShadowArgStillRejectsWithExplicitType(t *testing.T) {
	src := `sum-strs = (xs []str) (acc i64) {
    acc = 0
}

g = () (out i64) {
    ws []str = ['ab', 'c']
    s, _ = sum-strs(ws)
    out = s
}`
	results := ValidateFuncArgs(parseProg(t, src), "")
	if n := countTrace(results, "6fgg3htw") + countTrace(results, "mdlargsh"); n != 0 {
		t.Fatalf("explicitly typed local must not be flagged as module, got %d; all: %v", n, results)
	}
}

func TestModuleIdentifierAsValueLegalShapes(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "module_call_still_legal",
			src: `n = args.count()
print(n)`,
		},
		{
			name: "os_args_slice_still_legal",
			src: `take = (xs []str) {
    print(xs.len())
}

take(os.args())`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			results := ValidateFuncArgs(parseProg(t, c.src), "")
			if n := countTrace(results, "6fgg3htw"); n != 0 {
				t.Fatalf("legal module usage must not be rejected, got %d 6fgg3htw; all: %v", n, results)
			}
		})
	}
}
