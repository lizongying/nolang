package fmt

import (
	"fmt"
	"os"
	"strings"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// formatStatement formats a single statement. It returns true if it wrote any
// visible output, false if the statement is a no-op (synthetic `let`, bare `;`
// expression, or a block-scoped overflow annotation that was already active and
// thus emitted nothing). The caller uses this to skip the inter-statement gap so
// a no-op statement produces zero output (no blank line) — essential for idempotency.
func (f *formatter) formatStatement(stmt parser.Statement) bool {
	// Skip compiler-injected synthetic statements (e.g., `it = matched`)
	if ls, ok := stmt.(*parser.LetStatement); ok && ls.IsSynthetic {
		return false
	}
	// Use CommentedNode interface to get Doc comments
	var doc *parser.CommentGroup
	if d, ok := stmt.(interface{ GetDoc() *parser.CommentGroup }); ok {
		doc = d.GetDoc()
	}
	// 輸出語句前的註釋（Doc），保留註釋與語句之間的空行
	f.formatDocComments(doc)
	if doc != nil && len(doc.List) > 0 {
		lastDocLine := doc.List[len(doc.List)-1].Pos.Line
		stmtLine := stmtTokenLine(stmt)
		// 用 hasBlankLineBetween 偵測「語句前是否真的有空行」，而非單純行號落差：
		// 區塊級 #{overflow=...} 經 attachedAnnotations 合併到每個陳述、又由
		// propagateBlockScopedOverflow 以獨立註解陳述形式存在，formatter 會把註解
		// 印在 Doc 與陳述本體之間的一行上；若用 stmtLine > lastDocLine+1，二次
		// 格式化時陳述 token 行號被這一行推後，會誤判「有空行」而插入空行、再被
		// 偵測、再插入（非冪等）。hasBlankLineBetween 會略過 overflow 註解行，
		// 正確反映「用戶究竟有無在 Doc 與陳述間留空行」。
		// 導入語句的 Doc 註釋分兩種，排版不同：
		//   - 文件頭說明段（首條語句的 Doc，例如模組說明）與導入之間固定留
		//     一個空行（規則：導入與頂部模組註釋間距一行）；
		//   - 導入區段內的**分組註釋**緊貼它所註釋的導入，與上一條導入之間
		//     的空行由 formatProgram 的間隙邏輯負責——否則「導入之間不留空行」
		//     會失效。
		_, isUse := stmt.(*parser.UseStatement)
		switch {
		case isUse && !f.programDocEmitted && stmt == f.firstStmt:
			f.write("\n") // 文件頭說明段與首條導入之間固定一空行
		case isUse:
			// 分組註釋：緊貼導入，不保留源碼空行。
		case lastDocLine > 0 && f.hasBlankLineBetween(lastDocLine, stmtLine):
			// Preserve blank line between last Doc comment and statement
			f.write("\n") // bare blank line (no indent)
		}
		// 獨立 #{...} 註解若因 activeOverflow 去重而不輸出本體，就只有其 Doc
		// 會印出；此時不可收尾換行，否則會留下只有縮排的空行（非冪等）。行尾
		// 交由下一條陳述的 gap 邏輯或區塊的 `}` 收束。
		emitBody := true
		if as, ok := stmt.(*parser.AnnotationStatement); ok {
			emitBody = f.annotationStatementEmits(as)
		}
		if emitBody {
			f.newline() // indent for statement
		}
	}

	// Output attached annotations before the statement.
	// 平台/泛型註解（如 #{mac-arm64}）是陳述級附加，每次都輸出；overflow 註解則是
	// 區塊級：parser 的 propagateBlockScopedOverflow 已將其合併進區塊內每個陳述的
	// side-table，若在此對每個陳述都輸出會重複印 N 次。故 overflow 走 activeOverflow
	// 去重（模式不變則跳過），平台/泛型註解不受影響照常輸出。兩者分屬不同行。
	// 尾隨註解（`stmt #{...}`）收集起來，待陳述本體輸出後寫在同一行後方。
	var trailingAnns []*parser.AnnotationEntry
	if anns := f.attachedAnnotations(stmt); len(anns) > 0 {
		if os.Getenv("NOLANG_FMTDBG") != "" {
			fmt.Fprintf(os.Stderr, "[DBG] formatStatement attached-overflow on %T\n", stmt)
		}
		var others []*parser.AnnotationEntry
		var overflowModes []string
		seenMode := make(map[string]bool)
		for _, e := range anns {
			if e.Trailing {
				trailingAnns = append(trailingAnns, e)
				continue
			}
			if e.Key == "overflow" {
				// 無效 overflow：被標註陳述不含整數溢出運算（如整行僅字串拼接），
				// 註解對溢出毫無作用，`no fmt` 應移除。overflowRelevant 為 nil 時
				// 退回舊行為（保留）。
				// 例外：附加在裸 `->` 臂上的註解是語法上必要的——刪掉後下一輪
				// parse 會把 `->` 摺疊成上一條 cond 臂的 else 並報 k3r7mbqd
				//（見 annotationGuardsBareElse）。
				if !f.overflowEntryEffective(stmt) && !f.statementIsBareWildcardArm(stmt) {
					continue
				}
				if m := overflowModeStringOf(e); m != "" && !seenMode[m] {
					seenMode[m] = true
					overflowModes = append(overflowModes, m)
				}
			} else {
				others = append(others, e)
			}
		}
		if len(others) > 0 || len(overflowModes) > 0 {
			// 多個註解合併為單行：#{mac-arm64, overflow=wrap}。overflow 與
			// 平台/泛型等其它鍵同屬一行，避免為 overflow 多佔一行（否則幾乎
			// 每條含算術的陳述都自帶一行、嚴重膨脹且影響冪等）。
			f.write("#{")
			first := true
			for _, e := range others {
				if !first {
					f.write(", ")
				}
				f.write(e.String())
				first = false
			}
			if len(overflowModes) > 0 {
				if !first {
					f.write(", ")
				}
				f.write("overflow=")
				f.write(strings.Join(overflowModes, ","))
			}
			f.write("}")
			f.newline()
		}
	}

	emitted := true
	switch s := stmt.(type) {
	case *parser.UseStatement:
		f.formatUseStatement(s)
	case *parser.ExportStatement:
		f.formatExportStatement(s)
	case *parser.LetStatement:
		f.formatLetStatement(s)
	case *parser.TypeAlias:
		f.formatTypeAlias(s)
	case *parser.ReturnStatement:
		f.formatReturnStatement(s)
	case *parser.ExpressionStatement:
		if sm, ok := s.Expression.(*parser.SurfaceMatch); ok {
			// 「全臂同一目標賦值」的 match 折疊成 `v = subj: { … }`（值語境）。
			// 判據與理由見 match_assign_fold.go；不可折疊時走下面的常規路徑。
			if name, vals, foldable := f.foldableMatchAssign(sm); foldable {
				f.write(name)
				f.write(" = ")
				prev := f.foldArmValues
				f.foldArmValues = vals
				f.formatSurfaceMatch(sm)
				f.foldArmValues = prev
				break
			}
		}
		if s.Expression != nil {
			f.formatExpression(s.Expression)
		} else if isUnderscorePlaceholder(s) {
			// 用戶寫下的 `_` 佔位陳述（`-> _`、塊內裸 `_`）：語意是「不處理」的
			// no-op，但拼寫與留空的臂（`->`）不同，吞掉會破壞 `no fmt` 冪等。
			f.write("_")
		} else {
			// nil expression = bare { from condition: { body } syntax — skip silently
			emitted = false
		}
	case *parser.EmptyStatement:
		// `...` 佔位陳述原樣印回。它在 AST 裡有節點、在 HIR 裡被丟棄（不產生
		// 任何程式碼），fmt 兩邊都不能少：少了這個 case，每次 `no fmt` 都會把
		// 使用者的佔位符靜默刪掉。
		f.write("...")
	case *parser.FunctionDefinition:
		f.formatFunctionDefinition(s)
	case *parser.ForStatement:
		f.formatForStatement(s)
	case *parser.ChanSendStatement:
		// `ch <- v`
		f.formatExpression(s.Chan)
		f.write(" <- ")
		f.formatExpression(s.Value)
	case *parser.BreakStatement:
		f.formatBreakStatement(s)
	case *parser.ContinueStatement:
		f.formatContinueStatement(s)
	case *parser.BlockStatement:
		f.formatBlockStatement(s)
	case *parser.ProcessSpawnStatement:
		// 两种形状，都带空格：`pr{...}` 会拼成一个 IDENT（`pr`），
		// `acf(x)` 同理 —— `pr` 是上下文关键字，靠空格断开。
		f.write("pr")
		if s.Body != nil {
			f.write(" ")
			f.formatBlockStatement(s.Body)
			return true
		}
		if s.Call != nil {
			f.write(" ")
			f.formatExpression(s.Call)
		}
	case *parser.BlockMatchStatement:
		f.formatBlockMatchStatement(s)
	case *parser.EnumDefinition:
		f.formatEnumDefinition(s)
	case *parser.TaggedEnumDefinition:
		f.formatTaggedEnumDefinition(s)
	case *parser.InterfaceDefinition:
		f.formatInterfaceDefinition(s)
	case *parser.StructDefinition:
		f.formatStructDefinition(s)
	case *parser.MultiAssignStatement:
		f.formatMultiAssignStatement(s)
	case *parser.UnwrapAssignStatement:
		if s.Target != nil {
			f.formatExpression(s.Target)
			// lowering 只會為來源中顯式寫下的 `?=` 產生此節點（自動上拋的
			// maybeAutoPropagateIndex 已移除），故一律渲染回 `?=`。
			f.write(" ?= ")
		} else if s.Name != nil {
			f.formatExpression(s.Name)
			f.write(" ?= ")
		} else {
			// 裸形態 `?= expr`：無目標，僅求值並上拋失敗。
			f.write("?= ")
		}
		f.formatExpression(s.Value)
	case *parser.ExternStatement:
		f.formatExternStatement(s)
	case *parser.AnnotationStatement:
		if !f.formatAnnotationStatement(s) {
			emitted = false
		}
	}

	// 尾隨註解：寫回陳述同一行的後方（位置規則只允許「上方獨立成行」或「同一行
	// 尾隨」，搬到上方或丟掉都會改變使用者寫下的位置）。輸出在行內註釋之前，
	// 得到 `stmt #{...} ; comment`。
	if len(trailingAnns) > 0 {
		f.write(" #{")
		for i, e := range trailingAnns {
			if i > 0 {
				f.write(", ")
			}
			f.write(e.String())
		}
		f.write("}")
	}

	// For FunctionDefinition and ForStatement, inline comment is handled inside the specific formatter.
	// For other statement types, output inline comment here.
	if _, isFunc := stmt.(*parser.FunctionDefinition); !isFunc {
		var comment *parser.CommentGroup
		if c, ok := stmt.(interface{ GetComment() *parser.CommentGroup }); ok {
			comment = c.GetComment()
		}
		f.formatInlineComment(comment)
	}
	return emitted
}

// isStandaloneIfThen reports whether stmt is a standalone if-then
// (`cond -> body`, RTStandalone) that still lacks an else branch.
func (f *formatter) isStandaloneIfThen(stmt parser.Statement) bool {
	es, ok := stmt.(*parser.ExpressionStatement)
	if !ok || es.Expression == nil {
		return false
	}
	ie, ok := es.Expression.(*parser.IfExpression)
	if !ok {
		return false
	}
	return f.hasRT(ie, parser.RTStandalone) &&
		!f.hasRT(ie, parser.RTMatchWildcard) &&
		ie.Alternative == nil
}

// isBareElseAfterIfThen reports whether cur is a bare wildcard `-> body` arm
// (RTStandalone + RTMatchWildcard) that directly follows an else-less standalone
// if-then (prev) in the same block. Such a pair is semantically an if/else; the
// parser normally folds the `->` into the if's Alternative, but a preceding
// standalone `#{...}` annotation makes parseAnnotationStatement consume the `->`
// first, bypassing that folding and leaving two sibling statements. The
// formatter must render this shape identically to the folded one (a blank line
// before the else) to stay idempotent.
func (f *formatter) isBareElseAfterIfThen(prev, cur parser.Statement) bool {
	if prev == nil {
		return false
	}
	es, ok := cur.(*parser.ExpressionStatement)
	if !ok || es.Expression == nil {
		return false
	}
	ie, ok := es.Expression.(*parser.IfExpression)
	if !ok {
		return false
	}
	if !f.hasRT(ie, parser.RTStandalone) || !f.hasRT(ie, parser.RTMatchWildcard) {
		return false
	}
	return f.isStandaloneIfThen(prev)
}

// isUnderscorePlaceholder reports whether stmt is a bare `_` no-op statement
// written by the user (`-> _` in a match arm, or `_` alone in a block). The
// parser has no prefix handler for UNDERSCORE, so it leaves an
// ExpressionStatement whose Expression is nil but whose Token is still `_`.
// That nil makes it look identical to the `;`-separator / synthetic placeholders
// the formatter filters out, so every site that drops nil-expression statements
// must exempt this shape: `_` is the explicit "deliberately do nothing" marker
// and its spelling has to survive `no fmt`.
func isUnderscorePlaceholder(stmt parser.Statement) bool {
	es, ok := stmt.(*parser.ExpressionStatement)
	return ok && es.Expression == nil && es.Token.Type == lexer.UNDERSCORE
}

// statementEmitsSomething reports whether formatting this statement will produce
// any visible output. It mirrors the emit logic of formatStatement without
// side effects (except reading the read-only f.activeOverflow for overflow
// de-duplication), so callers can decide whether to insert the inter-statement
// gap. Synthetic `let`s, bare `;` expressions, and block-scoped overflow
// annotations that are already active emit nothing.
func (f *formatter) statementEmitsSomething(stmt parser.Statement) bool {
	switch s := stmt.(type) {
	case *parser.AnnotationStatement:
		// 即使註解本身因去重而不輸出，其前置 Doc 註釋仍會被 formatStatement
		// 印出，因此仍算「有輸出」：否則呼叫端 (formatBlockInner) 會因為
		// emits==false 而跳過換行，formatStatement 的 formatDocComments 就把
		// 註解直接接在上一條陳述結尾（典型：gzip.no 的
		// `}; FHCRC (bit 0) — 2 bytes CRC16`），非冪等。
		return f.annotationStatementEmits(s) || f.hasDocComment(s)
	case *parser.LetStatement:
		return !s.IsSynthetic
	case *parser.ExpressionStatement:
		return s.Expression != nil || isUnderscorePlaceholder(s)
	}
	return true
}

// overflowEntryEffective 報告一個 overflow 註解條目是否「有效」（其管轄陳述含整數
// 運算，會真的發生溢出）。gov 為該 overflow 註解所管轄的陳述：獨立成行節點路徑透過
// f.overflowGoverned 查得；附加（IDENT 起始）路徑直接以被標註陳述本身傳入。
//
// 當未提供 overflowRelevant / overflowGoverned（任一為 nil）時，退回「保留所有
// overflow 註解」的舊行為，視所有 overflow 為有效。此保守設計確保無型別資訊的場景
// （如 LSP 純格式化）不會誤刪。governed 為 nil（註解後方無被管轄陳述）亦視為無效。
func (f *formatter) overflowEntryEffective(gov parser.Statement) bool {
	if f.overflowRelevant == nil || f.overflowGoverned == nil {
		return true
	}
	if gov == nil {
		return false
	}
	return f.overflowRelevant[gov]
}

// statementIsBareWildcardArm reports whether stmt prints as a standalone
// `-> body` arm (as opposed to a `cond -> body` arm). An annotation attached
// to such a statement may be ineffective for overflow yet still load-bearing:
// see annotationGuardsBareElse.
func (f *formatter) statementIsBareWildcardArm(stmt parser.Statement) bool {
	es, ok := stmt.(*parser.ExpressionStatement)
	if !ok || es.Expression == nil {
		return false
	}
	ie, ok := es.Expression.(*parser.IfExpression)
	if !ok {
		return false
	}
	return (f.hasRT(ie, parser.RTStandalone) || f.hasRT(ie, parser.RTPipelineValue)) &&
		f.hasRT(ie, parser.RTMatchWildcard)
}

// annotationGuardsBareElse reports whether a standalone #{...} annotation is
// load-bearing purely because of its position: it sits immediately before a
// bare wildcard arm (`-> body`). The parser's else-folding only looks at the
// directly preceding statement; an intervening annotation statement keeps the
// `->` as a separate sibling instead of folding it into the previous
// `cond ->` as an else. If `no fmt` removes the annotation as "ineffective",
// the next parse sees a bare `->` outside an if-group and rejects the file
// (k3r7mbqd) — the formatter would emit source it cannot read back.
// Real victim: awk.no awk-is-numeric's `#{overflow=wrap}` before `-> yes = false`.
//
// The same annotation may instead be *attached* to the `->` statement by the
// parser (no standalone AnnotationStatement at all); formatStatement checks
// statementIsBareWildcardArm on that path too.
func (f *formatter) annotationGuardsBareElse(s *parser.AnnotationStatement) bool {
	return f.statementIsBareWildcardArm(f.overflowGoverned[s])
}

// annotationStatementEmits reports whether a standalone #{...} annotation
// statement will actually emit output. With `#{overflow=...}` as a line
// annotation (no more cross-statement de-duplication) every entry is emitted
// verbatim, so any non-overflow entry — or an effective overflow entry — yields
// output. An annotation whose only entry is an *ineffective* overflow (its
// governed statement has no integer arithmetic) emits nothing and must report
// false here so the enclosing gap logic does not leave a dangling blank line.
func (f *formatter) annotationStatementEmits(s *parser.AnnotationStatement) bool {
	if f.annotationGuardsBareElse(s) {
		return true
	}
	gov := f.overflowGoverned[s]
	for _, e := range s.Entries {
		if e.Key == "overflow" {
			if f.overflowEntryEffective(gov) {
				return true
			}
			continue
		}
		return true
	}
	return false
}

func (f *formatter) formatUseStatement(s *parser.UseStatement) {
	// 當前包模組寫作 `# /mod`（`#` 後**有空格**，'/' 不進 Path）；不得
	// 正規化成 `# mod`（會被當成包名導入），也不得改寫成無空格的 `#/mod`。
	if s.CurrentPackage {
		f.write("# /")
	} else {
		f.write("# ")
	}
	f.write(s.Path)
	if s.Function != "" {
		f.write(".")
		f.write(s.Function)
	}
	if s.Alias != "" {
		// 一律輸出裸別名（`# path.fn alias`）。checker 的 tgutu5g0 HINT 建議
		// 汰換 `as` 寫法；若 formatter 原樣保留，跑完 fmt 仍會被同一條 HINT
		// 提醒。parser 兩種寫法等價（只差 AsKeyword flag，不進語意），故此
		// 正規化是安全且可往返的（冪等由 imports_test.go 釘住）。
		f.write(" ")
		f.write(s.Alias)
	}
}

func (f *formatter) formatExportStatement(s *parser.ExportStatement) {
	if s.CurrentPackage {
		f.write("@ /")
	} else {
		f.write("@ ")
	}
	f.write(s.Path)
	if s.Function != "" {
		f.write(".")
		f.write(s.Function)
	}
	if s.Alias != "" {
		f.write(" ")
		f.write(s.Alias)
	}
}

func (f *formatter) formatTypeAlias(s *parser.TypeAlias) {
	f.write(s.Name)
	f.write(" = ")
	if s.IsUnion() {
		for i, t := range s.Union.Types {
			if i > 0 {
				f.write(" | ")
			}
			f.write(t.String())
		}
	} else if s.Type != nil {
		if ft, ok := s.Type.(*parser.FunctionType); ok {
			f.formatFunctionTypeAlias(ft)
		} else {
			f.write(s.Type.String())
		}
	}
}

// formatFunctionTypeAlias outputs a function type in alias syntax: (params)(results)?

// formatFunctionTypeAlias outputs a function type in alias syntax: (params)(results)?
func (f *formatter) formatFunctionTypeAlias(ft *parser.FunctionType) {
	f.write("(")
	for i, p := range ft.Params {
		if i > 0 {
			f.write(", ")
		}
		if p.Name != "" {
			f.write(p.Name)
			f.write(" ")
		}
		f.write(p.Type.String())
	}
	f.write(")")
	if len(ft.Results) > 0 {
		f.write(" (")
		for i, r := range ft.Results {
			if i > 0 {
				f.write(", ")
			}
			if r.Name != "" {
				f.write(r.Name)
				f.write(" ")
			}
			f.write(r.Type.String())
		}
		f.write(")")
	}
}

func (f *formatter) formatLetStatement(s *parser.LetStatement) {
	// 主動改寫：把冗餘的顯式型別標註視為「未書寫」。只在渲染本陳述期間暫時
	// 置空 s.Type，結束後還原——呼叫端（LSP 的 doc.AST / 工具鏈）持有的樹不被
	// 改動，且 boolFacts 已在 formatProgram 開頭收集完畢，不受這裡影響。
	// s.Type 為 nil 時，下方所有型別輸出分支與「值為 ArrayLiteral」的切片風格
	// 分支都不觸發，正好與 `no fmt` 先移除標註再重新解析得到的樹一致。
	if f.redundantTypes != nil && f.redundantTypes[s] {
		orig := s.Type
		s.Type = nil
		defer func() { s.Type = orig }()
	}
	f.formatExpression(s.Name)
	// S3 修復後，lowering 不再就地寫 `s.Type = &NullableType{IsInferred: true}`；
	// 推斷型別改走 Program.Sem.InferredType side-table。當 AST Type 為空但
	// side-table 帶有推斷型別時，formatter 必須視為隱式可選型別、跳過渲染——
	// 這與舊版 `*NullableType.IsInferred` 路徑逐字節相同。
	// ⚠️ 必須同時要求 `s.Type == nil`：side-table 的推斷事實不問原始碼有沒有寫
	// 型別，`res ?i64 = a[off + 1]` 這種「用戶顯式寫了 ?i64、推斷也得到 ?i64」
	// 的陳述在糖形態下照樣會被寫入推斷。少了這個守衛，顯式標註會被當成推斷而
	// 整段消失（`no fmt` 把 `res ?i64 = …` 印成 `res = …`）。
	hasInferred := f.sem != nil && s.Type == nil && f.sem.HasInferredType(s)
	// Render array/slice type: a [3]u16, v []u8, a [?]u16
	if at, ok := s.Type.(*parser.ArrayType); ok {
		if at.IsInferred {
			// 推斷型別：checker 合成、原始碼未書寫，不渲染。否則會把合成型別
			// （其 size/elem 的 token literal 可能為合成值，如複用變數名 "hash"）
			// 印出，且二次格式化無法還原 → 非冪等。原始碼沒寫型別就不印。
		} else {
			f.write(" [")
			if at.Size != nil {
				f.formatExpression(at.Size)
			} else {
				f.write("?") // [?] — infer size from literal
			}
			f.write("]")
			// Only output element type if explicitly written (not inferred default i64)
			if at.Elem != nil && !elemTypeInferred(at.Elem) {
				f.write(at.Elem.String())
			}
		}
	} else if st, ok := s.Type.(*parser.SliceType); ok && !st.IsInferred {
		f.write(" []")
		// Only output element type if explicitly written (not inferred default i64)
		if st.Elem != nil && !elemTypeInferred(st.Elem) {
			f.write(st.Elem.String())
		}
	} else if nt, ok := s.Type.(*parser.NamedType); ok && nt.Value != "" && !nt.IsInferred {
		f.write(" ")
		f.write(nt.Value)
	} else if nt, ok := s.Type.(*parser.NullableType); ok && !nt.IsInferred && !hasInferred {
		f.write(" ?")
		f.write(nt.Type.String())
	} else if mt, ok := s.Type.(*parser.MapType); ok && !mt.IsInferred {
		// map 型別：輸出 " [K]V"（MapType.String() 已回傳 "[K]V" 形式）。
		// IsInferred（parser 從右值推斷，如 `m = make-map()`）不渲染：原始碼未
		// 書寫型別，渲染會無中生有地加上 `[K]V` 標註，破壞冪等。
		f.write(" ")
		f.write(mt.String())
	} else if ct, ok := s.Type.(*parser.ChanType); ok && !ct.IsInferred {
		// 通道型別 `ch chan[T]`。與 map 同口徑：String() 已是 `chan[T]` 拼寫。
		f.write(" ")
		f.write(ct.String())
	}
	if s.Value != nil && !f.trivia.HasRTFlag(s, parser.RTChanDecl) {
		f.write(" = ")
		f.stringAlign = f.column
		// 當 ArraySize > 0 且值為 ArrayLiteral（由 [1, 2, 3] 轉換而來）
		// 以切片風格輸出 [1, 2, 3]，避免重複 size
		if at, ok := s.Type.(*parser.ArrayType); ok {
			if intLit, ok := at.Size.(*parser.IntegerLiteral); ok && intLit.Value > 0 {
				if arr, ok := s.Value.(*parser.ArrayLiteral); ok && isSliceConverted(arr) {
					f.write("[")
					multiLine := len(arr.Elements) > 8
					if multiLine {
						f.indent++
					}
					for i, el := range arr.Elements {
						if i > 0 && !(multiLine && i%8 == 0) {
							f.write(", ")
						}
						if multiLine && i%8 == 0 {
							f.newline()
						}
						f.formatExpression(el)
						if multiLine && (i%8 == 7 || i == len(arr.Elements)-1) {
							f.write(",")
						}
					}
					if multiLine {
						f.indent--
						f.newline()
					}
					f.write("]")
				} else {
					f.formatExpression(s.Value)
				}
			} else {
				f.formatExpression(s.Value)
			}
		} else {
			f.formatExpression(s.Value)
		}
		f.stringAlign = 0
	}
}

// formatMultiAssignStatement: q, r = func(args)

// formatMultiAssignStatement: q, r = func(args)
func (f *formatter) formatMultiAssignStatement(s *parser.MultiAssignStatement) {
	for i, target := range s.Targets {
		if i > 0 {
			f.write(", ")
		}
		f.formatExpression(target)
	}
	if s.Value != nil {
		f.write(" = ")
		f.formatExpression(s.Value)
	}
}

// isSliceConverted checks if ArrayLiteral was converted from SliceLiteral.
// 直接讀取 ArrayLiteral.WasSliceLiteral 欄位（由 parser 在轉換時設置），
// 避免依賴 Size.Token.Literal == "[" 的隱式 token 約定。

// isSliceConverted checks if ArrayLiteral was converted from SliceLiteral.
// 直接讀取 ArrayLiteral.WasSliceLiteral 欄位（由 parser 在轉換時設置），
// 避免依賴 Size.Token.Literal == "[" 的隱式 token 約定。
func isSliceConverted(arr *parser.ArrayLiteral) bool {
	return arr.WasSliceLiteral
}

// elemTypeInformed 判斷陣列/切片的元素型別是否為 parser 推斷。
// 直接讀取 IsInferred 欄位（parser 在推斷位置顯式設置），
// 避免依賴 token 位置相等啟發式。

// elemTypeInformed 判斷陣列/切片的元素型別是否為 parser 推斷。
// 直接讀取 IsInferred 欄位（parser 在推斷位置顯式設置），
// 避免依賴 token 位置相等啟發式。
func elemTypeInferred(t parser.Type) bool {
	switch typ := t.(type) {
	case *parser.NamedType:
		return typ.IsInferred
	case *parser.SliceType:
		return typ.IsInferred
	case *parser.ArrayType:
		return typ.IsInferred
	case *parser.NullableType:
		return typ.IsInferred
	}
	return false
}

func (f *formatter) formatReturnStatement(s *parser.ReturnStatement) {
	// 別名關鍵字 `rtn` 保留源碼拼寫（lexer 將 rtn 映射為 RETURN token，Literal 仍為 "rtn"）。
	if s.Token.Literal == "rtn" {
		f.write("rtn")
	} else {
		f.write("return")
	}
	if s.ReturnValue != nil {
		f.write(" ")
		f.formatExpression(s.ReturnValue)
	}
}

func (f *formatter) formatFunctionDefinition(s *parser.FunctionDefinition) {
	f.write(s.Name)
	// 只顯示明確泛型參數（大寫），跳過隱式推斷的單字母小寫泛型
	explicitGenericParams := filterExplicitGenericParams(s.GenericParams)
	if len(explicitGenericParams) > 0 {
		f.write("<")
		for i, gp := range explicitGenericParams {
			if i > 0 {
				f.write(", ")
			}
			f.write(gp)
		}
		f.write(">")
	}
	if s.ColonSyntax {
		f.write(": (")
	} else {
		f.write(" = (")
	}
	f.formatParameters(s.Parameters, s.IsVariadic)
	f.write(")")
	// Results[0] 是方法的接收者槽：顯式宣告 `self`（SelfMutable）時必須印出
	// bare `self`（無型別），否則是隱含接收者，不渲染。
	results := s.Results
	explicitSelf := false
	if isMethodDef(s) && len(results) > 0 && results[0].Name == "self" {
		if s.SelfMutable {
			explicitSelf = true
		}
		results = results[1:]
	}
	if explicitSelf || len(results) > 0 {
		f.write(" (")
		if explicitSelf {
			f.write("self")
			if len(results) > 0 {
				f.write(", ")
			}
		}
		f.formatParameters(results, false)
		f.write(")")
	}
	f.write(" {")
	// Output inline comment on the same line as the opening brace
	if s.Comment != nil && len(s.Comment.List) > 0 {
		c := s.Comment.List[0]
		f.writef("; %s", strings.TrimSpace(c.Text))
	}
	f.indent++
	// 區塊頂部空行只取決於首陳述有無 node 頭（doc/註解），與 `{` 行號無關；
	// 仍傳入真實的 '{' 行號供陳述間「源碼空行保留」規則使用。
	f.formatBlockInner(s.Body, s.Body.Token.Line)
	f.indent--
	f.newline()
	f.write("}")
}

// isMethodDef reports whether a function definition is a method.
// 直接讀取 IsMethodDef 欄位（parser 在方法定義位置顯式設置），
// 避免依賴 `strings.Contains(Name, ".")` 的字串子串啟發式。

// isMethodDef reports whether a function definition is a method.
// 直接讀取 IsMethodDef 欄位（parser 在方法定義位置顯式設置），
// 避免依賴 `strings.Contains(Name, ".")` 的字串子串啟發式。
func isMethodDef(s *parser.FunctionDefinition) bool {
	return s.IsMethodDef
}

// filterExplicitGenericParams 過濾隱式推斷的泛型參數，只保留明確聲明的泛型參數。
// 直接讀取 Identifier.IsImplicitGeneric 欄位（由 addImplicitGeneric 設置），
// 避免依賴「單字母小寫 a-z 視為隱式」的命名規則啟發式。

// filterExplicitGenericParams 過濾隱式推斷的泛型參數，只保留明確聲明的泛型參數。
// 直接讀取 Identifier.IsImplicitGeneric 欄位（由 addImplicitGeneric 設置），
// 避免依賴「單字母小寫 a-z 視為隱式」的命名規則啟發式。
func filterExplicitGenericParams(params []*parser.Identifier) []string {
	var result []string
	for _, p := range params {
		if !p.IsImplicitGeneric {
			result = append(result, p.Value)
		}
	}
	return result
}

func (f *formatter) formatParameters(params []*parser.Parameter, isVariadic bool) {
	for i, p := range params {
		if i > 0 {
			f.write(", ")
		}
		f.write(p.Name)
		if p.Type != nil {
			f.write(" ")
			if isVariadic && i == len(params)-1 {
				f.write("..")
				if st, ok := p.Type.(*parser.SliceType); ok {
					f.write(st.Elem.String())
				} else {
					f.write(p.Type.String())
				}
			} else {
				f.write(p.Type.String())
			}
		}
	}
}

// formatBlockInner formats the statements inside a block body (without writing
// the enclosing braces). It handles statement filtering, blank-line preservation,
// and doc-comment spacing. The caller is responsible for writing braces and
// managing indent. openBraceLine is the source line of '{' (0 if unknown).

// formatBlockInner formats the statements inside a block body (without writing
// the enclosing braces). It handles statement filtering, blank-line preservation,
// and doc-comment spacing. The caller is responsible for writing braces and
// managing indent. openBraceLine is the source line of '{' (0 if unknown).
func (f *formatter) formatBlockInner(body *parser.BlockStatement, openBraceLine int) {
	// 過濾掉 ; 分隔符產生的空表達式語句及 compiler 注入的合成語句
	statements := make([]parser.Statement, 0, len(body.Statements))
	for _, stmt := range body.Statements {
		// `_` 佔位陳述亦為 nil 表達式形態，但它是用戶顯式寫下的 no-op，必須保留。
		if es, ok := stmt.(*parser.ExpressionStatement); ok && es.Expression == nil && !isUnderscorePlaceholder(es) {
			continue
		}
		if ls, ok := stmt.(*parser.LetStatement); ok && ls.IsSynthetic {
			continue
		}
		statements = append(statements, stmt)
	}

	// 合併「先宣告型別、緊接一行賦值」的相鄰陳述（`v i64` + `v = .` →
	// `v i64 = .`）。語義等價性由 hir2mir 的宣告型別拓寬保證，見
	// decl_assign_fold.go 的判據說明。
	statements = f.foldDeclAssign(statements)

	// 追踪上一個「有輸出」的陳述，使無輸出的陳述（如已生效的區塊級
	// overflow 註解）不會產生空白行，且空白行保留以最後一個有輸出的陳述為基準。
	lastEmitEndLine := 0
	var lastEmitStmt parser.Statement
	prevEmitted := false
	anyEmitted := false
	for i, stmt := range statements {
		emits := f.statementEmitsSomething(stmt)
		if i > 0 {
			if emits {
				prevTokenLine := stmtTokenLine(statements[i-1])
				currTokenLine := stmtTokenLine(stmt)
				if prevEmitted && prevTokenLine > 0 && prevTokenLine == currTokenLine {
					// Same line: never emit ';' (reserved for comments); split onto a new line.
					f.newline()
				} else {
					prevEndLine := lastEmitEndLine
					// When the last emitting statement's end line is unknown,
					// fall back to the block's opening brace line.
					if prevEndLine == 0 {
						prevEndLine = openBraceLine
					}
					currStartLine := stmtFirstLine(stmt)
					// 帶 doc 註解的陳述一律與上方程式碼以一個空行分隔（與
					// api.go 的頂層規則一致）：註解是「下一段程式碼的標題」，
					// 沒有分隔就會與上一條陳述糊在一起（例如
					// `} (total < size)` 之後緊接 `; 截斷到實際讀取長度`）。
					// 注意：此規則**只**適用於區塊內第二條及之後的陳述；區塊
					// 首條陳述不套用，否則會在 `{` 之後憑空插入空行（見下方
					// i == 0 分支與 fmt/block_blank_test.go 的守衛）。
					// 獨立的 wildcard `-> body` 臂若緊跟在一條尚無 else 的
					// standalone if-then 之後，語意上就是該 if 的 else 分支：
					// 與「直接相鄰、被 parser 鏈成 Alternative」的情形採用
					// 相同的排版（else 另起一行時補一個空行），否則前置
					// `#{...}` 註解造成的非鏈式 AST 會與鏈式版本輸出不同 →
					// 非冪等（fmt.no / net.no 的漂移）。
					// 區塊頂部空行規範：在首條「有輸出」陳述之前（anyEmitted
					// 為 false，基準行是 `{`），源碼空行不再保留——只有帶
					// node 頭（doc/註解）的首陳述配得上空行（見下方 i==0 分支）。
					if (anyEmitted && f.hasBlankLineBetween(prevEndLine, currStartLine)) || f.nodeHeadWillEmit(stmt) || f.isBareElseAfterIfThen(lastEmitStmt, stmt) {
						f.write("\n") // blank line (no indent)
					}
					f.newline()
				}
			}
			// else: current statement emits nothing — skip the gap entirely so
			// it produces zero output (no leading newline, no blank line).
		} else {
			// 區塊頂部空行規範：只有首陳述帶 node 頭（doc 註釋和/或會輸出的
			// `#{...}` 註解）才在 `{` 後寫一個空行——註解需與區塊上方的程式碼
			// 隔開，否則會被誤讀成上一行的註解。普通首陳述沒有這種歧義，
			// 源碼裡憑空留下的頂部空行在格式化時移除（源碼有無都只看出 node 頭）。
			if emits {
				if f.nodeHeadWillEmit(stmt) {
					f.write("\n") // blank line (no indent)
				}
				f.newline()
			}
		}
		f.formatStatement(stmt)
		if emits {
			lastEmitEndLine = stmtTokenEndLine(stmt)
			lastEmitStmt = stmt
			anyEmitted = true
		}
		prevEmitted = emits
	}

	// 輸出尾隨註釋（保留其與上方程式碼之間的空行）
	prevEnd := lastEmitEndLine
	if prevEnd == 0 {
		prevEnd = openBraceLine
	}
	f.formatTrailingComments(body.TrailingComments, prevEnd)
}

func (f *formatter) formatBlockStatement(s *parser.BlockStatement) {
	// IsWrapper：parser 為雙層 `cond -> { { bare_match } }` 造的人工 BlockStatement
	// （見 parser/ast.go BlockStatement.IsWrapper）。它**沒有對應的源碼大括號**——源碼
	// 裡那一層是內層 short-circuit chain 自己的 `{}`，由 chain 節點負責印出。
	// 若照常印出大括號，每次 `no fmt` 都會多疊一層 `{ }`（非冪等），且會讓 arm 的
	// 隸屬關係失真。故這裡直接輸出內部陳述（不換行、不改縮排，父層已就位）。
	if s.IsWrapper {
		for i, stmt := range s.Statements {
			if i > 0 {
				f.newline()
			}
			f.formatStatement(stmt)
		}
		return
	}
	// IsAwaitGroup：`awy { ... }` 协程组（新语法）。重解析需要这个关键字，
	// 否则组内 `co` 会被判为组外而报错（AST→源码→AST 往返门禁）。
	if s.IsAwaitGroup {
		f.write("awy ")
	}
	f.write("{")
	// Output opening brace comment on the same line as {
	if obc := f.obcOf(s); obc != nil && len(obc.List) > 0 {
		f.write("; ")
		for _, c := range obc.List {
			f.write(strings.TrimSpace(c.Text))
		}
	}
	// Empty block with no comments: output `{}` on one line
	if len(s.Statements) == 0 && s.TrailingComments == nil && s.ClosingBraceComment == nil {
		f.write("}")
		return
	}
	f.indent++
	f.formatBlockInner(s, s.Token.Line)
	f.indent--
	f.newline()
	f.write("}")
}

// formatBlockMatchStatement 輸出陳述層級塊 match `{ body }: { arms }`。
//
// 這是 match 主語的第三種形態（值 `x:` / 表達式 `x + 1:` / 塊 `{…}:`）。
// 糖節點刻意保持 Match.Matched == nil：formatSurfaceMatch 見到 nil 只印一個裸
// `{`，緊接在主體區塊的 `}` 之後補 `: ` 就得到 `}: {`。若把合成 subject 寫進
// Matched，fmt 會印成 `__bm_1: {` 而原始碼根本沒有這個名字。
//
// 主體與臂都交給既有的區塊 / match 排版，因此註解、臂間空行、縮排全部沿用
// 同一套規則，`no fmt -d` 可逐位元往返。
func (f *formatter) formatBlockMatchStatement(s *parser.BlockMatchStatement) {
	if s.Body != nil {
		f.formatBlockStatement(s.Body)
	} else {
		f.write("{}")
	}
	f.write(": ")
	if s.Match != nil {
		f.formatSurfaceMatch(s.Match)
	} else {
		f.write("{}")
	}
}

func (f *formatter) formatBreakStatement(s *parser.BreakStatement) {
	// 新式 `**` 簡寫暫不推薦使用：無論源碼是否用簡寫，格式化一律輸出關鍵字
	// break（用戶要求，見 formatter_test.go TestFormatStarBreakContinue）。
	// 例外：別名關鍵字 `brk` 保留源碼拼寫（lexer 將 brk 映射為 BREAK token）。
	if s.Token.Literal == "brk" {
		f.write("brk")
	} else {
		f.write("break")
	}
	// 直接讀取 LabelKind 枚舉（parser 在 LABEL/IDENT token 位置顯式設置），
	// 避免依賴 isNumericLabel 字串內容啟發式。
	// 源碼簡寫 `** #1` 的標籤本就是數字形式，規範為 `break #1`。
	if s.Label != "" {
		if s.Token.Type == lexer.STAR_STAR || s.LabelKind == parser.LabelNumeric {
			f.write(" #")
		} else {
			f.write(" ")
		}
		f.write(s.Label)
	}
}

func (f *formatter) formatContinueStatement(s *parser.ContinueStatement) {
	// 新式 `*` 簡寫暫不推薦使用：格式化一律輸出關鍵字 continue（同上）。
	// 例外：別名關鍵字 `ctn` 保留源碼拼寫（lexer 將 ctn 映射為 CONTINUE token）。
	if s.Token.Literal == "ctn" {
		f.write("ctn")
	} else {
		f.write("continue")
	}
	// 直接讀取 LabelKind 枚舉（parser 在 LABEL/IDENT token 位置顯式設置），
	// 避免依賴 isNumericLabel 字串內容啟發式。
	// 源碼簡寫 `* #1` 的標籤本就是數字形式，規範為 `continue #1`。
	if s.Label != "" {
		if s.Token.Type == lexer.MUL || s.LabelKind == parser.LabelNumeric {
			f.write(" #")
		} else {
			f.write(" ")
		}
		f.write(s.Label)
	}
}

// formatFFIType renders an FFI parameter/result type in source syntax.
// CFuncType.String() carries the internal `c-fn:` marker for HIR/MIR, so the
// formatter must print the surface `fn(...)` / `fn!(...)` spelling instead.
func formatFFIType(t parser.Type) string {
	ct, ok := t.(*parser.CFuncType)
	if !ok {
		return t.String()
	}
	var b strings.Builder
	b.WriteString("fn")
	if ct.SignalSafe {
		b.WriteString("!")
	}
	writeFnTypeParams(&b, ct.Params)
	if len(ct.Results) > 0 {
		b.WriteString(" ")
		writeFnTypeParams(&b, ct.Results)
	}
	return b.String()
}

func writeFnTypeParams(b *strings.Builder, params []*parser.Parameter) {
	b.WriteString("(")
	for i, p := range params {
		if i > 0 {
			b.WriteString(", ")
		}
		if p.Name != "" {
			b.WriteString(p.Name)
			b.WriteString(" ")
		}
		if p.Type != nil {
			b.WriteString(formatFFIType(p.Type))
		}
	}
	b.WriteString(")")
}

func (f *formatter) formatExternStatement(s *parser.ExternStatement) {
	// 輸出 #{c} 或 #{c, extra=...} 格式
	f.write("#{")
	f.write(s.Lang)
	for _, a := range f.sem.AnnotationsOf(s) {
		f.write(", ")
		f.write(a.String())
	}
	f.write("}")
	f.newline()
	// 輸出函式宣告
	f.write(s.Name.Value)
	f.write(" = (")
	for i, p := range s.Parameters {
		if i > 0 {
			f.write(", ")
		}
		f.write(p.Name)
		if p.Type != nil {
			f.write(" ")
			f.write(formatFFIType(p.Type))
		}
	}
	f.write(")")
	if len(s.Results) > 0 {
		f.write(" (")
		for i, r := range s.Results {
			if i > 0 {
				f.write(", ")
			}
			f.write(r.Name)
			if r.Type != nil {
				f.write(" ")
				f.write(formatFFIType(r.Type))
			}
		}
		f.write(")")
	}
}

// formatAnnotationStatement 輸出獨立 #{...} 註解陳述。overflow 條目走 activeOverflow
// 去重（與 formatStatement 的附加註解路徑共用同一機制），避免區塊級 overflow 既以
// 獨立節點輸出、又經 side-table 合併到各陳述而重複印；平台/泛型條目則每次都輸出。
// formatAnnotationStatement 輸出獨立 #{...} 註解陳述。overflow 條目走 activeOverflow
// 去重（與 formatStatement 的附加註解路徑共用同一機制），避免區塊級 overflow 既以
// 獨立節點輸出、又經 side-table 合併到各陳述而重複印；平台/泛型條目則每次都輸出。
// 回傳是否實際輸出任何內容（區塊級 overflow 已生效時為 false，供上層跳過間隙不產生空行）。
func (f *formatter) formatAnnotationStatement(s *parser.AnnotationStatement) bool {
	if os.Getenv("NOLANG_FMTDBG") != "" {
		fmt.Fprintf(os.Stderr, "[DBG] formatAnnotationStatement standalone node, doc=%v\n", s.GetDoc() != nil)
	}
	var others []*parser.AnnotationEntry
	var overflowModes []string
	seenMode := make(map[string]bool)
	// 無效註解若正好擋在裸 `->` 臂前面就不能刪：見 annotationGuardsBareElse。
	// 保留它輸出（即便對 overflow 毫無作用）才能讓格式化結果重新解析。
	keepIneffective := f.annotationGuardsBareElse(s)
	for _, e := range s.Entries {
		if e.Key == "overflow" {
			// 無效 overflow：獨立成行註解所管轄的陳述不含整數溢出運算（如整行僅
			// 字串拼接），註解對溢出毫無作用，`no fmt` 應移除。overflowRelevant /
			// overflowGoverned 為 nil 時退回舊行為（保留）。gov 為 nil（註解後方無
			// 被管轄陳述）亦視為無效。
			if !keepIneffective && !f.overflowEntryEffective(f.overflowGoverned[s]) {
				continue
			}
			if m := overflowModeStringOf(e); m != "" && !seenMode[m] {
				seenMode[m] = true
				overflowModes = append(overflowModes, m)
			}
		} else {
			others = append(others, e)
		}
	}
	emitted := false
	if len(others) > 0 || len(overflowModes) > 0 {
		// 多個註解合併為單行：#{mac-arm64, overflow=wrap}（與
		// formatStatement 的附加註解路徑一致）。
		f.write("#{")
		first := true
		for _, e := range others {
			if !first {
				f.write(", ")
			}
			f.write(e.String())
			first = false
		}
		if len(overflowModes) > 0 {
			if !first {
				f.write(", ")
			}
			f.write("overflow=")
			f.write(strings.Join(overflowModes, ","))
		}
		f.write("}")
		emitted = true
	}
	return emitted
}

// attachedAnnotations returns annotations attached to a statement by the parser
// (e.g. platform annotations #{mac-arm64}, #{linux-amd64} attached via attachAnnotations),
// read from the semantic side-table.
