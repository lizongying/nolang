package build

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLocalModuleStructShadowsStdModule 钉住「本地模块短名遮蔽同名 std 模块」的规则。
//
// 缺陷形态（2026-12-09 实测）：
//
//	本地模块 link.no 定义 struct link{h}；合并后前缀成 link.link。
//	collectReferencedStdModules 只取限定名的前缀 link，误判为 std
//	同名短名模块并自动加载；它的 struct 也登记成 link.link，
//	在 HIR collectStructFields 里后写覆盖用户的字段表 ⇒
//	field "h" not found on "link.link"。
//
// 最初触发者是 std/collection/link.no（短名 link）；该模块已更名
// collection/linked-list，但机制对所有 std 短名成立（如 time/map/str），
// 故测试保留本地 link 模块作通用样例。
//
// 注意冲突对象**不是** std/actor-link.no：那个模块短名是 actor-link，
// 它的 struct 登记为 actor-link.link，键不同，不可能与 link.link 相撞。
//
// 修复后本地模块优先：同名 std 模块不被自动加载，字段 h 保留。
func TestLocalModuleStructShadowsStdModule(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "workspace.noml"),
		[]byte("{ test: '.' }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 本地模块：文件名 link.no ⇒ 短名 link，struct link ⇒ link.link。
	linkPath := filepath.Join(tmpDir, "link.no")
	if err := os.WriteFile(linkPath, []byte(
		"link {\n    h i64\n}\n\n"+
			"mk = () (v link) {\n    v = link{}\n    v.h = 7\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 主程序显式导入本地 link 模块；mk 的结果类型 link.link 会被
	// collectReferencedStdModules 扫到并取前缀 link。
	mainSrc := "# /link\n\nl = link.mk()\nprint(l.h)\n"
	mainPath := filepath.Join(tmpDir, "main.no")
	if err := os.WriteFile(mainPath, []byte(mainSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	trans := NewTranspiler(nil)
	trans.sourcePath = mainPath
	llvmIR, err := trans.Compile(mainSrc)
	if err != nil {
		t.Fatalf("compile error (local link module shadowed by std collection/link): %v", err)
	}
	if llvmIR == "" {
		t.Fatal("empty LLVM IR")
	}
}
