package build

import (
	"fmt"
	"strings"

	"github.com/lizongying/nolang/i18n"
	pkg "github.com/lizongying/nolang/package"
	"github.com/lizongying/nolang/parser"
)

// checkImportPathForms 攔下混用語義的導入路徑：`# /pkg/path`（`#` 後有空格，
// 表示目前包內模組）的路徑不得再以包名開頭，正確寫法是 `# pkg/path`。
//
// 必須在 validateEntryProgram 之前執行：後者會先把尚未解析的模組函式當成
// 未定義變量診斷（`h is not defined`），掩蓋真正的路徑書寫問題；而模組合併
// 階段的 resolveUseWithExportFilter 又太晚，同樣到不了。
//
// 包名判據用 pkg.ResolveWorkspaceAlias（workspace.noml 映射 + 各包
// package.noml name 自動註冊），因此 `# /src/helper` 這類合法寫法不受影響。
// 僅在 CLI 嚴格模式生效，保留編譯器測試夾具的本地路徑基建。
func (t *Transpiler) checkImportPathForms(program *parser.Program) error {
	if !enforcePackageImports || program == nil {
		return nil
	}
	wsRoot := t.workspaceRoot()
	if wsRoot == "" {
		return nil
	}

	var bad []string
	for _, stmt := range program.Statements {
		use, ok := stmt.(*parser.UseStatement)
		if !ok || !use.CurrentPackage || use.Path == "" {
			continue
		}
		// parser 已對空格形式去掉前導 '/'，但保留 TrimPrefix 以防未來改動。
		first := strings.SplitN(strings.TrimPrefix(use.Path, "/"), "/", 2)[0]
		if _, isPkgAlias := pkg.ResolveWorkspaceAlias(first, wsRoot); !isPkgAlias {
			continue
		}
		bad = append(bad, fmt.Sprintf(
			"line %d: import '/%s': current-package paths ('# /...') must not start with a package name '%s'; write '# %s' instead",
			use.Token.Line, use.Path, first, use.Path))
	}
	if len(bad) == 0 {
		return nil
	}
	return i18n.Errorf("trdj5rp8", "check error: %v", strings.Join(bad, "\n"))
}
