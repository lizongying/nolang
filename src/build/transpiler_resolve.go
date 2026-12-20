package build

import (
	"os"
	"path/filepath"
	"strings"

	nolang "github.com/lizongying/nolang"
	"github.com/lizongying/nolang/checker"
	"github.com/lizongying/nolang/mmast"
	pkg "github.com/lizongying/nolang/package"
	"github.com/lizongying/nolang/parser"

	"github.com/lizongying/nolang/i18n"
)

// workspaceRoot 回傳當前編譯的工作區根目錄（workspace.noml 所在目錄）。
// 優先使用套件宣告的 WorkspaceRoot，否則從 sourcePath 向上查找 workspace.noml。
// 這是所有本地導入路徑解析的單一基準，編譯器不再以當前源碼檔目錄作為相對基準。
func (t *Transpiler) workspaceRoot() string {
	if t.pkg != nil {
		if ws := t.pkg.WorkspaceRoot(); ws != "" {
			return ws
		}
		if t.pkg.RootDir != "" {
			return t.pkg.RootDir
		}
	}
	if t.sourcePath != "" {
		if ws, ok := pkg.FindWorkspaceRoot(t.sourcePath); ok {
			return ws
		}
	}
	return ""
}

// moduleFilePathForUse 回傳 UseStatement 對應的磁碟路徑，供 vet lint 歸因等
// 只需要路徑、不需要載入模組的場合使用。`#/mod` 走目前包基準，其餘維持原狀。
func (t *Transpiler) moduleFilePathForUse(use *parser.UseStatement) string {
	if use != nil && use.CurrentPackage {
		return pkg.ResolveCurrentPackageModule(t.sourcePath, t.workspaceRoot(), use.Path)
	}
	if use == nil {
		return ""
	}
	return resolveModuleFile(use.Path, t.workspaceRoot())
}

// resolveModuleFile resolves a module path (e.g. "std/byte", "/example/test1/src/utils")
// to its source file path on disk. For std/ modules it uses GetStdSourceFile;
// for user modules it resolves relative to the workspace root.
// Returns empty string if the path cannot be resolved (best-effort).
func resolveModuleFile(modPath, workspaceRoot string) string {
	if strings.HasPrefix(modPath, "std/") || modPath == "std" {
		relPath := strings.TrimPrefix(modPath, "std/")
		if modPath == "std" {
			relPath = ""
		}
		// Try direct path first
		if relPath != "" {
			if p := GetStdSourceFile(relPath); p != "" {
				if _, err := os.Stat(p); err == nil {
					return p
				}
			}
		}
		// Try lookup table (e.g. "net" → "net/net")
		if full, ok := checker.KnownStdModules()[relPath]; ok {
			if p := GetStdSourceFile(full); p != "" {
				if _, err := os.Stat(p); err == nil {
					return p
				}
			}
		}
		// Disk source unavailable (production embeds std via StdFS, and the
		// gob AST cache carries no on-disk path). Return the *logical* std path
		// so merged std statements still carry a std-recognizable SourceFile.
		// This lets `no vet` attribute and filter std-internal diagnostics
		// correctly instead of leaking them as empty-File lints at unrelated
		// line numbers (the "位置不可靠（报在无关语句 / 函数定义行）" symptom,
		// e.g. a std-internal lint at line 266 mis-attributed to a user module
		// because that module happens to have a function spanning that line).
		if relPath == "" {
			return "std"
		}
		if full, ok := checker.KnownStdModules()[relPath]; ok {
			return "std/" + full
		}
		return "std/" + relPath
	}
	// User module: resolve relative to workspace root
	relPath := strings.TrimPrefix(modPath, "/")
	fullPath := filepath.Join(workspaceRoot, relPath)
	if !strings.HasSuffix(fullPath, ".no") {
		fullPath = fullPath + ".no"
	}
	if _, err := os.Stat(fullPath); err == nil {
		return fullPath
	}
	// .noml 直接引入：磁碟上沒有同名 .no 時，將診斷（vet lint）歸因到 .noml。
	if noml := findNomlImport(fullPath); noml != "" {
		return noml
	}
	return ""
}

// resolveASTDependency 嘗試把已匹配的依賴鍵當成「預編 AST 依賴」處理：
// 鍵形如 nogit@github.com/lizongying/notools，發布產物是 <tool>-ast.zip。
//
// 一個 zip = 一個包，包內可含多模組；**沒有入口模組**（不存在 `# nogit/main`）。
// # 的語義由 fn（`# path.fn` 的 fn）決定：
//   - `# nogit/remote` / `# nogit/remote.fn` → 直接引入模組 "remote"
//   - `# nogit.fn`                          → nogit 只是包名，在包內按 fn 定位模組
//   - `# nogit`                             → nogit 是包別名，模組以 nogit.<module> 取用
//     （不導入 main，也不是一次性全部裸名導入）
//   - repo 前綴形式（`# <host/owner/repo>/nogit[/mod]`）同上
//
// 這類依賴沒有原始碼可下載（zip 裡就是 AST），所以不能走
// ResolveDependencyModule → DownloadPackage 那條路；命中時直接回傳
// mmast 解出的 *parser.Program。
//
// 回傳 (prog, true, err) 表示這是 AST 依賴（成功或失敗都由它定奪）；
// (nil, false, nil) 表示不是 AST 依賴，呼叫方續走原本的磁碟/下載解析。
// astPackageModulePath 是 resolveASTDependency 回傳的「包別名佔位 Program」的身份標記。
// 它不是 zip 裡的真實模組，只讓下游合併階段認出 `# nogit` 並展開成
// nogit.<module>.<symbol>；真正的模組 AST 仍由 mmast.EnsurePackageAST 取回。
const astPackageModulePath = "<ast-package>"

func (t *Transpiler) resolveASTDependency(key, version, importPath, fn string) (*parser.Program, bool, error) {
	if !pkg.IsASTDependencyKey(key) {
		return nil, false, nil
	}
	// workspace.noml 本機覆寫：命中則把本機原始碼 AST 註冊進 mmast registry，
	// 下游 Ensure* 全部改走本機來源；未命中為 no-op，退化到 ast.zip。
	// 循環映射 / 本機原始碼損壞是硬錯誤，不靜默退化。
	if err := t.ensureASTOverride(key, version); err != nil {
		return nil, true, err
	}
	at := strings.Index(key, "@")
	tool, repo := key[:at], key[at+1:]

	// 正規化 importPath → 模組路徑。"" 表示只给了包名（沒有子模組）。
	//   tool 前綴：`nogit` → ""，`nogit/remote` → "remote"
	//   repo 前綴：`repo/nogit` → ""，`repo/nogit/remote` → "remote"
	var module string
	rest, hit := subPathAfter(importPath, tool)
	if hit {
		module = rest
	} else {
		rest, hit = subPathAfter(importPath, repo)
		if !hit {
			return nil, true, i18n.Errorf("ts6fes3j",
				"import %q does not match AST dependency %s (use %q or %q)",
				importPath, key, tool, repo+"/"+tool)
		}
		// repo 前綴後還要再去掉工具名本身。
		rest, hit = subPathAfter(rest, tool)
		if !hit {
			return nil, true, i18n.Errorf("ts6fes3j",
				"import %q does not match AST dependency %s (use %q or %q)",
				importPath, key, tool, repo+"/"+tool)
		}
		module = rest
	}

	if module == "" {
		if fn == "" {
			// 包名是包別名，不是導入單位本身：下游以 tool.<module> 取用包內模組。
			// 這裡只回傳佔位 Program；真正展開在 mergeASTPackageModules 完成，
			// 讓其他 resolveUse 呼叫端也能安全地拿到非錯誤結果。
			return &parser.Program{
				ModulePath: astPackageModulePath,
				SourcePath: tool,
			}, true, nil
		}
		prog, err := mmast.EnsureModuleASTForFunction(key, version, fn)
		if err != nil {
			return nil, true, err
		}
		return prog, true, nil
	}

	prog, err := mmast.EnsureModuleAST(key, version, module)
	if err != nil {
		return nil, true, err
	}
	return prog, true, nil
}

// subPathAfter 回傳 importPath 去掉前綴 p 之後的剩餘段（已去掉前導 "/"）。
// hit 為 false 表示 importPath 不以 p 開頭（該前綴沒命中）。
func subPathAfter(importPath, p string) (rest string, hit bool) {
	if !strings.HasPrefix(importPath, p) {
		return "", false
	}
	return strings.TrimPrefix(strings.TrimPrefix(importPath, p), "/"), true
}

func (t *Transpiler) resolveUse(use *parser.UseStatement) (*parser.Program, error) {
	return t.resolveUseWithExportFilter(use, true)
}

// resolveUseWithExportFilter resolves a module and optionally applies the
// package's lib.no export surface. Module assembly disables the filter while
// collecting transitive dependencies, then applies it only to direct imports
// from outside the package.
func (t *Transpiler) resolveUseWithExportFilter(use *parser.UseStatement, filterExports bool) (*parser.Program, error) {
	// use path.fn → 載入 path.no 並取出 fn 函式
	path := use.Path

	// 源碼導入約束：禁止 "./" 和 "../" 相對跳轉
	// 所有外部代碼引用只能通過 workspace 別名或遠端包標識間接引入
	if strings.HasPrefix(path, "./") || strings.HasPrefix(path, "../") {
		return nil, i18n.Errorf("wlbc2ct9", "import %q: relative paths (./ ../) are not allowed in source code; use workspace alias or remote package identifier instead", path)
	}

	// `# /mod`：`#` 後有空格，表示**目前 package** 內的模組。Path 不帶
	// 前導 '/'（parser 已分流），所以下面針對 `/` 開頭的嚴格模式拒絕不會
	// 誤傷它。基準是含 entry 源檔的 package.noml 目錄，沒有 package 時退回
	// 工作區根；與 `# workspacepkg/mod` 語義互斥。無空格的 `#/mod` 保留
	// 前導 '/'，會被下面的嚴格模式拒絕。
	if use.CurrentPackage {
		fullPath := pkg.ResolveCurrentPackageModule(t.sourcePath, t.workspaceRoot(), path)
		if fullPath == "" {
			return nil, i18n.Errorf("k7qz4n2m",
				"import %q: cannot resolve current-package module without a source path", path)
		}
		if nomlPath := nomlImportPath(fullPath); nomlPath != "" {
			return t.resolveNomlFile(nomlPath)
		}
		return t.resolveFileWithExportFilter(fullPath, filterExports)
	}

	// `/` 開頭的 workspace 相對本地地址在 CLI 嚴格模式下停用：源碼中的 `#`
	// 導入必須以包名（workspace.noml 中註冊的短名）或 std/ / js/ / npm/ 等
	// 命名空間開頭。build / run / test / vet 四個公開入口一致開啟嚴格模式。
	//
	// 寬鬆模式（enforcePackageImports == false）保留原解析，唯一理由是保護
	// 編譯器自身的測試夾具：大量測試以 `# /tmp-mod` 形式驗證跨模組合併 /
	// transitive import 等底層機制，其 workspace 根是沒有註冊包名的臨時目錄，
	// 遷移成包名會失去測試意義。使用者沒有關閉此開關的選項。
	if strings.HasPrefix(path, "/") {
		if enforcePackageImports {
			return nil, i18n.Errorf("8patkcyi",
				"import %q: local paths starting with '/' are no longer allowed; use a package name registered in workspace.noml (e.g. 'nosql/src/ast') instead", path)
		}
		// 寬鬆模式（僅編譯器自身測試夾具）：保留原有的本地路徑解析，先嘗試
		// 依賴鍵匹配，再回退到相對於 workspace 根目錄的直接路徑。
		if t.pkg != nil && len(t.pkg.Dependencies) > 0 {
			if key, ver, matched := t.pkg.MatchDependency(path); matched {
				if prog, ok, err := t.resolveASTDependency(key, ver, path, use.Function); ok {
					return prog, err
				}
				modPath, err := t.pkg.ResolveDependencyModule(path)
				if err != nil {
					return nil, err
				}
				if modPath != "" {
					return t.resolveFileWithExportFilter(modPath, filterExports)
				}
			}
		}
		relPath := strings.TrimPrefix(path, "/")
		fullPath := pkg.ResolveToWorkspaceRoot(t.workspaceRoot(), relPath)
		if !strings.HasSuffix(fullPath, ".no") {
			fullPath = fullPath + ".no"
		}
		if nomlPath := nomlImportPath(fullPath); nomlPath != "" {
			return t.resolveNomlFile(nomlPath)
		}
		return t.resolveFileWithExportFilter(fullPath, filterExports)
	}
	// std/ 開頭 → 標準庫路徑（預設只從內嵌 StdFS 載入，支援單二進制分發）
	if strings.HasPrefix(path, "std/") || path == "std" {
		// strip "std/" prefix to get module path relative to std/
		relPath := strings.TrimPrefix(path, "std/")
		if path == "std" {
			relPath = ""
		}
		// 0. 開發期覆寫：當 $NOLANG_STD_SRC 設定時，優先從磁碟原始碼載入，
		//    讓對 std/ 模組的原始碼修改（含偵錯插樁）立即生效，免於每次重編譯編譯器。
		//    生產路徑（未設定環境變數）不受影響，仍走內嵌 StdFS。
		if env := os.Getenv(pkg.NOLANG_STD_SRC); env != "" {
			tryDisk := func(diskRel string) (*parser.Program, error) {
				diskPath := pkg.GetStdSourceFile(diskRel)
				if diskPath == "" {
					return nil, nil
				}
				data, err := os.ReadFile(diskPath)
				if err != nil {
					return nil, nil
				}
				return t.parseEmbeddedProgram(diskPath, data)
			}
			if relPath != "" {
				if prog, err := tryDisk(relPath); prog != nil {
					return prog, nil
				} else if err != nil {
					return nil, err
				}
			}
			if full, ok := checker.KnownStdModules()[relPath]; ok {
				if prog, err := tryDisk(full); prog != nil {
					return prog, nil
				} else if err != nil {
					return nil, err
				}
			}
		}
		// 1. 直接路徑：std/<relPath>.no
		if relPath != "" {
			embedPath := "std/" + relPath + ".no"
			// Tier 0: 优先用烤进二进制的 std AST（gzip+gob），省掉 lex+parse。
			if prog, ok := checker.StdASTFor(embedPath); ok {
				return prog, nil
			}
			if data, err := nolang.StdFS.ReadFile(embedPath); err == nil {
				return t.parseEmbeddedProgram(embedPath, data)
			}
		}
		// 2. Lookup table: match ShortName to FullPath (e.g. "net" → "net/net")
		if full, ok := checker.KnownStdModules()[relPath]; ok {
			embedPath := "std/" + full + ".no"
			if prog, ok := checker.StdASTFor(embedPath); ok {
				return prog, nil
			}
			if data, err := nolang.StdFS.ReadFile(embedPath); err == nil {
				return t.parseEmbeddedProgram(embedPath, data)
			}
		}
		// 找不到模組 → 返回語意化錯誤（不再回退到磁碟）
		return nil, i18n.Errorf("vekjerf5", "std module not found in embedded StdFS: %s", path)
	}
	// js/ 開頭 → JS 相容層路徑（內建第三方包，與 std/ 機制平行）
	// 模組名稱遵循 Nolang 的小寫中劃線風格（如 js/console-log、js/fs-read-file）
	if strings.HasPrefix(path, "js/") || path == "js" {
		relPath := strings.TrimPrefix(path, "js/")
		if path == "js" {
			relPath = ""
		}
		// 1. 嘗試從內嵌的 JsFS 載入（src/js/<module>.no）
		if relPath != "" {
			embedPath := "js/" + relPath + ".no"
			if data, err := nolang.JsFS.ReadFile(embedPath); err == nil {
				return t.parseEmbeddedProgram(embedPath, data)
			}
		}
		// 2. Lookup table: match ShortName to FullPath（與 std/ 的 checker.knownStdModules 機制平行）
		for _, info := range checker.KnownJsModules() {
			if info.FullPath == relPath || info.ShortName == relPath {
				embedPath := "js/" + info.FullPath + ".no"
				if data, err := nolang.JsFS.ReadFile(embedPath); err == nil {
					return t.parseEmbeddedProgram(embedPath, data)
				}
			}
		}
		// 3. fallback: src/js/<module>.no 相對於執行目錄
		if relPath != "" {
			fallback := "src/" + path + ".no"
			if _, err := os.Stat(fallback); err == nil {
				return t.resolveFileWithExportFilter(fallback, filterExports)
			}
		}
		return nil, i18n.Errorf("u0g1w0d7", "js compatibility module not found: %s", relPath)
	}
	// npm/ 開頭 → 第三方 ESM 模組導入（僅 JS 後端支援：LLVM 無法連結 JS 模組）。
	if strings.HasPrefix(path, "npm/") || path == "npm" {
		spec := strings.TrimPrefix(path, "npm/")
		return nil, i18n.Errorf("v9hnqn6w", "import %q: ESM (npm) imports are only supported by the JS backend; rebuild with `no build --js` or `no run --js` (specifier %q cannot be linked into a native binary)", path, spec)
	}
	// 依賴解析：嘗試所有導入路徑匹配 package.noml 中宣告的依賴
	// 支援 URL 風格（github.com/...）、路徑風格（/example/pkg、./pkg）、短名稱風格（test2）
	first := strings.SplitN(path, "/", 2)[0]
	isURLStyle := strings.Contains(first, ".")
	if t.pkg != nil && len(t.pkg.Dependencies) > 0 {
		if key, ver, matched := t.pkg.MatchDependency(path); matched {
			// `# <pkg>.<symbol>`：path 恰好等於依賴鍵（依賴鍵後沒有模組路徑），
			// Function 是該包 lib.no 宣告的符號級匯出。先查匯出表定位真實模組，
			// 再走與 `# <pkg>/<module>.<symbol>` 相同的過濾 / 合併路徑。
			// 若不在於此（沒這別名 / lib.no 無此符號 / 模組檔不存在），才回落
			// 到既有 ResolveDependencyModule 的 1qz0p808 診斷。
			if use.Function != "" && path == key {
				if symFile := checker.ResolvePackageExportSymbol(key, use.Function, t.workspaceRoot()); symFile != "" {
					return t.resolveFileWithExportFilter(symFile, filterExports)
				}
			}
			// 同上：預編 AST 依賴走 -ast.zip，不下載原始碼。
			if prog, ok, err := t.resolveASTDependency(key, ver, path, use.Function); ok {
				return prog, err
			}
			modPath, err := t.pkg.ResolveDependencyModule(path)
			if err != nil {
				return nil, err
			}
			if modPath != "" {
				return t.resolveFileWithExportFilter(modPath, filterExports)
			}
		}
	}
	if isURLStyle {
		// URL 風格的導入路徑但未在 dependencies 中宣告
		return nil, i18n.Errorf("7sfqpwmj", "dependency not found: %q is not declared in package.noml dependencies", path)
	}
	// 工作區套件別名 + lib.no 模組級匯出（`# test/assert`）。
	// 必須先於下方的直接拼接：那條路徑會把 `test` 當成普通目錄，
	// 完全看不到 workspace.noml 的 `test: '/test'` 與 test/lib.no 的映射。
	if resolved := checker.ResolvePackageExport(path, t.workspaceRoot()); resolved != "" {
		return t.resolveFileWithExportFilter(resolved, filterExports)
	}
	// 非 std 路徑 → 透過 alias 解析（一律相對於工作區根目錄，不再以當前源碼檔目錄為基準）
	modulePath := pkg.ResolveToWorkspaceRoot(t.workspaceRoot(), path)
	if !strings.HasSuffix(modulePath, ".no") {
		modulePath = modulePath + ".no"
	}
	modulePath = filepath.Clean(modulePath)
	// .noml 直接引入（與上面的 / 分支同口徑）。
	if nomlPath := nomlImportPath(modulePath); nomlPath != "" {
		return t.resolveNomlFile(nomlPath)
	}
	return t.resolveFileWithExportFilter(modulePath, filterExports)
}

// resolveFile parses a .no file and applies lib.no export filtering if present.
func (t *Transpiler) resolveFile(filePath string) (*parser.Program, error) {
	return t.resolveFileWithExportFilter(filePath, true)
}

func (t *Transpiler) resolveFileWithExportFilter(filePath string, filterExports bool) (*parser.Program, error) {
	prog, err := t.parseFile(filePath)
	if err != nil {
		return nil, err
	}
	if filterExports {
		prog, err = t.filterPackageExports(prog, filePath)
		if err != nil {
			return nil, err
		}
	}
	return prog, nil
}

// filterPackageExports applies lib.no only when the importer is outside the
// package. Package-local code may use private modules, while external callers
// see only the declared surface. The caller decides whether an import is direct;
// transitive dependencies are deliberately unfiltered so an exported API keeps
// its private implementation closure.
func (t *Transpiler) filterPackageExports(prog *parser.Program, filePath string) (*parser.Program, error) {
	pkgRoot := findPackageRootFromFile(filePath)
	if pkgRoot == "" {
		return prog, nil
	}
	entryRoot := findPackageRootFromFile(t.sourcePath)
	if entryRoot != "" && filepath.Clean(entryRoot) == filepath.Clean(pkgRoot) {
		return prog, nil
	}
	libPath := filepath.Join(pkgRoot, "lib.no")
	if _, err := os.Stat(libPath); err == nil {
		// CLI 嚴格模式：`@ /local` 導出必須先遷成 `@ <包名>/...`。
		if err := checker.ValidateExportPathsInLib(libPath); err != nil {
			return nil, err
		}
		return checker.FilterByExports(prog, libPath, filePath), nil
	}
	return prog, nil
}
