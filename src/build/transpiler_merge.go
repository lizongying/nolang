package build

import (
	"strings"

	"github.com/lizongying/nolang/build/js"
	"github.com/lizongying/nolang/checker"
	"github.com/lizongying/nolang/mmast"
	pkgspec "github.com/lizongying/nolang/package"
	"github.com/lizongying/nolang/parser"

	"github.com/lizongying/nolang/i18n"
)

// collectReassignedGlobals 掃描語句，找出 Type==nil 的 LetStatement（賦值），
// 記錄被重新賦值的變量名到 reassignedGlobals。
// 這些變量是可變全局變量，不應被常量傳播替換為初始值。
func collectReassignedGlobals(stmt parser.Statement, reassignedGlobals map[string]bool) {
	if stmt == nil {
		return
	}
	switch s := stmt.(type) {
	case *parser.LetStatement:
		if s.Type == nil && s.Name != nil {
			reassignedGlobals[s.Name.Value] = true
		}
		if s.Value != nil {
			collectReassignedGlobalsInExpr(s.Value, reassignedGlobals)
		}
	case *parser.FunctionDefinition:
		if s.Body != nil {
			for _, bs := range s.Body.Statements {
				collectReassignedGlobals(bs, reassignedGlobals)
			}
		}
	case *parser.ExpressionStatement:
		if s.Expression != nil {
			collectReassignedGlobalsInExpr(s.Expression, reassignedGlobals)
		}
	case *parser.ForStatement:
		if s.Init != nil {
			collectReassignedGlobals(s.Init, reassignedGlobals)
		}
		if s.Body != nil {
			for _, bs := range s.Body.Statements {
				collectReassignedGlobals(bs, reassignedGlobals)
			}
		}
	case *parser.BlockStatement:
		for _, bs := range s.Statements {
			collectReassignedGlobals(bs, reassignedGlobals)
		}
	}
}

func collectReassignedGlobalsInExpr(expr parser.Expression, reassignedGlobals map[string]bool) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *parser.FunctionLiteral:
		// 遞迴掃描函數體內的賦值語句
		if e.Body != nil {
			for _, bs := range e.Body.Statements {
				collectReassignedGlobals(bs, reassignedGlobals)
			}
		}
	case *parser.SurfaceMatch:
		// S1：糖形態 match。只收各臂體的重新賦值全域變數（與 IfExpression 分支
		// 只走 Consequence/Alternative 一致，不校 Condition）。
		for i := range e.Arms {
			arm := &e.Arms[i]
			if arm.Body != nil {
				for _, bs := range arm.Body.Statements {
					collectReassignedGlobals(bs, reassignedGlobals)
				}
			}
		}
	case *parser.IfExpression:
		if e.Consequence != nil {
			for _, bs := range e.Consequence.Statements {
				collectReassignedGlobals(bs, reassignedGlobals)
			}
		}
		if e.Alternative != nil {
			for _, bs := range e.Alternative.Statements {
				collectReassignedGlobals(bs, reassignedGlobals)
			}
		}
	case *parser.CallExpression:
		for _, arg := range e.Arguments {
			collectReassignedGlobalsInExpr(arg, reassignedGlobals)
		}
	case *parser.InfixExpression:
		collectReassignedGlobalsInExpr(e.Left, reassignedGlobals)
		collectReassignedGlobalsInExpr(e.Right, reassignedGlobals)
	}
}

// compileAssembly 承載裝配階段（S5 stage 6）的跨階段狀態。CompileTarget 在
// 入口驗證完成後取 program 的工作副本（CloneProgram），此後的改名 / 模組前綴 /
// 呼叫解析等寫點全部落在副本與 merged 上；解析輸出本體（audit root）保持乾淨
// （docs/design/nolang-parser-lowering-invariants.md §1.4）。
//
// 各欄位對應原 CompileTarget 內聯裝配區的區域變數。提取為結構體是為了讓
// CompileTarget 收斂為編排器（preload → parse → 驗證 → 裝配 → 驗證 →
// codegen），裝配細節按階段落在本檔（合併 / 前綴 / 解析）與
// transpiler_stdload.go（std 按需載入）、transpiler_monomorph.go（單態化）
// 的階段方法上。
type compileAssembly struct {
	t       *Transpiler
	program *parser.Program // 入口程式的工作副本（CloneProgram 後）
	// 入口事實（PASS 1-4 合併收集，見 collectEntryProgramFacts）
	varTypes        map[string]string // 全域 + 函數層級的變數型別表
	globalVarTypes  map[string]string // 僅頂層變數的型別表（供單態化方法解析）
	importedModules []string          // UseStatement ShortName + 已知 std 模組
	mainVarNames    map[string]bool   // 主程序頂層 let + 函式名（衝突判定）
	// qualifyModuleFns 記錄「整模組導入」的模組短名：這些模組的頂層自由函式
	// 必須以 module.fn 定義，裸名不再解析。`# path.fn` 的函式級導入不進此表，
	// 因此仍可裸名呼叫；std 模組走原有的 stdFuncModule 規則，也不進此表。
	qualifyModuleFns map[string]bool
	// 合併產物
	merged             *parser.Program        // 主程式 + 各模組語句的合併程式
	typeOwner          map[string]string      // bareName → moduleShortName（型別歸屬）
	mergedGlobalConsts map[string]bool        // 已加入 merged 的大寫常量名（跨模組去重）
	explicitStdModules map[string]bool        // 顯式 `# std/...` 導入的模組路徑
	loadedUserModules  map[string]bool        // 已載入的非 std 模組路徑（去重）
	pendingUses        []*parser.UseStatement // 傳遞依賴工作佇列（模組的 UseStatement）
	loadedStd          map[string]bool        // 已載入的 std 模組（自動載入去重）
	printInferredStd   map[string]bool        // 由 print/io 用法推斷引入的基礎模組
	// 前綴 / 解析階段
	mainLocalTypes map[string]bool   // 主程序自行定義的型別裸名（同名時不得加前綴）
	mainLocalOwner map[string]string // 剔除主程序本地型別後的 typeOwner
	prefixedFns    map[string]bool   // prefixCollidingFunctions 改名過的函數
	// nomlTypes / nomlStmts 記錄由 .noml 重建出的型別裸名與語句。結構體名預設
	// 就是文件名（可被頂部 `#{name = '...'}` 註解改寫），故它們必須與主程序
	// 本地型別同等對待：不參與模組前綴，也不被 typeOwner 中同名的模組型別
	// （如 std/server 的 server.server）改寫。
	// nomlTypeFiles 記錄型別名 → 來源 .noml，同一檔案被多次導入（例如再加
	// `as` 別名）時不重複輸出型別定義，不同檔案撞同名則報錯。
	nomlTypes     map[string]bool
	nomlStmts     map[parser.Statement]bool
	nomlTypeFiles map[string]string
	// actorGuardInjected 記錄「合成 main 的 Actor 入口守衛」是否已注入
	// （見 actor_guard.go）。注入只做一次：重複插入會讓 worker 模式多跑
	// 一次 argv 掃描，非 worker 模式則完全無感，但沒必要。
	actorGuardInjected bool
	// actorCodecsInjected 記錄 `__wire-encode/decode-<T>` 是否已生成
	// （見 actor_codec.go）。同樣只做一次。
	actorCodecsInjected bool
}

// newCompileAssembly 取 program 的工作副本並初始化合併產物（原 CompileTarget
// 的 clone + merge setup 段）：
//
//  1. CloneProgram：ParseProgram 輸出自此不可變，寫點全部落在副本上。
//  2. mangleOverloads：處理方法重載（入口程式）。
//  3. injectEnterLeave：插入作用域生命週期調用。
//  4. promoteScalarAssignments：賦值位置的整數 → 結構體隱式提升。
//  5. merged 初始化 + Sem / FmtTrivia 副表匯集 + 跨檔案簽名重新注入。
func newCompileAssembly(t *Transpiler, program *parser.Program, varTypes, globalVarTypes map[string]string, importedModules []string, mainVarNames map[string]bool) *compileAssembly {
	// S5 stage 6（2026-10-21）：進入裝配前取工作副本——ParseProgram 輸出
	// 自此不可變，改名 / 模組前綴 / 呼叫解析等寫點全部落在副本上（§1.4）。
	// 快取 Put 與 auditRegister 均已持有原樹，重綁定不影響兩者。
	program = parser.CloneProgram(program)
	// 名稱修飾 pass：處理方法重載
	mangleOverloads(program, varTypes)
	// 自動 enter/leave：插入作用域生命週期調用
	injectEnterLeave(program)
	// 隱式提升：賦值位置上把整數右值包進結構體的唯一無損構造子（如
	// `x bigint = 5` → `x bigint = bigint.from-i64(5)`）。必須與 mangleOverloads /
	// injectEnterLeave 同期落在工作副本上 —— 合成節點要與用戶手寫同形、且在
	// 模組前綴與方法解析之前就位（見 transpiler_promote.go）。
	promoteScalarAssignments(program)
	// 處理 use 陳述句：載入模組並合併函數定義和常量
	// 註：importedModules 和 mainVarNames 已在上方合併 PASS 中收集完成
	merged := &parser.Program{Statements: []parser.Statement{}}
	// 檔案尾端註解是 Program 級資料：合併只拼接 Statements，不搬就等於丟掉。
	// vet 的 trailing-comments lint 靠它報「游離註解」——沒有這一行，
	// `no vet`（合併路徑）永遠看不到，只有 LSP（原始 parse，不合併）看得到。
	merged.TrailingComments = program.TrailingComments
	// 合併語義副表：merged 匯集主程序與各模塊的 AST 節點，
	// 各自 side-table 中的節點語義（註解/平台鍵/embed 等）也必須匯集。
	merged.Sem = parser.NewSemanticContext()
	merged.Sem.Merge(program.Sem)
	// 重新注入內置 / 跨文件簽名快照。兩點原因使這裡不能只依賴 Merge：
	//   1. ExternFuncSigs / ExternMethodSigs 長期不在 Merge 的合併範圍內。
	//   2. Tier-1 user-AST 磁盤快照序列化 Sem 時不含這兩張表，故快照命中
	//      （cache hit）時 program.Sem.ExternMethodSigs 從一開始就是空的。
	// H0 scratch parser 靠這兩張表推斷 ?= 解箱右側的內建方法回傳型別
	// （如 `str.to-i64`）；缺表時 __unwrap_N 拿不到 ?T 型別 → MIR codegen
	// 報 "move src slot"（void 槽）。t.externMethodSigs 由 preloadModuleSignatures
	// 在 CompileTarget 開頭恆先填好，fresh parse 與 cache hit 兩條路徑一致受益。
	merged.Sem.MergeExternSigs(t.externFuncSigs, t.externMethodSigs)
	// 排版 trivia 表：與 Sem 並列的第二張副表，合併點同樣要匯集
	// （formatter 專用；build 本身不讀它，但漏合併會讓裝配後的 Program
	// 少帶一張本該有的表）。
	merged.FmtTrivia = parser.NewFmtTrivia()
	merged.FmtTrivia.Merge(program.FmtTrivia)
	// 記錄已顯式導入的模組路徑，避免重複載入
	explicitStdModules := make(map[string]bool)
	// moduleConstants 的功能已下沉到 Program.Sem 的 node-keyed side-table
	// （SemanticContext.ModuleConstOf）。合併模組時對 LetStatement 標記
	// SetModuleConstOf(ls, true)，resolveModuleConstants 改為走 Sem 收集常量。
	// mergedGlobalConsts tracks uppercase constant names already added to
	// merged from any module (std or user). Prevents duplicate-declaration
	// errors when multiple std modules define the same constant (e.g.
	// FNV-OFFSET/FNV-PRIME in both collection/map.no and
	// collection/static-hashmap.no). Only the first occurrence is kept.
	mergedGlobalConsts := make(map[string]bool)
	// typeOwner 記錄跨模組型別定義的歸屬（bareName → moduleShortName），
	// 用於將導入模組的 struct/interface/enum 等型別定義加上模組前綴
	// （如 result → sql.result），避免與主檔案變數或型別衝突。
	typeOwner := make(map[string]string)
	// stmtOwner 的功能已下沉到 Program.Sem 的 node-keyed side-table
	// （SemanticContext.ModuleOwnerOf / SetModuleOwnerOf，S5 從
	// CommentedNode.ModuleOwner 搬入）。語句的來源模組短名不再寫在 AST 上，
	// 供 prefixCollidingFunctions 判定：同名頂層函數衝突時，只有模組側定義
	// 改名為 module.fn，主程序定義永不改名。
	// stmtFileMap 的功能已下沉到 Program.Sem 的 node-keyed side-table
	// （SemanticContext.SourceFileOf / SetSourceFileOf，S5 從
	// CommentedNode.SourceFile 搬入）。語句的源碼檔案路徑不再寫在 AST 上，
	// 供 vet 模式的 RunAllLints 填充 LintResult.File，使 lint 診斷歸因到
	// 正確的源檔而非一律使用輸入檔路徑。
	// loadedUserModules tracks non-std module paths that have already been
	// imported (when use.Alias == ""). Prevents duplicate FunctionDefinition
	// pointers from being appended when the same module is referenced by
	// multiple `# /path/to/module.fn` directives — which would cause
	// mangleOverloads to remove ALL copies (pointer-keyed dedup removes
	// every occurrence of the same pointer).
	loadedUserModules := make(map[string]bool)
	return &compileAssembly{
		t:                  t,
		program:            program,
		varTypes:           varTypes,
		globalVarTypes:     globalVarTypes,
		importedModules:    importedModules,
		mainVarNames:       mainVarNames,
		qualifyModuleFns:   make(map[string]bool),
		merged:             merged,
		typeOwner:          typeOwner,
		mergedGlobalConsts: mergedGlobalConsts,
		explicitStdModules: explicitStdModules,
		loadedUserModules:  loadedUserModules,
		loadedStd:          make(map[string]bool),
		printInferredStd:   make(map[string]bool),
	}
}

// processUseAndMerge 載入 UseStatement 指定的模組，將其非 UseStatement 語句
// 合併進 merged，並把模組內部的 UseStatement 收集進 pendingUses 供遞歸處理
// （傳遞依賴，見 mergeModules 的 drain 迴圈）。
func (a *compileAssembly) processUseAndMerge(use *parser.UseStatement, direct bool) error {
	t := a.t
	// 第三方 ESM 導入（# npm/<specifier>）：JS 後端下**不**解析為 .no 原始碼。
	// 與 js_backend.go 的 processUseAndMerge 同口徑：先校驗 specifier 與
	// package.noml 宣告，再把 use 行原樣留在 merged 裡，供 JS 生成器發射
	// import 頭、checker 登記導入名（`lodash` / 別名 `deep-get` / `chunk`）。
	// 缺了這一支，`no vet` 會走 resolveUse → resolveModule 的 npm/ 硬錯分支，
	// 對 emit="js" 的套件（如 example/esm-imports）誤報 ERROR。
	if t.jsBackend && js.IsESMUse(use) {
		spec, _ := js.ESMSpecifier(use)
		if _, err := js.SanitizeSpecifier(spec); err != nil {
			return i18n.Errorf("l62tgcu4", "import %q: %w", use.Path, err)
		}
		if !esmDeclared(t.pkg, spec) {
			return i18n.Errorf("nz3ol1c4", "ESM module %q is not declared in package.noml dependencies; add dependencies: ['%s:^latest'] (or dev-dependencies) and run npm install", spec, spec)
		}
		a.merged.Statements = append(a.merged.Statements, use)
		return nil
	}
	// 原生包導入（#{bind = ffi|wasm} + wasm=/lib=）：JS 後端下同口徑——use 行是
	// 策略標記，不是本地 .no 模組，extern 由程式內的 #{c} 宣告提供。照舊解析會
	// 把 `# /math` 當成本地模組去找 `<ws-root>/math.no` 而硬錯
	// （`no vet example/native-wasm` 就是這樣）。故保留 use 行、跳過解析。
	if t.jsBackend {
		if np, isNative := js.NativeUsePolicy(use, a.merged.Sem); isNative {
			if np.WASM != "" && !js.IsRelativeSpecifier(np.WASM) && !esmDeclared(t.pkg, np.WASM) {
				return i18n.Errorf("2lsu55tb", "native wasm module %q is not declared in package.noml dependencies; add dependencies: ['%s:^latest'] (or dev-dependencies) and run npm install", np.WASM, np.WASM)
			}
			a.merged.Statements = append(a.merged.Statements, use)
			return nil
		}
	}
	if use.ModuleAlias() == "" && a.loadedUserModules[useCacheKey(use)] {
		return nil
	}
	// `.noml` 直接引入：結構體名就是文件名，不參與模組前綴（見 noml_import.go
	// 的 mergeNomlModule）。先看磁盤：傳遞依賴（從模組內部再導入）走不到
	// preload 的掃描，不能只依賴 resolveUse 登記的 nomlModules。
	if nomlPath := t.nomlImportForUse(use); nomlPath != "" {
		return a.mergeNomlModule(use, nomlPath)
	}
	// 模組別名：`# std/err error`（有別名、沒有函數名）＝把**整個模組**綁到
	// 別名下，之後用 `<alias>.<member>` 呼叫（`error.new(...)`、型別 `error.err`）。
	// 這是 parser 允許的寫法之一（路徑同行緊跟的 path-ident 即別名），先前合併
	// 階段一律當成錯誤（別名只對 `.noml` 或 `# path.fn as alias` 有意義），
	// 導致 src/std/global.no 的 `# std/err error` 無法通過 `no vet src/std`。
	moduleAlias := use.ModuleAlias()
	modProg, err := t.resolveUseWithExportFilter(use, false)
	if err != nil {
		return i18n.Errorf("kzsepkro", "loading module %s: %w", use.Path, err)
	}
	// `# nogit` 回傳的是包別名佔位：展開成 nogit.<module>.<symbol> 需要
	// 逐模組取 AST，不能在 resolveUse 的單一 Program 回傳值裡完成。
	if modProg != nil && modProg.ModulePath == astPackageModulePath {
		return a.mergeASTPackageModules(use, modProg.SourcePath)
	}
	// 解析模組的源碼檔案路徑，供 vet lint 歸因使用。
	// std/ 模組 → GetStdSourceFile；用戶模組 → workspace 根目錄解析。
	modFile := t.moduleFilePathForUse(use)
	if direct {
		modProg, err = t.filterPackageExports(modProg, modFile)
		if err != nil {
			return err
		}
	}
	useModShort := checker.ModuleShortName(use.Path)
	if moduleAlias != "" {
		useModShort = moduleAlias
	}
	// `# <pkg>.<symbol>`：symbol 可能是 lib.no 的導出 alias（如 `@ src/pure.pure p`
	// 配 `# core.p`），此時 use.Function 是外部名 p、模組內真實函式名是 pure。
	// mergeLoadedModule 靠 use.Function 找定義、use.Alias 改名，故正規化一份
	// use 副本為 Function=真實名 / Alias=外部符號，套用既有 fn→alias 機制。
	// 不修改原始 AST 節點（其他 pass 仍以原始 symbol 為準）。
	mergeUse := use
	if t.pkg != nil && use.Function != "" && use.Alias == "" {
		if key, _, matched := t.pkg.MatchDependency(use.Path); matched && use.Path == key {
			if realFn := checker.ResolvePackageExportSymbolRealFn(key, use.Function, t.workspaceRoot()); realFn != "" && realFn != use.Function {
				normalized := *use
				normalized.Function = realFn
				normalized.Alias = use.Function
				mergeUse = &normalized
			}
		}
	}
	return a.mergeLoadedModule(mergeUse, modProg, useModShort, modFile, false)
}

// useCacheKey 給去重集合用：`#/mod`（目前包模組）與 `# mod`（包名 mod）的
// Path 可能相同，不能共用同一個 key，否則其中一個會被靜默跳過。
func useCacheKey(use *parser.UseStatement) string {
	if use == nil {
		return ""
	}
	if use.CurrentPackage {
		return "@/" + use.Path
	}
	return use.Path
}

// moduleShortSegment 回傳模組路徑的最後一段（deep/util → util）。
// 與直接 `# pkg/deep/util` 導入的模組短名一致，也是點號呼叫能解析的最大段數。
func moduleShortSegment(modPath string) string {
	if i := strings.LastIndex(modPath, "/"); i >= 0 {
		return modPath[i+1:]
	}
	return modPath
}

// mergeASTPackageModules 展開 `# nogit` 這種包別名導入：包內每個模組 m 的
// 符號都以 <alias>.<m>.<symbol> 合併（如 nogit.remote.remote_greet）。
// 不做「導入全部裸名」——那會和 `# nogit.fn` 的按函式定位語義打架。
func (a *compileAssembly) mergeASTPackageModules(use *parser.UseStatement, tool string) error {
	pkgObj := a.t.pkg
	if pkgObj == nil {
		return i18n.Errorf("p7mn4vta", "loading module %s: no package.noml dependencies", use.Path)
	}
	key, version, matched := pkgObj.MatchDependency(use.Path)
	if !matched || !pkgspec.IsASTDependencyKey(key) {
		return i18n.Errorf("q3wz8hkb", "loading module %s: not an AST package dependency", use.Path)
	}
	set, err := mmast.EnsurePackageAST(key, version)
	if err != nil {
		return i18n.Errorf("kzsepkro", "loading module %s: %w", use.Path, err)
	}
	alias := tool
	if moduleAlias := use.ModuleAlias(); moduleAlias != "" {
		alias = moduleAlias
	}
	for _, modPath := range set.ModulePaths() {
		modProg := set.Modules[modPath]
		if modProg == nil {
			continue
		}
		// 前綴只用模組路徑的最後一段（與直接 `# pkg/path` 導入的短名一致）：
		// HIR 的點號呼叫解析只識別 <module>.<symbol> 兩段；完整路徑會
		// 變成四段（nogit.deep.util.fn）而在 codegen 端 unknown callee。
		prefix := alias
		if short := moduleShortSegment(modPath); short != "" {
			prefix += "." + short
		}
		importPath := use.Path
		if modPath != "" {
			importPath += "/" + modPath
		}
		modFile := resolveModuleFile(importPath, a.t.workspaceRoot())
		if err := a.mergeLoadedModule(use, modProg, prefix, modFile, true); err != nil {
			return err
		}
	}
	if use.ModuleAlias() == "" {
		a.loadedUserModules[useCacheKey(use)] = true
	}
	return nil
}

// mergeLoadedModule 把單一模組的 AST 合併進 a.merged；useModShort 是最終符號前綴
// （普通模組為模組短名 / 別名，包別名導入為 <pkg>.<module>）。
func (a *compileAssembly) mergeLoadedModule(use *parser.UseStatement, modProg *parser.Program, useModShort, modFile string, forcePrefix bool) error {
	t := a.t
	// 整模組導入（`# pkg/path`，無函式名）只綁定模組名：其頂層自由函式在
	// 合併後必須以 module.fn 存在，裸名呼叫不得解析。`# path.fn` 綁定的是
	// 函式本身，保持裸名；std / js / npm 模組沿用各自的既有規則。
	if use.Function == "" && useModShort != "" && !isQualifyExemptUse(use.Path) {
		a.qualifyModuleFns[useModShort] = true
	}
	// S5 stage 6：模組解析輸出同樣不可變——取工作副本後綴續（原樹留在
	// fileCache / audit root 中保持乾淨）。
	modProg = parser.CloneProgram(modProg)
	// 在模組 AST 剛解析、Sem 註解側表仍完整的時刻補跑型別檢查。合併後對
	// merged 補跑不可行：FilterByExports 等步驟會丟棄模組 Sem，
	// `#{overflow=wrap}` 查不到，合法的 `i = i + 1` 會被誤報成 15w45dqk。
	t.checkImportedModuleHardErrors(modProg, modFile, use.Path)
	a.merged.Sem.Merge(modProg.Sem)
	a.merged.FmtTrivia.Merge(modProg.FmtTrivia)
	if use.ModuleAlias() == "" {
		a.loadedUserModules[useCacheKey(use)] = true
	}
	if strings.HasPrefix(use.Path, "std/") || use.Path == "std" {
		a.explicitStdModules[use.Path] = true
	}
	prefixModuleStatements(modProg.Statements, useModShort, a.typeOwner)
	// 包別名導入（`# nogit`）的符號必須無條件帶 <pkg>.<module> 前綴：
	// 普通模組只在同名衝突時才由 prefixCollidingFunctions 加前綴，但
	// `nogit.remote.fn(...)` 是使用者明確給出的限定呼叫，定義側也必須
	// 同名，否則 codegen 報 unknown callee（checker 已從 preload 的簽名
	// 表看過這個名字，所以錯誤直到 MIR 階段才曝露出來）。
	if forcePrefix && useModShort != "" {
		rename := make(map[string]string)
		for _, ms := range modProg.Statements {
			switch s := ms.(type) {
			case *parser.FunctionDefinition:
				if !s.IsMethodDef && !strings.Contains(s.Name, ".") {
					rename[s.Name] = useModShort + "." + s.Name
					s.Name = rename[s.Name]
				}
			case *parser.LetStatement:
				if s.Name != nil && !strings.Contains(s.Name.Value, ".") {
					if _, isFn := s.Value.(*parser.FunctionLiteral); isFn {
						rename[s.Name.Value] = useModShort + "." + s.Name.Value
						s.Name.Value = rename[s.Name.Value]
					}
				}
			}
		}
		for _, ms := range modProg.Statements {
			renameBareFnRefsInStmt(ms, rename)
		}
	}
	for _, ms := range modProg.Statements {
		if nestedUse, ok := ms.(*parser.UseStatement); ok {
			if nestedUse.ModuleAlias() == "" && a.loadedUserModules[useCacheKey(nestedUse)] {
				continue
			}
			a.pendingUses = append(a.pendingUses, nestedUse)
			continue
		}
		if fd, ok := ms.(*parser.FunctionDefinition); ok {
			// 🔴 內建樁函式（#{buildin=...}）必須跳過（理由見原 processUseAndMerge）。
			if fd.BuiltinStub {
				if a.merged.BuiltinFuncNames == nil {
					a.merged.BuiltinFuncNames = make(map[string]bool)
				}
				a.merged.BuiltinFuncNames[fd.Name] = true
				continue
			}
			if use.Function != "" && use.Alias != "" {
				if fd.Name == use.Function {
					fd.Name = use.Alias
					a.merged.Statements = append(a.merged.Statements, fd)
					a.merged.Sem.SetSourceFileDeep(fd, modFile)
				}
			} else {
				a.merged.Statements = append(a.merged.Statements, fd)
				a.merged.Sem.SetModuleOwnerOf(fd, useModShort)
				a.merged.Sem.SetSourceFileDeep(fd, modFile)
			}
		}
		if ls, ok := ms.(*parser.LetStatement); ok && ls.Name != nil {
			if use.Function != "" && use.Alias != "" {
				if ls.Name.Value == use.Function {
					if _, ok := ls.Value.(*parser.FunctionLiteral); ok {
						ls.Name.Value = use.Alias
					}
					if !a.mainVarNames[ls.Name.Value] {
						a.merged.Statements = append(a.merged.Statements, ls)
						a.merged.Sem.SetSourceFileDeep(ls, modFile)
						if checker.IsConstantExpr(ls.Value) && checker.MatchesTargetPlatform(modProg.Sem.PlatformKeysOf(ls), t.targetGoos, t.targetGoarch) {
							a.merged.Sem.SetModuleConstOf(ls, true)
						}
					}
				}
			} else if !a.mainVarNames[ls.Name.Value] {
				isConst := checker.IsConstantExpr(ls.Value)
				// 先贏去重只適用於「大寫常量」：std 內部確實有跨模組同名常量
				// （FNV-OFFSET 等），而小寫頂層 let 是可變綁定，MIR 以裸名為槽位鍵，
				// 兩個模組各自宣告同名小寫值會讓一方被靜默改綁。不再去重，讓兩條
				// 都進 merged，由 validateCrossModuleDuplicateGlobals 統一攔成硬錯誤。
				isNamedConst := checker.IsConstantName(ls.Name.Value)
				platformKeys := modProg.Sem.PlatformKeysOf(ls)
				hasPlatformAnnotation := len(platformKeys) > 0
				if isNamedConst && a.mergedGlobalConsts[ls.Name.Value] && !hasPlatformAnnotation {
					continue
				}
				if isNamedConst && !hasPlatformAnnotation {
					a.mergedGlobalConsts[ls.Name.Value] = true
				}
				a.merged.Statements = append(a.merged.Statements, ls)
				a.merged.Sem.SetModuleOwnerOf(ls, useModShort)
				a.merged.Sem.SetSourceFileDeep(ls, modFile)
				if isConst && checker.MatchesTargetPlatform(platformKeys, t.targetGoos, t.targetGoarch) {
					a.merged.Sem.SetModuleConstOf(ls, true)
				}
			}
		}
		// 型別 / extern 隨整模組導入合併；成員式匯入只合併對應型別定義。
		if use.Function == "" || getTypeDefName(ms) == useModShort+"."+use.Function {
			if sd, ok := ms.(*parser.StructDefinition); ok {
				a.merged.Statements = append(a.merged.Statements, sd)
				a.merged.Sem.SetSourceFileOf(sd, modFile)
			}
			if id, ok := ms.(*parser.InterfaceDefinition); ok {
				a.merged.Statements = append(a.merged.Statements, id)
				a.merged.Sem.SetSourceFileOf(id, modFile)
			}
			if ta, ok := ms.(*parser.TypeAlias); ok {
				a.merged.Statements = append(a.merged.Statements, ta)
				a.merged.Sem.SetSourceFileOf(ta, modFile)
			}
			if ed, ok := ms.(*parser.EnumDefinition); ok {
				a.merged.Statements = append(a.merged.Statements, ed)
				a.merged.Sem.SetSourceFileOf(ed, modFile)
			}
			if ted, ok := ms.(*parser.TaggedEnumDefinition); ok {
				a.merged.Statements = append(a.merged.Statements, ted)
				a.merged.Sem.SetSourceFileOf(ted, modFile)
			}
			if use.Function == "" {
				if es, ok := ms.(*parser.ExternStatement); ok {
					a.merged.Statements = append(a.merged.Statements, es)
					a.merged.Sem.SetSourceFileOf(es, modFile)
				}
			}
		}
	}
	return nil
}

// mergeModules 合併主程序的 use 模組（第一遍）並 drain pendingUses 工作佇列
// （傳遞導入：每個被載入的模組可能自己又導入其他模組，那些模組也必須載入
// 合併，其函數定義才可用）。主程序的 FunctionDefinition / ExternStatement
// 也在此加入 merged；頂層非函式語句留待 appendTopLevelStatements 在單態化
// 之前加入。
func (a *compileAssembly) mergeModules() error {
	for _, stmt := range a.program.Statements {
		if use, ok := stmt.(*parser.UseStatement); ok {
			if err := a.processUseAndMerge(use, true); err != nil {
				return err
			}
			continue
		}
		// 主檔自身語句同樣要 Deep 標記（與導入模組側同口徑）：只標頂層語句時，
		// 函式體內的語句 SourceFile 留空，lint 端無法區分「主檔語句」與「溯源
		// 丟失的合併副本」，只能一律當作不可歸因（LintIneffectiveOverflow 的
		// merged 分支直接 continue），於是主檔自己真有的診斷被靜音。
		if _, ok := stmt.(*parser.FunctionDefinition); ok {
			a.merged.Statements = append(a.merged.Statements, stmt)
			a.merged.Sem.SetSourceFileDeep(stmt, a.t.sourcePath)
		}
		if es, ok := stmt.(*parser.ExternStatement); ok {
			// FFI extern 宣告 — 收集至 merged 供後續 codegen 使用（目前尚未實作）
			a.merged.Statements = append(a.merged.Statements, es)
			a.merged.Sem.SetSourceFileDeep(es, a.t.sourcePath)
		}
	}
	// Process transitive imports: drain the pendingUses worklist.
	// Each imported module may itself import other modules; those must also
	// be loaded and merged to make their function definitions available.
	for len(a.pendingUses) > 0 {
		use := a.pendingUses[0]
		a.pendingUses = a.pendingUses[1:]
		if err := a.processUseAndMerge(use, false); err != nil {
			return err
		}
	}
	return nil
}

// prefixImportedFunctions 依序跑「整模組導入強制前綴」與「同名衝突前綴」，
// 並累積兩者的 prefixedFns。第二階段會再跑一次；若像從前那樣直接指派，
// 第二輪回傳的空集合會把第一輪改過的名字沖掉，module.fn 呼叫就解析不到。
func (a *compileAssembly) prefixImportedFunctions() {
	if a.prefixedFns == nil {
		a.prefixedFns = make(map[string]bool)
	}
	for name := range prefixWholeModuleFunctions(a.merged, a.qualifyModuleFns) {
		a.prefixedFns[name] = true
	}
	for name := range prefixCollidingFunctions(a.merged) {
		a.prefixedFns[name] = true
	}
}

// prefixMethodsAndTypes 前綴 + 型別參考改寫 + 模組呼叫解析（裝配第一階段，
// 在原 CompileTarget 中位於 std 按需載入之後、頂層語句加入之前）。依序：
//
//  1. 收集主程序本地型別（mainLocalTypes）——主程序型別與 std 模組同名時
//     （如自定義 tree-set vs std/collection/tree-set），主程序方法不得加模組前綴。
//  2. prefixMethodNames：跨模組方法名稱重命名（方法定義在 B 模組但接收者型別
//     定義在 A 模組的場景，如 bufio.no 的 reader.fill，reader 定義在 io.no）。
//  3. 型別參考改寫（區分歸屬）：模組語句用完整 typeOwner，主程序語句用剔除
//     本地型別後的 mainLocalOwner。
//  4. prefixCollidingFunctions：多模組同名頂層函數改名為 module.fn。
//  5. 可變全域變數清除常量標記（避免被常量傳播替換為字面量）。
//  6. ResolveModuleConstants / ResolveModuleCalls / ResolveSelfMethodCalls。
//  7. devirtualizeInterfaceVars：介面變數具象化（必須在 resolveMethodCalls
//     之前執行，否則攤平會依介面名生成不存在的介面方法名）。
func (a *compileAssembly) prefixMethodsAndTypes() {
	// 第一階段型別參考改寫：將導入模組語句中的裸型別名改寫為 module.type 形式。
	// 必須在 resolveSelfMethodCalls 之前執行，因為 resolveSelfMethodCalls 透過
	// collectStructFields 以 struct 名稱為 key 查找，若型別定義已重命名為
	// module.name 但參考仍為裸名，會無法匹配。
	// 但先要完成跨模組方法名稱重命名：一個方法可能定義在 B 模組但接收者型別
	// 定義在 A 模組（如 bufio.no 的 reader.fill，reader 定義在 io.no）。
	// 此時 typeOwner 已包含所有模組的型別歸屬，可以正確重命名。
	// mainLocalTypes：主程序自行定義的型別裸名。主程序型別與 std 模組同名時
	//（如自定義 tree-set vs std/collection/tree-set），主程序方法不得加模組前綴。
	a.mainLocalTypes = make(map[string]bool)
	for _, mainStmt := range a.program.Statements {
		if name := getTypeDefName(mainStmt); name != "" {
			a.mainLocalTypes[name] = true
		}
	}
	// .noml 導入生成的型別同樣是本地型別：結構體名就是文件名，不得被同名
	// 模組型別前綴改寫（見 mergeNomlModule）。
	for name := range a.nomlTypes {
		a.mainLocalTypes[name] = true
	}
	prefixMethodNames(a.merged.Statements, a.typeOwner, a.mainLocalTypes)
	// 型別參考改寫必須區分歸屬：
	//   - 模組語句用完整 typeOwner（模組內的裸名引用要跟隨定義端一起改寫成
	//     module.type，否則模組自身的方法簽名與型別定義對不上）。
	//   - 主程序語句用剔除本地型別後的表：主程序自定義的 struct 與 std 模組
	//     同名時（tests/test-bare-match.no 的 tree-set vs std/collection/tree-set），
	//     主程序的裸名引用必須繼續指向本地定義，否則方法簽名被改成
	//     `%tree-set.tree-set*` 而定義名仍是 `tree-set.test-match`，呼叫端與
	//     定義端錯位，產生 "use of undefined value" 的無效 IR。
	a.mainLocalOwner = excludeLocalTypes(a.typeOwner, a.mainLocalTypes)
	if len(a.typeOwner) > 0 {
		mainStmtSet := make(map[parser.Statement]bool, len(a.program.Statements))
		for _, mainStmt := range a.program.Statements {
			mainStmtSet[mainStmt] = true
		}
		for _, mergedStmt := range a.merged.Statements {
			if mainStmtSet[mergedStmt] || a.nomlStmts[mergedStmt] {
				rewriteTypeRefsInStmt(mergedStmt, a.mainLocalOwner)
			} else {
				rewriteTypeRefsInStmt(mergedStmt, a.typeOwner)
			}
		}
	}
	checker.DebugCountHashFns("after-prefixMethodNames", a.merged)
	// 函數衝突前綴：多模組同名頂層函數（connect×4、get×5 …）改名為
	// module.fn 並改寫模組內裸呼叫。必須在 prefixMethodNames 之後執行，
	// 否則 path.join 之類的新名字會被誤認成 struct path 的方法。
	a.prefixImportedFunctions()
	// 掃描合併後的程序，找出被重新賦值的全局變量（Type==nil 的 LetStatement），
	// 從常量標記中移除可變全局變量，避免被常量傳播替換為字面量。
	// 這些可變全局變量在 codegen 中應從 @VAR 載入實際值，而非使用初始常量。
	// 必須在第一次 ResolveModuleConstants 之前執行，否則函數體中的裸名 COUNTER
	// 會被替換為字面量 0，破壞可變全局變量的語意。
	reassignedGlobals := make(map[string]bool)
	for _, stmt := range a.merged.Statements {
		collectReassignedGlobals(stmt, reassignedGlobals)
	}
	for _, stmt := range a.merged.Statements {
		if ls, ok := stmt.(*parser.LetStatement); ok && ls.Name != nil {
			if reassignedGlobals[ls.Name.Value] {
				a.merged.Sem.SetModuleConstOf(ls, false)
			}
		}
	}
	// 常量傳播：將模組常量替換為字面值，使 module functions 可以直接使用常量
	checker.ResolveModuleConstants(a.merged)
	checker.DebugCountHashFns("after-resolveModuleConstants", a.merged)
	// 解析 module.fn() 呼叫：將 DotExpression 重寫為 Identifier
	// 必須在 monomorphizeGenerics 之前執行，以便泛型模組函數也能被正確處理
	checker.ResolveModuleCalls(a.merged, a.importedModules, a.prefixedFns)
	checker.DebugCountHashFns("after-resolveModuleCalls", a.merged)
	// 解析 self.method() 呼叫：將方法體內的 self.method(args) 重寫為 Type.method(self, args)
	checker.ResolveSelfMethodCalls(a.merged)
	checker.DebugCountHashFns("after-resolveSelfMethodCalls", a.merged)
	// 介面具象化：把「宣告型別是介面、且具體實作可靜態唯一確定」的變數換成實作
	// 型別。必須在 resolveMethodCalls（方法呼叫攤平）之前執行，否則攤平會依介面
	// 名生成不存在的介面方法名（sql.db.exec）。
	devirtualizeInterfaceVars(a.program, a.merged, a.varTypes, a.typeOwner)
}

// appendTopLevelStatements 將主程序的非函式定義語句（頂層呼叫、let 宣告等）
// 加入 merged。
//
// 必須在 monomorphizeGenerics 之前添加，否則頂層的方法呼叫（如 a.clone()）
// 不會被解析與單態化；也必須在 monomorphizeUnions/rewriteUnionCalls 之前添加，
// 否則頂層呼叫（如 pow(2, 10, r)）不會被重寫為具體版本。
// MultiAssignStatement 在此轉換為舊的巢狀呼叫語法供 codegen 使用。
func (a *compileAssembly) appendTopLevelStatements() {
	for _, stmt := range a.program.Statements {
		if _, ok := stmt.(*parser.FunctionDefinition); ok {
			continue
		}
		if _, ok := stmt.(*parser.UseStatement); ok {
			continue
		}
		if _, ok := stmt.(*parser.ExportStatement); ok {
			continue
		}
		if _, ok := stmt.(*parser.ExternStatement); ok {
			// extern 為宣告，非頂層可執行語句（已於前述步驟收集至 merged）
			continue
		}
		// Convert MultiAssignStatement to old nested-call syntax for codegen
		if mas, ok := stmt.(*parser.MultiAssignStatement); ok {
			// Before converting, register all Identifier targets as declared
			// in the merged program's semantic context. After conversion to
			// nested-call syntax (bar(a, b)), the targets become call arguments
			// and would otherwise be reported as undefined by CollectDefinedVars.
			for _, target := range mas.Targets {
				if ident, ok := target.(*parser.Identifier); ok {
					a.merged.Sem.SetDeclared(ident.Value)
					// 型別一併搬到 merged：目標在 AST 上沒有型別節點，其型別只存在
					// 主檔 parser 的語義副表（lowering 的 registerMultiAssignTargetTypes
					// 依被呼叫者的回傳型別登記）。搬完後 checker 的宣告表與 codegen
					// 才不會把 `p, q = fracs(2.0)` 的 p/q 當成「型別未知」→ 保守假定
					// 有號整數 → 對純浮點 `p + q` 誤報未處理整數溢出（ovfhndld /
					// xmicjezl），也不會把 f64 運算降級成整數路徑。
					if a.program.Sem != nil {
						if t, ok := a.program.Sem.VarTypes[ident.Value]; ok && t != nil {
							a.merged.Sem.SetVarType(ident.Value, t.Raw())
						}
					}
				}
			}
			if innerCall, ok := mas.Value.(*parser.CallExpression); ok {
				// Create: innerCall(outerArgs) with outerArgs being the target expressions
				outerCall := &parser.CallExpression{
					Token:     innerCall.Token,
					Function:  innerCall,
					Arguments: mas.Targets,
				}
				a.merged.Statements = append(a.merged.Statements, &parser.ExpressionStatement{Expression: outerCall})
			}
			continue
		}
		a.merged.Statements = append(a.merged.Statements, stmt)
		// 主檔頂層語句（`f = (..) { .. }` 是 LetStatement + FunctionLiteral）
		// 同樣 Deep 標記，理由見 mergeModules：不然頂層函式字面量的整個函式體
		// 都拿不到來源檔，lint 只能回退成「不可歸因」。
		a.merged.Sem.SetSourceFileDeep(stmt, a.t.sourcePath)
	}
}

// secondStageResolution 第二階段解析：待處理佇列收斂、所有 std 模組就位後，
// 在「完整程式」上統一解析一次（僅此一次，不在單態化迴圈內每輪重跑——
// 這些 pass 並非安全冪等，見 runMonomorphizationLoop 的註解）。含
// checkUnresolvedModuleCalls 錯誤路徑：合法的 module.fn / Type.method 呼叫
// 此時都已被改寫，殘留的模組點呼叫即非法。
func (a *compileAssembly) secondStageResolution() error {
	// 第二階段型別參考改寫：主檔案的頂層語句（struct 定義、let 宣告等）
	// 在此時才加入 merged，需要再次改寫以處理主檔案中對導入模組型別的引用。
	// 已改寫過的型別名（含 "."）會被 prefixTypeName 自動跳過，安全無副作用。
	// 使用剔除主程序本地型別後的表：主程序自定義型別與模組同名時，裸名引用
	// 必須保持指向本地定義（與 prefixMethodNames 的本地優先語義一致）。
	// 待處理佇列收斂、所有 std 模組就位後，在「完整程式」上重跑一次名稱修飾
	// （僅此一次，不在迴圈內每輪重跑，避免對已處理函數的非冪等破壞）。
	a.prefixImportedFunctions()
	rewriteTypeRefs(a.merged.Statements, a.mainLocalOwner)
	// 解析頂層代碼中的 module.fn() 呼叫
	checker.ResolveModuleCalls(a.merged, a.importedModules, a.prefixedFns)
	// 再次傳播模組常量：頂層語句此時已加入 merged，且 module.CONST 已被
	// ResolveModuleCalls 改寫為裸名（如 math.PI → PI），需要再次將裸名
	// 常量替換為字面值。否則頂層代碼中的模組常量會殘留為變數引用。
	// reassignedGlobals 已在前面處理（清除 Sem 上的 ModuleConst 標記），
	// 可變全局變量不會被常量傳播替換。
	checker.ResolveModuleConstants(a.merged)
	// 解析 Type.method(args) 靜態方法呼叫：將 bigint.cmp(d, d2) 重寫為
	// bigint.bigint.cmp(d, d2)，與 prefixMethodNames 重命名後的方法定義對齊。
	// 必須在 resolveSelfMethodCalls 之後執行（該 pass 已用正確的 module 前綴
	// 生成 Type.method(self, args)），並在所有頂層代碼加入 merged 之後執行。
	checker.ResolveMethodCalls(a.merged, a.typeOwner)
	checker.DebugCountHashFns("after-resolveMethodCalls", a.merged)
	// 檢查期診斷：主程式中呼叫不存在的 module.fn（如 bigint.from-int）。
	// 以前這類錯誤會落到 LLVM opt 才報 `use of undefined value`，難以定位。
	// 必須在 ResolveModuleCalls + ResolveMethodCalls 之後執行：合法的
	// module.fn / Type.method 呼叫此時都已被改寫，殘留的模組點呼叫即非法。
	if err := checkUnresolvedModuleCalls(a.merged, a.importedModules); err != nil {
		return i18n.Errorf("trdj5rp8", "check error: %v", err)
	}
	if err := checkBareWholeModuleCalls(a.merged, a.prefixedFns, a.qualifyModuleFns); err != nil {
		return i18n.Errorf("trdj5rp8", "check error: %v", err)
	}
	// 語言規範診斷：頂層（全局/常量）綁定必須全大寫（SCREAMING），即使同模組跨函式
	// 存取也一樣；函式/方法/結構體名與 main 局部變量不受限。
	if errs := checkLowercaseGlobals(a.merged); len(errs) > 0 {
		return i18n.Errorf("trdj5rp8", "check error: %v", strings.Join(errs, "\n"))
	}
	// 語言規範診斷：大寫（全局風格）名字只能是全局變量，全局變量必須在頂層定義。
	// 函式體內寫大寫名但本模組頂層沒有宣告時，報硬錯誤（noleetcode r26 的 pollution
	// 源頭：函式內 `E, _ = f()` 寫回 std/math.E 全局槽）。與上面同一 trdj5rp8 出口。
	if errs := checkUppercaseBindingsNeedTopLevel(a.merged); len(errs) > 0 {
		return i18n.Errorf("trdj5rp8", "check error: %v", strings.Join(errs, "\n"))
	}
	// 函式名必須小寫：build 路徑不跑 RunAllLints，這裡補上與上面對稱的硬錯誤，
	// 使大寫函式名（如 ADD = (...) {...}）在 build / vet 兩條路徑都被攔下。
	if errs := checkUppercaseFunctionNames(a.merged); len(errs) > 0 {
		return i18n.Errorf("trdj5rp8", "check error: %v", strings.Join(errs, "\n"))
	}
	return nil
}
