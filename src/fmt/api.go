package fmt

import (
	"fmt"
	"strings"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

type Formatter struct{}

func NewFormatter() *Formatter {
	return &Formatter{}
}

// LoopStyle 決定 formatter 輸出「循環」時使用的預設寫法。同一個 ForStatement
// AST（條件 / 計數 / 恆真 / 恆假）可以寫成條件前置或條件後置，兩者語義相同，
// 差別只是閱讀順序：
//
//	prefix（預設）: (cond) { }   N * { }   !! { }   ! { }
//	suffix（舊式）: { } (cond)   { } * N   { } (true)   { } ()
type LoopStyle int

const (
	// LoopStylePrefix 條件前置（預設）：`(cond) { }`、`N * { }`、
	// 恆真 `!! { }`、恆假 `! { }`。
	LoopStylePrefix LoopStyle = iota
	// LoopStyleSuffix 條件後置（舊式）：`{ } (cond)`、`{ } * N`、
	// 恆真 `{ } (true)`、恆假 `{ } ()`。
	LoopStyleSuffix
)

// LoopStyleFromName 把 `-loop-style=` 的字串值轉成 LoopStyle。
// 接受 "prefix" / "suffix"（大小寫不敏感）；空字串回傳預設值 prefix。
func LoopStyleFromName(s string) (LoopStyle, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "prefix":
		return LoopStylePrefix, true
	case "suffix":
		return LoopStyleSuffix, true
	}
	return LoopStylePrefix, false
}

func (s LoopStyle) String() string {
	if s == LoopStyleSuffix {
		return "suffix"
	}
	return "prefix"
}

type formatter struct {
	buf         strings.Builder
	indent      int
	sourceLines []string                // original source lines (for blank line detection)
	column      int                     // current output column (0-based)
	stringAlign int                     // alignment column for multi-line string concat continuation lines
	sem         *parser.SemanticContext // 語義 side-table（來自 program.Sem，可為 nil）
	// boolFacts 是布林比較化簡的「單檔可確證」事實表，由 formatProgram 於
	// 遍歷前一次性收集：只有確證為 bool 值的運算元才化簡，option 與未知
	// 一律保留 `== true` / `== false`（見 expr.go 的 boolComparisonFacts）。
	boolFacts *boolComparisonFacts
	// trivia 是 formatter 專用的表層 trivia 表（RTFlags / `{` 同行註釋），
	// 來自 program.FmtTrivia，可為 nil（blob 解碼的 Program 沒有它——fmt/LSP
	// 一律 fresh parse，故實務上不會發生；各存取子皆 nil 安全）。
	// 它與 sem 的差別：sem 服務編譯管線，trivia 只服務排版。
	trivia    *parser.FmtTrivia
	loopStyle LoopStyle // 循環預設寫法（prefix = 條件前置）

	// overflowRelevant 由 checker 計算：標註「含整數溢出運算」的陳述集合。
	// 當非 nil 時，formatter 會移除「無效」的 #{overflow=...} 註解——亦即其
	// 管轄陳述不在集合中的 overflow 註解（例如整行僅字串拼接，中劃線是拼接而非
	// 減法）。為 nil 時退回「保留所有 overflow 註解」的舊行為（不刪除）。
	overflowRelevant map[parser.Statement]bool
	// overflowGoverned 把「獨立成行」的 #{overflow=...} 註解節點對應到其行注解
	// 語意下所管轄的陳述（可能為 nil）。與 overflowRelevant 配套使用：對獨立節點
	// 路徑以 governed 查 relevant。
	overflowGoverned map[*parser.AnnotationStatement]parser.Statement

	// redundantTypes 由呼叫端（LSP 的主動改寫 / 工具鏈）用 checker 判定後傳入：
	// 這些 LetStatement 的顯式型別標註被視為「未書寫」，渲染時不輸出。
	// 與 CLI `no fmt` 先做文字手術再重新解析的結果等價，但不需要改動來源字串，
	// 也不會污染呼叫端持有的 AST（見 stmt.go formatLetStatement 的臨時置空）。
	// nil / 空表 = 保留所有標註的舊行為。
	redundantTypes map[*parser.LetStatement]bool

	// forceInline：僅供 inlineWidth 量測使用 —— 為 true 時，格式化的中綴一律走
	// 單行分支（不因源碼跨行而插入換行），讓量測得到「完全攤平」的宽度。
	forceInline bool

	// foldArmValues：正在折疊的 match（「全臂同一目標賦值」→ `v = subj: { … }`）
	// 的「臂指標 → 應產出的值表達式」對照表。非空時 writeMatchArm 會把該臂的
	// body 陳述換成這條值表達式，使 writeArm 走既有的單行臂路徑把它印成
	// `cond -> <值>`。以臂指標為鍵 ⇒ 嵌套的 match（臂內值本身又是 match）不會
	// 命中，天然不外溢。見 match_assign_fold.go。
	foldArmValues map[*parser.MatchArm]parser.Expression

	// firstStmt 是導入位置歸一化之後的 Program.Statements[0]。formatStatement
	// 用它判定「文件頭說明段」：首條陳述的 Doc 註釋是模組說明，與其後的導入
	// 行之間固定留一個空行；區段內其它導入的分組註釋則緊貼導入。
	firstStmt parser.Statement
	// programDocEmitted：Program.Doc（帶錨點的模組說明）已經輸出，且它自身的
	// 空行由 formatProgram 補齊——避免首條導入的 Doc 分支再補一次空行。
	programDocEmitted bool
}

// hasRT 查詢 IfExpression 的 fmt 往返標誌：查 trivia 表（f.trivia 為 nil 時安全）。
func (f *formatter) hasRT(e *parser.IfExpression, fl parser.RTFlag) bool {
	return f.trivia.HasRTFlag(e, fl)
}

// obcOf 返回節點的 `{` 同行註釋（無則 nil）。
func (f *formatter) obcOf(n parser.Node) *parser.CommentGroup {
	return f.trivia.OpeningBraceCommentOf(n)
}

func (f *formatter) writeIndent() {
	indent := strings.Repeat("    ", f.indent)
	f.buf.WriteString(indent)
	f.column = len(indent)
}

func (f *formatter) write(s string) {
	f.buf.WriteString(s)
	f.column += len(s)
}

// lastByte 回傳已寫出內容的最後一個位元組（尚無內容時回傳 0）。
//
// 用途：`self` 在方法體內一律簡寫成 `.`，但若前一個位元組已經是 `.`——最典型的是
// 區間寫法的 `[0..` 之後接隱式 self 成員——直接寫 `.` 會拼出三點 `...`，而 `...`
// 自 2026-11-04 起是單一 token 的佔位陳述，輸出因此變成語法錯誤（`TestFormatReparseClean`
// 對 `src/std/str.no` 等 17 檔全紅）。這種位置必須退回顯式 `self`。
func (f *formatter) lastByte() byte {
	s := f.buf.String()
	if s == "" {
		return 0
	}
	return s[len(s)-1]
}

func (f *formatter) writef(format string, args ...any) {
	f.buf.WriteString(fmt.Sprintf(format, args...))
}

func (f *formatter) newline() {
	f.buf.WriteString("\n")
	f.writeIndent()
}

// docStartLine returns the first line of the Doc comment before a statement, or 0.

func (f *formatter) formatProgram(p *parser.Program) {
	// 導入位置歸一化：非頂部的導入（代碼之後、塊/函式體內）先搬到頂部區段
	// （import_hoist.go），再做區段規範化：去重、移除無別名的純 std 模組導入、
	// 按字典序排序（imports.go）。
	hoistImports(p)
	normalizeImportRun(p)
	// 布林比較化簡的證據表在遍歷前一次性收集：只有單檔可確證為 bool 值的
	// 運算元才化簡，option / 未知一律保留原比較（見 expr.go）。
	f.boolFacts = collectBoolComparisonFacts(p, f.sem)
	if len(p.Statements) > 0 {
		f.firstStmt = p.Statements[0]
	}
	// 模組 doc（`; [arr](#arr)` 收尾的那段）先輸出：它在 AST 上掛在 Program
	// 而非首個陳述，故不能交給 formatStatement。與陳述的 Doc 一樣保留它與下方
	// 程式碼之間的空行（由 formatStatement 的同一套 hasBlankLineBetween 判定），
	// 否則 `no fmt` 會把檔案頭的空行吃掉、與原檔不一致。
	moduleDocEmitted := false
	if p.Doc != nil && len(p.Doc.List) > 0 {
		f.formatDocComments(p.Doc)
		moduleDocEmitted = true
		f.programDocEmitted = true
	}
	// L0 模組級 `#{native}`：固定輸出在檔案頭（模組 doc 或普通檔案頭註釋之後），
	// 與下方主體（含 L1 的 `#{c}` 等）空一行，與 glossary 的 L0「文件頭注解 +
	// 至少一個空行」規範一致。
	if p.ModuleNative {
		if moduleDocEmitted {
			docLast := p.Doc.List[len(p.Doc.List)-1].Pos.Line
			if p.ModuleNativeLine > docLast+1 {
				f.write("\n\n") // 結束 doc 行，再留一個空行
			} else {
				f.write("\n")
			}
		} else {
			// 模組錨點可選：`#{native}` 上方允許有普通 `;` 註釋，原樣保留，
			// 不可搬到 `#{native}` 下方（那會把檔案頭註釋誤當主體的 Doc）。
			for i := 0; i < p.ModuleNativeLine-1 && i < len(f.sourceLines); i++ {
				line := f.sourceLines[i]
				trimmed := strings.TrimSpace(line)
				if trimmed == "" || strings.HasPrefix(trimmed, ";") || strings.HasPrefix(trimmed, "//") {
					f.write(line + "\n")
				}
			}
		}
		f.write("#{native}\n\n")
		moduleDocEmitted = false // #{native} 已提供與下方內容之間空行
	}
	// 追蹤上一個「有輸出」的頂層陳述，使無輸出的陳述不會產生空白行，且空白行
	// 保留以最後一個有輸出的陳述為基準（見 formatBlockInner 的同名邏輯）。
	lastEmitEndLine := 0
	prevEmitted := false
	for i, stmt := range p.Statements {
		emits := f.statementEmitsSomething(stmt)
		if emits && i == 0 && moduleDocEmitted {
			// 首個陳述緊接在模組 doc 之後：一般陳述按源碼是否留空行決定，
			// 但**導入區段**與模組註釋之間固定空一行（導入區段是獨立的排版
			// 區塊，緊貼模組說明會讓 `; [mod](#mod)` 與 `# std/x` 黏成一體）。
			lastDocLine := p.Doc.List[len(p.Doc.List)-1].Pos.Line
			_, firstIsUse := stmt.(*parser.UseStatement)
			if firstIsUse || (lastDocLine > 0 && f.hasBlankLineBetween(lastDocLine, stmtFirstLine(stmt))) {
				f.write("\n") // bare blank line (no indent)
			}
			f.newline()
		} else if i > 0 && emits {
			prevEndLine := lastEmitEndLine
			currStartLine := stmtFirstLine(stmt)
			_, prevIsFunc := p.Statements[i-1].(*parser.FunctionDefinition)
			_, currIsFunc := stmt.(*parser.FunctionDefinition)
			_, prevIsUse := p.Statements[i-1].(*parser.UseStatement)
			_, currIsUse := stmt.(*parser.UseStatement)
			// 導入區段的排版契約（imports.go / import_hoist.go 保證導入只出現在
			// 頂部連續區段）：
			//   - 導入之間不留空行，但本條導入上方帶註釋/`#{...}` 註解時，註釋塊
			//     與上一條導入之間留一個空行 —— 「註釋 + 導入」是一個 node，
			//     node 之間才分隔。
			//   - 導入區段與其它陳述之間固定一個空行（無論源碼有無）。
			if currIsUse {
				if prevIsUse {
					if f.nodeHeadWillEmit(stmt) {
						f.write("\n") // blank line before the comment group
					}
					f.newline()
				} else {
					f.write("\n") // blank line (no indent)
					f.newline()
				}
			} else if prevIsUse {
				f.write("\n") // blank line (no indent)
				f.newline()
			} else if prevEmitted {
				if prevEndLine == 0 {
					prevEndLine = stmtTokenEndLine(p.Statements[i-1])
				}
				if f.hasBlankLineBetween(prevEndLine, currStartLine) || (prevIsFunc && currIsFunc) || f.nodeHeadWillEmit(stmt) {
					f.newline()
				}
				f.newline()
			} else {
				// 上一個陳述無輸出：仍需換到新行，但不保留空白行
				f.newline()
			}
		}
		f.formatStatement(stmt)
		if emits {
			lastEmitEndLine = stmtTokenEndLine(stmt)
		}
		prevEmitted = emits
	}

	// 輸出尾隨註釋（檔案尾），保留其與上方程式碼之間的空行（與
	// formatTrailingComments 的區塊級邏輯一致）。
	if p.TrailingComments != nil {
		prevLine := lastEmitEndLine
		for _, c := range p.TrailingComments.List {
			if prevLine > 0 && c.Pos.Line > 0 && f.hasBlankLineBetween(prevLine, c.Pos.Line) {
				f.write("\n") // blank line (no indent)
			}
			f.newline()
			f.writeCommentBody(c)
			prevLine = c.Pos.Line
		}
	}
}

// stmtTokenLine returns the first source line of a statement (1-based).
// Every statement's Pos() is its leading token line, so delegating to Pos()
// reproduces the previous per-type switch exactly without the maintenance cost.

// formatProgram parses and formats the given code, returning the formatted
// output (without any guarantee about a trailing newline), a bool indicating
// success, and any parser error messages. On parse error or
// empty/whitespace-only input the bool is false, out is empty, and errs holds
// the parser errors (nil for the empty-input case).
func formatProgram(code string) (out string, ok bool, errs []string) {
	return formatProgramWithLoopStyle(code, LoopStylePrefix)
}

// formatProgramWithLoopStyle 同 formatProgram，但可指定循環輸出風格。
func formatProgramWithLoopStyle(code string, style LoopStyle) (out string, ok bool, errs []string) {
	if strings.TrimSpace(code) == "" {
		return "", false, nil
	}

	l := lexer.New(code)
	p := parser.New(l)
	// S4：取**糖 AST**（SkipLowering），formatter 直接渲染語法節點本身——
	// `?=`、`x = v[i]`、`x: { … }` 的臂模式全部原樣輸出，不再從降糖後的形狀
	// 反推、也不再依賴任何痕跡欄位。
	//
	// 舊的 SkipUnwrapLowering + SkipSafeIndexLowering（「surface」）只保留兩種糖，
	// match 仍在解析期被展開成 if 鏈：那條路無法還原類型 match 的主語與臂模式
	// （`no fmt` 把 `r = x: { i32 -> lo … }` 印成不可重解析的 `r = : { lo } else: { … }`）。
	// 糖形態由 src/fmt/sugar_fmt_ab_test.go 把守：532 個語料檔案逐字節相同，
	// 唯一相異的 type-match.no 正是這一類被修好的檔案。
	p.SkipLowering = true
	program := p.ParseProgram()

	// 如果解析失敗，返回原始碼，不修改；並透出錯誤訊息讓上層（如 `no fmt`）回報
	if len(p.Errors()) > 0 {
		return "", false, p.Errors()
	}

	return formatProgramASTWithLoopStyle(program, code, style)
}

// formatProgramAST formats an already-parsed program. The original source is
// required so the formatter can preserve blank lines between statements and
// comments (see hasBlankLineBetween). Callers that already hold a *parser.Program
// (e.g. the LSP, which parses each document for indexing) should parse once and
// call this instead of re-lexing and re-parsing the source.

// formatProgramAST formats an already-parsed program. The original source is
// required so the formatter can preserve blank lines between statements and
// comments (see hasBlankLineBetween). Callers that already hold a *parser.Program
// (e.g. the LSP, which parses each document for indexing) should parse once and
// call this instead of re-lexing and re-parsing the source.
func formatProgramAST(program *parser.Program, code string) (out string, ok bool, errs []string) {
	return formatProgramASTWithLoopStyle(program, code, LoopStylePrefix)
}

// formatProgramASTWithLoopStyle 同 formatProgramAST，但可指定循環輸出風格。
func formatProgramASTWithLoopStyle(program *parser.Program, code string, style LoopStyle) (out string, ok bool, errs []string) {
	if program == nil || (len(program.Statements) == 0 && !program.ModuleNative) {
		return "", false, nil
	}

	sourceLines := strings.Split(code, "\n")
	f := &formatter{
		sourceLines: sourceLines,
		sem:         program.Sem,
		trivia:      program.FmtTrivia,
		loopStyle:   style,
	}
	f.formatProgram(program)

	return f.buf.String(), true, nil
}

// formatProgramASTWithOverflow 同 formatProgramASTWithLoopStyle，但傳入由 checker
// 計算的 overflow 註解相關性資訊（relevant / governed）。relevant 為 nil 時退回舊行為
// （不移除任何 overflow 註解）；governed 配合 relevant 處理「獨立成行」overflow 註解。
func formatProgramASTWithOverflow(program *parser.Program, code string, style LoopStyle, relevant map[parser.Statement]bool, governed map[*parser.AnnotationStatement]parser.Statement) (out string, ok bool, errs []string) {
	if program == nil || len(program.Statements) == 0 {
		return "", false, nil
	}

	sourceLines := strings.Split(code, "\n")
	f := &formatter{
		sourceLines:      sourceLines,
		sem:              program.Sem,
		trivia:           program.FmtTrivia,
		loopStyle:        style,
		overflowRelevant: relevant,
		overflowGoverned: governed,
	}
	f.formatProgram(program)

	return f.buf.String(), true, nil
}

// FormatProgramWithOverflow 與 FormatProgram 同，但移除「無效」的 #{overflow=...}
// 註解（其管轄陳述不含整數運算，如整行僅字串拼接）。relevant 為 nil 時退回舊行為。
// 循環風格固定為 prefix；需要 -loop-style 的呼叫端改用下面帶 style 的版本。
func FormatProgramWithOverflow(program *parser.Program, source string, relevant map[parser.Statement]bool, governed map[*parser.AnnotationStatement]parser.Statement) string {
	return FormatProgramWithOverflowAndLoopStyle(program, source, LoopStylePrefix, relevant, governed)
}

// FormatProgramWithOverflowAndLoopStyle 同 FormatProgramWithOverflow，但可指定循環
// 輸出風格。CLI 的主動改寫路徑（computeFmtResult）必須走這裡：過去本函式硬編碼
// LoopStylePrefix，導致 `no fmt -loop-style=suffix` 只在解析失敗的 fallback 生效。
func FormatProgramWithOverflowAndLoopStyle(program *parser.Program, source string, style LoopStyle, relevant map[parser.Statement]bool, governed map[*parser.AnnotationStatement]parser.Statement) string {
	out, ok, _ := formatProgramASTWithOverflow(program, source, style, relevant, governed)
	if !ok {
		return source
	}
	return ensureTrailingNewline(out)
}

// Format reformats a code fragment. It does NOT add a trailing newline; callers
// that format a complete source file should use FormatFile instead. This keeps
// the fragment-level contract stable for unit tests and inline formatting.
// Parse errors are silently ignored (the original code is returned) — callers
// that need to surface errors should use FormatFileWithErrors.

// Format reformats a code fragment. It does NOT add a trailing newline; callers
// that format a complete source file should use FormatFile instead. This keeps
// the fragment-level contract stable for unit tests and inline formatting.
// Parse errors are silently ignored (the original code is returned) — callers
// that need to surface errors should use FormatFileWithErrors.
func Format(code string) string {
	out, ok, _ := formatProgram(code)
	if !ok {
		return code
	}
	return strings.TrimRight(out, "\n")
}

// ensureTrailingNewline guarantees s ends with exactly one newline.
// Multiple trailing newlines are collapsed to one; a missing trailing newline
// is appended. Empty input is returned unchanged.

// ensureTrailingNewline guarantees s ends with exactly one newline.
// Multiple trailing newlines are collapsed to one; a missing trailing newline
// is appended. Empty input is returned unchanged.
func ensureTrailingNewline(s string) string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return ""
	}
	return s + "\n"
}

// FormatFile formats a complete source file and guarantees the output ends
// with exactly one trailing newline (an empty line at EOF). Missing trailing
// newlines are appended; multiple trailing blank lines are collapsed to one.
// Unparseable or empty input is returned unchanged so the formatter never
// mangles a file it cannot understand. Parse errors are silently ignored
// (the original code is returned) — callers that need to surface errors should
// use FormatFileWithErrors.

// FormatFile formats a complete source file and guarantees the output ends
// with exactly one trailing newline (an empty line at EOF). Missing trailing
// newlines are appended; multiple trailing blank lines are collapsed to one.
// Unparseable or empty input is returned unchanged so the formatter never
// mangles a file it cannot understand. Parse errors are silently ignored
// (the original code is returned) — callers that need to surface errors should
// use FormatFileWithErrors.
func FormatFile(code string) string {
	out, ok, _ := formatProgram(code)
	if !ok {
		return code
	}
	return ensureTrailingNewline(out)
}

// FormatFileWithErrors behaves like FormatFile but also returns any parser
// error messages encountered while parsing the source. When parsing fails, out
// is the original (unchanged) code and errs holds the parser errors so callers
// such as `no fmt` can report them to the user instead of silently leaving the
// file untouched. errs is nil when formatting succeeded.

// FormatFileWithErrors behaves like FormatFile but also returns any parser
// error messages encountered while parsing the source. When parsing fails, out
// is the original (unchanged) code and errs holds the parser errors so callers
// such as `no fmt` can report them to the user instead of silently leaving the
// file untouched. errs is nil when formatting succeeded.
func FormatFileWithErrors(code string) (out string, errs []string) {
	return FormatFileWithErrorsAndLoopStyle(code, LoopStylePrefix)
}

// FormatFileWithErrorsAndLoopStyle behaves like FormatFileWithErrors but also
// selects the loop-spelling style (see LoopStyle).
func FormatFileWithErrorsAndLoopStyle(code string, style LoopStyle) (out string, errs []string) {
	o, ok, perrs := formatProgramWithLoopStyle(code, style)
	if !ok {
		return code, perrs
	}
	return ensureTrailingNewline(o), nil
}

// FormatFileWithLoopStyle behaves like FormatFile but renders loops in the
// requested style (see LoopStyle).
func FormatFileWithLoopStyle(code string, style LoopStyle) string {
	out, ok, _ := formatProgramWithLoopStyle(code, style)
	if !ok {
		return code
	}
	return ensureTrailingNewline(out)
}

// FormatProgram formats an already-parsed program. The original source must be
// supplied so blank lines between statements/comments are preserved. Callers
// that already parsed the source (e.g. the LSP, which parses each document for
// indexing) should use this instead of FormatFile to avoid re-lexing and
// re-parsing. When the program is nil or empty, the original source is returned
// unchanged.

// FormatProgram formats an already-parsed program. The original source must be
// supplied so blank lines between statements/comments are preserved. Callers
// that already parsed the source (e.g. the LSP, which parses each document for
// indexing) should use this instead of FormatFile to avoid re-lexing and
// re-parsing. When the program is nil or empty, the original source is returned
// unchanged.
func FormatProgram(program *parser.Program, source string) string {
	out, ok, _ := formatProgramAST(program, source)
	if !ok {
		return source
	}
	return ensureTrailingNewline(out)
}

func (f *Formatter) Format(code string) string {
	return Format(code)
}

func (f *Formatter) FormatFile(code string) string {
	return FormatFile(code)
}
