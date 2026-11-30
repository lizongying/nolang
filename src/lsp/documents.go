package lsp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/lizongying/nolang/builtin"
	"github.com/lizongying/nolang/checker"
	nfmt "github.com/lizongying/nolang/fmt"
	"github.com/lizongying/nolang/lexer"
	pkg "github.com/lizongying/nolang/package"
	"github.com/lizongying/nolang/parser"
)

type DocumentManager struct {
	documents map[string]*TextDocument
	indices   map[string]*SymbolIndex
	mu        sync.RWMutex
	// sig 為所有文件解析提供跨模組簽名配置（與 `no fmt` 共用
	// build.FmtSigLoader；`no build` / `no vet` 走 preloadModuleSignatures，
	// 兩邊共用 SemRebuildConfig 契約）。ParseDocument 把 cfg、診斷、糖 AST
	// 一起發布到 parseSnapshots。
	sig *lspSigContext
	// parseSnapshots 是「一次 ParseDocument 的完整產出」。長期決策：即時診斷、
	// format 守門員與主動改寫都讀同一份結果（errs + cfg + ast），不再各自
	// parse 一次；改寫只碰 ast 的深拷貝，索引樹保持不變。
	// 由 m.mu 保護；內容發布後不再修改，讀取方可安全併讀。
	parseSnapshots map[string]*parseSnapshot
	// moduleCache caches parsed module files (std / local / dependency) keyed
	// by absolute path. std modules rarely change within a session, so this
	// avoids re-parsing the entire std library on every keystroke.
	moduleCache map[string]*moduleCacheEntry
	moduleMu    sync.Mutex
}

// moduleCacheEntry holds a parsed module program together with the file's
// modtime and source text at parse time, so the entry can be invalidated when
// the file changes on disk.
type moduleCacheEntry struct {
	modTime time.Time
	prog    *parser.Program
	source  string
}

// parseSnapshot 是一次 ParseDocument 的完整產出。text 記錄「這次解析讀到的
// 原始碼」，因為 didOpen/didChange 的解析是非同步的：存檔請求可能比它先到，
// 此時不能拿舊診斷去決定要不要格式化（ensureFormatSnapshot 會同步補跑一次
// 同一個 ParseDocument）。
type parseSnapshot struct {
	text string
	errs []string
	cfg  nfmt.ParseConfig
	ast  *parser.Program
}

func NewDocumentManager() *DocumentManager {
	return &DocumentManager{
		documents:      make(map[string]*TextDocument),
		indices:        make(map[string]*SymbolIndex),
		moduleCache:    make(map[string]*moduleCacheEntry),
		parseSnapshots: make(map[string]*parseSnapshot),
		sig:            newLSPSigContext(),
	}
}

// snapshotFor 回傳目前快取的解析結果（唯讀視圖，發布後不再修改）。
func (m *DocumentManager) snapshotFor(uri string) *parseSnapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.parseSnapshots[uri]
}

// invalidateParseSnapshots 在 package.noml / workspace.noml 變動時清掉診斷
// 快取；下一次 format 會重新解析，不會繼續用舊簽名表判定語義診斷。
func (m *DocumentManager) invalidateParseSnapshots() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.parseSnapshots = make(map[string]*parseSnapshot)
}

// parseModuleFile reads and parses a module .no file, caching the result by
// absolute path + modtime. This eliminates the per-keystroke re-parse of the
// whole std library that go-to-definition indexing previously performed.
func (m *DocumentManager) parseModuleFile(modFilePath string) (*parser.Program, string, error) {
	info, err := os.Stat(modFilePath)
	if err != nil {
		return nil, "", err
	}
	source, err := os.ReadFile(modFilePath)
	if err != nil {
		return nil, "", err
	}
	m.moduleMu.Lock()
	if e, ok := m.moduleCache[modFilePath]; ok && e.modTime.Equal(info.ModTime()) && e.source == string(source) {
		m.moduleMu.Unlock()
		return e.prog, e.source, nil
	}
	m.moduleMu.Unlock()

	l := lexer.New(string(source))
	p := parser.New(l)
	prog := p.ParseProgram()
	if len(p.Errors()) > 0 {
		return nil, "", fmt.Errorf("parse errors in module %s", modFilePath)
	}
	m.moduleMu.Lock()
	m.moduleCache[modFilePath] = &moduleCacheEntry{modTime: info.ModTime(), prog: prog, source: string(source)}
	m.moduleMu.Unlock()
	return prog, string(source), nil
}

// parseStdModuleFile parses a std module, preferring the Tier-0 std AST blob
// (checker.StdASTFor) over a fresh parse.
//
// The fallback is a BARE parser.New — no SetExternSignatures, no enum variants.
// Parsing is not inference-free: lowering's safe-index normalisation and match
// desugaring consult the injected cross-module tables, so that fallback produces
// a DIFFERENT AST than the build path for the same source (see checker.StdASTBlob
// for the shipped `txt.replace-n` bug that came from exactly that divergence).
// The blob is produced with build.parseEmbeddedProgram's configuration, so
// preferring it makes the indexed std symbols the ones the compiler actually
// compiles.
//
// The source text is still read from disk even on a Tier-0 hit: the caller needs
// the real path for symbol locations, and indexBuiltinComments scans the text.
func (m *DocumentManager) parseStdModuleFile(embedPath, modFilePath string) (*parser.Program, string, error) {
	info, err := os.Stat(modFilePath)
	if err != nil {
		return nil, "", err
	}
	source, err := os.ReadFile(modFilePath)
	if err != nil {
		return nil, "", err
	}
	m.moduleMu.Lock()
	if e, ok := m.moduleCache[modFilePath]; ok && e.modTime.Equal(info.ModTime()) && e.source == string(source) {
		m.moduleMu.Unlock()
		return e.prog, e.source, nil
	}
	m.moduleMu.Unlock()

	prog, ok := checker.StdASTFor(embedPath)
	if !ok {
		l := lexer.New(string(source))
		p := parser.New(l)
		prog = p.ParseProgram()
		if len(p.Errors()) > 0 {
			return nil, "", fmt.Errorf("parse errors in module %s", modFilePath)
		}
	}
	m.moduleMu.Lock()
	m.moduleCache[modFilePath] = &moduleCacheEntry{modTime: info.ModTime(), prog: prog, source: string(source)}
	m.moduleMu.Unlock()
	return prog, string(source), nil
}

func (m *DocumentManager) OpenDocument(uri string, text string) (*TextDocument, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if doc, ok := m.documents[uri]; ok {
		doc.Text = text
		doc.Item.Text = text
		doc.Item.Version++
		doc.Dirty = true
		return doc, nil
	}

	doc := &TextDocument{
		Item: TextDocumentItem{
			URI:        uri,
			LanguageID: "nolang",
			Version:    1,
			Text:       text,
		},
		Text:  text,
		Dirty: true,
	}

	m.documents[uri] = doc
	return doc, nil
}

func (m *DocumentManager) RemoveDocument(uri string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	delete(m.documents, uri)
	delete(m.indices, uri)
	delete(m.parseSnapshots, uri)

	return nil
}

func (m *DocumentManager) UpdateDocument(uri string, changes []TextDocumentContentChange, version int) (*TextDocument, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	doc, ok := m.documents[uri]
	if !ok {
		return nil, ErrDocumentNotFound
	}

	for _, change := range changes {
		if change.Range == nil {
			doc.Text = change.Text
		} else {
			m.applyContentChange(doc, change)
		}
	}

	doc.Item.Version = version
	doc.Dirty = true

	return doc, nil
}

func (m *DocumentManager) applyContentChange(doc *TextDocument, change TextDocumentContentChange) {
	lines := getLines(doc.Text)
	startLine := int(change.Range.Start.Line)
	startChar := int(change.Range.Start.Character)
	endLine := int(change.Range.End.Line)
	endChar := int(change.Range.End.Character)

	if startLine >= len(lines) {
		lines = append(lines, "")
	}

	before := ""
	if startLine < len(lines) {
		if startChar <= len(lines[startLine]) {
			before = lines[startLine][:startChar]
		} else {
			before = lines[startLine] + strings.Repeat(" ", startChar-len(lines[startLine]))
		}
	}

	after := ""
	if endLine < len(lines) {
		if endChar <= len(lines[endLine]) {
			after = lines[endLine][endChar:]
		}
	}

	newLine := before + change.Text + after

	newLines := make([]string, 0, len(lines)-(endLine-startLine)+1)
	newLines = append(newLines, lines[:startLine]...)
	newLines = append(newLines, newLine)
	if endLine+1 < len(lines) {
		newLines = append(newLines, lines[endLine+1:]...)
	}

	doc.Text = strings.Join(newLines, "\n")
}

func (m *DocumentManager) GetDocument(uri string) (*TextDocument, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	doc, ok := m.documents[uri]
	if !ok {
		return nil, ErrDocumentNotFound
	}

	return doc, nil
}

func (m *DocumentManager) GetAllDocuments() map[string]*TextDocument {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result := make(map[string]*TextDocument, len(m.documents))
	for k, v := range m.documents {
		result[k] = v
	}

	return result
}

func (m *DocumentManager) ParseDocument(uri string) (*parser.Program, []string, error) {
	// Snapshot the document's text and version under a brief read lock.
	// All heavy work (lex/parse, file IO, indexing) runs OUTSIDE the lock so
	// that concurrent readers (GetDocument/GetIndex) and other parses are not
	// blocked while a single keystroke re-parses the std library.
	m.mu.RLock()
	doc, ok := m.documents[uri]
	var text string
	var version int
	if ok {
		text = doc.Text
		version = doc.Item.Version
	}
	m.mu.RUnlock()
	if !ok {
		return nil, nil, ErrDocumentNotFound
	}

	l := lexer.New(text)
	p := parser.New(l)
	p.Filename = filenameFromURI(uri)
	cfg := m.sig.configFor(uri, text)
	// S4：LSP 主解析改读**糖 AST**（SkipLowering，完全不降糖），与另外两个
	// 消费方同一形态——fmt/api.go 的 formatProgramWithLoopStyle 与
	// cmd/no/main.go 的 parseProgramForFmt 都已是 SkipLowering。三者读同一棵
	// 树，才不会在「谁看得见 match 臂」这类问题上互相漂移。
	//
	// 在此之前这里是两个局部 skip 旗标（SkipUnwrapLowering +
	// SkipSafeIndexLowering，§4.3（2026-10-17）已刪除，糖形態是唯一非編譯形態），它们恰好保留 surface AST 只是因为「这两处降糖
	// 会把 `v ?= expr` 改写成不可再解析的 __unwrap_N 區塊，format-on-save 会把它們
	// 寫回使用者源碼」。SkipLowering 是同一动机的全集：糖节点全部存活，formatter 原样渲染。
	p.SkipLowering = true
	// 注入跨模組簽名（std 內嵌表 + use/# 指向的本地模組 + EnumVariants），
	// 與 build.astParseConfig / no fmt 的 FmtSigLoader 同一份協定。
	// cfg.Apply 會寫回 p.Filename（同值）與 AllowAnonymousFnType（原本即
	// 為 false），故診斷文字與降糖診斷行為不變；formatter 之後讀的
	// program.Sem.ExternFuncSigs 也從「只有 std」變成完整視野。
	cfg.Apply(p)
	ast := p.ParseProgram()

	errs := p.Errors()

	// `?=` 的診斷（`lowerUnwrapAssign` 發出，例如「所在函式沒有 option 型別的結果參數」）
	// 只有在**啟用** UnwrapAssign lowering 時才會產生；而 LSP 主解析現在整把 SkipLowering
	// 撐著（見上面的說明）。因此另外跑一次純診斷解析，把這批錯誤補回來。只在文件真的
	// 出現 `?=` 時才跑，避免每次擊鍵多一次完整解析。
	if ast != nil {
		seen := make(map[string]bool, len(errs))
		for _, e := range errs {
			seen[e] = true
		}
		errs = append(errs, collectUnwrapLoweringErrors(text, filenameFromURI(uri), cfg, seen)...)
	}

	// Rebuild symbol index
	index := NewSymbolIndex(uri, version)
	index.AddBuiltinSymbols()

	// Pre-populate auto-imported module exports (e.g., pi/e from std/math)
	// before the AST walk, so user-defined vars in main take precedence.
	if ast != nil {
		moduleNames := checker.GetStdModuleShortNames()
		for _, stmt := range ast.Statements {
			if use, ok := stmt.(*parser.UseStatement); ok {
				short := use.Path
				if idx := strings.LastIndex(short, "/"); idx >= 0 {
					short = short[idx+1:]
				}
				moduleNames = append(moduleNames, short)
			}
		}
		exports := checker.GetModuleExports(moduleNames)
		for _, ex := range exports {
			if ex.Value != "" {
				// Use the actual type from the module's type annotation
				// (e.g. "u64" for BLAKE2B-MASK), falling back to "i64"
				// for integer constants without explicit type.
				constType := ex.Type
				if constType == "" {
					constType = "i64"
				}
				index.symbols[ex.Name] = &IndexEntry{
					Name:  ex.Name,
					Kind:  SymbolKindConstant,
					Type:  constType,
					Value: ex.Value,
				}
				// Don't overwrite definitions — the module indexing loop below
				// provides proper Location info for go-to-definition.
				if _, exists := index.definitions[ex.Name]; !exists {
					index.definitions[ex.Name] = index.symbols[ex.Name]
				}
			} else {
				fnEntry := &IndexEntry{
					Name: ex.Name,
					Kind: SymbolKindFunction,
					Type: "fn",
				}
				// AddBuiltinSymbols 先註冊了內建函式的完整簽名（Params /
				// ResultParams / Doc）。若同名內建已存在，保留其簽名資訊，
				// 否則 `size ?= fstat-size(.fd)` 等 ?= 賦值的型別推導會退化
				// 為 "call fstat-size" 佔位符。
				if existing, ok := index.functions[ex.Name]; ok && existing != nil {
					fnEntry.Type = existing.Type
					fnEntry.Params = existing.Params
					fnEntry.ResultParams = existing.ResultParams
					fnEntry.Doc = existing.Doc
					fnEntry.Value = existing.Value
				}
				index.functions[ex.Name] = fnEntry
				if _, exists := index.definitions[ex.Name]; !exists {
					index.definitions[ex.Name] = fnEntry
				}
			}
		}

		// Index auto-imported std module files with location info for go-to-definition.
		// Module parses are cached by path+modtime (see parseStdModuleFile), so the
		// std library is only parsed once per session, not on every keystroke — and
		// on a Tier-0 hit it is not parsed at all.
		for _, full := range checker.GetStdModules() {
			modFilePath := checker.ResolveStdModulePath(full)
			if modFilePath == "" {
				continue
			}
			modProg, source, err := m.parseStdModuleFile("std/"+full+".no", modFilePath)
			if err != nil || modProg == nil {
				continue
			}
			if absPath, err := filepath.Abs(modFilePath); err == nil {
				modURI := "file://" + absPath
				// Scan for comment-only built-in function declarations FIRST,
				// so that built-in functions like `read`/`write` get their
				// comment declaration location before any struct method
				// (e.g. `file.read`) registers the same short name.
				m.indexBuiltinComments(index, string(source), modURI, checker.ModuleShortName(full))
				for _, ms := range modProg.Statements {
					m.indexModuleStatement(index, ms, modURI)
				}
			}
		}

		// Index local module imports for go-to-definition
		for _, stmt := range ast.Statements {
			if use, ok := stmt.(*parser.UseStatement); ok && (use.CurrentPackage || strings.HasPrefix(use.Path, "/")) {
				relPath := strings.TrimPrefix(use.Path, "/")
				modFilePath := m.resolveLocalModuleFile(relPath, uri)
				if use.CurrentPackage {
					modFilePath = m.resolveCurrentPackageModuleFile(use.Path, uri)
				}
				if _, err := os.Stat(modFilePath); err != nil {
					continue
				}
				modProg, _, err := m.parseModuleFile(modFilePath)
				if err != nil || modProg == nil {
					continue
				}
				modURI := "file://" + modFilePath
				for _, ms := range modProg.Statements {
					m.indexModuleStatement(index, ms, modURI)
				}
			}
		}

		// Index dependency-based module imports (e.g., github.com/org/repo/...)
		for _, stmt := range ast.Statements {
			if use, ok := stmt.(*parser.UseStatement); ok {
				if use.CurrentPackage || strings.HasPrefix(use.Path, "/") || strings.HasPrefix(use.Path, "std/") || use.Path == "std" {
					continue // handled by current-package / local / std module indexing
				}
				modFilePath := m.resolveDependencyModuleFile(use.Path, uri)
				if modFilePath == "" {
					continue
				}
				if _, err := os.Stat(modFilePath); err != nil {
					continue
				}
				modProg, _, err := m.parseModuleFile(modFilePath)
				if err != nil || modProg == nil {
					continue
				}
				modURI := "file://" + modFilePath
				for _, ms := range modProg.Statements {
					m.indexModuleStatement(index, ms, modURI)
				}
			}
		}

		// Index ExportStatement symbols for go-to-definition
		// e.g. "@ mypkg/src/utils.greet a" resolves the alias "a" and function "greet"
		// to the definition in src/utils.no
		for _, stmt := range ast.Statements {
			if export, ok := stmt.(*parser.ExportStatement); ok && export.Path != "" && export.Function != "" {
				relPath := strings.TrimPrefix(export.Path, "/")
				targetFilePath := m.resolveLocalModuleFile(relPath, uri)
				if export.CurrentPackage {
					targetFilePath = m.resolveCurrentPackageModuleFile(export.Path, uri)
				}
				if _, err := os.Stat(targetFilePath); err != nil {
					continue
				}
				targetProg, _, err := m.parseModuleFile(targetFilePath)
				if err != nil || targetProg == nil {
					continue
				}
				targetURI := "file://" + targetFilePath

				for _, ts := range targetProg.Statements {
					var name string
					var token any

					switch s := ts.(type) {
					case *parser.FunctionDefinition:
						if s.Name == export.Function {
							name = s.Name
							token = s.Token
						}
					case *parser.LetStatement:
						if s.Name != nil && s.Name.Value == export.Function {
							if _, ok := s.Value.(*parser.FunctionLiteral); ok {
								name = s.Name.Value
								token = s.Name.Token
							}
						}
					}

					if name == "" {
						continue
					}

					var line, column int
					switch t := token.(type) {
					case lexer.Token:
						line = t.Line
						column = t.Column
					default:
						continue
					}

					loc := Location{
						URI: targetURI,
						Range: Range{
							Start: Position{Line: uint32(line - 1), Character: uint32(column - 1)},
							End:   Position{Line: uint32(line - 1), Character: uint32(column - 1 + len(name))},
						},
					}
					entry := &IndexEntry{
						Name:     export.Function,
						Kind:     CompletionItemKindFunction,
						Type:     "fn",
						Location: loc,
					}
					index.functions[export.Function] = entry
					index.definitions[export.Function] = entry

					// Also index the alias so clicking on it navigates to the target
					if export.Alias != "" {
						aliasEntry := *entry
						aliasEntry.Name = export.Alias
						index.functions[export.Alias] = &aliasEntry
						index.definitions[export.Alias] = &aliasEntry
					}
					break
				}
			}
		}

		// Register aliases for imported functions so that e.g.
		// "# path.fn as alias" creates an index entry for "alias".
		for _, stmt := range ast.Statements {
			if use, ok := stmt.(*parser.UseStatement); ok && use.Function != "" && use.Alias != "" {
				if entry, ok := index.functions[use.Function]; ok {
					aliasEntry := *entry
					aliasEntry.Name = use.Alias
					index.functions[use.Alias] = &aliasEntry
					index.definitions[use.Alias] = &aliasEntry
				}
			}
		}

		walker := NewASTWalker(index, &TextDocument{Item: TextDocumentItem{URI: uri}}, ast)
		walker.Walk()
	}
	// Publish results under a brief write lock. We only touch the maps here;
	// the heavy parse/index work above ran without holding m.mu.
	m.mu.Lock()
	if d, ok := m.documents[uri]; ok {
		if len(errs) == 0 {
			d.AST = ast
		}
		d.Dirty = len(errs) > 0
	}
	// 診斷、注入配置、糖 AST 一起發布：format-on-save 直接消費這份快照，
	// 不再另起一次 parse（也就不再有「即時診斷」與「格式閘門」兩套錯誤集合）。
	// text 必須是本次解析實際讀到的文字，而不是發布當下的 doc.Text。
	m.parseSnapshots[uri] = &parseSnapshot{text: text, errs: errs, cfg: cfg, ast: ast}
	m.indices[uri] = index
	m.mu.Unlock()

	return ast, errs, nil
}

func (m *DocumentManager) GetIndex(uri string) *SymbolIndex {
	m.mu.RLock()
	defer m.mu.RUnlock()

	idx, ok := m.indices[uri]
	if !ok {
		return nil
	}
	return idx
}

func (m *DocumentManager) IsDirty(uri string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()

	doc, ok := m.documents[uri]
	if !ok {
		return false
	}

	return doc.Dirty
}

var ErrDocumentNotFound = errors.New("document not found")

// resolveCurrentPackageModuleFile 解析 `@/mod` / `#/mod`：`mod` 相對於含 docURI
// 的 package.noml 目錄；沒有 package 時由 ResolveCurrentPackageModule 退到
// workspace 根。與 resolveLocalModuleFile（舊 `/mod`）行走不同基準。
func (m *DocumentManager) resolveCurrentPackageModuleFile(relPath, docURI string) string {
	docPath := strings.TrimPrefix(docURI, "file://")
	return pkg.ResolveCurrentPackageModule(docPath, "", relPath)
}

// resolveLocalModuleFile resolves a local module relative path (no leading /)
// to an absolute file path by searching for the project root (package.noml).
func (m *DocumentManager) resolveLocalModuleFile(relPath, docURI string) string {
	// Extract document directory from URI (file:///path/to/file.no)
	docPath := strings.TrimPrefix(docURI, "file://")
	docDir := filepath.Dir(docPath)

	// 優先向上搜尋 workspace.noml，以 workspace 根目錄為導入基準
	wsRoot := docDir
	for {
		wsCandidate := filepath.Join(wsRoot, pkg.WorkspaceFileName)
		if _, err := os.Stat(wsCandidate); err == nil {
			return filepath.Join(wsRoot, relPath) + ".no"
		}
		parent := filepath.Dir(wsRoot)
		if parent == wsRoot {
			break
		}
		wsRoot = parent
	}

	// 沒有 workspace.noml，向上搜尋 package.noml 作為包根目錄
	root := docDir
	for {
		candidate := filepath.Join(root, pkg.PackageManifestName)
		if _, err := os.Stat(candidate); err == nil {
			return filepath.Join(root, relPath) + ".no"
		}
		parent := filepath.Dir(root)
		if parent == root {
			break
		}
		root = parent
	}

	// Fallback: relative to document directory
	return filepath.Join(docDir, relPath) + ".no"
}

// resolveDependencyModuleFile resolves a dependency-based module import path
// (e.g., "github.com/org/repo/pkg/module") to an absolute .no file path.
func (m *DocumentManager) resolveDependencyModuleFile(usePath, docURI string) string {
	// Extract document directory from URI
	docPath := strings.TrimPrefix(docURI, "file://")
	docDir := filepath.Dir(docPath)

	// Load Package from the document's project root
	pkg, _ := pkg.LoadPackage(docDir)
	if pkg == nil {
		return ""
	}

	// Check if this path matches a dependency
	modPath, err := pkg.ResolveDependencyModule(usePath)
	if err != nil || modPath == "" {
		return ""
	}
	return modPath
}

// indexModuleStatement adds a FunctionDefinition or function-typed LetStatement
// from a module file into the symbol index for go-to-definition support.
func (m *DocumentManager) indexModuleStatement(index *SymbolIndex, stmt parser.Statement, modURI string) {
	var name string
	var token any
	var params []ParamInfo
	var resultParams []ParamInfo
	var isVariadic bool
	var doc string

	switch s := stmt.(type) {
	case *parser.FunctionDefinition:
		name = s.Name
		token = s.Token
		isVariadic = s.IsVariadic
		doc = extractDocComment(&s.CommentedNode)
		params = buildParamInfos(s.Parameters, isVariadic)
		resultParams = buildParamInfos(s.Results, false)
	case *parser.LetStatement:
		if s.Name != nil {
			if funcLit, ok := s.Value.(*parser.FunctionLiteral); ok {
				name = s.Name.Value
				token = s.Name.Token
				isVariadic = funcLit.IsVariadic
				doc = extractDocComment(&s.CommentedNode)
				params = buildParamInfos(funcLit.Parameters, isVariadic)
				resultParams = buildParamInfos(funcLit.Results, false)
			} else {
				// Regular variable/constant: index with location info so
				// go-to-definition works for module-level constants.
				typeStr := ""
				if s.Type != nil {
					typeStr = s.Type.String()
				}
				loc := Location{
					URI: modURI,
					Range: Range{
						Start: Position{Line: uint32(s.Name.Token.Line - 1), Character: uint32(s.Name.Token.Column - 1)},
						End:   Position{Line: uint32(s.Name.Token.Line - 1), Character: uint32(s.Name.Token.Column - 1 + len(s.Name.Value))},
					},
				}
				entry := &IndexEntry{
					Name:     s.Name.Value,
					Kind:     SymbolKindConstant,
					Type:     typeStr,
					Location: loc,
					Doc:      extractDocComment(&s.CommentedNode),
				}
				// Only add if not already defined with location info
				if existing, exists := index.definitions[s.Name.Value]; !exists || existing.Location.URI == "" {
					index.symbols[s.Name.Value] = entry
					index.definitions[s.Name.Value] = entry
				}
				return
			}
		} else {
			return
		}
	case *parser.ExternStatement:
		if s.Name == nil {
			return
		}
		name = s.Name.Value
		token = s.Token
		doc = extractDocComment(&s.CommentedNode)
		params = buildParamInfos(s.Parameters, false)
		resultParams = buildParamInfos(s.Results, false)
	default:
		return
	}

	// Keep built-in declarations (registered by indexBuiltinComments for
	// #{buildin} / comment-form declarations in std modules) authoritative:
	// a real function definition that merely re-declares a built-in stub in a
	// declaration-only std file must not clobber the built-in symbol entry.
	if existing, ok := index.definitions[name]; ok && existing.IsBuiltin {
		return
	}

	var line, column int
	switch t := token.(type) {
	case lexer.Token:
		line = t.Line
		column = t.Column
	default:
		return
	}

	entry := newFunctionEntry(name, modURI, "", doc, line, column, params, resultParams)
	index.functions[name] = entry
	index.definitions[name] = entry
	// Per the language spec (docs/docs/lang/module.md), only print/eprint/format
	// are exempt from module prefix. All other module-level functions and struct
	// methods must be called with a module prefix (e.g. fs.read) or via a
	// receiver instance (e.g. f.read()). Therefore, short names for dotted
	// methods (file.read → "read", tar.read → "read") are NOT registered —
	// they only cause ambiguity and conflicts across modules.
	// Built-in comment declarations (indexBuiltinComments) handle registering
	// the plain name for built-in functions that are called within the same
	// module file (e.g. read() inside fs.no's file.read method body).
}

// indexBuiltinComments scans raw source text for comment-only built-in function
// declarations (lines like `; write = (fd fd, data str, n i64) (written i64) { }`)
// and adds them to the symbol index with location info, so that go-to-definition
// on a built-in function jumps to its comment declaration in the std library.
//
// Without this, built-in functions added via AddBuiltinSymbols have empty Location
// fields, and go-to-definition does nothing.
func (m *DocumentManager) indexBuiltinComments(index *SymbolIndex, source, modURI, modShortName string) {
	// Build a set of known built-in function names (global, non-method).
	builtinNames := make(map[string]bool)
	for _, b := range builtin.BuiltinMethodList {
		// Skip type methods (e.g. "str.len", "[]byte.clear")
		if strings.Contains(b.MethodName, ".") {
			continue
		}
		builtinNames[b.MethodName] = true
	}

	lines := strings.Split(source, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		// Skip annotation-only lines (e.g. #{buildin=NAME}); the following
		// `NAME = (params) (results) { }` line carries the actual declaration.
		if strings.HasPrefix(trimmed, "#{") {
			continue
		}
		// Comment-form declarations start with ';'; strip it so the signature
		// body parses identically to a real (non-comment) declaration.
		content := trimmed
		if strings.HasPrefix(content, ";") {
			content = strings.TrimSpace(content[1:])
		}
		// Look for pattern: NAME = ( ...  — a function signature
		eqIdx := strings.Index(content, " = (")
		if eqIdx <= 0 {
			continue
		}
		name := content[:eqIdx]
		// Validate the name: must be alphanumeric with hyphens
		if !isValidIdent(name) {
			continue
		}
		// Only index if this is a known built-in function
		if !builtinNames[name] {
			continue
		}
		// If a real (non-builtin) definition with the SAME name already exists
		// (e.g. a user-defined `write` with a body), don't overwrite it — the
		// real implementation takes priority over the declaration stub.
		existing, exists := index.definitions[name]
		if exists && existing.Name == name && existing.Location.URI != "" && !existing.IsBuiltin {
			continue // real definition with same name, don't overwrite
		}

		loc := Location{
			URI: modURI,
			Range: Range{
				Start: Position{Line: uint32(i), Character: 0},
				End:   Position{Line: uint32(i), Character: uint32(len(line))},
			},
		}
		// Carry over the built-in's authoritative signature. AddBuiltinSymbols
		// populates index.functions but NOT index.definitions, so `existing`
		// alone is often nil here. Without the fallback, option-return builtins
		// (stat-size / fstat-size / file-size) lose their folded `?T` result
		// type and `size ?= fstat-size(.fd)` degrades to a "call fstat-size"
		// placeholder (and hover shows "build-in" instead of the signature).
		src := existing
		if fn, ok := index.functions[name]; ok && fn != nil && fn.Type != "" {
			src = fn
		}
		entry := &IndexEntry{
			Name:      name,
			Kind:      SymbolKindFunction,
			Location:  loc,
			IsBuiltin: true,
		}
		if src != nil {
			entry.Type = src.Type
			entry.Params = src.Params
			entry.ResultParams = src.ResultParams
			entry.Doc = src.Doc
			entry.Value = src.Value
		}
		if entry.Type == "" {
			entry.Type = "build-in"
		}
		index.functions[name] = entry
		index.definitions[name] = entry
		// Also store under the module-qualified name (e.g. "fs.read") so that
		// module-aware go-to-definition can resolve `fs.read` directly.
		if modShortName != "" {
			qualifiedName := modShortName + "." + name
			index.functions[qualifiedName] = entry
			index.definitions[qualifiedName] = entry
		}
	}
}

// isValidIdent checks if a string is a valid Nolang identifier
// (alphanumeric with hyphens, starting with a letter).
func isValidIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, c := range s {
		if c == '-' {
			continue
		}
		if c >= 'a' && c <= 'z' {
			continue
		}
		if c >= 'A' && c <= 'Z' {
			continue
		}
		if i > 0 && c >= '0' && c <= '9' {
			continue
		}
		return false
	}
	return true
}

// filenameFromURI extracts the base filename from a file:// URI.
func filenameFromURI(uri string) string {
	// Strip "file://" prefix
	path := strings.TrimPrefix(uri, "file://")
	return filepath.Base(path)
}

// collectUnwrapLoweringErrors 以「啟用 UnwrapAssign lowering」的方式重新解析一次，
// 只為收集 `?=` 相關診斷；回傳的 AST 一律丟棄，絕不能拿來覆蓋 doc.AST。
//
// 背景：LSP 主解析走糖形態（parser.SkipLowering=true，§4.3 已刪除 SkipUnwrapLowering
// 旗標）——doc.AST 會被 format-on-save 直接渲染回源碼（server.go formatNolangCode），
// 而 lowering 展開的 __unwrap_N 區塊不可再解析，寫回即損壞檔案。代價是 lowerUnwrapAssign
// 裡的檢查
// （「`?=` 只能用在有 option 型別結果參數的函式內」等）完全不會執行，編輯器看不到
// 這些錯誤，使用者只能在 `no build` 時才發現。
//
// seen 由呼叫端傳入已回報過的錯誤字串，避免與主解析的診斷重複。
func collectUnwrapLoweringErrors(text, filename string, cfg nfmt.ParseConfig, seen map[string]bool) []string {
	if !strings.Contains(text, "?=") {
		return nil
	}
	l := lexer.New(text)
	p := parser.New(l)
	p.Filename = filename
	// 這棵診斷樹必須與主解析看到同一組簽名，否則 `?=` 的 option 結果
	// 判斷（依賴函式結果型別）會與 format-on-save 的 AST 互相漂移。
	cfg.Apply(p)
	_ = p.ParseProgram()

	var extra []string
	for _, e := range p.Errors() {
		if seen[e] {
			continue
		}
		seen[e] = true
		extra = append(extra, e)
	}
	return extra
}
