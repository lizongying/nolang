package checker

import (
	"reflect"

	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/parser"
)

// redundantParensTraceID 是「冗餘括號」風格提示的 HINT 碼。
//
// 判定與 `no fmt` 完全共用 parser.ParensRedundant：同一對括號，fmt 會自動
// 拿掉，vet 就給一條 HINT；fmt 不會拿掉的（優先序需要、數值字面量作 `.`
// 接收者、未建模的形態），vet 也不提示。因此 `no fmt -w` 之後此類提示必為 0。
//
// 只提示、不報錯：括號不改變語意，屬純風格問題。
const redundantParensTraceID = "rdnparen"

// parenCtx 描述目前走訪位置對表達式綁定力的要求，與 fmt 呼叫
// formatExprIn 時傳入的參數同構。
type parenCtx struct {
	minPrec      int
	rightOperand bool
	dotReceiver  bool
}

var parenCtxTop = parenCtx{minPrec: parser.LOWEST}

// ValidateRedundantParens 對可安全省略的括號（GroupedExpression）發 HINT
// （`rdnparen`），建議直接寫內部表達式；`no fmt` 會自動移除。
//
// 與 value-match 主語括號（msubjprn）的分工：主語最外層那對括號由
// ValidateMatchSubjectParens 提示，本檢查跳過該括號鏈，只檢查其內部的
// 其他冗餘括號，避免同一對括號被提示兩次。
func ValidateRedundantParens(program *parser.Program, mainFile string) []ValidateResult {
	if program == nil {
		return nil
	}
	var results []ValidateResult

	report := func(g *parser.GroupedExpression, file string) {
		pos := g.Pos()
		results = append(results, ValidateResult{
			Line:    pos.Line,
			Column:  pos.Column,
			File:    file,
			TraceID: redundantParensTraceID,
			Message: i18n.T("rdnparen",
				"these parentheses are redundant: they do not change the grouping of this expression, so they can be removed. Write the expression without them — `no fmt` removes such parentheses automatically."),
		})
	}

	var walkExpr func(e parser.Expression, ctx parenCtx, file string)
	var walkBlock func(b *parser.BlockStatement, file string)
	var walkStmt func(stmts []parser.Statement, file string)
	var walkStmtSingle func(s parser.Statement, file string)

	walkExpr = func(e parser.Expression, ctx parenCtx, file string) {
		if e == nil {
			return
		}
		if rv := reflect.ValueOf(e); rv.Kind() == reflect.Ptr && rv.IsNil() {
			return
		}
		if g, ok := e.(*parser.GroupedExpression); ok {
			if g == nil {
				return
			}
			if parser.ParensRedundant(g.Expression, ctx.minPrec, ctx.rightOperand, ctx.dotReceiver) {
				report(g, file)
				// 同一條括號鏈（`((x))`）只提示一次；內部子表達式照常走訪。
				inner := g.Expression
				for {
					ig, ok := inner.(*parser.GroupedExpression)
					if !ok || ig == nil {
						break
					}
					inner = ig.Expression
				}
				walkExpr(inner, parenCtxTop, file)
				return
			}
			// 括號必需：括號內部回到頂層上下文，繼續找內層冗餘括號。
			walkExpr(g.Expression, parenCtxTop, file)
			return
		}
		switch x := e.(type) {
		case *parser.InfixExpression:
			opPrec, opKnown := parser.InfixPrecedence(x.Operator)
			if x.Right == nil {
				opPrec, opKnown = parser.CALL, true
			}
			if opKnown {
				walkExpr(x.Left, parenCtx{minPrec: opPrec}, file)
				walkExpr(x.Right, parenCtx{minPrec: opPrec, rightOperand: true}, file)
			} else {
				walkExpr(x.Left, parenCtxTop, file)
				walkExpr(x.Right, parenCtxTop, file)
			}
		case *parser.PrefixExpression:
			walkExpr(x.Right, parenCtx{minPrec: parser.PREFIX, rightOperand: true}, file)
		case *parser.CallExpression:
			walkExpr(x.Function, parenCtx{minPrec: parser.CALL}, file)
			for _, a := range x.Arguments {
				walkExpr(a, parenCtxTop, file)
			}
			for _, a := range x.GenericArgs {
				walkExpr(a, parenCtxTop, file)
			}
		case *parser.DotExpression:
			walkExpr(x.Receiver, parenCtx{minPrec: parser.CALL, dotReceiver: true}, file)
		case *parser.IndexExpression:
			walkExpr(x.Left, parenCtx{minPrec: parser.CALL}, file)
			walkExpr(x.Index, parenCtxTop, file)
		case *parser.SliceExpression:
			walkExpr(x.Left, parenCtx{minPrec: parser.CALL}, file)
			if x.Range != nil {
				walkExpr(x.Range.Start, parenCtxTop, file)
				walkExpr(x.Range.End, parenCtxTop, file)
			}
		case *parser.ConditionalExpression:
			cond := parenCtx{minPrec: parser.CONDITIONAL, rightOperand: true}
			walkExpr(x.Condition, cond, file)
			walkExpr(x.Consequence, cond, file)
			walkExpr(x.Alternative, cond, file)
		case *parser.CoalesceExpression:
			// `??` / `?` 與三元同綁定力（見 parser/parens.go ExprPrecedence 與
			// fmt.formatCoalesceExpression）；缺此分支時糖形態的走訪整棵
			// coalesce 子樹被跳過，兩側的冗餘括號漏報（lowered 形已展開成
			// let/match，不受影響），與 rdnparen 對外契約相反。
			cond := parenCtx{minPrec: parser.CONDITIONAL, rightOperand: true}
			walkExpr(x.Left, cond, file)
			walkExpr(x.Right, cond, file)
		case *parser.CastExpression:
			walkExpr(x.Expr, parenCtx{minPrec: parser.CONDITIONAL, rightOperand: true}, file)
		case *parser.AssignExpression:
			walkExpr(x.Left, parenCtxTop, file)
			walkExpr(x.Value, parenCtxTop, file)
		case *parser.RangeExpression:
			walkExpr(x.Start, parenCtxTop, file)
			walkExpr(x.End, parenCtxTop, file)
		case *parser.ArrayLiteral:
			walkExpr(x.Size, parenCtxTop, file)
			for _, el := range x.Elements {
				walkExpr(el, parenCtxTop, file)
			}
		case *parser.SliceLiteral:
			for _, el := range x.Elements {
				walkExpr(el, parenCtxTop, file)
			}
		case *parser.StructLiteral:
			for _, f := range x.Fields {
				walkExpr(f.Value, parenCtxTop, file)
			}
		case *parser.MapLiteral:
			for _, p := range x.Pairs {
				walkExpr(p.Key, parenCtxTop, file)
				walkExpr(p.Value, parenCtxTop, file)
			}
		case *parser.IfExpression:
			walkExpr(x.Condition, parenCtxTop, file)
			walkBlock(x.Consequence, file)
			walkBlock(x.Alternative, file)
		case *parser.FunctionLiteral:
			walkBlock(x.Body, file)
		case *parser.CoExpression:
			walkExpr(x.Call, parenCtxTop, file)
		case *parser.SurfaceMatch:
			// 主語最外層括號鏈由 ValidateMatchSubjectParens（msubjprn）負責，
			// 這裡剝掉整條鏈、只走訪其內部與各臂。
			subject := x.Matched
			for {
				g, ok := subject.(*parser.GroupedExpression)
				if !ok || g == nil {
					break
				}
				subject = g.Expression
			}
			walkExpr(subject, parenCtxTop, file)
			for i := range x.Arms {
				arm := &x.Arms[i]
				walkExpr(arm.Condition, parenCtxTop, file)
				for _, pv := range arm.MultiValuePatterns {
					walkExpr(pv, parenCtxTop, file)
				}
				if arm.Body != nil {
					walkStmt(arm.Body.Statements, file)
				}
			}
		}
	}

	walkBlock = func(b *parser.BlockStatement, file string) {
		if b == nil {
			return
		}
		walkStmt(b.Statements, file)
	}

	walkStmt = func(stmts []parser.Statement, file string) {
		for _, s := range stmts {
			if s == nil {
				continue
			}
			if program.Sem != nil {
				if f := program.Sem.SourceFileOf(s); f != "" {
					file = f
				}
			}
			switch st := s.(type) {
			case *parser.FunctionDefinition:
				walkBlock(st.Body, file)
			case *parser.BlockStatement:
				walkStmt(st.Statements, file)
			case *parser.BlockMatchStatement:
				walkStmt(blockMatchChildStatements(st), file)
			case *parser.LetStatement:
				walkExpr(st.Value, parenCtxTop, file)
			case *parser.MultiAssignStatement:
				walkExpr(st.Value, parenCtxTop, file)
			case *parser.UnwrapAssignStatement:
				walkExpr(st.Target, parenCtxTop, file)
				walkExpr(st.Value, parenCtxTop, file)
			case *parser.ReturnStatement:
				walkExpr(st.ReturnValue, parenCtxTop, file)
			case *parser.ExpressionStatement:
				walkExpr(st.Expression, parenCtxTop, file)
			case *parser.ChanSendStatement:
				walkExpr(st.Chan, parenCtxTop, file)
				walkExpr(st.Value, parenCtxTop, file)
			case *parser.ProcessSpawnStatement:
				walkExpr(st.Call, parenCtxTop, file)
				walkBlock(st.Body, file)
			case *parser.ForStatement:
				if st.IterRange != nil {
					if st.IterRange.Range != nil {
						walkExpr(st.IterRange.Range.Start, parenCtxTop, file)
						walkExpr(st.IterRange.Range.End, parenCtxTop, file)
					}
					walkExpr(st.IterRange.RangeExpr, parenCtxTop, file)
				}
				walkExpr(st.Condition, parenCtxTop, file)
				walkExpr(st.CountExpr, parenCtx{minPrec: parser.CALL}, file)
				walkStmtSingle(st.Init, file)
				walkStmtSingle(st.Update, file)
				walkBlock(st.Body, file)
			}
		}
	}

	walkStmtSingle = func(s parser.Statement, file string) {
		if s == nil {
			return
		}
		walkStmt([]parser.Statement{s}, file)
	}

	walkStmt(program.Statements, mainFile)
	return results
}
