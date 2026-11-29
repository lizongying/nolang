package build

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lizongying/nolang/mmast"
	pkg "github.com/lizongying/nolang/package"
	"github.com/lizongying/nolang/parser"
)

// ensureASTOverride 在 resolveASTDependency 頂部被呼叫：若 AST 依賴在
// workspace.noml 中有可用的本機覆寫，就把本機原始碼解析成的 ASTZip 註冊進
// mmast 進程內註冊表，讓下游所有 Ensure* / 簽名收集 / 包別名展開統一命中
// 本機原始碼，而不是抓 <tool>-ast.zip。
//
// 退化語義：
//   - 無映射 / 映射目錄不存在（或不是目錄）→ 靜默 no-op，下游自然退化到
//     FetchModuleSet 抓 ast.zip（含磁碟快取）。
//   - 映射鏈循環、目錄存在但原始碼解析失敗 / 零模組 → 硬錯誤，不退化
//     （避免混合來源構建掩蓋本機破壞，與 resolveDependency 對路徑圖層的口徑一致）。
//
// 冪等：同一 key 在單次編譯中只解析一次（astOverrideDone）；registry 寫入本身
// 是 sync.Map 寫，重複也安全。
func (t *Transpiler) ensureASTOverride(key, version string) error {
	if t == nil || t.pkg == nil {
		return nil
	}
	root := t.workspaceRoot()
	if root == "" {
		return nil
	}
	if t.astOverrideDone == nil {
		t.astOverrideDone = make(map[string]bool)
	}
	if t.astOverrideDone[key] {
		return nil
	}
	t.astOverrideDone[key] = true

	dir, found, err := pkg.ResolveASTWorkspaceOverride(key, root)
	if err != nil {
		return err // 循環映射：硬錯誤
	}
	if !found {
		return nil // 退化到 ast.zip
	}
	set, err := t.buildASTSetFromDir(dir)
	if err != nil {
		return err // 本機來源損壞：硬錯誤
	}
	mmast.RegisterModuleAST(key, set) // 同時註冊工具名別名
	return nil
}

// buildASTSetFromDir 把一個本機套件目錄解析成 *mmast.ASTZip，模組鍵推導規則
// 與 `no pack` / packAST 完全一致（相對包根路徑去 .no、"/" 分隔），確保
// `use nogit/src/remote` 這類導入與发布 ast.zip 的模組路徑對得上。
//
// 解析走 t.parseFile：與一般本機模組導入同一條路徑（同一份 astParseConfig /
// Tier-1 快取 / audit 註冊），因此本地覆寫的語義事實與一般原始碼模組一致。
// 改寫 ModulePath / SourcePath 前先淺拷貝，避免動到 audit 快照的原 Program。
func (t *Transpiler) buildASTSetFromDir(dir string) (*mmast.ASTZip, error) {
	p, err := LoadPackage(dir)
	if err != nil || p == nil {
		return nil, fmt.Errorf("AST workspace override %s: package.noml not found: %v", dir, err)
	}

	mods := map[string]*parser.Program{}
	err = filepath.WalkDir(dir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." {
				// 巢狀套件視為獨立包，跳過整個子樹（與 packAST 同規則）。
				if _, e := os.Stat(filepath.Join(path, pkg.PackageManifestName)); e == nil {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".no") {
			return nil
		}
		if p.IsIgnored(path) {
			return nil
		}
		prog, err := t.parseFile(path)
		if err != nil {
			return fmt.Errorf("AST workspace override %s: %w", rel, err)
		}
		module := strings.TrimSuffix(rel, ".no")
		stamped := *prog // 淺拷貝：不改動 audit 註冊的原 Program
		stamped.ModulePath = module
		stamped.SourcePath = rel
		mods[module] = &stamped
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(mods) == 0 {
		return nil, fmt.Errorf("AST workspace override %s has no .no modules", dir)
	}
	pkgNoml, _ := os.ReadFile(filepath.Join(dir, pkg.PackageManifestName))
	return &mmast.ASTZip{PackageNoml: pkgNoml, Modules: mods}, nil
}
