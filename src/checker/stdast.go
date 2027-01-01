package checker

import (
	"bytes"
	"compress/gzip"
	"encoding/gob"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"

	"github.com/lizongying/nolang/i18n"
)

// std AST cache (Tier 0 of the incremental-build AST cache).
//
// The serialized std AST blob is produced by genstdsig and embedded into the
// binary by the separate `checker/stdastembed` package (so that genstdsig
// itself — which compiles this package — does not require the blob to already
// exist). The embed package populates Blob at program init; cmd/no and cmd/lsp
// hand it to checker via SetStdASTBlob before any build. A nil blob makes
// StdASTFor fall back to on-the-fly parsing, so the build still works.
//
// The format is parser.CachedProgram, which is now the *syntax tree only*
// (`CachedProgram{Prog}`): every derived fact is regenerated after decoding by
// parser.BuildSemViews. See parser/semviews.go for why the blob must not carry
// compiler-derived data. AST only — MIR/LLVM IR is never cached here, so the
// cache key needs no target/opt-level/bounds-check dimension.
var (
	stdASTMu     sync.Mutex
	stdASTBlob   []byte
	stdASTMap    map[string][]byte
	stdASTLoaded bool
)

// SetStdASTBlob installs the baked std AST blob into the checker at process
// start. Called by cmd/no and cmd/lsp from the stdastembed package. Two
// independent stamps guard the blob at load time: StdASTBlob.Config (the parser
// configuration it was parsed with) and StdASTBlob.StdKey (the src/std content
// hash it was parsed FROM). Both must match this binary; see
// validateStdASTBlob.
func SetStdASTBlob(blob []byte) {
	stdASTMu.Lock()
	stdASTBlob = blob
	stdASTLoaded = false // force re-decode on next use
	stdASTMap = nil
	stdASTMu.Unlock()
}

// StdASTBlob is the Tier-0 payload: two stamps describing the inputs that
// produced the AST, plus the module list. Each Mods entry is the gob of one
// parser.CachedProgram — the module's path now lives INSIDE that gob, on
// Program.SourcePath (embed path) / Program.ModulePath (import path), so no
// outer path → payload key is needed. Mods is ordered by SourcePath at
// generation time so the encoded bytes are reproducible.
//
// Config is the Tier-0 counterpart of build.astCacheSalt. Parsing is not
// inference-free (lowering consults the injected cross-module tables), so a
// baked AST is only valid for the configuration that produced it. Storing the
// fingerprint here — and comparing it at load time — is what makes "parse std
// with a bare parser.New and bake the result" fail loudly. That is not
// hypothetical: it is exactly how std/txt.no's `txt.replace-n` shipped an AST
// the build path would never have produced (`parts[i]` left as a bare element
// read, so `s = it` bound a txt where an option payload was expected, and
// `u.replace-n('one','1',1)` returned "1one" instead of "1 two one").
//
// StdKey is the other half: Config only moves when the SIGNATURE TABLES move,
// so editing a std function BODY leaves both Config and want
// unchanged and a stale blob would pass. StdKey is the same src/std content
// hash the Makefile injects as checker.StdSigKey, baked at generation time and
// compared by value at load time. It closes that gap without relying solely on
// the Makefile dependency chain.
//
// Shape is the third stamp: a structural fingerprint of the AST type graph
// (parser.ASTShapeFingerprint) computed from the generator's OWN source and
// compared at load time against the consuming binary's current types. Config
// and StdKey both describe what the generator SAW, so they agree with each
// other when a binary relinks WITHOUT re-running genstdsig (mtime lies: cp,
// interrupted runs) — an old-parser blob then silently decodes into the new
// struct with missing fields as zero values. Shape is derived from the
// consumer's own code, so that window fails loudly no matter what the
// generator stamped.
type StdASTBlob struct {
	Config string
	StdKey string
	Shape  string
	Mods   [][]byte
}

// stdParseConfigFingerprint derives the expected Tier-0 configuration from the
// signature tables this binary would inject into the parser. The tables are the
// baked ones (embeddedStdFuncSigs / ...), projected to their RESULT types —
// which is the shape parser.SetExternSignatures consumes and therefore the
// shape the generator's fingerprint is computed from.
func stdParseConfigFingerprint(funcSigs, methodSigs map[string]StdSigEntry, structFields map[string]map[string]string, enumVariants map[string][]string) string {
	fs := make(map[string][]string, len(funcSigs))
	for k, e := range funcSigs {
		fs[k] = e.Results
	}
	ms := make(map[string][]string, len(methodSigs))
	for k, e := range methodSigs {
		ms[k] = e.Results
	}
	return parser.ExternSignatureFingerprint(fs, ms, structFields, enumVariants)
}

// validateStdASTBlob proves that a decoded Tier-0 blob was produced from the
// SAME src/std and with the SAME parser configuration as this binary would use.
// It returns a human-readable reason on failure; loadStdAST turns that into a
// hard exit.
//
// Empty values are errors, not "no expectation to compare". The old guard used
// `blob.Config != "" && StdSigKey != ""` as a skip condition, so a blob baked
// without a fingerprint (or a binary built without the baked tables) simply
// skipped validation and its AST was consumed unchecked. Every empty stamp is
// now a hard failure — including the embedded signature tables themselves.
//
// Keeping this as a pure function (rather than exiting inline) is what lets the
// tests exercise each failure mode without killing the test binary.
func validateStdASTBlob(blob StdASTBlob) error {
	if len(embeddedStdFuncSigs) == 0 && len(embeddedStdMethodSigs) == 0 &&
		len(embeddedStdStructFields) == 0 && len(embeddedStdEnumVariants) == 0 {
		return fmt.Errorf("本二進位沒有內嵌 std 簽名表（embeddedStd* 全空，stdsig_gen.go 未產生）")
	}
	if StdSigKey == "" {
		return fmt.Errorf("標準庫簽名 key 未注入（StdSigKey 為空，非 `make` 建構）")
	}
	if blob.Config == "" {
		return fmt.Errorf("blob 未攜帶解析配置指紋（Config 為空）")
	}
	if blob.StdKey == "" {
		return fmt.Errorf("blob 未攜帶 std 內容簽名（StdKey 為空，舊格式 blob）")
	}
	want := stdParseConfigFingerprint(embeddedStdFuncSigs, embeddedStdMethodSigs, embeddedStdStructFields, embeddedStdEnumVariants)
	if blob.Config != want {
		return fmt.Errorf("解析配置指紋不符：blob=%s 本二進位=%s（blob 是用不同的 parser 配置烤出來的）", blob.Config, want)
	}
	if blob.StdKey != StdSigKey {
		return fmt.Errorf("std 內容簽名不符：blob=%s 本二進位=%s（src/std 在 blob 產生後被改動，或 genstdsig 與 -key-only 讀到不同檔案）", blob.StdKey, StdSigKey)
	}
	if blob.Shape == "" {
		return fmt.Errorf("blob 未攜帶 AST 結構指紋（Shape 為空，舊格式 blob）：執行 `make gen` 重新產生")
	}
	if want := parser.ASTShapeFingerprint(); blob.Shape != want {
		return fmt.Errorf("AST 結構指紋不符：blob=%s 本二進位=%s（parser AST 結構已變而 blob 未重烤；執行 `make gen` 重新產生）", blob.Shape, want)
	}
	return nil
}

// loadStdAST decodes stdASTBlob into stdASTMap exactly once.
func loadStdAST() {
	stdASTMu.Lock()
	defer stdASTMu.Unlock()
	if stdASTLoaded {
		return
	}
	stdASTLoaded = true
	if len(stdASTBlob) == 0 {
		return
	}
	zr, err := gzip.NewReader(bytes.NewReader(stdASTBlob))
	if err != nil {
		// blob 存在但讀不開：這不是「沒有 blob」的合法回退（nil 才是），
		// 而是建構產物損壞。與 validate 失敗同一待遇 —— 顯式失敗，不靜默
		// 退化成源碼解析（那會讓每次構建無聲變慢且無人察覺）。
		fmt.Fprintln(os.Stderr, "[no] ERROR: 內嵌 std AST blob 解壓失敗（損壞或格式錯誤）："+err.Error())
		fmt.Fprintln(os.Stderr, "[no]   修正：執行 `make gen`（或 `make no`）重新產生 blob。")
		os.Exit(1)
	}
	defer zr.Close()
	var blob StdASTBlob
	if err := gob.NewDecoder(zr).Decode(&blob); err != nil {
		fmt.Fprintln(os.Stderr, "[no] ERROR: 內嵌 std AST blob 解碼失敗（損壞或格式錯誤）："+err.Error())
		fmt.Fprintln(os.Stderr, "[no]   修正：執行 `make gen`（或 `make no`）重新產生 blob。")
		os.Exit(1)
	}
	// The blob must have been produced from THIS binary's baked signature
	// tables (Config) and from the SAME src/std content (StdKey). Empty stamps
	// are rejected too: skipping validation on an empty value is how a stale or
	// unconfigured blob used to be consumed unchecked.
	if err := validateStdASTBlob(blob); err != nil {
		fmt.Fprintln(os.Stderr, "[no] ERROR: 內嵌 std AST blob 與本二進位不一致（建構不一致）："+err.Error())
		fmt.Fprintln(os.Stderr, "[no]   意即 blob 的 AST 不等於建置路徑會產生的 AST：可能烤 blob 時未注入跨模組簽名表，或 src/std 在 blob 產生後被改動。")
		fmt.Fprintln(os.Stderr, "[no]   修正：執行 `make gen`（或 `make no`）重新產生 blob 與簽名表。")
		os.Exit(1)
	}
	// 路徑已隨 AST 走（Program.SourcePath / ModulePath），容器本身只剩 []byte。
	// 解一次 gob 取出 embed 路徑建索引；StdASTFor 仍每次重新解碼，保持
	// 「每次載入都是新樹」的語意。
	dec := make(map[string][]byte, len(blob.Mods))
	for _, raw := range blob.Mods {
		var cp parser.CachedProgram
		if err := gob.NewDecoder(bytes.NewReader(raw)).Decode(&cp); err != nil || cp.Prog == nil {
			// 外層解開了、內層條目卻解不開：blob 損壞或條目格式漂移。
			// 靜默 continue 會讓該模組此後每次載入都無聲退化成源碼解析
			//（歷史上「內層多 gzip 從未被解開」的整包靜默回退正是這類），
			// 與外層解碼失敗同一待遇 —— 顯式失敗。
			fmt.Fprintln(os.Stderr, "[no] ERROR: 內嵌 std AST blob 的模組條目解碼失敗（損壞或格式漂移）："+err.Error())
			fmt.Fprintln(os.Stderr, "[no]   修正：執行 `make gen`（或 `make no`）重新產生 blob。")
			os.Exit(1)
		}
		path := cp.Prog.SourcePath
		if path == "" {
			path = cp.Prog.ModulePath
		}
		if path != "" {
			dec[path] = raw
		}
	}
	stdASTMap = dec
}

// StdASTFor returns the baked std module Program for embedPath (e.g.
// "std/math.no"), deserializing it on demand. The second result is false when
// the module was not baked (or the blob is stale/undecodable), in which case
// the caller should parse from StdFS as before. Each call returns a FRESH
// decode, preserving the current "parse fresh per load" codegen semantics.
func StdASTFor(embedPath string) (*parser.Program, bool) {
	loadStdAST()
	stdASTMu.Lock()
	raw, ok := stdASTMap[embedPath]
	stdASTMu.Unlock()
	if !ok {
		return nil, false
	}
	var cp parser.CachedProgram
	if err := gob.NewDecoder(bytes.NewReader(raw)).Decode(&cp); err != nil || cp.Prog == nil {
		// 索引建好了、條目卻解不開：blob 損壞或條目格式漂移，顯式失敗。
		// map miss（模組沒烤進 blob）才是合法回退路徑。
		fmt.Fprintln(os.Stderr, "[no] ERROR: 內嵌 std AST blob 的模組條目解碼失敗（損壞或格式漂移）："+err.Error())
		fmt.Fprintln(os.Stderr, "[no]   修正：執行 `make gen`（或 `make no`）重新產生 blob。")
		os.Exit(1)
	}
	// The blob carries the syntax tree only, so the semantic views (`?T`
	// inference, index proofs, IdxLocalTypes) must be regenerated — with the
	// same configuration the generator baked it under. That configuration is
	// the baked signature tables, which loadStdAST has already proven this
	// binary would inject (the Config fingerprint check above).
	parser.BuildSemViews(cp.Prog, stdSemConfig(embedPath, bakedStdParseTables()))
	if os.Getenv("NOLANG_DEBUG_IT") != "" {
		fmt.Fprintf(os.Stderr, "[debug-it] StdASTFor HIT: %s\n", embedPath)
	}
	return cp.Prog, true
}

// BakeStdUnionAliasModules 掃描 fsys 下的每個 std 模組，回傳「宣告了 union 型別
// 別名的模組 → 別名清單」（ShortName → 別名，按原始碼順序）。
//
// 只給 genstdsig 用：把「哪幾個模組有 union 別名」變成執行期可查的表，讓
// CollectStdUnionAliases 不必為找 5 條別名而解析全部 119 個模組。值的內容仍由
// 執行期重新解析該模組得到（完整保真），這裡只提供「去哪找」的索引。
func BakeStdUnionAliasModules(fsys fs.FS) (map[string][]string, error) {
	out := make(map[string][]string)
	for _, info := range ListStdModules(fsys) {
		embedPath := "std/" + info.FullPath + ".no"
		source, err := fs.ReadFile(fsys, embedPath)
		if err != nil {
			continue
		}
		prog := parser.New(lexer.NewCached(embedPath, string(source))).ParseProgram()
		if prog == nil {
			// 產生器（genstdsig）專用診斷，不進 i18n catalog：這條路徑不在
			// 任何使用者指令的執行期上。
			return nil, fmt.Errorf("parse %s for union aliases: nil program", embedPath)
		}
		var names []string
		for _, stmt := range prog.Statements {
			if ta, ok := stmt.(*parser.TypeAlias); ok && ta.IsUnion() {
				names = append(names, ta.Name)
			}
		}
		if len(names) > 0 {
			out[info.ShortName] = names
		}
	}
	return out, nil
}

// BakeStdModuleExports 為 fsys 下的每個 std 模組烘焙「導出符號」表
// （FullPath → []ModuleExport）。
//
// 刻意呼叫**執行期同一個** parseModuleExportsFromSource（HIR 導出收集），而不是
// 另寫一份 AST 走查：烤出來的值因此與現算值逐字相同，不存在「生成器一套口徑、
// 執行期另一套」的漂移。src/std 改了而沒有重跑 `make gen` 時，StdSigKey 的
// 注入/比對會先失敗（見 stdsig_cache.go），不會靜默用舊表。
func BakeStdModuleExports(fsys fs.FS) (map[string][]ModuleExport, error) {
	out := make(map[string][]ModuleExport)
	for _, info := range ListStdModules(fsys) {
		embedPath := "std/" + info.FullPath + ".no"
		source, err := fs.ReadFile(fsys, embedPath)
		if err != nil {
			continue
		}
		out[info.FullPath] = parseModuleExportsFromSource(source)
	}
	return out, nil
}

// stdParseTables holds the parser inputs that shape a std module's parse.
// Lowering is NOT inference-free: buildMatchDesugar normalises an
// index-expression match subject (`parts[i]: { ok -> ... }`) into a synthetic
// `?elem` binding only when parser.isSafeIndexBase can resolve the base's
// container type, and that type comes from the injected cross-module signature
// tables. Parsing with a bare parser.New (no SetExternSignatures) therefore
// produces a DIFFERENT AST than the build path does for the same source.
type stdParseTables struct {
	FuncSigs     map[string][]string
	MethodSigs   map[string][]string
	StructFields map[string]map[string]string
	EnumVariants map[string][]string
}

// stdParseTablesFor collects the tables a std module body must be parsed with.
//
// CollectStdSigsFromFS is used rather than CollectStdModuleSignatures because
// the latter hard-fails when StdSigKey is unset, and genstdsig runs BEFORE the
// key exists (the Makefile injects it into the binary, not into the generator).
func stdParseTablesFor(fsys fs.FS) (stdParseTables, error) {
	funcEntries, methodEntries, structFields, _, _, enumVariants, err := CollectStdSigsFromFS(fsys)
	if err != nil {
		return stdParseTables{}, i18n.Errorf("j42y1qyx", "collect std signatures: %w", err)
	}
	// The parser's inference tables are RESULT-only (see parser.funcSignatures).
	t := stdParseTables{
		FuncSigs:     make(map[string][]string, len(funcEntries)),
		MethodSigs:   make(map[string][]string, len(methodEntries)),
		StructFields: structFields,
		EnumVariants: enumVariants,
	}
	for k, e := range funcEntries {
		t.FuncSigs[k] = e.Results
	}
	for k, e := range methodEntries {
		t.MethodSigs[k] = e.Results
	}
	return t, nil
}

// stdSemConfig is the parse configuration a std module body is parsed with.
// Both the generator (newStdModuleParser) and the Tier-0 rebuild (StdASTFor)
// go through it, so a configuration change cannot reach one and miss the other.
//
// 字段到 cfg 的映射不在本函数里：交给 parser.NewSemRebuildConfig（与 build、
// fmt / LSP 同一个构造点），因此给 parser 加输入时这里不会静默落后。
//
// CompilerSwitches 取零值是有意的：std 模块体不属于任何 package.noml，
// compiler.anonymous-fn-type 对它没有定义域。若将来 std 需要某个解析期开关，
// 必须在这里显式给值 —— 那也意味着**烤 blob 与重建两条路径同时**获得它。
func stdSemConfig(embedPath string, t stdParseTables) parser.SemRebuildConfig {
	return parser.NewSemRebuildConfig(filepath.Base(embedPath), parser.CompilerSwitches{}, parser.SigTableSet{
		FuncSigs:     t.FuncSigs,
		MethodSigs:   t.MethodSigs,
		StructFields: t.StructFields,
		EnumVariants: t.EnumVariants,
	})
}

// newStdModuleParser builds the parser for a std module body with the SAME
// configuration build.parseEmbeddedProgram uses, because StdASTFor replaces
// that call at build time. Keep the two in sync: the parse result (not just its
// diagnostics) depends on Filename, the cross-module signature tables and the
// enum variants.
//
// Shared with the blob/fresh-parse consistency test so a future divergence
// cannot be hidden by the test reproducing the same wrong configuration the
// generator used — which is exactly how the `parts[i]` regression slipped
// through: the old test compared a bare-parsed blob against a bare-parsed
// baseline, so both sides were missing the safe-index normalisation and agreed.
func newStdModuleParser(filename, source string, t stdParseTables) *parser.Parser {
	p := parser.New(lexer.NewCached(filename, source))
	stdSemConfig(filename, t).Apply(p)
	return p
}

// bakedStdParseTables projects the baked signature tables into the shape the
// parser consumes (result types only), once per process. It is the runtime
// counterpart of stdParseTablesFor, which reads the same tables off StdFS at
// bake time — the two must stay the same shape or a rebuilt std AST would
// diverge from the baked one.
func bakedStdParseTables() stdParseTables {
	bakedTablesOnce.Do(func() {
		t := stdParseTables{
			StructFields: embeddedStdStructFields,
			EnumVariants: embeddedStdEnumVariants,
		}
		if embeddedStdFuncSigs != nil {
			t.FuncSigs = make(map[string][]string, len(embeddedStdFuncSigs))
			for k, e := range embeddedStdFuncSigs {
				t.FuncSigs[k] = e.Results
			}
		}
		if embeddedStdMethodSigs != nil {
			t.MethodSigs = make(map[string][]string, len(embeddedStdMethodSigs))
			for k, e := range embeddedStdMethodSigs {
				t.MethodSigs[k] = e.Results
			}
		}
		bakedTables = t
	})
	return bakedTables
}

var (
	bakedTablesOnce sync.Once
	bakedTables     stdParseTables
)

// SerializeStdAST parses every std module under fsys and returns a StdASTBlob
// whose Mods is [][]byte — one gob-encoded parser.CachedProgram per module,
// each carrying its embed/import path on Program.SourcePath / ModulePath so the
// container needs no path → payload key. Mods is sorted by SourcePath for
// byte-reproducible output (the whole blob is gzipped once by genstdsig).
// No per-module gzip: StdASTFor gob-decodes the inner bytes directly, so a
// second gzip layer would be redundant — and it was a latent bug, because the
// inner gzip was never undone on decode, so the baked blob always failed to
// decode and the build silently fell back to parsing std from source.
//
// Every module goes through newStdModuleParser so the baked AST equals what the
// build path would have parsed. Skipping that configuration used to bake a
// silently different AST, because the only staleness key at the time covered
// src/std content, never the parser configuration. Concretely, std/txt.no's
// `txt.replace-n` was baked with `parts[i]` left as a bare element read, so
// `s = it` bound a `txt` where an option payload was expected and
// `u.replace-n('one', '1', 1)` returned "1one" instead of "1 two one"
// (test-std/src/txt.no: `replace-n limit 1` / `limit 2`).
func SerializeStdAST(fsys fs.FS) (*StdASTBlob, error) {
	known := ListStdModules(fsys)
	tables, err := stdParseTablesFor(fsys)
	if err != nil {
		return nil, i18n.Errorf("nh8jhhz7", "std AST: %w", err)
	}
	// Bake the src/std content hash with the SAME function the Makefile uses
	// for -key-only (checker.ComputeStdSigKeyFromFS wraps
	// computeStdSigKeyFromFS). Both runs read the same fsys, so a matching
	// blob.StdKey proves the blob and the injected checker.StdSigKey were
	// derived from identical std sources — even if only a function BODY moved
	// and Config therefore stayed put.
	stdKey, err := computeStdSigKeyFromFS(fsys)
	if err != nil {
		return nil, i18n.Errorf("nh8jhhz7", "std AST: %w", err)
	}
	blob := &StdASTBlob{StdKey: stdKey, Shape: parser.ASTShapeFingerprint(), Mods: make([][]byte, 0, len(known))}
	// 路徑隨 AST 走之後 Mods 不再有 Path 欄位；先攢 (path, bytes) 排好序再
	// 只留下 bytes，才能維持 blob 的位元組可重現性。
	type bakedMod struct {
		path string
		data []byte
	}
	baked := make([]bakedMod, 0, len(known))
	for _, info := range known {
		embedPath := "std/" + info.FullPath + ".no"
		source, err := fs.ReadFile(fsys, embedPath)
		if err != nil {
			return nil, i18n.Errorf("vgfb39et", "std AST: read %s: %w", embedPath, err)
		}
		p := newStdModuleParser(embedPath, string(source), tables)
		prog := p.ParseProgram()
		if len(p.Errors()) > 0 {
			return nil, i18n.Errorf("n51paa43", "std AST: parse %s failed: %v", embedPath, p.Errors())
		}
		// Read the configuration back OFF THE PARSER instead of recomputing it
		// from `tables`. `tables` is what we MEANT to inject; the parser holds
		// what was actually injected. Only the latter can detect
		// newStdModuleParser losing its SetExternSignatures call — the exact
		// regression that shipped the txt.replace-n bug. Every module is parsed
		// with the same configuration, so the first one's fingerprint is the
		// blob's.
		if blob.Config == "" {
			blob.Config = p.ExternSignatureFingerprint()
		}
		// 兩個隱式註解隨 AST 進 gob：實際 embed 路徑與模組導入路徑。std 兩者
		// 相同（"std/math.no"）；第三方 -ast.zip 則分別是 "remote.no" 與
		// "mypkg/remote"。消費端 loadStdAST 直接從载荷讀路徑建索引。
		prog.SourcePath = embedPath
		prog.ModulePath = embedPath
		cp := &parser.CachedProgram{Prog: prog}
		var raw bytes.Buffer
		if err := gob.NewEncoder(&raw).Encode(cp); err != nil {
			return nil, i18n.Errorf("50ztzqeo", "std AST: encode %s: %w", embedPath, err)
		}
		baked = append(baked, bakedMod{path: embedPath, data: raw.Bytes()})
	}
	// Sorted by path so the encoded blob is byte-reproducible run to run.
	sort.Slice(baked, func(i, j int) bool { return baked[i].path < baked[j].path })
	for _, m := range baked {
		blob.Mods = append(blob.Mods, m.data)
	}
	if blob.Config == "" {
		blob.Config = parser.ExternSignatureFingerprint(nil, nil, nil, nil)
	}
	return blob, nil
}
