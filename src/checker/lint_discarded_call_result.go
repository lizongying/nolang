package checker

// lint_discarded_call_result.go — 裸呼叫陳述丟棄返回值（HINT）。
//
// 陳述位置的裸呼叫 `f()` / `obj.method()` / `mod.fn()` 合法：函式照常執行，
// 所有輸出槽由編譯器提供臨時槽並丟棄。但「有結果卻不接」通常代表漏寫賦值或
// 誤以為函式沒有輸出，因此 `no vet` / LSP 以 HINT 提醒（trace `dscdcall`）。
// 取 HINT 而非 WARNING：標準庫既有大量合法的結果忽略呼叫（`fs.close` 等，
// 實測 447 條），升為 WARNING 會讓 `--strict` 失敗並淹沒真正的新問題。
//
// 不報的情形：
//   - 有接收目標：`x = f()`、`a, b = f()`；
//   - 顯式丟棄：`_ = f()`（`LetStatement{Name: "_"}`）；
//   - `?= f()`（`UnwrapAssignStatement`，成功值丟棄、失敗上拋）；
//   - 被呼叫端沒有宣告任何結果參數（`DeclaredResults` 為空，方法的隱式 self
//     不算結果），以及無法判定簽名的呼叫（寧漏報，不誤報）。
//
// 簽名判定沿用 `lookupReturnCount`（使用者函式 / extern / 內建 / std 模組與
// 方法表）；走訪時自建「變數名 → 型別」作用域棧，讓 `x.method()` 能按接收者
// 型別查方法簽名。合併模式（`no vet`）下 `recv.m(args)` 可能被攤平成合成
// Identifier `Type.m` 且位置歸零，故位置為 0 時回退到首個引數的位置。

import (
	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/parser"
)

// DiscardedCallResultTraceID 是「裸呼叫丟棄返回值」的穩定診斷代碼。
const DiscardedCallResultTraceID = "dscdcall"

// ValidateDiscardedCallResult 報告陳述位置的裸呼叫中、被呼叫端有結果參數者。
func ValidateDiscardedCallResult(program *parser.Program) []ValidateResult {
	if program == nil {
		return nil
	}
	sigs := make(map[string]*funcSig)
	for _, stmt := range program.Statements {
		switch st := stmt.(type) {
		case *parser.FunctionDefinition:
			sigs[st.Name] = funcSigFromDef(st)
		case *parser.ExternStatement:
			if st.Name == nil || st.Name.Value == "" {
				continue
			}
			if _, exists := sigs[st.Name.Value]; exists {
				continue
			}
			params := make([]paramInfo, 0, len(st.Parameters))
			for _, p := range st.Parameters {
				if p == nil {
					continue
				}
				typ := ""
				if p.Type != nil {
					typ = p.Type.String()
				}
				params = append(params, paramInfo{Name: p.Name, Type: typ})
			}
			results := make([]paramInfo, 0, len(st.Results))
			for _, r := range st.Results {
				if r == nil {
					continue
				}
				typ := ""
				if r.Type != nil {
					typ = r.Type.String()
				}
				results = append(results, paramInfo{Name: r.Name, Type: typ})
			}
			sigs[st.Name.Value] = &funcSig{ParamTypes: params, ResultTypes: results}
		}
	}
	v := &discardedCallVisitor{program: program, sigs: sigs, sem: program.Sem}
	v.walkBlock(program.Statements, "")
	return v.results
}

type discardedCallVisitor struct {
	program *parser.Program
	sigs    map[string]*funcSig
	sem     *parser.SemanticContext
	results []ValidateResult
	scopes  []map[string]string
}

func (v *discardedCallVisitor) pushScope() {
	v.scopes = append(v.scopes, map[string]string{})
}

func (v *discardedCallVisitor) popScope() {
	if len(v.scopes) > 0 {
		v.scopes = v.scopes[:len(v.scopes)-1]
	}
}

func (v *discardedCallVisitor) declareVar(name, typ string) {
	if name == "" || typ == "" || len(v.scopes) == 0 {
		return
	}
	v.scopes[len(v.scopes)-1][name] = typ
}

func (v *discardedCallVisitor) lookupVar(name string) string {
	for i := len(v.scopes) - 1; i >= 0; i-- {
		if t, ok := v.scopes[i][name]; ok {
			return t
		}
	}
	return ""
}

// varTypes 把作用域栈展平成 lookupReturnCount 需要的名稱→型別表（內層覆蓋外層）。
func (v *discardedCallVisitor) varTypes() map[string]string {
	out := make(map[string]string)
	for _, scope := range v.scopes {
		for k, t := range scope {
			out[k] = t
		}
	}
	return out
}

func (v *discardedCallVisitor) sourceFile(s parser.Statement) string {
	if v.sem == nil {
		return ""
	}
	return v.sem.SourceFileOf(s)
}

// literalType 只做接收者型別解析需要的最小字面量推斷；推斷不出回 ""。
func (v *discardedCallVisitor) literalType(e parser.Expression) string {
	switch ex := e.(type) {
	case *parser.StringLiteral, *parser.CharLiteral:
		return "str"
	case *parser.IntegerLiteral:
		return "i64"
	case *parser.FloatLiteral:
		return "f64"
	case *parser.BooleanLiteral:
		return "bool"
	case *parser.Identifier:
		return v.lookupVar(ex.Value)
	}
	return ""
}

func (v *discardedCallVisitor) walkBlock(stmts []parser.Statement, file string) {
	v.pushScope()
	for _, s := range stmts {
		v.walkStmt(s, file)
	}
	v.popScope()
}

func (v *discardedCallVisitor) walkStmt(s parser.Statement, file string) {
	if s == nil {
		return
	}
	if f := v.sourceFile(s); f != "" {
		file = f
	}
	switch st := s.(type) {
	case *parser.FunctionDefinition:
		v.pushScope()
		for _, p := range st.Parameters {
			if p != nil && p.Type != nil {
				v.declareVar(p.Name, p.Type.String())
			}
		}
		for _, r := range parser.DeclaredResults(st) {
			if r != nil && r.Type != nil {
				v.declareVar(r.Name, r.Type.String())
			}
		}
		if st.Body != nil {
			v.walkBlock(st.Body.Statements, file)
		}
		v.popScope()
	case *parser.BlockStatement:
		v.walkBlock(st.Statements, file)
	case *parser.BlockMatchStatement:
		v.walkBlock(blockMatchChildStatements(st), file)
	case *parser.ForStatement:
		v.walkExpr(st.Condition, file)
		if st.IterRange != nil {
			v.walkExpr(st.IterRange, file)
		}
		v.walkExpr(st.CountExpr, file)
		if st.Init != nil {
			v.walkStmt(st.Init, file)
		}
		if st.Update != nil {
			v.walkStmt(st.Update, file)
		}
		if st.Body != nil {
			v.walkBlock(st.Body.Statements, file)
		}
	case *parser.LetStatement:
		v.walkExpr(st.Value, file)
		if st.Name == nil || st.Name.Value == "_" {
			return
		}
		typ := ""
		if st.Type != nil {
			typ = st.Type.String()
		} else {
			typ = v.literalType(st.Value)
		}
		v.declareVar(st.Name.Value, typ)
	case *parser.MultiAssignStatement:
		for _, t := range st.Targets {
			v.walkExpr(t, file)
		}
		v.walkExpr(st.Value, file)
	case *parser.UnwrapAssignStatement:
		v.walkExpr(st.Value, file)
	case *parser.ProcessSpawnStatement:
		// 糖形態（SkipLowering）保留 `pr f(...)` / `pr { ... }`；降糖後 Body 的
		// 語句會被搬進 fork 子進程分支，兩軌都要走進 Body 才能看到其中的裸呼叫。
		// Call 形態本身是 spawn（結果無處可綁），只走引數，不當裸呼叫陳述檢查。
		v.walkExpr(st.Call, file)
		if st.Body != nil {
			v.walkBlock(st.Body.Statements, file)
		}
	case *parser.ReturnStatement:
		v.walkExpr(st.ReturnValue, file)
	case *parser.ExpressionStatement:
		if call, ok := st.Expression.(*parser.CallExpression); ok {
			v.checkCall(call, file)
		}
		v.walkExpr(st.Expression, file)
	}
}

func (v *discardedCallVisitor) walkExpr(e parser.Expression, file string) {
	if e == nil {
		return
	}
	switch ex := e.(type) {
	case *parser.CallExpression:
		v.walkExpr(ex.Function, file)
		for _, a := range ex.Arguments {
			v.walkExpr(a, file)
		}
	case *parser.DotExpression:
		v.walkExpr(ex.Receiver, file)
	case *parser.InfixExpression:
		v.walkExpr(ex.Left, file)
		v.walkExpr(ex.Right, file)
	case *parser.PrefixExpression:
		v.walkExpr(ex.Right, file)
	case *parser.GroupedExpression:
		v.walkExpr(ex.Expression, file)
	case *parser.FunctionLiteral:
		v.pushScope()
		for _, p := range ex.Parameters {
			if p != nil && p.Type != nil {
				v.declareVar(p.Name, p.Type.String())
			}
		}
		for _, r := range ex.Results {
			if r != nil && r.Type != nil {
				v.declareVar(r.Name, r.Type.String())
			}
		}
		if ex.Body != nil {
			v.walkBlock(ex.Body.Statements, file)
		}
		v.popScope()
	case *parser.CoExpression:
		// `co { ... }` 的體是 FunctionLiteral；`co work(...)` 的呼叫本身是 spawn，
		// 結果無處可綁，只走引數（walkExpr 不把它當裸呼叫陳述）。
		v.walkExpr(ex.Call, file)
	case *parser.RangeExpression:
		v.walkExpr(ex.Start, file)
		v.walkExpr(ex.End, file)
	case *parser.IterationExpr:
		if ex.Range != nil {
			v.walkExpr(ex.Range, file)
		}
		v.walkExpr(ex.RangeExpr, file)
	case *parser.BlockMatchStatement:
		v.walkBlock(blockMatchChildStatements(ex), file)
	case *parser.IfExpression:
		v.walkExpr(ex.Condition, file)
		if ex.Consequence != nil {
			v.walkBlock(ex.Consequence.Statements, file)
		}
		if ex.Alternative != nil {
			v.walkBlock(ex.Alternative.Statements, file)
		}
	case *parser.SurfaceMatch:
		walkSurfaceMatchChildren(ex, nil,
			func(sub parser.Expression) { v.walkExpr(sub, file) },
			func(sub parser.Statement) { v.walkStmt(sub, file) })
	case *parser.IndexExpression:
		v.walkExpr(ex.Left, file)
		v.walkExpr(ex.Index, file)
	case *parser.AssignExpression:
		v.walkExpr(ex.Left, file)
		v.walkExpr(ex.Value, file)
	case *parser.ArrayLiteral:
		for _, el := range ex.Elements {
			v.walkExpr(el, file)
		}
	case *parser.SliceLiteral:
		for _, el := range ex.Elements {
			v.walkExpr(el, file)
		}
	case *parser.SliceExpression:
		v.walkExpr(ex.Left, file)
		if ex.Range != nil {
			v.walkExpr(ex.Range.Start, file)
			v.walkExpr(ex.Range.End, file)
		}
	case *parser.CastExpression:
		v.walkExpr(ex.Expr, file)
	case *parser.ConditionalExpression:
		v.walkExpr(ex.Condition, file)
		v.walkExpr(ex.Consequence, file)
		v.walkExpr(ex.Alternative, file)
	case *parser.StructLiteral:
		for _, f := range ex.Fields {
			v.walkExpr(f.Value, file)
		}
	case *parser.MapLiteral:
		for _, pair := range ex.Pairs {
			v.walkExpr(pair.Key, file)
			v.walkExpr(pair.Value, file)
		}
	}
}

func (v *discardedCallVisitor) checkCall(call *parser.CallExpression, file string) {
	if call == nil || call.Function == nil {
		return
	}
	validationMu.Lock()
	n := lookupReturnCount(call, v.sigs, v.varTypes())
	validationMu.Unlock()
	if n <= 0 {
		return
	}
	full, base := calleeParts(call.Function)
	if isSyntheticGroupTailCall(full, base) {
		return
	}
	name := full
	if name == "" {
		name = base
	}
	if name == "" {
		name = "<call>"
	}
	pos := call.Function.Pos()
	endCol := call.Function.EndPos().Column
	if pos.Line == 0 {
		// 合併模式把 `recv.m(args)` 攤平成合成的 Identifier `Type.m`，位置歸零，
		// 接收者被挪到 Arguments[0] 且保留原位置。
		if len(call.Arguments) > 0 {
			if p := call.Arguments[0].Pos(); p.Line > 0 {
				pos = p
				endCol = recvEndColumn(call.Arguments[0]) + 1 + len(base)
			}
		}
		if pos.Line == 0 {
			pos = call.Pos()
		}
	}
	if endCol <= pos.Column {
		endCol = pos.Column + len(name)
	}
	v.results = append(v.results, ValidateResult{
		Line:      pos.Line,
		Column:    pos.Column,
		EndColumn: endCol,
		File:      file,
		Message: i18n.T("dscdcall",
			"call to `%s` returns a value that is discarded; bind it to a variable, or write `_ = %s(...)` to discard it explicitly (use `?=` to propagate an option failure)",
			name, name),
		TraceID: DiscardedCallResultTraceID,
	})
}

// isSyntheticGroupTailCall 識別 `pr` 降糖合成的組尾義務呼叫。
//
// `pr f(...)` / `pr { ... }` 在降糖期會展開出裸呼叫 `ipc.child-reset(keep)` /
// `ipc.parent-drop(keep)`（它們回傳 i64 狀態）。這些節點不是使用者寫的，糖形態
// （SkipLowering）根本不存在，若照報會在每個 `pr` 組上冒出指向 `pr` 行的提示，
// 且造成 checker 糖/降糖漂移門禁失敗。使用者手寫同名裸呼叫時少一條 HINT 也無害。
func isSyntheticGroupTailCall(full, base string) bool {
	if full == "ipc.child-reset" || full == "ipc.parent-drop" {
		return true
	}
	// 合并/摊平路径下模块限定名会被剥成裸名（full == base == "child-reset"），
	// 只认 full 会漏掉这一类合成调用。
	return base == "child-reset" || base == "parent-drop"
}
