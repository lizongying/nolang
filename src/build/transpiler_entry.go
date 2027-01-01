package build

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lizongying/nolang/cache"
	"github.com/lizongying/nolang/checker"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/mmast"
	pkgspec "github.com/lizongying/nolang/package"
	"github.com/lizongying/nolang/parser"

	"github.com/lizongying/nolang/i18n"
)

// parserWarningsByCode 回傳 parser 診斷中指定碼的 WARNING 級 Diagnostic（含位置）。
// parser 只對外暴露格式化後的字串版 WarningsByCode；這裡需要行號/列號以轉成
// LintResult（vet 輸出）或在 stderr 印出，故自行過濾 Diagnostics()。
func parserWarningsByCode(p *parser.Parser, code string) []parser.Diagnostic {
	var out []parser.Diagnostic
	for _, d := range p.Diagnostics() {
		if d.Severity == parser.SeverityWarning && d.Code == code {
			out = append(out, d)
		}
	}
	return out
}

// parseFile resolves filePath to its AST. parseFileWrapped is the real body;
// this wrapper exists so the AST-write gate can snapshot every Program at the
// exact moment it enters the compiler (see auditRegister).
func (t *Transpiler) parseFile(filePath string) (*parser.Program, error) {
	prog, err := t.parseFileWrapped(filePath)
	if err == nil {
		t.auditRegister(filePath, prog)
	}
	return prog, err
}

func (t *Transpiler) parseFileWrapped(filePath string) (*parser.Program, error) {
	// 快取命中：同一檔案在單次編譯中可能被 resolveUse 調用多次
	if t.fileCache != nil {
		if cached, ok := t.fileCache[filePath]; ok {
			if os.Getenv("NOLANG_DEBUG_IT") != "" {
				fmt.Fprintf(os.Stderr, "[debug-it] parseFile CACHE HIT: %s\n", filePath)
			}
			return cached, nil
		}
	}
	if os.Getenv("NOLANG_DEBUG_IT") != "" {
		fmt.Fprintf(os.Stderr, "[debug-it] parseFile NEW PARSE: %s externFuncSigs=%v externMethodSigs=%v\n", filePath, t.externFuncSigs != nil, t.externMethodSigs != nil)
	}
	source, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	// The parse configuration is expressed ONCE here and consumed by both the
	// fresh parse below and the Tier-1 rebuild, so a new parser input cannot be
	// added to one path only.
	cfg := t.astParseConfig(filePath)
	// Tier 1: on-disk content-addressed AST cache. Skips lex+parse for every
	// unchanged user file across builds. The salt captures the non-source
	// ParseProgram inputs (injected cross-file signatures, the anonymous-fn
	// flag, std key) so a restored AST is always identical to a fresh parse.
	if dc, derr := parser.DefaultUserASTCache(); derr == nil && dc != nil {
		salt := t.astCacheSalt()
		key := dc.KeyFor(string(source), salt)
		if cached, ok := dc.Get(key, cfg); ok {
			if os.Getenv("NOLANG_DEBUG_IT") != "" {
				fmt.Fprintf(os.Stderr, "[debug-it] parseFile DISK CACHE HIT: %s\n", filePath)
			}
			if t.fileCache != nil {
				t.fileCache[filePath] = cached
			}
			return cached, nil
		}
	}
	l := lexer.NewCached(filePath, string(source))
	p := parser.New(l)
	cfg.Apply(p)
	prog := p.ParseProgram()
	if len(p.Errors()) > 0 {
		return nil, fmt.Errorf("%s: %s", filePath, parser.FormatDiagnostics(p.Diagnostics(), parser.SeverityError))
	}
	// export 別名與函數名相同只是提醒；保留給 vet 以 warning 輸出。
	t.exportAliasHints = append(t.exportAliasHints, parserWarningsByCode(p, parser.WarnExportAlias)...)
	// W_SEMI_EAT warnings are handled by LSP diagnostics; build path no longer
	// emits them to stderr to avoid noise during compilation.
	if t.fileCache != nil {
		t.fileCache[filePath] = prog
	}
	// Tier 1: store the freshly parsed AST so the next build reuses it.
	if dc, derr := parser.DefaultUserASTCache(); derr == nil && dc != nil {
		dc.Put(dc.KeyFor(string(source), t.astCacheSalt()), prog)
	}
	return prog, nil
}

// astCacheSalt summarizes every ParseProgram input that is not the raw source
// text, so the Tier 1 on-disk AST cache key stays correct. Two builds that
// differ only in these inputs must NOT share a cached AST, because the parser's
// semantic side-table (sem.VarTypes / sem.EnumVariants, consumed during
// lowering) is shaped by them.
//
// 结果由 preloadModuleSignatures 在装载完签名表之后算一次并缓存（见
// computeASTSalt）——同一个编译目标内这些表不会再变，而序列化的是上千条签名。
// 原先每次调用都重新 marshal：Tier-1 键、重建回验、每个模块文件的解析各一次，
// 全是同一份内容的重复计算。缓存失效点只有一个（签名表被重新装载），
// seminputs_consistency_test.go 的 TestAstCacheSaltFollowsSignatureTables 钉住它。
func (t *Transpiler) astCacheSalt() string {
	if t.saltCache == "" {
		t.saltCache = t.computeASTSalt()
	}
	return t.saltCache
}

// computeASTSalt 是 salt 的唯一计算点；顺序与字段名都不能改 —— 它进磁盘缓存
// 键，改动等于让所有已烤好的 AST 失效一次。
func (t *Transpiler) computeASTSalt() string {
	b, _ := json.Marshal(struct {
		FuncSigs     map[string][]string          `json:"f"`
		MethodSigs   map[string][]string          `json:"m"`
		StructFields map[string]map[string]string `json:"s"`
		VarTypes     map[string]string            `json:"v"`
		AllowAnon    bool                         `json:"a"`
		StdKey       string                       `json:"k"`
	}{t.externFuncSigs, t.externMethodSigs, t.externStructFields, t.externVarTypes, t.switches.AnonymousFnType, checker.StdSigKey})
	return string(b)
}

// astParseConfig returns the source-independent inputs that shape a parse of
// filePath. It is consumed by BOTH the fresh-parse path and the Tier-1 rebuild
// path (`UserASTCache.Get`), which is the whole point: the AST blob carries the
// syntax tree only, so the semantic views have to be regenerated with the same
// configuration that produced the tree. Expressing that configuration once is
// what keeps the two paths from drifting — a new parser input added here reaches
// both, and one added by hand at a single call site reaches only that one.
//
// 字段到 cfg 的映射不在本函数里：本函数只交出「文件名 + package 级开关 +
// 外部签名表」三个整体，由 parser.NewSemRebuildConfig 统一装配
// （见 parser/seminputs.go）。这样 fmt / LSP 与 Tier-0 std blob 三个生产者
// 不可能各自漏掉一个 cfg 字段。
//
// An empty filePath yields an empty Filename (not filepath.Base("") == "."),
// matching the old `if t.sourcePath != ""` guard in parseEntryProgram.
func (t *Transpiler) astParseConfig(filePath string) parser.SemRebuildConfig {
	name := ""
	if filePath != "" {
		name = filepath.Base(filePath)
	}
	// EnumVariants 目前只有 std 一份（checker 侧 sync.Once 缓存，重复调用是
	// 原子读，不是重新收集）。本地模块的枚举变体从未进过 cfg —— 三个生产者
	// 一致缺失，见 parser.SigTableSet 的注释。
	return parser.NewSemRebuildConfig(name, t.switches, parser.SigTableSet{
		FuncSigs:     t.externFuncSigs,
		MethodSigs:   t.externMethodSigs,
		StructFields:   t.externStructFields,
		EnumVariants:   checker.CollectStdEnumVariants(),
		ExternVarTypes: t.externVarTypes,
	})
}

// parseEmbeddedProgram 從內嵌 FS 的位元組資料解析 Nolang 程式。
// 與 parseFile 平行，但來源為 embed.FS.ReadFile 的結果而非磁碟檔案。
// 用於 js/ 相容層模組解析（# js/<module>）。
// parseEmbeddedProgram parses embedded std source. Wrapped for the same
// reason as parseFile: auditRegister must see the Program before assembly.
func (t *Transpiler) parseEmbeddedProgram(filename string, data []byte) (*parser.Program, error) {
	prog, err := t.parseEmbeddedProgramWrapped(filename, data)
	if err == nil {
		t.auditRegister("embed:"+filename, prog)
	}
	return prog, err
}

func (t *Transpiler) parseEmbeddedProgramWrapped(filename string, data []byte) (*parser.Program, error) {
	// 快取命中：同一內嵌檔案在單次編譯中可能被 resolveUse 調用多次
	if t.fileCache != nil {
		if cached, ok := t.fileCache[filename]; ok {
			return cached, nil
		}
	}
	l := lexer.NewCached(filename, string(data))
	p := parser.New(l)
	t.astParseConfig(filename).Apply(p)
	prog := p.ParseProgram()
	if len(p.Errors()) > 0 {
		return nil, fmt.Errorf("%s: %s", filename, parser.FormatDiagnostics(p.Diagnostics(), parser.SeverityError))
	}
	// W_SEMI_EAT warnings are handled by LSP diagnostics; build path no longer
	// emits them to stderr to avoid noise during compilation.
	if t.fileCache != nil {
		t.fileCache[filename] = prog
	}
	return prog, nil
}

// collectModuleVarTypes 從已解析模組收集頂層非函數全域變數的型別（裸名 +
// modShort 限定名），供跨模組安全索引推斷使用。
func collectModuleVarTypes(modProg *parser.Program, modShort string, varTypes map[string]string) {
	if modProg == nil {
		return
	}
	for _, ms := range modProg.Statements {
		ls, ok := ms.(*parser.LetStatement)
		if !ok || ls.Name == nil || ls.Name.Value == "" {
			continue
		}
		if _, isFn := ls.Value.(*parser.FunctionLiteral); isFn {
			continue
		}
		vt := ""
		if ls.Type != nil {
			vt = ls.Type.String()
		} else if ls.Value != nil {
			vt = inferTypeFromExpr(ls.Value)
		}
		if vt == "" {
			continue
		}
		if _, exists := varTypes[ls.Name.Value]; !exists {
			varTypes[ls.Name.Value] = vt
		}
		qualified := modShort + "." + ls.Name.Value
		if _, exists := varTypes[qualified]; !exists {
			varTypes[qualified] = vt
		}
	}
}

// probeExternVarTypes 用隔離的 Transpiler 預掃 use 傳遞閉包，先拿齊所有導入模組
// 的頂層全域變數型別。正式解析（下方 preloadModuleSignatures 的單遍掃描）仍以
// 原本的 std-only 簽名配置解析各模組，只多注入這張 varTypes 表，不改變既有
// 名稱修飾 / 合併語義。
func (t *Transpiler) probeExternVarTypes(source string) map[string]string {
	probe := NewTranspiler(t.pkg)
	probe.sourcePath = t.sourcePath
	probe.switches = t.switches
	probe.externFuncSigs, probe.externStructFields = checker.CollectStdModuleSignatures()
	probe.externMethodSigs = stdMethodSigsForParser()
	varTypes := make(map[string]string)
	loadedPaths := make(map[string]bool)
	matches := moduleUseRe.FindAllStringSubmatch(source, -1)
	rawPaths := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) >= 2 {
			rawPaths = append(rawPaths, m[1])
		}
	}
	for len(rawPaths) > 0 {
		rawPath := rawPaths[0]
		rawPaths = rawPaths[1:]
		if rawPath == "std" || strings.HasPrefix(rawPath, "std/") {
			continue
		}
		candidates := []string{rawPath}
		if idx := strings.LastIndex(rawPath, "."); idx > 0 {
			candidates = append(candidates, rawPath[:idx])
		}
		var modProg *parser.Program
		var matchedPath string
		for _, usePath := range candidates {
			if loadedPaths[usePath] {
				break
			}
			prog, err := probe.resolveUse(&parser.UseStatement{Path: usePath})
			if err == nil && prog != nil {
				modProg = prog
				matchedPath = usePath
				loadedPaths[usePath] = true
				break
			}
		}
		if modProg == nil {
			continue
		}
		modShort := matchedPath
		if idx := strings.LastIndex(matchedPath, "/"); idx >= 0 {
			modShort = matchedPath[idx+1:]
		}
		if idx := strings.LastIndex(modShort, "."); idx > 0 {
			modShort = modShort[:idx]
		}
		if modProg.ModulePath != astPackageModulePath {
			collectModuleVarTypes(modProg, modShort, varTypes)
		}
		for _, sub := range modProg.Statements {
			if u, ok := sub.(*parser.UseStatement); ok && u.Path != "" {
				rawPaths = append(rawPaths, u.Path)
			}
		}
	}
	return varTypes
}

// preloadModuleSignatures 掃描源碼中的 use 語句，預載入模組的函數簽名和 struct 欄位型別。
// 這些簽名會注入到 parser 中，使 let 型別推斷能處理跨文件方法調用。
// 也預載入所有已知 std 模組的簽名，因為 transpiler 會自動載入這些模組。
func (t *Transpiler) preloadModuleSignatures(source string) (map[string][]string, map[string][]string, map[string]map[string]string) {
	funcSigs := make(map[string][]string)
	methodSigs := make(map[string][]string)
	structFields := make(map[string]map[string]string)
	// 先在隔離的 probe 上預掃傳遞閉包拿齊全域變數型別；正式單遍解析只多注入
	// 這張表，其餘配置與從前完全一致（std-only 簽名 → 本地簽名合併）。
	varTypes := t.probeExternVarTypes(source)
	t.externVarTypes = varTypes
	loadedPaths := make(map[string]bool) // 避免重複載入同一模組
	// 0. 合併 std 模組簽名快取，並掛到 t.externFuncSigs：
	// 本地子模組（如 # /agent/agent）在下方步驟 1 就會被 parseFile 解析並
	// 寫入 fileCache，若此時 externFuncSigs 尚未設置，子模組內的
	// `resp = http.do-req(req)` 等 let 推斷拿不到任何 std 簽名，resp 無
	// 型別注解 → codegen 端 option inner 推斷錯誤（i64），字段訪問級聯崩潰。
	// 注意：本地模組簽名（步驟 1）寫入同一 map，同名鍵覆蓋 std 簽名，
	// 維持原「本地優先」語義。
	// 第一遍（簽名預收集）必須全量解析所有 std：nolang 的標準庫隱式可用
	// （無需顯式 `use std/...` 即可呼叫 module.fn()），parser 做 let 型別
	// 推斷時需要全部 std 簽名，故無法按「是否引用」跳過（對應審查點 ②）。
	// 真正可省略的 std 工作在第二遍（語義/IR）：見下方自動載入 std 迴圈，
	// 僅載入程式實際引用到的 std 模組體，其餘略過。
	stdSigs, stdFields := checker.CollectStdModuleSignatures()
	stdMethodSigs := stdMethodSigsForParser()
	// 这里刻意**整表拷贝**，不要改成直接引用：
	//   - 这三张 std 表是 checker 的全局缓存（stdSigsOnce 背后那几张 map）；
	//   - 步骤 1 会把本地模块签名写进同一张 map（本地键覆盖同名 std 键）。
	// 直接引用等于就地改写全局缓存 —— 静默、且会跨编译目标传染。
	// 拷贝量级约 2000 条 × 每个文件（十几毫秒），不值得为它冒这个险。
	for name, sigs := range stdSigs {
		funcSigs[name] = sigs
	}
	for name, sigs := range stdMethodSigs {
		methodSigs[name] = sigs
	}
	for name, fields := range stdFields {
		structFields[name] = fields
	}
	t.externFuncSigs = funcSigs
	t.externMethodSigs = methodSigs
	t.externStructFields = structFields
	// collectSignaturesFromProg 從已解析的 Program 中收集函數簽名和 struct 欄位。
	// 主體已抽到包級函式 collectModuleSignatures（fmt_signatures.go），讓
	// `no fmt` 的 FmtSigLoader 與本處共用同一套收集口徑，避免兩邊對
	//「方法鍵 / 陣列方法裸名 / struct 欄位」的判定各自漂移。
	collectSignaturesFromProg := func(modProg *parser.Program, modShort string) {
		collectModuleSignatures(modProg, modShort, funcSigs, methodSigs, structFields)
	}
	// 1. 扫描显式 use/# 语句（非 std 模块，std 模块由缓存提供）
	// 正则与 FmtSigLoader 共用包级 moduleUseRe：两条管道必须看到同一组
	// use / # 陈述，且不能再每文件重编一次。
	matches := moduleUseRe.FindAllStringSubmatch(source, -1)
	seedPaths := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) >= 2 {
			seedPaths = append(seedPaths, m[1])
		}
	}
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		rawPath := m[1]
		// std/ 模組簽名一律由 checker.CollectStdModuleSignatures 快取提供
		// （含跨模組同名 struct/函數的 module.name 限定鍵）。此處不得重複
		// 載入：直接解析會以裸名註冊簽名（如 do-req → ?response），在步驟 2
		// 的 !exists 合併中壓過快取的限定簽名，令 parser 推斷出未限定的
		// ?response 注解，codegen 端 mapToLLVMType 對裸名失敗回退 i64，
		// 造成 it 綁定型別錯誤與字段訪問級聯崩潰（status-code.to-str bug）。
		if rawPath == "std" || strings.HasPrefix(rawPath, "std/") {
			continue
		}
		// 嘗試解析模組路徑：先嘗試完整路徑，再嘗試去掉最後 .function 部分
		candidates := []string{rawPath}
		if idx := strings.LastIndex(rawPath, "."); idx > 0 {
			candidates = append(candidates, rawPath[:idx])
		}
		var modProg *parser.Program
		var matchedPath string
		for _, usePath := range candidates {
			if loadedPaths[usePath] {
				modProg = nil
				break
			}
			fakeUse := &parser.UseStatement{Path: usePath}
			prog, err := t.resolveUse(fakeUse)
			if err == nil && prog != nil {
				modProg = prog
				matchedPath = usePath
				loadedPaths[usePath] = true
				break
			}
		}
		if modProg != nil {
			// modShort = matchedPath 的最後一段（如 /src/tail.tail → tail）
			modShort := matchedPath
			if idx := strings.LastIndex(matchedPath, "/"); idx >= 0 {
				modShort = matchedPath[idx+1:]
			}
			if idx := strings.LastIndex(modShort, "."); idx > 0 {
				modShort = modShort[:idx]
			}
			if modProg.ModulePath == astPackageModulePath {
				// `# nogit` 只回傳包別名佔位（無 Statements），checker 在模組
				// 合併之前就要看到符號，否則 `nogit.remote.fn(...)` 會被報
				// 「fn is not defined」。展開整包，以 <pkg>.<module> 前綴
				// 註冊簽名；同時以模組裸名註冊，與 `# pkg/module` 的呼叫
				// 習慣保持一致。
				if t.pkg != nil {
					if key, ver, matched := t.pkg.MatchDependency(matchedPath); matched && pkgspec.IsASTDependencyKey(key) {
						if set, err := mmast.EnsurePackageAST(key, ver); err == nil {
							for mp, p := range set.Modules {
								short := moduleShortSegment(mp)
								prefix := modShort
								if short != "" {
									prefix += "." + short
								}
								collectSignaturesFromProg(p, prefix)
								// 模組裸名也註冊，與 `# pkg/module` 的呼叫習慣一致。
								if short != "" {
									collectSignaturesFromProg(p, short)
								}
							}
						}
					}
				}
			} else {
				collectSignaturesFromProg(modProg, modShort)
				// 導入模組的頂層全域變數型別也要讓主模組解析期可見，
				// 否則 `IMPORTED-ARR[0]` 在 parse/lowering 期被視為無型別
				// 索引，生成零值讀取（模組內函數卻正常）。
				collectModuleVarTypes(modProg, modShort, varTypes)
			}
		}
	}
	// std 簽名已於步驟 0 合入（本地模組簽名在步驟 1 直接覆蓋同名鍵）。
	//
	// salt 的重算点就在这里：步骤 1 的 resolveUse 会在本函数内部解析模块文件，
	// 那些解析发生在签名表只含 std 的时刻，用的就是那一刻的 salt（对它们而言
	// 是对的）。步入步骤 1 之后表变了，因此返回前必须重算，否则入口文件（用
	// 完整表解析）会拿 std-only 的 salt 去命中按另一组表烤出来的 blob。
	t.saltCache = t.computeASTSalt()
	return funcSigs, methodSigs, structFields
}

// isStdLibraryCode 判斷本次編譯目標是否為標準庫代碼——僅標準庫能使用
// ..any 等受限功能。pkg 非空時看套件根目錄；pkg 為 nil（直接編譯單檔）
// 時看源碼檔案路徑。兩者都命中 "std" 路徑成分時視為標準庫。
func (t *Transpiler) isStdLibraryCode() bool {
	if t.pkg != nil && pathHasComponent(t.pkg.RootDir, "std") {
		return true
	}
	if t.sourcePath != "" && pathHasComponent(t.sourcePath, "std") {
		return true
	}
	return false
}

// parseEntryProgram 取得入口程序的 AST，依序嘗試三條路徑：
//
//  1. NOLANG_REUSE_STD_AST=1 時的 std 內容復用（no vet src/std 場景：
//     target 即某個 std 模組，其 Program 已在 PASS1 解析過，內容哈希命中
//     直接復用）。限定標準庫——非 std 文件不會命中任何 std 模組鍵。
//  2. Tier 1 on-disk content-addressed AST cache。salt 涵蓋全部非源碼
//     ParseProgram 輸入（預載入簽名、匿名函式型別旗標、std key），保證
//     還原的 AST 與同輸入下的 fresh parse 一致。
//  3. fresh parse（lexer + parser，注入外部簽名 / std 枚舉變體）。
//
// fresh parse 路徑還會收集主程序的 parser 期 lint 提示（chained-if 與
// `+=` 一族複合賦算廢棄提示，仅主程序、不含自動載入的 std 库），並把
// AST 寫回 Tier 1 快取供下次建置使用。
func (t *Transpiler) parseEntryProgram(source string) (*parser.Program, error) {
	// B（開關 NOLANG_REUSE_STD_AST）：no vet src/std 時，target 即某個 std 模組，
	// 其 Program 已在 CollectStdModuleSignatures PASS1 解析過。若磁盤文件內容與
	// embed 解析內容一致（內容哈希命中），直接復用該 Program，跳過磁盤重新 parse。
	var program *parser.Program
	if os.Getenv("NOLANG_REUSE_STD_AST") == "1" {
		if reused := checker.StdProgramForContent(cache.ContentKey(source)); reused != nil {
			program = reused
		}
	}
	if program == nil {
		// Tier 1: on-disk content-addressed AST cache for the entry file.
		if dc, derr := parser.DefaultUserASTCache(); derr == nil && dc != nil {
			if cached, ok := dc.Get(dc.KeyFor(source, t.astCacheSalt()), t.astParseConfig(t.sourcePath)); ok {
				if os.Getenv("NOLANG_DEBUG_IT") != "" {
					fmt.Fprintf(os.Stderr, "[debug-it] entry DISK CACHE HIT: %s\n", t.sourcePath)
				}
				program = cached
				// Stale-cache detector (development aid, off by default). The
				// cache key carries SrcSigKey (the whole-source content hash),
				// so any parser-source change invalidates old blobs
				// automatically — the failure mode this catches is entries
				// written BEFORE that axis existed (or by non-make builds in
				// the empty-key namespace) still hitting and serving
				// pre-change inferred types. NOLANG_AST_CACHE_VERIFY=1
				// re-parses the entry on every cache hit and compares the
				// inferred-type side tables, turning the silent staleness
				// into a loud warning.
				if os.Getenv("NOLANG_AST_CACHE_VERIFY") != "" {
					if detail := parser.VerifyASTCacheFreshness(source, t.astCacheSalt(), t.astParseConfig(t.sourcePath), cached); detail != "" {
						fmt.Fprintf(os.Stderr, "[ast-cache] STALE ENTRY detected for %s: %s\n", t.sourcePath, detail)
						fmt.Fprintf(os.Stderr, "[ast-cache] run `no cache clear` to drop all on-disk entries\n")
					}
				}
			}
		}
	}
	if program == nil {
		l := lexer.NewCached(t.sourcePath, source)
		p := parser.New(l)
		// 外部簽名由 preloadModuleSignatures 在本函式呼叫前填好；此處與 Tier-1
		// 重建路徑共用同一份配置（見 astParseConfig）。
		t.astParseConfig(t.sourcePath).Apply(p)
		program = p.ParseProgram()
		if len(p.Errors()) > 0 {
			// 結構化返回 parser 診斷（含 Fixes 修復建議），供 no vet / LSP 直接消費；
			// Error() 渲染與舊 parser.FormatDiagnostics 字串逐字一致，指紋門禁零漂移。
			return nil, &DiagnosticError{
				Lints:  parserDiagnosticsToLints(p.Diagnostics(), parser.SeverityError, ""),
				Prefix: "parser errors",
			}
		}
		// 收集主程序中链式 -> 条件的 lint 提示（仅主程序，不含自动载入的 std 库，
		// 避免库代码触发噪音）。buildWithPkg 会在编译成功后打印。
		t.chainedIfHints = p.WarningsByCode(parser.WarnChainedIf)
		// 同理收集 `+=` 一族复合赋算的廢棄提示（parser 期診斷，含位置）。
		t.compoundAssignHints = parserWarningsByCode(p, parser.WarnCompoundAssign)
		t.exportAliasHints = append(t.exportAliasHints, parserWarningsByCode(p, parser.WarnExportAlias)...)
		// Tier 1: store the freshly parsed entry AST for the next build.
		if dc, derr := parser.DefaultUserASTCache(); derr == nil && dc != nil {
			dc.Put(dc.KeyFor(source, t.astCacheSalt()), program)
		}
	}
	return program, nil
}

// checkReservedMainName 遞迴走訪所有函式定義（含嵌套在其它函式 / 區塊內的），
// 攔截任何層級命名為 main 的函式（含方法 .main）。
//
// 'main' 是程式入口的保留名。Nolang 的入口由頂層語句自動合成（見
// hir2mir.synthesizeMainForTopLevel），不需要也不允許使用者顯式定義名為
// main 的函式。顯式定義 main 直接報錯。
func checkReservedMainName(program *parser.Program) error {
	var mainErr error
	var walkForMain func(stmts []parser.Statement)
	walkForMain = func(stmts []parser.Statement) {
		for _, stmt := range stmts {
			if mainErr != nil {
				return
			}
			switch s := stmt.(type) {
			case *parser.FunctionDefinition:
				if s.Name == "main" || strings.HasSuffix(s.Name, ".main") {
					// 結構化返回：攜帶 Fixes 修復建議，Error() 渲染與舊 i18n.Errorf 字串一致
					// （含 "line %d, column %d:" 前綴），指紋門禁零漂移。
					mainErr = &DiagnosticError{
						Lints: []checker.LintResult{{
							Line:     s.Token.Line,
							Column:   s.Token.Column,
							Severity: checker.LintError,
							Source:   "nolang-compile",
							Message:  i18n.T("xgs17cqx", "line %d, column %d: 'main' is a reserved name and cannot be used as a function name; use top-level statements instead (the entry point is synthesized automatically)", s.Token.Line, s.Token.Column),
							TraceID:  "xgs17cqx",
							Fixes: []parser.DiagnosticFix{{
								Description: "rename the function (e.g. to 'main-fn'), or replace it with top-level statements; the entry point is synthesized automatically",
							}},
						}},
						Prefix: "validation errors",
					}
					return
				}
				if s.Body != nil {
					walkForMain(s.Body.Statements)
				}
			case *parser.BlockStatement:
				walkForMain(s.Statements)
			}
		}
	}
	walkForMain(program.Statements)
	return mainErr
}

// prepareEntryProgram 對入口程序做裝配前的表面準備（就地修改 program）：
//
//  1. 移除標準庫內建樁函式（#{buildin=...}）：其真實實作位於 Go runtime，
//     nolang 函式體僅為聲明，編譯器不處理（不校驗、不 codegen）。幂等，
//     缓存命中與全新解析都執行一次。
//  2. 注入 -ld-KEY=VALUE 全域常量（在 embed 處理之前，使注入變數可被後續 pass 使用）。
//  3. 處理 #{embed=...} 註解：編譯期讀取嵌入文件。
func (t *Transpiler) prepareEntryProgram(program *parser.Program) error {
	stripBuiltinStubs(program)
	if t.ldFlags != nil {
		injectLDFlags(program, t.ldFlags)
	}
	if err := t.processEmbeds(program, t.sourcePath); err != nil {
		return err
	}
	return nil
}

// collectEntryProgramFacts 合併 PASS 1+2+3+4：單次遍歷 program.Statements 同時執行：
//
//	(1) ..any 標準庫限制檢查（非用戶代碼才允許 []any 變參）
//	(2) 構建 varTypes / globalVarTypes（頂層 let/推斷 + 函數參數/返回值 + 函數體收集）
//	(3) 收集 importedModules（UseStatement 的 ShortName + 全部已知 std 模塊預填充）
//	(4) 收集 mainVarNames（頂層 Let + FunctionDefinition 名）
//
// 原本為 4 次獨立遍歷，合併後降至 1 次。
func collectEntryProgramFacts(program *parser.Program, isUserCode bool) (varTypes, globalVarTypes map[string]string, importedModules []string, mainVarNames map[string]bool, err error) {
	varTypes = make(map[string]string)
	globalVarTypes = make(map[string]string)
	mainVarNames = make(map[string]bool)
	// declared 記錄「已在模組層登記過具名型別」，供下面的重賦值守衛判斷：
	// 同一名字的第二次 Let（`b = 0`）是重賦值，不得改寫已宣告型別。
	declared := make(map[string]bool)
	// 預填充已知 std 模塊的 ShortName，允許 math.degrees()、base64.encode-std() 等呼叫無需顯式導入
	for short := range checker.KnownStdModules() {
		importedModules = append(importedModules, short)
	}
	for _, stmt := range program.Statements {
		// (1) ..any 標準庫限制檢查
		if fd, ok := stmt.(*parser.FunctionDefinition); ok && isUserCode {
			if fd.IsVariadic {
				for _, p := range fd.Parameters {
					if p.Type.String() == "[]any" {
						// 結構化返回：攜帶 Fixes 修復建議，Error() 渲染與舊 i18n.Errorf 字串一致。
						return nil, nil, nil, nil, &DiagnosticError{
							Lints: []checker.LintResult{{
								Line:     fd.Pos().Line,
								Column:   fd.Pos().Column,
								Severity: checker.LintError,
								Source:   "nolang-compile",
								Message:  i18n.T("2243l8if", "..any is only allowed in standard library, not in user code (function: %s)", fd.Name),
								TraceID:  "2243l8if",
								Fixes: []parser.DiagnosticFix{{
									Description: "remove the ..any parameter/annotation, or move this declaration into the standard library",
								}},
							}},
							Prefix: "validation errors",
						}
					}
				}
			}
		}
		// (2) 構建變數類型表
		if ls, ok := stmt.(*parser.LetStatement); ok {
			// 模組層的重賦值（`b byte = 0x41` … `b = 0`）同樣是 LetStatement 且
			// 帶合成型別（i64）；先宣告者勝，否則變數被改型別、union 方法派發
			// 挑錯單態副本（`byte.to-str__i64`）。
			firstType := !declared[ls.Name.Value] || varTypes[ls.Name.Value] == ""
			if ls.Type != nil {
				if firstType {
					varTypes[ls.Name.Value] = ls.Type.String()
					globalVarTypes[ls.Name.Value] = ls.Type.String()
				}
				declared[ls.Name.Value] = true
			} else if ls.Value != nil {
				if t := inferTypeFromExpr(ls.Value); t != "" {
					if firstType {
						varTypes[ls.Name.Value] = t
						globalVarTypes[ls.Name.Value] = t
					}
					declared[ls.Name.Value] = true
				}
			}
			// (4) 收集主程序變量名
			if ls.Name != nil {
				mainVarNames[ls.Name.Value] = true
			}
		}
		// (2) 函數參數/返回值類型收集
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			for _, p := range fd.Parameters {
				if p.Type != nil {
					varTypes[p.Name] = p.Type.String()
				}
			}
			for _, r := range fd.Results {
				if r.Type != nil {
					varTypes[r.Name] = r.Type.String()
				}
			}
			collectVarTypesFromBody(fd.Body, varTypes, program.Sem)
			// (4) 收集主程序函數名
			mainVarNames[fd.Name] = true
		}
		// (3) 收集導入的模塊路徑
		if use, ok := stmt.(*parser.UseStatement); ok {
			importedModules = append(importedModules, checker.ModuleShortName(use.Path))
			// 模組別名導入（`# /util/helper hx`）：跨模組呼叫寫的是別名前綴
			// （`hx.h-fn`），所以別名本身也要登記成可解析的模組名，否則
			// resolveModuleCalls 不會把 `hx.h-fn` 攤平成 `h-fn`，JS 後端
			// （不做模組前綴改寫）會留下一個不存在的 `hx.h-fn` 呼叫。
			if moduleAlias := use.ModuleAlias(); moduleAlias != "" {
				importedModules = append(importedModules, moduleAlias)
			}
		}
	}
	return varTypes, globalVarTypes, importedModules, mainVarNames, nil
}
