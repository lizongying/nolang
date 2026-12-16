// js_backend.go 集中放置 JS 後端（`no build --js` / `no run --js`）的建置管線：
// buildJSBackend / buildJSPkg 兩個入口、resolveAndMergeJSModules 本地模組合併、
// BuildJS/BuildJSEx/BuildJSBrowser codegen 呼叫，以及瀏覽器 import map 的 CDN 解析。
// 與 builder.go 的 native（LLVM）與 Direct-WASM 路徑分離，JS 相關改動只動本檔。
package build

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lizongying/nolang/build/js"
	"github.com/lizongying/nolang/checker"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"

	"github.com/lizongying/nolang/i18n"
)

// buildJSBackend 對應原 main.go 的 -js 分支：繞過 LLVM 工具鏈，發射 JS 原始碼並寫入
// opts.Output（預設 dist/<name>.js）。BrowserMode 時額外產出 HTML 包裝並返回 .html 路徑。
func buildJSBackend(inputPath string, opts BuildOptions) (string, error) {
	// 目錄 → main.no（workspace 模式不支援 JS 後端，要求明確輸入檔）。
	if info, err := os.Stat(inputPath); err == nil && info.IsDir() {
		mainPath := filepath.Join(inputPath, "main.no")
		if _, err := os.Stat(mainPath); err == nil {
			inputPath = mainPath
		} else {
			return "", i18n.Errorf("0hl9ybj4", "JS backend requires an explicit input file or main.no (workspace mode not supported)")
		}
	}

	if opts.BrowserMode {
		baseName := strings.TrimSuffix(filepath.Base(inputPath), ".no")
		if baseName == "main" {
			if pkg, _ := LoadPackage(filepath.Dir(inputPath)); pkg != nil && pkg.Name != "" {
				baseName = pkg.Name
			}
		}
		outJs := filepath.Join("dist", baseName+".js")
		outHtml := filepath.Join("dist", baseName+".html")
		if opts.Output != "" {
			outJs = opts.Output
			outHtml = strings.TrimSuffix(opts.Output, filepath.Ext(opts.Output)) + ".html"
		}
		if !opts.CheckOnly {
			os.MkdirAll("dist", 0755)
		}
		jsCode, htmlCode, esmImports, err := BuildJSBrowser(inputPath, BuildOptions{Verbose: opts.Verbose, UseJS: true, BrowserMode: true}, baseName+".js", esmCDNBase(inputPath, opts))
		if err != nil {
			return "", i18n.Errorf("3bl2ts85", "JS build error: %w", err)
		}
		if opts.CheckOnly {
			return "", nil
		}
		if err := os.WriteFile(outJs, []byte(jsCode), 0644); err != nil {
			return "", i18n.Errorf("v1j0odm2", "writing JS output %s: %w", outJs, err)
		}
		if err := os.WriteFile(outHtml, []byte(htmlCode), 0644); err != nil {
			return "", i18n.Errorf("bsnjql1o", "writing HTML output %s: %w", outHtml, err)
		}
		if len(esmImports) > 0 {
			if err := writeESMModuleSidecar(outJs); err != nil {
				return "", err
			}
		}
		return outHtml, nil
	}

	res, err := BuildJSEx(inputPath, opts)
	if err != nil {
		return "", i18n.Errorf("3bl2ts85", "JS build error: %w", err)
	}
	if opts.CheckOnly {
		return "", nil
	}
	out := opts.Output
	if out == "" {
		baseName := strings.TrimSuffix(filepath.Base(inputPath), ".no")
		if baseName == "main" {
			if pkg, _ := LoadPackage(filepath.Dir(inputPath)); pkg != nil && pkg.Name != "" {
				baseName = pkg.Name
			}
		}
		out = filepath.Join("dist", baseName+".js")
		os.MkdirAll("dist", 0755)
	}
	if err := os.WriteFile(out, []byte(res.Code), 0644); err != nil {
		return "", i18n.Errorf("v1j0odm2", "writing JS output %s: %w", out, err)
	}
	// ESM output must be loaded as a module: drop a package.json sidecar next
	// to the artifact (npm convention) so `node dist/x.js` treats it as ESM.
	if len(res.ESMImports) > 0 {
		if err := writeESMModuleSidecar(out); err != nil {
			return "", err
		}
	}
	return out, nil
}

// buildJSPkg 使用 JS 後端從 Nolang 源碼發射 JavaScript 並寫入輸出檔案。
// 當 package.noml 的 compiler.emit 為 "js" 時由 buildWithPkg 呼叫，
// 使 workspace 模式下的單個 JS 目標也能自動走 JS 後端。
func buildJSPkg(source []byte, inputPath string, pkg *Package, opts BuildOptions, outPath string, sink *bytes.Buffer) error {
	// 輸出路徑加上 .js 副檔名
	if !strings.HasSuffix(outPath, ".js") {
		outPath = outPath + ".js"
	}

	// 解析為 AST
	l := lexer.NewCached(inputPath, string(source))
	p := parser.New(l)
	p.Filename = filepath.Base(inputPath)
	program := p.ParseProgram()
	if program == nil {
		return i18n.Errorf("umcsmsz6", "%s: parser returned nil program", inputPath)
	}
	if errs := p.Errors(); len(errs) > 0 {
		return fmt.Errorf("%s: %v", inputPath, errs)
	}

	// 通道只有 LLVM 後端實作；JS generator 遇通道節點會落進
	// `/* unhandled stmt */` 的靜默分支，故在此明確拒絕。
	if err := rejectChanForNonLLVM(program, "JS"); err != nil {
		return err
	}

	// Inject -ld-KEY=VALUE compile-time global constants
	injectLDFlags(program, opts.LDFlags)

	// 解析並合併本地模組導入。注意 resolveAndMergeJSModules 只對「導入的模組」
	// 降糖，主程式的 UnwrapAssignStatement 等 sugar 節點原樣保留。
	program, err := resolveAndMergeJSModules(program, inputPath, pkg)
	if err != nil {
		return i18n.Errorf("gczvzsdh", "module resolution: %w", err)
	}

	// 型別校驗必須在主程式 sugar 降糖之前跑：checker 的 ValidateUndefinedVars
	// 依賴 UnwrapAssignStatement 節點把 `p ?= expr` 的目標註冊進函式作用域，
	// 降糖展開成 BlockStatement 後目標落在子塊會誤報 4bek3xc6。放在合併之後
	// 可同時覆蓋導入模組（其在 resolveAndMergeJSModules 內已降糖）。
	if err := validateProgram(program, inputPath); err != nil {
		return err
	}

	// P7 re-home：js 後端改走 DesugarSurfaceMatchesPlain（純 IfExpression 鏈，不含 match 專用欄位）。
	// 校驗完成後才展開主程式的糖節點，供 JS generator 消費。
	p.DesugarSurfaceMatchesPlain(program)

	// JS 後端 codegen（型別擦除）
	g := js.NewGenerator()
	g.SetTargetPlatform("js", "")
	envMode := "node"
	if opts.BrowserMode {
		g.SetTargetEnv("browser")
		envMode = "browser"
	}
	if opts.Verbose {
		vprintf(sink, "[js] emit: js (type erasure), env: %s\n", envMode)
	}
	jsCode, err := g.Generate(program)
	if err != nil {
		return i18n.Errorf("8jsgdrcw", "JS generation error: %w", err)
	}
	// --check：codegen 已通過，不建立目錄、不寫 .js、不寫 sidecar。
	if opts.CheckOnly {
		return nil
	}

	// 確保輸出目錄存在
	if dir := filepath.Dir(outPath); dir != "" {
		_ = os.MkdirAll(dir, 0755)
	}
	if err := os.WriteFile(outPath, []byte(jsCode), 0644); err != nil {
		return i18n.Errorf("q20a8lbi", "writing JS output: %w", err)
	}
	// ESM output needs the package.json {"type":"module"} sidecar too.
	if imports, err := js.ExtractESMImports(program); err != nil {
		return err
	} else if len(imports) > 0 {
		if err := writeESMModuleSidecar(outPath); err != nil {
			return err
		}
	}

	return nil
}

// resolveAndMergeJSModules resolves local module imports (UseStatements with
// paths starting with "/") and merges their statements into the main program.
// This is necessary because the JS backend, unlike the LLVM backend, does not
// go through the full Transpiler.Compile pipeline that handles module merging.
//
// Without this step, global variables and functions defined in imported local
// modules (e.g. state.no, editor.no) would be missing from the generated JS,
// causing runtime ReferenceErrors (e.g. "EDITOR is not defined").
//
// js/ modules are skipped — their function calls are mapped to JS builtins by
// builtin.go. std/ modules are also skipped — common std functions are mapped
// by builtin.go, and merging full std source would bloat the output.
// npm/ (third-party ESM) modules are never merged as source either: the use
// statement itself is kept in the merged program so the JS generator can emit
// the import header and the checker can register the imported names.
func resolveAndMergeJSModules(program *parser.Program, inputPath string, pkgConfig *Package) (*parser.Program, error) {
	if program == nil {
		return program, nil
	}

	// Determine workspace root for resolving "/"-prefixed import paths.
	var wsRoot string
	if pkgConfig != nil {
		wsRoot = pkgConfig.WorkspaceRoot()
		if wsRoot == "" {
			wsRoot = pkgConfig.RootDir
		}
	}
	if wsRoot == "" {
		if ws, ok := FindWorkspaceRoot(inputPath); ok {
			wsRoot = ws
		}
	}

	// S5 stage 6（2026-10-21）：JS 後端同口徑——進入裝配前取工作副本，
	// ParseProgram 輸出不可變（§1.4），後續合併/改寫全落在副本上。
	program = parser.CloneProgram(program)
	// 隱式提升（賦值位置整數 → bigint）與 native 後端同口徑：checker 已依同一張
	// 表放行，兩邊都得改寫，否則 JS 目標上 `x bigint = 5` 又變回靜默誤編譯。
	promoteScalarAssignments(program)

	// Collect main program's top-level variable and function names to avoid
	// duplicating them when merging module statements.
	mainVarNames := make(map[string]bool)
	for _, stmt := range program.Statements {
		if ls, ok := stmt.(*parser.LetStatement); ok && ls.Name != nil {
			mainVarNames[ls.Name.Value] = true
		}
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			mainVarNames[fd.Name] = true
		}
	}

	// Build the merged program: start with a fresh statement list and merge
	// semantic contexts from the main program and all imported modules.
	merged := &parser.Program{Statements: []parser.Statement{}}
	merged.Sem = parser.NewSemanticContext()
	merged.Sem.Merge(program.Sem)
	// 排版 trivia 表（formatter 專用，與 Sem 並列），合併點同步匯集。
	merged.FmtTrivia = parser.NewFmtTrivia()
	merged.FmtTrivia.Merge(program.FmtTrivia)

	loadedModules := make(map[string]bool) // track resolved file paths to avoid duplicate loading
	// nomlTypeFiles 記錄 .noml 生成的型別名 → 來源檔案：同一檔案被多次導入
	// （例如再加 `as` 別名）時不重複輸出型別定義，不同檔案撞同名則報錯。
	nomlTypeFiles := make(map[string]string)

	// parseModuleFile reads and parses a .no file, applying lib.no export
	// filtering if the module belongs to a package with exports.
	parseModuleFile := func(filePath string) (*parser.Program, error) {
		source, err := os.ReadFile(filePath)
		if err != nil {
			return nil, err
		}
		// .noml 直接引入：與 LLVM 後端同口徑，把 noml 重建為 nolang 源碼。
		if strings.HasSuffix(filePath, ".noml") {
			src, gerr := NomlImportSource(filePath, source)
			if gerr != nil {
				return nil, gerr
			}
			source = []byte(src)
		}
		l := lexer.NewCached(filePath, string(source))
		p := parser.New(l)
		p.Filename = filepath.Base(filePath)
		prog := p.ParseProgram()
		// P7 re-home：合併的模組也改走 Plain 變體（純 IfExpression 鏈）。
		p.DesugarSurfaceMatchesPlain(prog)
		if len(p.Errors()) > 0 {
			return nil, fmt.Errorf("%s: %v", filePath, p.Errors())
		}
		if strings.HasSuffix(filePath, ".noml") {
			renameNomlTypesForJS(prog)
		}
		// Apply lib.no export filtering if the module's package has exports.
		pkgRoot := FindPackageRoot(filePath)
		if pkgRoot != "" {
			libPath := filepath.Join(pkgRoot, "lib.no")
			if _, err := os.Stat(libPath); err == nil {
				prog = checker.FilterByExports(prog, libPath, filePath)
			}
		}
		return prog, nil
	}

	// resolveModulePath converts a UseStatement to a file path.
	// `#/mod` resolves against the containing package; other local paths
	// (starting with "/") use the workspace root. std/ and js/ are skipped
	// by the caller.
	resolveModulePath := func(use *parser.UseStatement) string {
		if use.CurrentPackage {
			fullPath := ResolveCurrentPackageModule(inputPath, wsRoot, use.Path)
			if nomlPath := nomlImportPath(fullPath); nomlPath != "" {
				return nomlPath
			}
			return fullPath
		}
		usePath := use.Path
		relPath := strings.TrimPrefix(usePath, "/")
		fullPath := ResolveToWorkspaceRoot(wsRoot, relPath)
		if !strings.HasSuffix(fullPath, ".no") {
			fullPath = fullPath + ".no"
		}
		fullPath = filepath.Clean(fullPath)
		// .noml 直接引入：同名 .no 不存在時改用 .noml。
		if nomlPath := nomlImportPath(fullPath); nomlPath != "" {
			return nomlPath
		}
		return fullPath
	}

	// processUseAndMerge loads a module from a UseStatement, merges its
	// non-UseStatement statements into merged, and collects its UseStatements
	// for transitive processing.
	var pendingUses []*parser.UseStatement
	// jsImportedModules 收集本次合併涉及的本模組名與模組別名，供結尾把
	// `mod.fn()` / `mod.CONST` 攤平成扁平引用（JS 沒有模組命名空間）。
	var jsImportedModules []string
	// esmSeen deduplicates ESM use statements (the same import reached from
	// the main program and a transitively-imported module).
	esmSeen := make(map[string]bool)
	processUseAndMerge := func(use *parser.UseStatement) error {
		// Third-party ESM imports (# npm/<specifier>): never resolved to .no
		// source. The specifier must be declared in package.noml, and the use
		// statement is kept verbatim so the JS backend can emit the import
		// header and the checker can register the imported names.
		if js.IsESMUse(use) {
			spec, _ := js.ESMSpecifier(use)
			if _, err := js.SanitizeSpecifier(spec); err != nil {
				return i18n.Errorf("l62tgcu4", "import %q: %w", use.Path, err)
			}
			if !esmDeclared(pkgConfig, spec) {
				return i18n.Errorf("nz3ol1c4", "ESM module %q is not declared in package.noml dependencies; add dependencies: ['%s:^latest'] (or dev-dependencies) and run npm install", spec, spec)
			}
			key := use.Path + "\x00" + use.Function + "\x00" + use.Alias
			if !esmSeen[key] {
				esmSeen[key] = true
				merged.Statements = append(merged.Statements, use)
			}
			return nil
		}

		// 原生包導入（#{bind = ffi|wasm}）：import 行是策略標記，不解析為本地 .no
		// 模組——extern 由程式內的 #{c} 宣告提供。本地 / 模組的語句照例合併，但 use
		// 行本身一貫被丟棄，那會連帶丟掉附在行上的 bind=/wasm=/lib= 註解，故對原生
		// 導入改為保留 use 行，讓 merge 後的 CollectNativePolicy 仍讀得到策略。
		if np, isNative := js.NativeUsePolicy(use, merged.Sem); isNative {
			// A relative wasm= specifier ("./math-wasm.mjs") is a local file
			// next to the emitted output, not an npm package: it needs no
			// dependencies entry and is not installed by npm.
			if np.WASM != "" && !js.IsRelativeSpecifier(np.WASM) && !esmDeclared(pkgConfig, np.WASM) {
				return i18n.Errorf("2lsu55tb", "native wasm module %q is not declared in package.noml dependencies; add dependencies: ['%s:^latest'] (or dev-dependencies) and run npm install", np.WASM, np.WASM)
			}
			merged.Statements = append(merged.Statements, use)
			return nil
		}
		// Only resolve local module imports (`#/mod` or path starts with "/").
		// Skip js/ modules (handled by builtin.go) and std/ modules
		// (common functions handled by builtin.go).
		if !use.CurrentPackage && !strings.HasPrefix(use.Path, "/") {
			return nil
		}

		// 記錄本次導入的模組名（含模組別名），供最後統一攤平 `mod.fn` 呼叫。
		// JS 輸出是扁平函數集、沒有模組命名空間，所以 `hx.h-fn(41)` 必須被
		// 改寫成 `h-fn(41)`，否則產出物會留下 `hx.hFn(...)` → ReferenceError。
		// 別名（`# /util/helper hx`）在此也算一個可解析的模組名。
		jsImportedModules = append(jsImportedModules, checker.ModuleShortName(use.Path))
		if moduleAlias := use.ModuleAlias(); moduleAlias != "" {
			jsImportedModules = append(jsImportedModules, moduleAlias)
		}

		modulePath := resolveModulePath(use)
		isNoml := strings.HasSuffix(modulePath, ".noml")
		// 與 LLVM 端同口徑：無別名的導入去重。.noml 的 `as` 別名導入只是在同一份
		// 型別上多一個值綁定，需要再走一次合併（型別定義由 nomlTypeFiles 去重）。
		if loadedModules[modulePath] && !(isNoml && use.ModuleAlias() != "") {
			return nil
		}
		loadedModules[modulePath] = true

		// 模組別名導入（`# /util/helper hx`，有別名無函數名）：JS 後端不做模組
		// 前綴改寫，別名只影響呼叫側前綴（`hx.h-fn`），由結尾的
		// checker.ResolveModuleCalls 攤平成裸名。因此這裡按「導入整個模組」
		// 處理，不再拒絕。單函數導入（`# path.fn as alias`）仍走下面只導入
		// 指名函數的分支。
		jsOwner := checker.ModuleShortName(use.Path)
		if moduleAlias := use.ModuleAlias(); moduleAlias != "" && !isNoml {
			jsOwner = moduleAlias
		}

		modProg, err := parseModuleFile(modulePath)
		if err != nil {
			return i18n.Errorf("kzsepkro", "loading module %s: %w", use.Path, err)
		}
		modProg = parser.CloneProgram(modProg) // S5 stage 6：模組工作副本
		merged.Sem.Merge(modProg.Sem)
		merged.FmtTrivia.Merge(modProg.FmtTrivia)
		// 生成物的值名可能是檔名、也可能是頂部 `#{name = '...'}` 註解指定的名字。
		nomlBinding := ""
		if isNoml {
			nomlBinding = nomlBindingName(modProg)
		}

		for _, ms := range modProg.Statements {
			// Collect transitive UseStatements for recursive processing.
			// Only local module imports (path starts with "/") are merged;
			// std/ and js/ modules are handled by builtin.go. ESM imports are
			// queued too — they are kept verbatim by the ESM branch above.
			if nestedUse, ok := ms.(*parser.UseStatement); ok {
				if nestedUse.CurrentPackage || strings.HasPrefix(nestedUse.Path, "/") || js.IsESMUse(nestedUse) {
					pendingUses = append(pendingUses, nestedUse)
				}
				continue
			}

			// When alias is specified, only import the specific function/constant.
			// .noml 例外：別名只改寫頂層值綁定名，結構體定義照常合併（結構體名
			// 預設就是文件名，可被頂部註解改寫）。模組別名（moduleAlias）同樣
			// 不算「只導入指名函數」——它的別名是呼叫側前綴，不是新綁定名。
			if use.Function != "" && use.Alias != "" && !isNoml {
				if fd, ok := ms.(*parser.FunctionDefinition); ok {
					if use.Function != "" && fd.Name == use.Function {
						fd.Name = use.Alias
						merged.Statements = append(merged.Statements, fd)
					}
				}
				if ls, ok := ms.(*parser.LetStatement); ok && ls.Name != nil {
					if use.Function != "" && ls.Name.Value == use.Function {
						ls.Name.Value = use.Alias
						if !mainVarNames[ls.Name.Value] {
							merged.Statements = append(merged.Statements, ls)
						}
					}
				}
				continue
			}
			if moduleAlias := use.ModuleAlias(); isNoml && moduleAlias != "" {
				if ls, ok := ms.(*parser.LetStatement); ok && ls.Name != nil && ls.Name.Value == nomlBinding {
					ls.Name.Value = nomlValueName(moduleAlias)
				}
			}
			// 同一份 .noml 再次導入（帶 `as` 別名）時，型別定義不重複輸出。
			if isNoml {
				if name := getTypeDefName(ms); name != "" {
					if prev, ok := nomlTypeFiles[name]; ok {
						if prev != modulePath {
							return i18n.Errorf("cnsb9bys", "import %s: type %q is also defined by %s; tell them apart with a top-level #{name = '...'} annotation", use.Path, name, prev)
						}
						continue
					}
					nomlTypeFiles[name] = modulePath
				}
			}

			// No alias: merge all non-UseStatement statements.
			// Skip variables/functions that already exist in the main program.
			// 合併時一併記下來源模組（有模組別名時記別名）：結尾的
			// ResolveModuleCalls 靠這個 owner 判定 `mod.fn()` 該不該攤平。
			if fd, ok := ms.(*parser.FunctionDefinition); ok {
				if !mainVarNames[fd.Name] {
					merged.Statements = append(merged.Statements, fd)
					merged.Sem.SetModuleOwnerOf(fd, jsOwner)
				}
			} else if ls, ok := ms.(*parser.LetStatement); ok && ls.Name != nil {
				if !mainVarNames[ls.Name.Value] {
					merged.Statements = append(merged.Statements, ls)
					merged.Sem.SetModuleOwnerOf(ls, jsOwner)
				}
			} else if sd, ok := ms.(*parser.StructDefinition); ok {
				merged.Statements = append(merged.Statements, sd)
			} else if id, ok := ms.(*parser.InterfaceDefinition); ok {
				merged.Statements = append(merged.Statements, id)
			} else if ta, ok := ms.(*parser.TypeAlias); ok {
				merged.Statements = append(merged.Statements, ta)
			} else if ed, ok := ms.(*parser.EnumDefinition); ok {
				merged.Statements = append(merged.Statements, ed)
			} else if ted, ok := ms.(*parser.TaggedEnumDefinition); ok {
				merged.Statements = append(merged.Statements, ted)
			} else if es, ok := ms.(*parser.ExternStatement); ok {
				merged.Statements = append(merged.Statements, es)
			}
		}
		return nil
	}

	// Process main program's UseStatements first, then drain transitive imports.
	for _, stmt := range program.Statements {
		if use, ok := stmt.(*parser.UseStatement); ok {
			if err := processUseAndMerge(use); err != nil {
				return nil, err
			}
			continue
		}
		// Add main program's own statements to merged (except UseStatements).
		merged.Statements = append(merged.Statements, stmt)
	}

	// Process transitive imports: drain the pendingUses worklist.
	for len(pendingUses) > 0 {
		use := pendingUses[0]
		pendingUses = pendingUses[1:]
		if err := processUseAndMerge(use); err != nil {
			return nil, err
		}
	}

	// 攤平跨模組限定的引用（`hx.h-fn()` → `h-fn()`、`helper.CONST` → `CONST`），
	// 與 LLVM 端 transpiler 的 ResolveModuleCalls 同口徑：只有當成員確實屬於
	// 該模組時才攤平（owner 檢查在 resolveModuleCalls 內），因此不會誤傷同名
	// 的主程式函數或 `str.len(...)` 這類方法呼叫。
	checker.ResolveModuleCalls(merged, jsImportedModules, nil)

	return merged, nil
}

// renameNomlTypesForJS 給 .noml 生成的結構體名加 "-type" 後綴。
//
// JS 的 class 宣告與同名 let 在同一作用域衝突（`class server { }` +
// `let server = ...` 直接語法錯誤），而配置值必須保留文件名作綁定名（用戶寫
// `server.port`）。型別名在 JS 輸出裡只是內部構造器，後綴對用戶不可見。
//
// 引用同步改寫借助 rewriteTypeRefs 的語義：typeOwner 的 key 是新名、value
// 是舊名，prefixTypeName 會把裸舊名換成新名。
func renameNomlTypesForJS(prog *parser.Program) {
	if prog == nil {
		return
	}
	owner := make(map[string]string)
	for _, stmt := range prog.Statements {
		sd, ok := stmt.(*parser.StructDefinition)
		if !ok || sd.Name == "" || strings.Contains(sd.Name, ".") {
			continue
		}
		old := sd.Name
		sd.Name = old + "-type"
		owner[sd.Name] = old
	}
	if len(owner) == 0 {
		return
	}
	rewriteTypeRefs(prog.Statements, owner)
}

// BuildJSResult carries the JS backend output plus the third-party ESM module
// list, so callers can emit the ESM sidecar (package.json {"type":"module"})
// only when the program actually imports external modules.
type BuildJSResult struct {
	Code       string
	ESMImports []js.ESMImport
}

// BuildJS 使用 JS 後端從 Nolang 源碼直接產生 JavaScript 原始碼字串。
// 當 opts.UseJS 為 true 時呼叫。輸出的 JS 可由 node 直接執行。
//
// 流程：
//  1. 讀取源碼檔案
//  2. 以 lexer + parser 解析為 *parser.Program
//  3. 解析並合併本地模組導入（resolveAndMergeJSModules）
//  4. 由 js.Generator.Generate(program) 直接發射 JS 原始碼（型別擦除）
//  5. 回傳 JS 原始碼字串
//
// 此路徑不經過 LLVM 工具鏈（opt/llc/clang），適用於 Node.js 與瀏覽器環境。
func BuildJS(inputPath string, opts BuildOptions) (string, error) {
	res, err := BuildJSEx(inputPath, opts)
	if err != nil {
		return "", err
	}
	return res.Code, nil
}

// BuildJSEx is BuildJS with the ESM module list exposed (see BuildJS for the
// pipeline description).
func BuildJSEx(inputPath string, opts BuildOptions) (*BuildJSResult, error) {
	// 1. 讀取源碼
	source, err := os.ReadFile(inputPath)
	if err != nil {
		return nil, i18n.Errorf("8apmtyk6", "reading input file: %w", err)
	}

	// 2. 解析為 AST（與 BuildDirectWasm 一致的最小流程）
	l := lexer.NewCached(inputPath, string(source))
	p := parser.New(l)
	p.Filename = filepath.Base(inputPath)
	program := p.ParseProgram()
	if program == nil {
		return nil, i18n.Errorf("umcsmsz6", "%s: parser returned nil program", inputPath)
	}
	if errs := p.Errors(); len(errs) > 0 {
		return nil, fmt.Errorf("%s: %v", inputPath, errs)
	}

	// 通道只有 LLVM 後端實作；JS generator 遇通道節點會落進
	// `/* unhandled stmt */` 的靜默分支，故在此明確拒絕。
	if err := rejectChanForNonLLVM(program, "JS"); err != nil {
		return nil, err
	}

	// Inject -ld-KEY=VALUE compile-time global constants
	injectLDFlags(program, opts.LDFlags)

	// 3. 解析並合併本地模組導入（只對導入模組降糖，主程式 sugar 原樣保留）。
	pkgConfig, _ := LoadPackage(filepath.Dir(inputPath))
	program, err = resolveAndMergeJSModules(program, inputPath, pkgConfig)
	if err != nil {
		return nil, i18n.Errorf("gczvzsdh", "module resolution: %w", err)
	}

	// 3.5 型別校驗：必須在主程式 sugar 降糖之前跑，否則 ValidateUndefinedVars
	// 看不到 UnwrapAssignStatement 節點，`p ?= expr` 的目標落入子塊而誤報
	// 4bek3xc6。放在合併之後可同時覆蓋導入模組。
	if err := validateProgram(program, inputPath); err != nil {
		return nil, err
	}

	// P7 re-home：js 後端改走 DesugarSurfaceMatchesPlain（純 IfExpression 鏈，不含 match 專用欄位）。
	// 校驗完成後才展開主程式糖節點供 JS generator 消費。
	p.DesugarSurfaceMatchesPlain(program)

	// 3.6 第三方 ESM 模組清單（供呼叫方決定是否寫 package.json sidecar）
	esmImports, err := js.ExtractESMImports(program)
	if err != nil {
		return nil, err
	}

	// 3.7 原生包呼叫：FFI 需 koffi、WASM 需 wasm specifier，都以合成 ESMImport
	// 形態併入清單，使 sidecar、依賴探測與瀏覽器 import map 涵蓋它們。無原生
	// 意圖時不新增任何項目（逐位元組相容）。
	linkLibs := []string(nil)
	if pkgConfig != nil {
		linkLibs = pkgConfig.Compiler.LinkLibs
	}
	nativeImports, nerr := js.NativeESMImports(program, opts.BrowserMode, linkLibs)
	if nerr != nil {
		return nil, nerr
	}
	esmImports = append(esmImports, nativeImports...)

	// 4. JS 後端 codegen（型別擦除）
	g := js.NewGenerator()
	g.SetTargetPlatform("js", "")
	envMode := "node"
	if opts.BrowserMode {
		g.SetTargetEnv("browser")
		envMode = "browser"
	}
	g.SetNativeConfig(linkLibs, opts.BrowserMode)
	if opts.Verbose {
		fmt.Fprintf(os.Stderr, "[js] target: js (type erasure), env: %s\n", envMode)
	}
	code, err := g.Generate(program)
	if err != nil {
		return nil, err
	}
	return &BuildJSResult{Code: code, ESMImports: esmImports}, nil
}

// esmCDNBase resolves the browser import-map CDN base: an explicit
// BuildOptions.ESMCDN (the --esm-cdn flag) wins, then package.noml
// compiler.esm-cdn, then "" (the built-in default in the js package).
func esmCDNBase(inputPath string, opts BuildOptions) string {
	if opts.ESMCDN != "" {
		return opts.ESMCDN
	}
	if pkg, err := LoadPackage(filepath.Dir(inputPath)); err == nil && pkg != nil {
		return pkg.Compiler.ESMCDN
	}
	return ""
}

// BuildJSBrowser compiles Nolang source to browser-targeted JS and an HTML wrapper.
// Returns (jsCode, htmlCode, esmImports, error). The HTML references the JS file
// by name (basename only); when the program imports third-party ESM modules the
// HTML becomes a module script plus an import map resolving bare specifiers
// through cdnBase ("" = the built-in default).
func BuildJSBrowser(inputPath string, opts BuildOptions, jsFileName, cdnBase string) (jsCode, htmlCode string, esmImports []js.ESMImport, err error) {
	opts.BrowserMode = true
	res, err := BuildJSEx(inputPath, opts)
	if err != nil {
		return "", "", nil, err
	}

	// Determine title from package name or filename
	title := strings.TrimSuffix(filepath.Base(inputPath), ".no")
	if pkg, perr := LoadPackage(filepath.Dir(inputPath)); perr == nil && pkg != nil && pkg.Name != "" {
		title = pkg.Name
	}

	if len(res.ESMImports) > 0 {
		htmlCode = js.RenderHTMLModule(title, jsFileName, res.ESMImports, cdnBase)
	} else {
		htmlCode = js.RenderHTML(title, jsFileName)
	}
	return res.Code, htmlCode, res.ESMImports, nil
}
