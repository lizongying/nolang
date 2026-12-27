package lsp

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/lizongying/nolang/builtin"
	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

type SymbolInfo struct {
	Name      string
	Kind      int
	Detail    string
	Position  Position
	Scope     string
	IsBuiltin bool
}

type CompletionProvider struct {
	index *SymbolIndex
	doc   *TextDocument
}

func NewCompletionProvider(doc *TextDocument, index *SymbolIndex) *CompletionProvider {
	return &CompletionProvider{
		index: index,
		doc:   doc,
	}
}

func (cp *CompletionProvider) GetCompletions(position Position, triggerCharacter string) []CompletionItem {
	// Check if we're on an @ export line - provide export completions regardless of trigger
	if cp.isExportLine(position) {
		return cp.getExportCompletions(position)
	}

	trigger := getTriggerType(triggerCharacter)

	switch trigger {
	case TriggerDot:
		return cp.getCompletionsAfterDot(position)
	case TriggerColon:
		return cp.getCompletionsAfterColon(position)
	case TriggerEquals:
		return cp.getCompletionsAfterEquals(position)
	case TriggerAt:
		return cp.getExportCompletions(position)
	case TriggerWord:
		return cp.getWordBasedCompletions(position)
	default:
		return cp.getAllCompletions(position)
	}
}

type TriggerType int

const (
	TriggerNone TriggerType = iota
	TriggerDot
	TriggerColon
	TriggerEquals
	TriggerWord
	TriggerAt
)

func getTriggerType(trigger string) TriggerType {
	switch trigger {
	case ".":
		return TriggerDot
	case ":":
		return TriggerColon
	case "=":
		return TriggerEquals
	case "@":
		return TriggerAt
	default:
		return TriggerWord
	}
}

func (cp *CompletionProvider) getAllCompletions(position Position) []CompletionItem {
	var items []CompletionItem
	items = append(items, cp.getKeywordCompletions()...)
	items = append(items, cp.getTypeCompletions()...)
	items = append(items, cp.getIdentifierCompletions(position)...)
	// The alias suggestions filter themselves by the word before the cursor, so
	// this stays a no-op unless something has actually been typed.
	items = append(items, cp.getAliasCompletions(position)...)
	return items
}

func (cp *CompletionProvider) getWordBasedCompletions(position Position) []CompletionItem {
	word := cp.getCurrentWord(position)
	if word == "" {
		return cp.getAllCompletions(position)
	}
	var items []CompletionItem
	items = append(items, cp.getKeywordCompletionsWithFilter(word)...)
	items = append(items, cp.getTypeCompletionsWithFilter(word)...)
	items = append(items, cp.getIdentifierCompletionsWithFilter(position, word)...)
	items = append(items, cp.getAliasCompletions(position)...)
	return items
}

func (cp *CompletionProvider) getCurrentWord(position Position) string {
	return getWordAtPosition(cp.doc.Text, position)
}

// maxAliasCompletions caps how many std-alias suggestions one request may
// return. The catalog holds ~2100 rows, so a single-letter query matches a lot
// of them; capping keeps the response small without hiding anything a reader
// would actually scroll to.
const maxAliasCompletions = 200

// getAliasCompletions proposes standard English identifiers from the localized
// alias catalog: the reader types what they CAN spell — full pinyin (huoqu),
// the name's initials (hqcs), zhuyin key positions (fm3), or a word from their
// own language — and the item inserts the identifier the compiler actually
// accepts (get). This is the whole reason the alias catalog grew its keystroke
// columns.
//
// The prefix comes from the line, not from getWordAtPosition: that helper
// returns "" when the cursor sits just past the last character, which is exactly
// where someone who just finished typing `hqcs` is.
func (cp *CompletionProvider) getAliasCompletions(position Position) []CompletionItem {
	entries := i18n.AliasEntries()
	if len(entries) == 0 {
		return nil
	}
	rng := cp.aliasReplaceRange(position)
	filter := cp.textInRange(rng)
	if filter == "" {
		return nil
	}
	query := toLowerStr(filter)
	if !isAliasQuery(query) {
		return nil
	}
	// A doc comment or an import path is text, not code: suggesting `get` there
	// is noise at best.
	if cp.inCommentOrImport(position) {
		return nil
	}
	// `-` is a word character here (arr-stack-pop), so the typed word may carry
	// one that no keystroke column does; match both spellings.
	plain := strings.ReplaceAll(query, "-", "")
	seen := make(map[string]bool, 16)
	var items []CompletionItem
	for _, e := range entries {
		ident := i18n.IdentifierOf(e.Anchor)
		display := e.Display()
		if !aliasMatches(e, display, ident, query, plain) {
			continue
		}
		// Different modules may expose the same identifier with the same name
		// (`args.get` / `map.get`): one item is enough, since inserting either
		// produces the same text.
		key := ident + "\x00" + display
		if seen[key] {
			continue
		}
		seen[key] = true
		items = append(items, CompletionItem{
			Label:  display,
			Kind:   CompletionItemKindFunction,
			Detail: e.Anchor,
			// SortText keeps same-named suggestions adjacent instead of
			// scattering them by display name.
			SortText: ident,
			// FilterText is load-bearing: clients fuzzy-match the LABEL by
			// default, and a Chinese label does not contain `hqcs`, so without
			// this the item is dropped client-side right after we return it.
			FilterText: strings.Join(nonEmptyStrings(display, e.Keys, e.EnKeys, e.Full, ident), " "),
			// Replace the typed keystrokes rather than inserting after them,
			// otherwise `hqcs` + `get` becomes `hqcsget`.
			TextEdit: &TextEdit{Range: rng, NewText: ident},
		})
		if len(items) >= maxAliasCompletions {
			break
		}
	}
	return items
}

// aliasMatches reports whether any spellable form of a row starts with the
// typed query. Comparison is byte-wise and case-insensitive, which is why the
// catalog gate restricts the columns to ASCII.
func aliasMatches(e i18n.AliasEntry, display, ident, query, plain string) bool {
	if aliasPrefix(e, display, ident, query) {
		return true
	}
	return plain != query && aliasPrefix(e, display, ident, plain)
}

func aliasPrefix(e i18n.AliasEntry, display, ident, prefix string) bool {
	return hasPrefixIgnoreCase(e.Keys, prefix) ||
		hasPrefixIgnoreCase(e.EnKeys, prefix) ||
		hasPrefixIgnoreCase(e.Full, prefix) ||
		hasPrefixIgnoreCase(display, prefix) ||
		hasPrefixIgnoreCase(ident, prefix)
}

// isAliasQuery reports whether a typed word can possibly match a keystroke
// column. Non-ASCII input (a reader typing 中文 directly) cannot: every column is
// ASCII by construction, and the byte-indexed word range would mis-slice it.
func isAliasQuery(query string) bool {
	for i := 0; i < len(query); i++ {
		c := query[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' {
			continue
		}
		return false
	}
	return true
}

// inCommentOrImport reports whether the cursor sits in a `;` comment or on a
// `#` import line, where code completion does not belong.
func (cp *CompletionProvider) inCommentOrImport(position Position) bool {
	lines := getLines(cp.doc.Text)
	if int(position.Line) >= len(lines) {
		return false
	}
	line := lines[position.Line]
	col := int(position.Character)
	if col > len(line) {
		col = len(line)
	}
	trimmed := strings.TrimSpace(line[:col])
	return strings.HasPrefix(trimmed, ";") || strings.HasPrefix(trimmed, "#")
}

func nonEmptyStrings(values ...string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// aliasReplaceRange returns the span a suggestion replaces — the whole word
// around the cursor, including a cursor sitting just past the last character.
//
// getWordRange cannot be used here: it returns an empty range when the cursor
// is at end of line, which is exactly where someone finishing a keystroke
// sequence is. Inserting there would append the identifier to what was typed
// (`hqcs` + `get`) instead of replacing it.
func (cp *CompletionProvider) aliasReplaceRange(position Position) Range {
	lines := getLines(cp.doc.Text)
	if int(position.Line) >= len(lines) {
		return Range{Start: position, End: position}
	}
	line := lines[position.Line]
	col := int(position.Character)
	if col > len(line) {
		col = len(line)
	}
	start, end := col, col
	for start > 0 && isWordChar(line[start-1]) {
		start--
	}
	for end < len(line) && isWordChar(line[end]) {
		end++
	}
	return Range{
		Start: Position{Line: position.Line, Character: uint32(start)},
		End:   Position{Line: position.Line, Character: uint32(end)},
	}
}

// textInRange returns the document text a range covers, clamped to the document
// (a client may send a position one past the last character).
func (cp *CompletionProvider) textInRange(r Range) string {
	lines := getLines(cp.doc.Text)
	if int(r.Start.Line) >= len(lines) || r.Start.Line != r.End.Line {
		return ""
	}
	line := lines[r.Start.Line]
	start, end := int(r.Start.Character), int(r.End.Character)
	if start > len(line) {
		start = len(line)
	}
	if end > len(line) {
		end = len(line)
	}
	if start >= end {
		return ""
	}
	return line[start:end]
}

func (cp *CompletionProvider) getKeywordCompletions() []CompletionItem {
	var items []CompletionItem
	for _, kw := range keywords {
		item := CompletionItem{
			Label:            kw.keyword,
			Kind:             kw.kind,
			Detail:           kw.detail,
			InsertText:       kw.snippet,
			InsertTextFormat: InsertTextFormatSnippet,
		}
		items = append(items, item)
	}
	return items
}

func (cp *CompletionProvider) getKeywordCompletionsWithFilter(filter string) []CompletionItem {
	var items []CompletionItem
	for _, kw := range keywords {
		if hasPrefixIgnoreCase(kw.keyword, filter) {
			item := CompletionItem{
				Label:            kw.keyword,
				Kind:             kw.kind,
				Detail:           kw.detail,
				InsertText:       kw.snippet,
				InsertTextFormat: InsertTextFormatSnippet,
			}
			items = append(items, item)
		}
	}
	return items
}

// builtinTypes lists all Nolang built-in type names.
var builtinTypes = []struct {
	name   string
	detail string
}{
	{"i8", "signed 8-bit integer"},
	{"i16", "signed 16-bit integer"},
	{"i32", "signed 32-bit integer"},
	{"i64", "signed 64-bit integer"},
	{"i128", "signed 128-bit integer"},
	{"u8", "unsigned 8-bit integer"},
	{"u16", "unsigned 16-bit integer"},
	{"u32", "unsigned 32-bit integer"},
	{"u64", "unsigned 64-bit integer"},
	{"u128", "unsigned 128-bit integer"},
	{"f32", "32-bit float"},
	{"f64", "64-bit float"},
	{"byte", "byte (uint8)"},
	{"char", "unicode character"},
	{"str", "string"},
	{"bool", "boolean"},
	{"ptr", "pointer"},
	{"err", "error"},
	{"bigint", "big integer"},
	{"void", "void type"},
}

// 佈局型別（txt / vec / arr）由 parser.BuiltinTypes() 補齊：「有哪些內建型別」
// 這件事已經有唯一出處，不在此處再維護一份。str 已在上面（"string"），跳過。
func init() {
	have := make(map[string]bool, len(builtinTypes))
	for _, t := range builtinTypes {
		have[t.name] = true
	}
	for _, t := range parser.BuiltinTypes() {
		if have[t.Name] {
			continue
		}
		builtinTypes = append(builtinTypes, struct {
			name   string
			detail string
		}{t.Name, t.Summary})
	}
}

func (cp *CompletionProvider) getTypeCompletions() []CompletionItem {
	var items []CompletionItem
	for _, t := range builtinTypes {
		items = append(items, CompletionItem{
			Label:  t.name,
			Kind:   CompletionItemKindTypeParameter,
			Detail: t.detail,
		})
	}
	return items
}

func (cp *CompletionProvider) getTypeCompletionsWithFilter(filter string) []CompletionItem {
	var items []CompletionItem
	for _, t := range builtinTypes {
		if hasPrefixIgnoreCase(t.name, filter) {
			items = append(items, CompletionItem{
				Label:  t.name,
				Kind:   CompletionItemKindTypeParameter,
				Detail: t.detail,
			})
		}
	}
	return items
}

func (cp *CompletionProvider) getIdentifierCompletions(position Position) []CompletionItem {
	var items []CompletionItem
	if cp.index == nil {
		return items
	}
	entries := cp.index.GetSymbolsBeforeLine(position.Line)
	for _, e := range entries {
		item := CompletionItem{
			Label:  e.Name,
			Kind:   e.Kind,
			Detail: e.Type,
			TextEdit: &TextEdit{
				Range:   cp.getWordRange(position),
				NewText: e.Name,
			},
		}
		items = append(items, item)
	}
	return items
}

func (cp *CompletionProvider) getIdentifierCompletionsWithFilter(position Position, filter string) []CompletionItem {
	var items []CompletionItem
	if cp.index == nil {
		return items
	}
	entries := cp.index.GetSymbolsBeforeLine(position.Line)
	for _, e := range entries {
		if hasPrefixIgnoreCase(e.Name, filter) {
			item := CompletionItem{
				Label:  e.Name,
				Kind:   e.Kind,
				Detail: e.Type,
				TextEdit: &TextEdit{
					Range:   cp.getWordRange(position),
					NewText: e.Name,
				},
			}
			items = append(items, item)
		}
	}
	return items
}

func (cp *CompletionProvider) getWordRange(position Position) Range {
	lines := getLines(cp.doc.Text)
	if int(position.Line) >= len(lines) {
		return Range{Start: position, End: position}
	}
	line := lines[position.Line]
	start := position.Character
	end := position.Character
	if int(position.Character) >= len(line) {
		return Range{Start: position, End: position}
	}
	for start > 0 {
		if isWordChar(line[start-1]) {
			start--
		} else {
			break
		}
	}
	for end < uint32(len(line)) {
		if isWordChar(line[end]) {
			end++
		} else {
			break
		}
	}
	return Range{
		Start: Position{Line: position.Line, Character: start},
		End:   Position{Line: position.Line, Character: end},
	}
}

func (cp *CompletionProvider) getCompletionsAfterDot(position Position) []CompletionItem {
	var items []CompletionItem
	receiverStr := cp.getReceiverStringAtPosition(position)
	if receiverStr == "" {
		return items
	}

	// Builtin module completions
	moduleBuiltins := getModuleBuiltinCompletions()
	if symbols, ok := moduleBuiltins[receiverStr]; ok {
		rangeStart := Position{
			Line:      position.Line,
			Character: position.Character - uint32(len(receiverStr)) - 1,
		}
		for _, sym := range symbols {
			item := CompletionItem{
				Label:  sym.Name,
				Kind:   sym.Kind,
				Detail: sym.Detail,
				TextEdit: &TextEdit{
					Range:   Range{Start: rangeStart, End: position},
					NewText: receiverStr + "." + sym.Name,
				},
			}
			items = append(items, item)
		}
	}

	// Type-based method completions
	receiverType := cp.getReceiverTypeForString(receiverStr)
	if receiverType != "" {
		methods := cp.getMethodsForType(receiverType)
		items = append(items, methods...)
	}

	return items
}

func (cp *CompletionProvider) getReceiverStringAtPosition(position Position) string {
	lines := getLines(cp.doc.Text)
	if int(position.Line) >= len(lines) {
		return ""
	}
	line := lines[position.Line]
	if int(position.Character) < 2 {
		return ""
	}
	start := int(position.Character) - 2
	for start > 0 {
		if line[start] == '.' {
			break
		}
		start--
	}
	if start == 0 || line[start] != '.' {
		return ""
	}
	for start > 0 {
		c := line[start-1]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			start--
		} else {
			break
		}
	}
	if start >= int(position.Character)-1 {
		return ""
	}
	return line[start : int(position.Character)-1]
}

func (cp *CompletionProvider) getReceiverTypeForString(receiverStr string) string {
	if cp.index == nil {
		return ""
	}
	entry, ok := cp.index.Lookup(receiverStr)
	if !ok {
		return ""
	}
	return entry.Type
}

func (cp *CompletionProvider) getMethodsForType(typeName string) []CompletionItem {
	var items []CompletionItem
	if cp.index == nil {
		return items
	}
	for _, m := range builtin.BuiltinMethodList {
		if m.ReceiverType.String() != "" && m.ReceiverType.String() == typeName {
			item := CompletionItem{
				Label:  m.MethodName,
				Kind:   CompletionItemKindMethod,
				Detail: m.Doc,
			}
			items = append(items, item)
		}
	}
	return items
}

func (cp *CompletionProvider) getCompletionsAfterColon(position Position) []CompletionItem {
	var items []CompletionItem
	for _, t := range builtinTypes {
		items = append(items, CompletionItem{
			Label:  t.name,
			Kind:   CompletionItemKindTypeParameter,
			Detail: t.detail,
		})
	}
	return items
}

func (cp *CompletionProvider) getCompletionsAfterEquals(position Position) []CompletionItem {
	var items []CompletionItem
	items = append(items,
		CompletionItem{Label: "true", Kind: CompletionItemKindKeyword, Detail: "boolean true", InsertText: "true"},
		CompletionItem{Label: "false", Kind: CompletionItemKindKeyword, Detail: "boolean false", InsertText: "false"},
		CompletionItem{Label: "nil", Kind: CompletionItemKindKeyword, Detail: "null value", InsertText: "nil"},
	)
	entries := cp.index.GetSymbolsBeforeLine(position.Line)
	for _, e := range entries {
		if e.Kind == SymbolKindVariable || e.Kind == SymbolKindConstant || e.Kind == SymbolKindEnumMember {
			items = append(items, CompletionItem{
				Label:  e.Name,
				Kind:   CompletionItemKindEnumMember,
				Detail: e.Type,
			})
		}
	}
	return items
}

func (cp *CompletionProvider) GetFunctionDeclarations() []CompletionItem {
	var items []CompletionItem
	funcs := cp.index.GetAllFunctions()
	for _, e := range funcs {
		item := CompletionItem{
			Label:  e.Name,
			Kind:   CompletionItemKindFunction,
			Detail: e.Type,
		}
		items = append(items, item)
	}
	return items
}

func (cp *CompletionProvider) ResolveCompletionItem(item CompletionItem) CompletionItem {
	if item.Kind == CompletionItemKindFunction {
		if cp.index != nil {
			entry, ok := cp.index.Lookup(item.Label)
			if ok {
				item.Documentation = entry.Value
			} else {
				item.Documentation = "Function"
			}
		} else {
			item.Documentation = "Function"
		}
	} else if item.Kind == CompletionItemKindVariable {
		if cp.index != nil {
			entry, ok := cp.index.Lookup(item.Label)
			if ok && entry.Value != "" {
				item.Documentation = "Value: " + entry.Value
			}
		}
	} else if item.Kind == CompletionItemKindKeyword {
		item.Documentation = "Nolang keyword"
	}
	return item
}

// isExportLine checks whether the cursor is on a line starting with @ (export context).
func (cp *CompletionProvider) isExportLine(position Position) bool {
	lines := getLines(cp.doc.Text)
	if int(position.Line) >= len(lines) {
		return false
	}
	line := lines[position.Line]
	cursorCol := int(position.Character)
	if cursorCol > len(line) {
		cursorCol = len(line)
	}
	lineBeforeCursor := line[:cursorCol]
	trimmed := strings.TrimSpace(lineBeforeCursor)
	return strings.HasPrefix(trimmed, "@")
}

// getExportCompletions provides completions for @ export statements in lib.no.
// It handles file path completion and function name completion after the dot.
// Completions use TextEdit with a range to ensure proper spacing after @.
func (cp *CompletionProvider) getExportCompletions(position Position) []CompletionItem {
	lines := getLines(cp.doc.Text)
	if int(position.Line) >= len(lines) {
		return nil
	}
	line := lines[position.Line]
	cursorCol := int(position.Character)
	if cursorCol > len(line) {
		cursorCol = len(line)
	}
	lineBeforeCursor := line[:cursorCol]

	// Find @ position in the original (untrimmed) line
	trimmedLeft := strings.TrimLeft(lineBeforeCursor, " \t")
	atIndex := strings.Index(trimmedLeft, "@")
	if atIndex < 0 {
		return nil
	}
	// Compute @ column in the original line
	leadingSpaces := len(lineBeforeCursor) - len(trimmedLeft)
	atCol := leadingSpaces + atIndex

	// Range from right after @ to cursor (replaces anything typed after @)
	pathReplaceRange := Range{
		Start: Position{Line: position.Line, Character: uint32(atCol + 1)},
		End:   position,
	}

	// What comes after @ (user-typed path)
	afterAt := strings.TrimSpace(line[atCol+1 : cursorCol])

	// Find project root
	docPath := strings.TrimPrefix(cp.doc.Item.URI, "file://")
	docDir := filepath.Dir(docPath)
	projectRoot := findProjectRoot(docDir)
	if projectRoot == "" {
		return nil
	}

	// Check if there's a dot (function name completion context)
	lastDot := strings.LastIndex(lineBeforeCursor, ".")
	if lastDot >= 0 && lastDot > atCol {
		funcPrefix := lineBeforeCursor[lastDot+1:]

		// Extract file part: between @ and the dot
		filePart := strings.TrimSpace(lineBeforeCursor[atCol+1 : lastDot])
		relPath := strings.TrimPrefix(filePart, "/")
		filePath := filepath.Join(projectRoot, relPath) + ".no"

		funcRange := Range{
			Start: Position{Line: position.Line, Character: uint32(lastDot + 1)},
			End:   position,
		}

		if _, err := os.Stat(filePath); err == nil {
			return cp.getFunctionCompletionsFromFile(filePath, funcPrefix, funcRange)
		}
		return nil
	}

	// Otherwise, suggest file path completions
	pathPrefix := strings.TrimSpace(afterAt)
	return cp.getFileCompletions(projectRoot, pathPrefix, pathReplaceRange)
}

// findProjectRoot searches upward from startDir for a package.noml file.
func findProjectRoot(startDir string) string {
	dir := startDir
	for {
		candidate := filepath.Join(dir, "package.noml")
		if _, err := os.Stat(candidate); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// getFileCompletions finds .no files under projectRoot matching the given prefix.
// Paths are shown relative to project root with a leading /.
func (cp *CompletionProvider) getFileCompletions(projectRoot, prefix string, replaceRange Range) []CompletionItem {
	prefix = "/" + strings.TrimPrefix(prefix, "/")
	var items []CompletionItem

	_ = filepath.WalkDir(projectRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			// Skip hidden directories and known dependency dirs
			if strings.HasPrefix(d.Name(), ".") || d.Name() == "nolang_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".no") {
			return nil
		}
		// Skip lib.no and main.no
		if d.Name() == "lib.no" || d.Name() == "main.no" {
			return nil
		}
		relPath, err := filepath.Rel(projectRoot, path)
		if err != nil {
			return nil
		}
		// Convert to forward-slash path with leading /
		relPath = "/" + strings.ReplaceAll(relPath, "\\", "/")
		// Remove .no extension for display
		displayPath := relPath[:len(relPath)-3]

		if !hasPrefixIgnoreCase(displayPath, prefix) {
			return nil
		}

		items = append(items, CompletionItem{
			Label:  displayPath,
			Kind:   CompletionItemKindFile,
			Detail: "export path",
			TextEdit: &TextEdit{
				Range:   replaceRange,
				NewText: " " + displayPath + ".",
			},
		})
		return nil
	})

	return items
}

// getFunctionCompletionsFromFile parses a .no file and returns its function names as completions.
func (cp *CompletionProvider) getFunctionCompletionsFromFile(filePath, prefix string, replaceRange Range) []CompletionItem {
	source, err := os.ReadFile(filePath)
	if err != nil {
		return nil
	}

	l := lexer.New(string(source))
	p := parser.New(l)
	prog := p.ParseProgram()
	if len(p.Errors()) > 0 {
		return nil
	}

	var items []CompletionItem
	for _, stmt := range prog.Statements {
		var funcName string
		switch s := stmt.(type) {
		case *parser.FunctionDefinition:
			funcName = s.Name
		case *parser.LetStatement:
			if s.Name != nil {
				if _, ok := s.Value.(*parser.FunctionLiteral); ok {
					funcName = s.Name.Value
				}
			}
		}
		if funcName == "" {
			continue
		}
		if prefix != "" && !hasPrefixIgnoreCase(funcName, prefix) {
			continue
		}
		items = append(items, CompletionItem{
			Label:  funcName,
			Kind:   CompletionItemKindFunction,
			Detail: "export function",
			TextEdit: &TextEdit{
				Range:   replaceRange,
				NewText: funcName + " ",
			},
		})
	}

	return items
}

// getModuleBuiltinCompletions returns completions for module-like prefixes.
// It builds the mapping from:
// 1. Builtin methods whose MethodName contains "-" (e.g. "str-index" → module "str", name "str-index")
// 2. Builtin methods whose ForwardFunc contains "-" (e.g. ForwardFunc "math-clamp" → module "math", name "clamp")
func getModuleBuiltinCompletions() map[string][]SymbolInfo {
	result := make(map[string][]SymbolInfo)
	seen := make(map[string]map[string]bool)

	for _, m := range builtin.BuiltinMethodList {
		module := ""

		// Try MethodName: "str-index" → module "str"
		if parts := strings.SplitN(m.MethodName, "-", 2); len(parts) >= 2 {
			module = parts[0]
		}

		// Try ForwardFunc: "math-clamp" → module "math"
		if module == "" && m.ForwardFunc != "" {
			if parts := strings.SplitN(m.ForwardFunc, "-", 2); len(parts) >= 2 {
				module = parts[0]
			}
		}

		if module == "" {
			continue
		}

		if seen[module] == nil {
			seen[module] = make(map[string]bool)
		}

		// Use bare method name (without module prefix) as the completion label
		label := m.MethodName
		if seen[module][label] {
			continue
		}
		seen[module][label] = true

		result[module] = append(result[module], SymbolInfo{
			Name:   label,
			Kind:   CompletionItemKindFunction,
			Detail: m.Doc,
		})
	}

	// Also include manually-defined std module functions from ast FunctionDefinitions
	// These are discovered via the document's import statements and resolved at runtime.
	// For now, known std modules are handled above.

	return result
}

// getImportedModulesFromText extracts imported module short names from document text.
// It scans for # patterns like "# std/math" → "math", "# fmt" → "fmt".
func getImportedModulesFromText(text string) []string {
	lines := getLines(text)
	var modules []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "#") {
			continue
		}
		// Strip # prefix
		rest := strings.TrimSpace(trimmed[1:])
		if rest == "" {
			continue
		}
		// Extract last path segment
		if idx := strings.LastIndex(rest, "/"); idx >= 0 {
			modules = append(modules, rest[idx+1:])
		} else {
			modules = append(modules, rest)
		}
	}
	return modules
}

type keywordDef struct {
	keyword string
	kind    int
	detail  string
	snippet string
}

var keywords = []keywordDef{
	// 別名關鍵字（2026-11 新增）：ctn⇒continue、brk⇒break、rtn⇒return
	{"ctn", CompletionItemKindKeyword, "continue (alias keyword)", "ctn"},
	{"brk", CompletionItemKindKeyword, "break (alias keyword)", "brk"},
	{"rtn", CompletionItemKindKeyword, "return (alias keyword)", "rtn"},
	// 新式語法
	{"*", CompletionItemKindKeyword, "continue shorthand (not recommended yet)", "*"},
	{"**", CompletionItemKindKeyword, "break shorthand (not recommended yet)", "**"},
	{"***", CompletionItemKindKeyword, "return/terminate shorthand (planned, not recommended yet)", "***"},
	// 舊式語法（deprecated，n 版本後移除）
	{"!!", CompletionItemKindKeyword, "infinite loop (deprecated, use '{ } (true)')", "!! {\n\t$0\n}"},
	{"if", CompletionItemKindKeyword, "if statement (deprecated)", "if ${1:condition} {\n\t$0\n}"},
	{"else", CompletionItemKindKeyword, "else statement (deprecated)", "else {\n\t$0\n}"},
	{"elif", CompletionItemKindKeyword, "else if statement (deprecated)", "elif ${1:condition} {\n\t$0\n}"},
	{"for", CompletionItemKindKeyword, "for loop (deprecated)", "for ${1:condition} {\n\t$0\n}"},
	{"break", CompletionItemKindKeyword, "break statement", "break"},
	{"continue", CompletionItemKindKeyword, "continue statement", "continue"},
	{"return", CompletionItemKindKeyword, "return statement", "return"},
	{"true", CompletionItemKindKeyword, "boolean true", "true"},
	{"false", CompletionItemKindKeyword, "boolean false", "false"},
	{"nil", CompletionItemKindKeyword, "null value", "nil"},
	{"match", CompletionItemKindKeyword, "match expression (deprecated)", "match ${1:expr} {\n\t${2:pattern} => ${3:value},\n\t_ => ${4:default},\n}"},
	{"fn", CompletionItemKindKeyword, "function literal", "fn(${1:params}) {\n\t$0\n}"},
	// 並發關鍵字（上下文關鍵字；th/co/pr 只能寫在 awy 組內）
	{"awy", CompletionItemKindKeyword, "coroutine/thread group", "awy {\n\t$0\n}"},
	{"th", CompletionItemKindKeyword, "OS thread spawn (inside awy; th f(...) or th { ... })", "th {\n\t$0\n}"},
	{"co", CompletionItemKindKeyword, "coroutine spawn (inside awy; co f(...) or co { ... })", "co {\n\t$0\n}"},
	{"pr", CompletionItemKindKeyword, "process spawn (inside awy; pr f(...) or pr { ... })", "pr {\n\t$0\n}"},
}

func hasPrefixIgnoreCase(s, prefix string) bool {
	if len(prefix) > len(s) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		sc := toLower(s[i])
		pc := toLower(prefix[i])
		if sc != pc {
			return false
		}
	}
	return true
}

func toLower(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 32
	}
	return c
}

func toLowerStr(s string) string {
	b := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		b[i] = toLower(s[i])
	}
	return string(b)
}

func containsIgnoreCase(s, lowerQuery string) bool {
	return strings.Contains(toLowerStr(s), lowerQuery)
}

func isWordChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
}
