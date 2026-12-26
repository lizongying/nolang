// parens.go — 冗餘括號判定的單一來源。
//
// `(expr)` 在 AST 裡是 GroupedExpression：括號本身不帶語意，只釘住內部
// 表達式的分組。但哪些括號可以拿掉而不改變解析結果，取決於內部表達式的
// 優先序與所處的語法上下文。`no fmt`（渲染時丟括號）與 `no vet` 的
// `redundant-parens` HINT 必須用同一套判定，否則會出現「fmt 不刪但 vet 提示
// 該刪」或反過來的不一致——故兩邊都只呼叫本檔的 ParensRedundant。
package parser

// InfixPrecedence 回傳二元中綴運算符的 Pratt 綁定力（與 expr.go 的
// precedences 表同源，按運算符字面量查）。ok 為 false 表示不是已知的二元
// 中綴運算符（例如自增自減等後綴形態）。
func InfixPrecedence(op string) (int, bool) {
	switch op {
	case "||":
		return LOGICAL_OR, true
	case "&&":
		return LOGICAL_AND, true
	case "==", "!=":
		return EQUALS, true
	case "<", "<=", ">", ">=":
		return LESSGREATER, true
	case "+", "-", "|", "^":
		return SUM, true
	case "*", "/", "%", "<<", ">>", "&":
		return PRODUCT, true
	}
	return LOWEST, false
}

// ExprPrecedence 回傳表達式在「能否省括號」判定中的綁定力。
// ok 為 false 表示該形態的語法互動未在此建模（if / match / 閉包 / map 字面量
// 等），呼叫端必須保守地保留括號。
func ExprPrecedence(e Expression) (int, bool) {
	switch n := e.(type) {
	case *Identifier, *IntegerLiteral, *FloatLiteral, *StringLiteral, *CharLiteral,
		*RegexLiteral, *BooleanLiteral, *NilLiteral,
		*CallExpression, *DotExpression, *IndexExpression, *SliceExpression,
		*ArrayLiteral, *SliceLiteral, *StructLiteral:
		return CALL, true
	case *GroupedExpression:
		if n == nil || n.Expression == nil {
			return LOWEST, false
		}
		return ExprPrecedence(n.Expression)
	case *PrefixExpression:
		return PREFIX, true
	case *InfixExpression:
		if n.Right == nil {
			// 後綴 `++` / `--`（InfixExpression 且 Right == nil）
			return CALL, true
		}
		return InfixPrecedence(n.Operator)
	case *ConditionalExpression:
		return CONDITIONAL, true
	case *CoalesceExpression:
		return CONDITIONAL, true
	case *CastExpression:
		return CONDITIONAL, true
	}
	return LOWEST, false
}

// ParensRedundant 報告：包裹 inner 的一對括號，在「允許未加括號的表達式
// 綁定力至少為 minPrec」的上下文中是否可以省略而不改變解析結果。
//
//   - rightOperand 為 true 表示此處是左結合二元運算符的右運算元，必須嚴格
//     高於運算符自身優先序（同優先序會被左結合吃掉分組）。
//   - dotReceiver 為 true 表示此處是 `.` 成員存取的接收者：數值字面量
//     `(5).foo` 去掉括號會重詞法化成浮點 `5.`，必須保留。
func ParensRedundant(inner Expression, minPrec int, rightOperand, dotReceiver bool) bool {
	if inner == nil {
		return false
	}
	base := inner
	for {
		g, ok := base.(*GroupedExpression)
		if !ok || g == nil || g.Expression == nil {
			break
		}
		base = g.Expression
	}
	if dotReceiver {
		switch b := base.(type) {
		case *IntegerLiteral, *FloatLiteral:
			return false
		case *Identifier:
			// `(.).x` / `(..foo).x`：formatter 會把 self/super 識別字印成 `.` / `..`，
			// 去掉括號後再接 `.x` 會拼成 `..x`（super.x），語義改變。
			if b.Value == "self" || b.Value == "super" {
				return false
			}
		}
	}
	prec, ok := ExprPrecedence(base)
	if !ok {
		return false
	}
	if rightOperand {
		return prec > minPrec
	}
	return prec >= minPrec
}
