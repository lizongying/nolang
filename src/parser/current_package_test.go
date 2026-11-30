package parser

import (
	"testing"

	"github.com/lizongying/nolang/hir"
	"github.com/lizongying/nolang/lexer"
)

// `# /mod`（有空格）与 `#/mod`（无空格）的空白会被 lexer 吞掉，因此在 AST
// 上钉住两者必须分流：CurrentPackage 只在**有空格**形式为真，且 Path 不带
// 前导 '/'; 无空格形式 Path 仍带 '/'，供 CLI 严格模式给出「不允许无空格」诊断。
func TestCurrentPackageUseVsWorkspaceLocalPath(t *testing.T) {
	tests := []struct {
		src          string
		wantPath     string
		wantFunction string
		wantCurrent  bool
	}{
		{"# /src/assert\n", "src/assert", "", true},
		{"# /src/assert.eq\n", "src/assert", "eq", true},
		{"#/src/assert\n", "/src/assert", "", false},
		{"#/src/assert.eq\n", "/src/assert", "eq", false},
		{"# src/assert.eq\n", "src/assert", "eq", false},
	}
	for _, tt := range tests {
		t.Run(tt.src, func(t *testing.T) {
			p := New(lexer.New(tt.src))
			prog := p.ParseProgram()
			if len(p.Errors()) > 0 {
				t.Fatalf("parse errors: %v", p.Errors())
			}
			if len(prog.Statements) != 1 {
				t.Fatalf("got %d statements, want 1", len(prog.Statements))
			}
			us, ok := prog.Statements[0].(*UseStatement)
			if !ok {
				t.Fatalf("got %T, want *UseStatement", prog.Statements[0])
			}
			if us.Path != tt.wantPath {
				t.Errorf("Path = %q, want %q", us.Path, tt.wantPath)
			}
			if us.Function != tt.wantFunction {
				t.Errorf("Function = %q, want %q", us.Function, tt.wantFunction)
			}
			if us.CurrentPackage != tt.wantCurrent {
				t.Errorf("CurrentPackage = %v, want %v", us.CurrentPackage, tt.wantCurrent)
			}
		})
	}
}

func TestCurrentPackageExportVsWorkspaceLocalPath(t *testing.T) {
	tests := []struct {
		src         string
		wantPath    string
		wantCurrent bool
	}{
		{"@ /src/assert\n", "src/assert", true},
		{"@ /src/assert.eq alias\n", "src/assert", true},
		{"@/src/assert\n", "/src/assert", false},
		{"@ src/assert\n", "src/assert", false},
	}
	for _, tt := range tests {
		t.Run(tt.src, func(t *testing.T) {
			p := New(lexer.New(tt.src))
			prog := p.ParseProgram()
			if len(p.Errors()) > 0 {
				t.Fatalf("parse errors: %v", p.Errors())
			}
			if len(prog.Statements) != 1 {
				t.Fatalf("got %d statements, want 1", len(prog.Statements))
			}
			es, ok := prog.Statements[0].(*ExportStatement)
			if !ok {
				t.Fatalf("got %T, want *ExportStatement", prog.Statements[0])
			}
			if es.Path != tt.wantPath {
				t.Errorf("Path = %q, want %q", es.Path, tt.wantPath)
			}
			if es.CurrentPackage != tt.wantCurrent {
				t.Errorf("CurrentPackage = %v, want %v", es.CurrentPackage, tt.wantCurrent)
			}
		})
	}
}

// HIR 是 AST 的鏡像：CurrentPackage 必須以 FlagCurrentPackage 帶過去，
// 否則 hir -> AST 重建與自舉差分會把 `# /mod` 還原成 `# mod`。
func TestCurrentPackageFlagLowersToHIR(t *testing.T) {
	root := lowerSrc(t, "# /src/assert.eq\n@ /src/assert.eq a\n")
	_, use := topNode(t, root, 0, hir.KUse)
	_, export := topNode(t, root, 1, hir.KExport)
	if !use.Has(hir.FlagCurrentPackage) {
		t.Error("KUse missing FlagCurrentPackage")
	}
	if !export.Has(hir.FlagCurrentPackage) {
		t.Error("KExport missing FlagCurrentPackage")
	}
}
