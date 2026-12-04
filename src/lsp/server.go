package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/lizongying/nolang/checker"
	nolangfmt "github.com/lizongying/nolang/fmt"
	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/i18n/catalog"
	"github.com/lizongying/nolang/parser"
	"go.lsp.dev/jsonrpc2"
)

type Server struct {
	conn         jsonrpc2.Conn
	documents    *DocumentManager
	shutdown     bool
	mu           sync.RWMutex
	capabilities ServerCapabilities
	// projectDirs is where `locales/<tag>.noml` overrides are looked up. It is
	// fixed at construction so a client-supplied locale in `initialize` can be
	// resolved against exactly the same search list the process used at
	// startup — otherwise "the editor says zh-CN" and "the project ships
	// locales/zh-cn.noml" could disagree about which file wins.
	projectDirs []string
	// fmtCfg 是 format-on-save 的行為開關，預設與 CLI `no fmt` 一致（見
	// fmt_config.go）。客戶端可在 initialize 或 didChangeConfiguration 覆寫。
	fmtCfg *fmtConfigState
}

func NewServer() *Server {
	return &Server{
		documents:   NewDocumentManager(),
		shutdown:    false,
		projectDirs: catalog.ProjectDirs(),
		fmtCfg:      newFmtConfigState(),
		capabilities: ServerCapabilities{
			TextDocumentSync: &TextDocumentSyncOptions{
				OpenClose:         true,
				Change:            TextDocumentSyncKindFull,
				WillSave:          true,
				WillSaveWaitUntil: true,
				Save: &SaveOptions{
					IncludeText: true,
				},
			},
			CompletionProvider: &CompletionOptions{
				ResolveProvider:   true,
				TriggerCharacters: []string{".", ":", "=", "@", "/"},
			},
			SignatureHelpProvider: &SignatureHelpOptions{
				TriggerCharacters: []string{"(", ","},
			},
			HoverProvider:              true,
			DefinitionProvider:         true,
			ReferencesProvider:         true,
			DocumentHighlightProvider:  true,
			DocumentSymbolProvider:     true,
			WorkspaceSymbolProvider:    true,
			DocumentFormattingProvider: true,
			FoldingRangeProvider:       true,
			RenameProvider:             true,
			CodeActionProvider:         true,
			SemanticTokensProvider: &SemanticTokensOptions{
				Legend: GetSemanticTokensLegend(),
				Full:   true,
			},
		},
	}
}

func (s *Server) sendNotification(method string, params any) error {
	return s.conn.Notify(context.Background(), method, params)
}

func (s *Server) publishDiagnostics(uri string, diagnostics []Diagnostic) error {
	return s.sendNotification("textDocument/publishDiagnostics", PublishDiagnosticsParams{
		URI:         uri,
		Diagnostics: diagnostics,
	})
}

func (s *Server) handleInitialize(params InitializeParams) (any, error) {
	s.mu.Lock()
	s.shutdown = false
	s.mu.Unlock()

	// 客戶端可在 initializationOptions 裡覆寫格式化開關；未提供時保留
	// DefaultFmtConfig（與 CLI 一致的主動改寫）。
	s.fmtCfg.apply(params.InitializationOptions)

	// The client's locale outranks the machine's. An editor that runs in
	// English while $LANG is zh_CN would otherwise get Chinese diagnostics and
	// Chinese hover text inside an English UI, which reads as a bug in the
	// editor rather than a language setting. Precedence is therefore
	// initialize.locale > NOLANG_LANG > compiler.lang > LC_ALL > LANG > en, and an
	// empty locale means "no opinion" — the startup resolution stands. Because
	// a client locale is explicit here, it also outranks the project default
	// that startup may have picked up from package.noml.
	//
	// This must happen before any diagnostic is built: the checker translates
	// when it constructs a message, not when it renders one.
	if params.Locale != "" {
		if err := catalog.Init(catalog.Options{
			Lang:        params.Locale,
			LangSet:     true,
			ProjectDirs: s.projectDirs,
			Warn:        func(msg string) { log.Printf("i18n: %s", msg) },
		}); err != nil {
			log.Printf("i18n: %v", err)
		}
	}

	return InitializeResult{
		Capabilities: s.capabilities,
		ServerInfo: &ServerInfo{
			Name:    "lsp",
			Version: "0.2.0",
		},
	}, nil
}

func (s *Server) handleShutdown() (any, error) {
	s.mu.Lock()
	s.shutdown = true
	s.mu.Unlock()
	return nil, nil
}

func (s *Server) handleExit() (any, error) {
	s.mu.RLock()
	shutdown := s.shutdown
	s.mu.RUnlock()
	if shutdown {
		os.Exit(0)
	}
	os.Exit(1)
	return nil, nil
}

func (s *Server) handleTextDocumentDidOpen(params DidOpenTextDocumentParams) (any, error) {
	_, err := s.documents.OpenDocument(params.TextDocument.URI, params.TextDocument.Text)
	if err != nil {
		return nil, err
	}

	go func() {
		ast, parseErrors, err := s.documents.ParseDocument(params.TextDocument.URI)
		if err != nil {
			log.Printf("Error parsing document: %v", err)
		}

		s.publishDocumentDiagnostics(params.TextDocument.URI, parseErrors, ast)
	}()

	return nil, nil
}

func (s *Server) publishDocumentDiagnostics(uri string, parseErrors []string, ast any) {
	var diagnostics []Diagnostic

	for _, errMsg := range parseErrors {
		diagnostic := s.parseErrorToDiagnostic(errMsg)
		diagnostics = append(diagnostics, diagnostic)
	}

	if ast != nil {
		prog, ok := ast.(*parser.Program)
		if ok && prog != nil {
			docPath := strings.TrimPrefix(uri, "file://")
			docDir := filepath.Dir(docPath)

			// Run all lints via shared entry point — same code path as
			// `no vet` and `nolang-lsp vet`. Eliminates the ~300 lines of
			// duplicated Validate* + Diagnostic construction that was here
			// before (and had duplicate calls to ValidateUninitOutputParams
			// and ValidateInterfaceImplementation).
			lints := checker.RunAllLints(prog, checker.LintOptions{
				SourcePath:      docPath,
				RootDir:         docDir,
				LightweightMode: true,
			})
			for _, l := range lints {
				endChar := uint32(l.Column)
				if l.EndColumn > 0 {
					endChar = uint32(l.EndColumn - 1)
				}
				var sev int
				var tags []DiagnosticTag
				var code any
				switch l.Severity {
				case checker.LintError:
					sev = DiagnosticSeverityError
				case checker.LintWarning:
					sev = DiagnosticSeverityWarning
				case checker.LintHint:
					sev = DiagnosticSeverityHint
					// Unused variables carry the Unnecessary tag for IDE
					// strikethrough; RunAllLints marks them as "hint" +
					// source "nolang-lint" with message containing
					// "is defined but never used".
					if strings.Contains(l.Message, "is defined but never used") {
						tags = []DiagnosticTag{DiagnosticTagUnnecessary}
					}
				}
				// 有號整數相減溢出提示帶固定 Code，供 code action 識別並提供
				// 「插入 #{overflow = wrap|clamp0}」quickfix。
				if l.Source == "nolang-overflow" {
					code = "overflow-wrap"
				}
				// 無效 overflow 註解（管轄陳述不含整數運算）帶固定 Code，供 code action
				// 識別並提供「移除 #{overflow}」quickfix。
				if l.Source == "nolang-overflow-ineffective" {
					code = "overflow-ineffective"
				}
				diagnostics = append(diagnostics, Diagnostic{
					Range: Range{
						Start: Position{Line: uint32(l.Line - 1), Character: uint32(l.Column - 1)},
						End:   Position{Line: uint32(l.Line - 1), Character: endChar},
					},
					Severity:           sev,
					Code:               code,
					Source:             l.Source,
					Tags:               tags,
					Message:            l.Message,
					Fixes:              l.Fixes,
					RelatedInformation: relatedFromFixes(l.Fixes, uri, l),
				})
			}
		}
	}

	if err := s.publishDiagnostics(uri, diagnostics); err != nil {
		log.Printf("Error publishing diagnostics: %v", err)
	}
}

// relatedFromFixes 把診斷的修復建議轉成 LSP RelatedInformation（次級資訊），
// 編輯器內可於診斷下方看到可套用代碼片段。
func relatedFromFixes(fixes []parser.DiagnosticFix, uri string, l checker.LintResult) []DiagnosticRelatedInformation {
	if len(fixes) == 0 {
		return nil
	}
	startCh := uint32(l.Column - 1)
	endCh := uint32(l.EndColumn - 1)
	if l.EndColumn <= 0 {
		endCh = startCh
	}
	var out []DiagnosticRelatedInformation
	for _, f := range fixes {
		msg := f.Description
		if f.Snippet != "" {
			if msg != "" {
				msg += "\n"
			}
			msg += f.Snippet
		}
		out = append(out, DiagnosticRelatedInformation{
			Location: Location{
				URI: uri,
				Range: Range{
					Start: Position{Line: uint32(l.Line - 1), Character: startCh},
					End:   Position{Line: uint32(l.Line - 1), Character: endCh},
				},
			},
			Message: msg,
		})
	}
	return out
}

// parseErrorToDiagnostic converts a parser diagnostic string
// ("[filename:]line L, column M: [CODE] message") into an LSP error diagnostic.
//
// The string is taken APART rather than dumped into Message: the position goes
// to Range, the code to Code, and only the human text stays in Message. Keeping
// the whole string rendered as "line 3, column 10: [E_GENERAL] …" in the editor
// — the position printed twice (once by the editor's own gutter, once in the
// prose) and the code glued into the sentence.
func (s *Server) parseErrorToDiagnostic(errMsg string) Diagnostic {
	var diagnostic Diagnostic
	diagnostic.Source = "nolang-parser"
	// parser.Diagnostic.Error() 在 Filename 非空時輸出 "fs.no:line 789, column 10: ..."。
	// 直接對整串做 Sscanf("line %d, column %d:") 會因為開頭的檔名前綴而匹配失敗，
	// 行/列保持 0 → 所有解析錯誤都被釘在 (0,0)。故先剝掉 "filename:" 前綴。
	stripped := stripDiagFilename(errMsg)
	line, col := 0, 0
	if n, _ := fmt.Sscanf(stripped, "line %d, column %d:", &line, &col); n < 2 {
		line, col = 0, 0
	}
	if line > 0 {
		diagnostic.Range.Start.Line = uint32(line - 1)
	}
	if col > 0 {
		diagnostic.Range.Start.Character = uint32(col - 1)
	}
	diagnostic.Range.End = diagnostic.Range.Start
	diagnostic.Range.End.Character += 1
	diagnostic.Severity = DiagnosticSeverityError

	// 位置前綴從正文移除（已由 Range 表達）。容忍無 column 的 "line L:" 形式。
	msg := stripped
	if line > 0 {
		for _, prefix := range []string{
			fmt.Sprintf("line %d, column %d:", line, col),
			fmt.Sprintf("line %d:", line),
		} {
			if strings.HasPrefix(msg, prefix) {
				msg = strings.TrimSpace(strings.TrimPrefix(msg, prefix))
				break
			}
		}
	}
	// The message ID lives in the TRAILING "[xxxxxxxx]" slot: parser.Diagnostic
	// renders "line L, column C: body [id]", and the same token is what `no vet`
	// and build.splitCompileErrParts read from the end. Move it into Code so the
	// editor can filter/quickfix on it and Message stays a sentence.
	//
	// The leading form is still accepted: a diagnostic assembled by hand (or a
	// message whose body legitimately ends with a bracket) should not lose its
	// code just because it was not produced by Diagnostic.Error().
	if code, body, ok := splitTrailingMsgID(msg); ok {
		diagnostic.Code = code
		msg = body
	} else if strings.HasPrefix(msg, "[") {
		if end := strings.Index(msg, "] "); end > 0 {
			diagnostic.Code = msg[1:end]
			msg = msg[end+2:]
		}
	}
	diagnostic.Message = msg
	return diagnostic
}

// trailingMsgIDRe splits "body [xxxxxxxx]" into its two halves.
var trailingMsgIDRe = regexp.MustCompile(`^(.*) \[([0-9a-z]{8})\]$`)

// splitTrailingMsgID reports the message ID rendered at the end of s, if any.
func splitTrailingMsgID(s string) (code, body string, ok bool) {
	m := trailingMsgIDRe.FindStringSubmatch(s)
	if m == nil {
		return "", "", false
	}
	return m[2], m[1], true
}

// stripDiagFilename 去掉 "file.no:line N, column M: [CODE] msg" 中的 "file.no:" 前綴，
// 讓 Sscanf("line %d, column %d:") 能正確匹配到位置。沒有該前綴時原樣回傳。
func stripDiagFilename(s string) string {
	idx := strings.Index(s, "line ")
	if idx > 0 && strings.HasSuffix(s[:idx], ":") {
		return s[idx:]
	}
	return s
}

// parseWarningToDiagnostic converts a parser warning string ("line %d, column %d: message")
// or ("filename:line %d, column %d: [CODE] message") into an LSP hint diagnostic.
// Returns nil if parsing fails.
func (s *Server) parseWarningToDiagnostic(warnMsg string) *Diagnostic {
	// Strip optional "filename:" prefix so Sscanf can match "line N, column M:".
	stripped := warnMsg
	if idx := strings.Index(stripped, "line "); idx > 0 {
		stripped = stripped[idx:]
	}
	var line, col int
	if _, err := fmt.Sscanf(stripped, "line %d, column %d:", &line, &col); err != nil {
		return nil
	}
	// Extract message after "line %d, column %d: " prefix
	msg := stripped
	prefix := fmt.Sprintf("line %d, column %d:", line, col)
	if strings.HasPrefix(msg, prefix) && len(msg) > len(prefix) {
		msg = strings.TrimPrefix(msg, prefix)
		msg = strings.TrimPrefix(msg, " ")
	}
	// Strip the "[W_CODE] " tag prefix (e.g. "[W_SEMI_EAT] ") for cleaner display.
	if strings.HasPrefix(msg, "[W_") {
		if endBracket := strings.Index(msg, "] "); endBracket >= 0 {
			msg = msg[endBracket+2:]
		}
	}
	return &Diagnostic{
		Range: Range{
			Start: Position{Line: uint32(line - 1), Character: uint32(col - 1)},
			End:   Position{Line: uint32(line - 1), Character: uint32(col)},
		},
		Severity: DiagnosticSeverityHint,
		Source:   "nolang-lint",
		Tags:     []DiagnosticTag{DiagnosticTagUnnecessary},
		Message:  msg,
	}
}

func (s *Server) handleTextDocumentDidChange(params DidChangeTextDocumentParams) (any, error) {
	_, err := s.documents.UpdateDocument(params.TextDocument.URI, params.ContentChanges, params.TextDocument.Version)
	if err != nil {
		return nil, err
	}

	go func() {
		ast, parseErrors, err := s.documents.ParseDocument(params.TextDocument.URI)
		if err != nil {
			log.Printf("Error parsing document: %v", err)
		}

		s.publishDocumentDiagnostics(params.TextDocument.URI, parseErrors, ast)
	}()

	return nil, nil
}

func (s *Server) handleTextDocumentDidClose(params DidCloseTextDocumentParams) (any, error) {
	s.documents.RemoveDocument(params.TextDocument.URI)
	s.publishDocumentDiagnostics(params.TextDocument.URI, nil, nil)
	return nil, nil
}

func (s *Server) handleTextDocumentCompletion(params TextDocumentPositionParams) (any, error) {
	doc, err := s.documents.GetDocument(params.TextDocument.URI)
	if err != nil {
		return CompletionList{IsIncomplete: false, Items: []CompletionItem{}}, nil
	}

	index := s.documents.GetIndex(params.TextDocument.URI)
	if index == nil {
		index = NewSymbolIndex(params.TextDocument.URI, 0)
		index.AddBuiltinSymbols()
	}

	provider := NewCompletionProvider(doc, index)

	triggerChar := ""
	if params.Position.Character > 0 {
		lines := getLines(doc.Text)
		if int(params.Position.Line) < len(lines) {
			line := lines[params.Position.Line]
			if int(params.Position.Character-1) < len(line) {
				triggerChar = string(line[params.Position.Character-1])
			}
		}
	}

	items := provider.GetCompletions(params.Position, triggerChar)

	return CompletionList{
		IsIncomplete: false,
		Items:        items,
	}, nil
}

func (s *Server) handleCompletionItemResolve(item CompletionItem) (any, error) {
	// Resolve is handled inline now
	return item, nil
}

func (s *Server) handleTextDocumentHover(params TextDocumentPositionParams) (any, error) {
	doc, err := s.documents.GetDocument(params.TextDocument.URI)
	if err != nil {
		return nil, nil
	}

	index := s.documents.GetIndex(params.TextDocument.URI)
	if index == nil {
		return nil, nil
	}

	provider := NewHoverProvider(doc, index)
	hover, found := provider.GetHover(params.Position)
	if !found {
		return nil, nil
	}

	return hover, nil
}

func (s *Server) handleTextDocumentDefinition(params TextDocumentPositionParams) (any, error) {
	doc, err := s.documents.GetDocument(params.TextDocument.URI)
	if err != nil {
		return nil, nil
	}

	index := s.documents.GetIndex(params.TextDocument.URI)
	if index == nil {
		return nil, nil
	}

	provider := NewDefinitionProvider(doc, index)
	location, found := provider.GetDefinition(params.Position)
	if !found {
		return nil, nil
	}

	return location, nil
}

func (s *Server) handleTextDocumentReferences(params ReferenceParams) (any, error) {
	doc, err := s.documents.GetDocument(params.TextDocument.URI)
	if err != nil {
		return []Location{}, nil
	}

	index := s.documents.GetIndex(params.TextDocument.URI)
	if index == nil {
		return []Location{}, nil
	}

	provider := NewReferencesProvider(doc, index)
	locations := provider.GetReferences(params.Position, params.Context.IncludeDeclaration)

	return locations, nil
}

func (s *Server) handleTextDocumentDocumentHighlight(params TextDocumentPositionParams) (any, error) {
	doc, err := s.documents.GetDocument(params.TextDocument.URI)
	if err != nil {
		return []DocumentHighlight{}, nil
	}

	index := s.documents.GetIndex(params.TextDocument.URI)
	if index == nil {
		return []DocumentHighlight{}, nil
	}

	provider := NewDocumentHighlightProvider(doc, index)
	return provider.GetHighlights(params.Position), nil
}

func (s *Server) handleTextDocumentSymbol(params DocumentSymbolParams) (any, error) {
	doc, err := s.documents.GetDocument(params.TextDocument.URI)
	if err != nil {
		return []SymbolInformation{}, nil
	}

	index := s.documents.GetIndex(params.TextDocument.URI)
	if index == nil {
		return []SymbolInformation{}, nil
	}

	provider := NewSymbolProvider(doc, index)
	symbols := provider.GetSymbols()

	// Convert DocumentSymbol tree to flat SymbolInformation array
	// (vscode-languageclient expects SymbolInformation format)
	var results []SymbolInformation
	var flatten func(syms []DocumentSymbol, container string)
	flatten = func(syms []DocumentSymbol, container string) {
		for _, sym := range syms {
			results = append(results, SymbolInformation{
				Name:          sym.Name,
				Kind:          sym.Kind,
				Location:      Location{URI: params.TextDocument.URI, Range: sym.Range},
				ContainerName: container,
			})
			flatten(sym.Children, sym.Name)
		}
	}
	flatten(symbols, "")

	return results, nil
}

func (s *Server) handleWorkspaceSymbol(params WorkspaceSymbolParams) (any, error) {
	var symbols []SymbolInformation
	documents := s.documents.GetAllDocuments()

	for uri := range documents {
		index := s.documents.GetIndex(uri)
		if index == nil {
			continue
		}

		entries := index.Search(params.Query)
		for _, e := range entries {
			symbols = append(symbols, SymbolInformation{
				Name:     e.Name,
				Kind:     e.Kind,
				Location: e.Location,
			})
		}
	}

	sort.Slice(symbols, func(i, j int) bool {
		aLower := strings.ToLower(symbols[i].Name)
		bLower := strings.ToLower(symbols[j].Name)
		aStartsWith := strings.HasPrefix(aLower, strings.ToLower(params.Query))
		bStartsWith := strings.HasPrefix(bLower, strings.ToLower(params.Query))
		if aStartsWith && !bStartsWith {
			return true
		}
		if !aStartsWith && bStartsWith {
			return false
		}
		return len(aLower) < len(bLower)
	})

	return symbols, nil
}

func (s *Server) handleTextDocumentSignatureHelp(params TextDocumentPositionParams) (any, error) {
	doc, err := s.documents.GetDocument(params.TextDocument.URI)
	if err != nil {
		return nil, nil
	}

	index := s.documents.GetIndex(params.TextDocument.URI)
	if index == nil {
		return nil, nil
	}

	provider := NewSignatureHelpProvider(doc, index)
	result, found := provider.GetSignatureHelp(params.Position)
	if !found {
		return nil, nil
	}
	return result, nil
}

func (s *Server) handleTextDocumentRename(params RenameParams) (any, error) {
	doc, err := s.documents.GetDocument(params.TextDocument.URI)
	if err != nil {
		return nil, nil
	}

	index := s.documents.GetIndex(params.TextDocument.URI)
	if index == nil {
		return nil, nil
	}

	provider := NewRenameProvider(doc, index)
	edit, found := provider.GetRenameEdits(params.Position, params.NewName)
	if !found {
		return nil, nil
	}

	return edit, nil
}

func (s *Server) handleTextDocumentFoldingRange(params FoldingRangeParams) (any, error) {
	doc, err := s.documents.GetDocument(params.TextDocument.URI)
	if err != nil {
		return []FoldingRange{}, nil
	}

	provider := NewFoldingRangeProvider(doc)
	return provider.GetFoldingRanges(), nil
}

func (s *Server) handleTextDocumentSemanticTokensFull(params SemanticTokensParams) (any, error) {
	doc, err := s.documents.GetDocument(params.TextDocument.URI)
	if err != nil {
		return nil, nil
	}

	provider := NewSemanticTokensProvider(doc)
	return provider.GetSemanticTokens(), nil
}

func getWordBeforePosition(text string, position Position) string {
	lines := getLines(text)
	if int(position.Line) >= len(lines) {
		return ""
	}
	line := lines[position.Line]
	if int(position.Character) < 1 {
		return ""
	}

	end := position.Character - 1
	// Skip whitespace
	for end > 0 && line[end] == ' ' {
		end--
	}
	if end == 0 {
		return ""
	}

	start := end
	for start > 0 {
		c := line[start-1]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			start--
		} else {
			break
		}
	}

	if start > end {
		return ""
	}
	return line[start : end+1]
}

// formatNolangCode reformats a document according to the active FmtConfig.
// Both callers (handleTextDocumentFormatting / handleTextDocumentWillSaveWaitUntil)
// already bail out on parse errors, so unparseable input is never rewritten.
//
// 純排版（rewrite=false）且簽名視野不變時，直接複用索引用的 doc.AST，零額外
// parse。開啟主動改寫後則用 ParseDocument 發布的 snap.ast 深拷一份工作副本：
// FixStringConcatOperators 會就地改 AST，直接拿索引樹會污染 hover / 補全，
// 且「省略冗餘標註」的渲染結果與緩衝區文字不同，不能讓索引樹繼續代表它。
// 預設設定下這是零額外 parse；關掉跨模組簽名、或快照文字與緩衝區不同步時，
// 才退回 fresh parse（見 rewriteAndFormat）。
func formatNolangCode(doc *TextDocument, cfg nolangfmt.ParseConfig, c FmtConfig, snap *parseSnapshot) string {
	if !c.Rewrite && c.CrossModuleSignatures && doc.AST != nil {
		return nolangfmt.FormatProgram(doc.AST, doc.Text)
	}
	var base *parser.Program
	if snap != nil && snap.text == doc.Text {
		base = snap.ast
	}
	return rewriteAndFormat(doc.Text, cfg, c, base)
}

func computeTextEdits(original, formatted string) []TextEdit {
	if original == formatted {
		return nil
	}
	oLines := strings.Split(original, "\n")
	lastLine := uint32(len(oLines) - 1)
	lastChar := uint32(0)
	if len(oLines) > 0 {
		lastChar = uint32(len(oLines[lastLine]))
	}
	return []TextEdit{
		{
			Range: Range{
				Start: Position{Line: 0, Character: 0},
				End:   Position{Line: lastLine, Character: lastChar},
			},
			NewText: formatted,
		},
	}
}

func (s *Server) handleTextDocumentFormatting(params DocumentFormattingParams) (any, error) {
	doc, err := s.documents.GetDocument(params.TextDocument.URI)
	if err != nil {
		return nil, err
	}
	// The guard reads the SAME parse result that produced the editor's live
	// diagnostics (see ensureFormatSnapshot) — no second parse with a different
	// signature view. On diagnostics we return empty edits so the formatter
	// never re-emits a half-parsed AST over the user's source on save.
	snap, err := s.ensureFormatSnapshot(params.TextDocument.URI)
	if err != nil {
		return nil, err
	}
	if len(snap.errs) > 0 {
		return []TextEdit{}, nil
	}
	formatted := formatNolangCode(doc, snap.cfg, s.fmtCfg.get(), snap)
	edits := computeTextEdits(doc.Text, formatted)
	if edits == nil {
		return []TextEdit{}, nil
	}
	return edits, nil
}

func (s *Server) handleTextDocumentWillSaveWaitUntil(params WillSaveWaitUntilParams) (any, error) {
	doc, err := s.documents.GetDocument(params.TextDocument.URI)
	if err != nil {
		return nil, err
	}
	// Same guard as the synchronous formatting handler: the editor must not
	// silently overwrite a file whose live diagnostics are non-empty.
	snap, err := s.ensureFormatSnapshot(params.TextDocument.URI)
	if err != nil {
		return nil, err
	}
	if len(snap.errs) > 0 {
		return []TextEdit{}, nil
	}
	formatted := formatNolangCode(doc, snap.cfg, s.fmtCfg.get(), snap)
	edits := computeTextEdits(doc.Text, formatted)
	if edits == nil {
		return []TextEdit{}, nil
	}
	return edits, nil
}

// ensureFormatSnapshot returns the parse result that BOTH feeds the editor's
// live diagnostics and drives format-on-save. One ParseDocument call per buffer
// state produces diagnostics, the sugar AST and the injected signature config;
// formatting consumes all three: errs as the gate, cfg as the render view and
// ast as the (cloned) working tree for active rewrites. Only a narrowed
// signature view or a stale-text race falls back to a fresh parse.
//
// didOpen/didChange parse asynchronously, so a save can arrive before the
// snapshot covers the current text. In that race we synchronously run the SAME
// ParseDocument — never a bespoke gate parse with its own signature view.
// Normal saves are zero-extra-parse.
func (s *Server) ensureFormatSnapshot(uri string) (*parseSnapshot, error) {
	if s == nil || s.documents == nil {
		return nil, ErrDocumentNotFound
	}
	doc, err := s.documents.GetDocument(uri)
	if err != nil {
		return nil, err
	}
	if snap := s.documents.snapshotFor(uri); snap != nil && snap.text == doc.Text {
		return snap, nil
	}
	if _, _, err := s.documents.ParseDocument(uri); err != nil {
		return nil, err
	}
	snap := s.documents.snapshotFor(uri)
	if snap == nil {
		return nil, ErrDocumentNotFound
	}
	return snap, nil
}

// isPackageManifestEvent 只認 package.noml / workspace.noml（名稱與
// pkg.PackageManifestName / pkg.WorkspaceFileName 一致）。用字面量而非 import
// pkg，避免 LSP 再多一條對包管理子的直接依賴。
func isPackageManifestEvent(e FileEvent) bool {
	base := filepath.Base(strings.TrimPrefix(e.URI, "file://"))
	return base == "package.noml" || base == "workspace.noml"
}

func (s *Server) Handle(method string, params json.RawMessage) (any, error) {
	switch method {
	case "initialize":
		var p InitializeParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		return s.handleInitialize(p)
	case "workspace/didChangeConfiguration":
		// 執行期改設定：只合併明確出現的欄位，其餘保留現值。
		var p DidChangeConfigurationParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		s.fmtCfg.apply(p.Settings)
		return nil, nil
	case "workspace/didChangeWatchedFiles":
		// package.noml / workspace.noml 變動時才失效簽名快取。一般 .no 存檔
		// 不該讓整個 package 的 loader 重建（loaders 會重新 resolveUse 所有
		// 本地模組）。用戶端沒註冊 watcher 時，快取在 session 內不失效。
		var p DidChangeWatchedFilesParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		for _, e := range p.Changes {
			if isPackageManifestEvent(e) {
				// VetFile 用的是另一個包級 context（VetDirectory 逐檔呼叫），
				// 也要一併失效，否則 manifest 改了 LSP 目錄 vet 仍讀舊 loader。
				vetSigContext.invalidate()
				if s.documents != nil {
					s.documents.sig.invalidate()
					s.documents.invalidateParseSnapshots()
				}
				break
			}
		}
		return nil, nil
	case "shutdown":
		return s.handleShutdown()
	case "exit":
		return s.handleExit()
	case "textDocument/didOpen":
		var p DidOpenTextDocumentParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		return s.handleTextDocumentDidOpen(p)
	case "textDocument/didChange":
		var p DidChangeTextDocumentParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		return s.handleTextDocumentDidChange(p)
	case "textDocument/didClose":
		var p DidCloseTextDocumentParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		return s.handleTextDocumentDidClose(p)
	case "textDocument/completion":
		var p TextDocumentPositionParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		return s.handleTextDocumentCompletion(p)
	case "completionItem/resolve":
		var item CompletionItem
		if params != nil {
			if err := json.Unmarshal(params, &item); err != nil {
				return nil, err
			}
		}
		return s.handleCompletionItemResolve(item)
	case "textDocument/hover":
		var p TextDocumentPositionParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		return s.handleTextDocumentHover(p)
	case "textDocument/definition":
		var p TextDocumentPositionParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		return s.handleTextDocumentDefinition(p)
	case "textDocument/references":
		var p ReferenceParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		return s.handleTextDocumentReferences(p)
	case "textDocument/documentHighlight":
		var p TextDocumentPositionParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		return s.handleTextDocumentDocumentHighlight(p)
	case "textDocument/documentSymbol":
		var p DocumentSymbolParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		return s.handleTextDocumentSymbol(p)
	case "textDocument/formatting":
		var p DocumentFormattingParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		return s.handleTextDocumentFormatting(p)
	case "textDocument/willSaveWaitUntil":
		var wp WillSaveWaitUntilParams
		if params != nil {
			if err := json.Unmarshal(params, &wp); err != nil {
				return nil, err
			}
		}
		return s.handleTextDocumentWillSaveWaitUntil(wp)
	case "textDocument/signatureHelp":
		var p TextDocumentPositionParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		return s.handleTextDocumentSignatureHelp(p)
	case "textDocument/rename":
		var p RenameParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		return s.handleTextDocumentRename(p)
	case "textDocument/foldingRange":
		var p FoldingRangeParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		return s.handleTextDocumentFoldingRange(p)
	case "textDocument/semanticTokens/full":
		var p SemanticTokensParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		return s.handleTextDocumentSemanticTokensFull(p)
	case "textDocument/codeAction":
		var p CodeActionParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		return s.handleTextDocumentCodeAction(p)
	case "workspace/symbol":
		var p WorkspaceSymbolParams
		if params != nil {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		return s.handleWorkspaceSymbol(p)
	default:
		return nil, fmt.Errorf("method not found: %s", method)
	}
}

// handleTextDocumentCodeAction 對「整數運算溢出」提示（Code = "overflow-wrap"）
// 提供五個 quickfix，插入對應的 #{overflow = <mode>} 註解：
//
//	wrap   無聲 2's complement 回繞
//	clamp0 下溢歸零
//	min    飽和箝位到型別最小值
//	max    飽和箝位到型別最大值
//	saturate 飽和箝位到型別區間
//
// 五者都把整數運算的預設 option<int> 結果改為普通 int。
func (s *Server) handleTextDocumentCodeAction(params CodeActionParams) (any, error) {
	uri := params.TextDocument.URI

	// 若客戶端透過 context.only 限定了動作種類，且不含 quickfix（或其子類），
	// 則不產生任何 action，符合 LSP 語意。
	if len(params.Context.Only) > 0 {
		wantQuickFix := false
		for _, k := range params.Context.Only {
			if k == CodeActionKindQuickFix || strings.HasPrefix(string(k), string(CodeActionKindQuickFix)+".") {
				wantQuickFix = true
				break
			}
		}
		if !wantQuickFix {
			return []CodeAction{}, nil
		}
	}

	var actions []CodeAction
	for _, diag := range params.Context.Diagnostics {
		switch fmt.Sprint(diag.Code) {
		case "overflow-wrap":
			line := diag.Range.Start.Line
			for _, mode := range []string{"wrap", "clamp0", "min", "max", "saturate"} {
				if edit := s.overflowAnnotationEdit(uri, line, mode); edit != nil {
					actions = append(actions, CodeAction{
						Title:       "Add #{overflow = " + mode + "}",
						Kind:        CodeActionKindQuickFix,
						Diagnostics: []Diagnostic{diag},
						Edit:        edit,
					})
				}
			}
		case "overflow-ineffective":
			// 無效 overflow 註解的 quickfix：移除該 #{overflow = ...}（交由 formatter
			// 依 no fmt 語意移除無效 overflow 並清理因此變空的整行註解）。
			if edit := s.removeIneffectiveOverflowEdit(uri); edit != nil {
				actions = append(actions, CodeAction{
					Title:       "Remove ineffective #{overflow}",
					Kind:        CodeActionKindQuickFix,
					Diagnostics: []Diagnostic{diag},
					Edit:        edit,
				})
			}
		}
		// 通用分支：對診斷攜帶的修復建議各生成一個 QuickFix（替換 span 為 Snippet）。
		for _, fix := range diag.Fixes {
			if fix.Snippet == "" {
				continue
			}
			edit := &WorkspaceEdit{Changes: map[string][]TextEdit{uri: {{
				Range:   fixEditRange(fix, diag),
				NewText: fix.Snippet,
			}}}}
			title := i18n.P("fxapply1", "Apply fix")
			if fix.Description != "" {
				title = title + ": " + fix.Description
			}
			actions = append(actions, CodeAction{
				Title:       title,
				Kind:        CodeActionKindQuickFix,
				Diagnostics: []Diagnostic{diag},
				Edit:        edit,
			})
		}
	}
	if actions == nil {
		return []CodeAction{}, nil
	}
	return actions, nil
}

// fixEditRange 把修復建議的源 span（1-based 行列）轉為 LSP 替換範圍；若未顯式指定
// span，則回退到診斷自身範圍（diag.Range，已為 0-based）。
func fixEditRange(fix parser.DiagnosticFix, diag Diagnostic) Range {
	if fix.StartLine > 0 {
		endLine := fix.EndLine
		if endLine == 0 {
			endLine = fix.StartLine
		}
		endCh := fix.EndCol
		if endCh == 0 {
			endCh = fix.StartCol + 1
		}
		return Range{
			Start: Position{Line: uint32(fix.StartLine - 1), Character: uint32(fix.StartCol - 1)},
			End:   Position{Line: uint32(endLine - 1), Character: uint32(endCh - 1)},
		}
	}
	return diag.Range
}

// overflowAnnotationEdit 在 line 上方插入 `#{overflow = <mode>}` 註解，縮排與該行一致。
func (s *Server) overflowAnnotationEdit(uri string, line uint32, mode string) *WorkspaceEdit {
	doc, err := s.documents.GetDocument(uri)
	if err != nil || doc == nil {
		return nil
	}
	lines := strings.Split(doc.Text, "\n")
	indent := ""
	if int(line) < len(lines) {
		indent = leadingWhitespace(lines[line])
	}
	newText := indent + "#{overflow = " + mode + "}\n"
	te := TextEdit{
		Range: Range{
			Start: Position{Line: line, Character: 0},
			End:   Position{Line: line, Character: 0},
		},
		NewText: newText,
	}
	return &WorkspaceEdit{
		Changes: map[string][]TextEdit{uri: {te}},
	}
}

// leadingWhitespace 回傳字串開頭的連續空白（空格/製表符）。
func leadingWhitespace(s string) string {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return s[:i]
}

// removeIneffectiveOverflowEdit 移除文件中所有「無效」的 #{overflow = ...} 註解
// （管轄陳述不含整數運算，如整行僅字串拼接），並清理因此變空的整行註解。實作上
// 直接復用 no fmt 的 overflow 移除語意（FormatProgramWithOverflow），保證 LSP 與
// 命令列 `no fmt` 行為完全一致。若無任何變更則回傳 nil。
func (s *Server) removeIneffectiveOverflowEdit(uri string) *WorkspaceEdit {
	doc, err := s.documents.GetDocument(uri)
	if err != nil || doc == nil {
		return nil
	}
	prog := doc.AST
	if prog == nil {
		return nil
	}
	relevant, governed := checker.OverflowAnnotationRelevance(prog)
	if relevant == nil {
		return nil
	}
	formatted := nolangfmt.FormatProgramWithOverflow(prog, doc.Text, relevant, governed)
	if formatted == doc.Text {
		return nil
	}
	return &WorkspaceEdit{
		Changes: map[string][]TextEdit{uri: computeTextEdits(doc.Text, formatted)},
	}
}

func (s *Server) GetDocumentManager() *DocumentManager {
	return s.documents
}

func RunServer(ctx context.Context, server *Server) error {
	stream := jsonrpc2.NewStream(stdrwc{})
	conn := jsonrpc2.NewConn(stream)
	server.conn = conn

	log.SetOutput(os.Stderr)
	log.Println("Nolang LSP Server starting...")

	handler := func(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
		result, err := server.Handle(req.Method(), json.RawMessage(req.Params()))
		return reply(ctx, result, err)
	}

	conn.Go(ctx, handler)
	<-conn.Done()
	return conn.Err()
}

type stdrwc struct{}

func (stdrwc) Read(p []byte) (int, error)  { return os.Stdin.Read(p) }
func (stdrwc) Write(p []byte) (int, error) { return os.Stdout.Write(p) }
func (stdrwc) Close() error                { return nil }
