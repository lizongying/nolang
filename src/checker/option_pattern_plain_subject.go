package checker

import (
	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/parser"
	"github.com/lizongying/nolang/ty"
)

// optionPatternPlainSubjectTraceID 是「plain 主语配 ok/nil/err 臂」的型别不符诊断 ID。
//
// 语义裁定（2026-12-20，breaking change）：裸 option 变体关键字（ok/nil/err）
// 只对 `?T` 有意义。主语静态型别已知且不是 option（也不是 enum）时，`x: { ok -> … }`
// 的 ok 臂恒 false —— 过去被静默当成「永不匹配、走兜底臂」（nossh B1 踩坑），
// 现在直接报硬错误，避免「写了 ok 分支却永远不执行」的静默 bug。
//
// 为什么放在 checker 而不是 parser：型别不符属于 checker 职责；且放在
// ValidateTypes 的 hard error 路径（`no build`/`no run`/`no vet` 共用）而非
// ParseProgram，可避免 fmt / mir / parser 单测（只走 parser 或局部 checker
// 函数、不跑 ValidateTypes）被无谓波及。这与 optxarm1（parser 层、穷举后
// 不可达兜底臂）分工不同：那条规定的是「已经是 option 且列满」，本条是
// 「主语根本不是 option」。
const optionPatternPlainSubjectTraceID = "optmism1"

// ValidateOptionPatternOnPlainSubject 报告所有「主语型别已知且非 option/enum，
// 却写了 option 专属臂（ok/nil/err）」的 match。
//
// 只处理能确证型别的主语：Identifier 查语义副表；内联表达式主语另按运算元
// 型别判定——浮点算术默认 IEEE、结果 plain（见 inferPlainFloatArith 与
// float_overflow.go），位元/移位、比较/逻辑、强转、字面量也都有确定的 plain
// 型别（见 plainExprSubjectType），其 ok 臂永远不成立。查不到型别时保守跳过，
// 避免误报（未知呼叫返回值等情形由其他规则处理）。enum 主语的变体恰好叫
// ok/nil/err 时必须放行 —— 那是合法的变体匹配，不是 option 臂。
func ValidateOptionPatternOnPlainSubject(program *parser.Program) []ValidateResult {
	if program == nil || program.Sem == nil {
		return nil
	}
	roots, rootFunc, rootFile, rootMode := collectSugarMatchRoots(program)

	// `v ?= expr` 重绑定的变量：sem 类型表可能仍记着它声明时的 plain 型别
	// （如 `j ?= i + 2` 后 j 仍是 i64 的旧记录），但 ?= 解包后它实际承载 option
	// 载荷，再写 `j: { ok -> ... }` 是合法的。按函数名收集目标名并放行，
	// 避免把这类真 option 误报成 plain 主语。
	unwrapTargets := map[string]map[string]bool{}
	w := &programWalker{
		program: program,
		onStmt: func(fn, file, mode string, s parser.Statement) {
			uas, ok := s.(*parser.UnwrapAssignStatement)
			if !ok || uas.Name == nil {
				return
			}
			if unwrapTargets[fn] == nil {
				unwrapTargets[fn] = map[string]bool{}
			}
			unwrapTargets[fn][uas.Name.Value] = true
		},
	}
	w.run()

	var results []ValidateResult
	for _, sm := range roots {
		// 块 match 的 Matched 为 nil（合成 ?i64 主语），不适用。
		if sm == nil || sm.Matched == nil {
			continue
		}
		// 没有 option 专属臂就跳过（普通值 match / 枚举变体 match）。
		vs := sugarMatchVariants(sm)
		if len(vs) == 0 {
			continue
		}
		fn := rootFunc[sm]
		subjectName := ""
		subjType := ""
		// 括号不改变语义：`(c): { … }` 与 `(a + b): { … }` 按内层表达式判定。
		subjectExpr := sm.Matched
		for {
			g, isGrouped := subjectExpr.(*parser.GroupedExpression)
			if !isGrouped || g == nil {
				break
			}
			subjectExpr = g.Expression
		}
		if id, ok := subjectExpr.(*parser.Identifier); ok {
			if unwrapTargets[fn][id.Value] {
				continue
			}
			t, found := program.Sem.FuncVarType(fn, id.Value)
			if !found || t == "" {
				t, found = program.Sem.VarType(id.Value)
				if !found {
					continue
				}
			}
			subjectName = id.Value
			subjType = t
		} else {
			// 內聯主語：`#{overflow=error}` 的浮點算術結果是 ?f64/?f32，不是 plain，
			// 必須放行；其餘能確定為 plain 的表達式（浮點算術、位元/移位、比較/邏輯、
			// 強轉、字面量）要報。推不出型別時保守跳過。
			if rootMode[sm] == "error" {
				continue
			}
			ft := plainExprSubjectType(subjectExpr, plainSubjectVars(program, fn))
			if ft == "" {
				continue
			}
			if label := sugarExprLabel(subjectExpr); label != "" && label != "?" {
				subjectName = label
			} else {
				subjectName = sugarMatchSubjectName(sm)
			}
			subjType = ft
		}
		// option / enum 主语放行。
		if ty.IsOptionRaw(subjType) || ty.IsViewRaw(subjType) {
			continue
		}
		if _, isEnum := program.Sem.EnumVariants[subjType]; isEnum {
			continue
		}
		pos := sm.Pos()
		results = append(results, ValidateResult{
			TraceID:   optionPatternPlainSubjectTraceID,
			Line:      pos.Line,
			Column:    pos.Column,
			EndColumn: sm.EndPos().Column,
			File:      rootFile[sm],
			Message: i18n.T("optmism1",
				"option patterns (ok/nil/err) require an option subject, but '%s' has type '%s' - a plain value can never be ok/nil/err. Declare the subject as ?T (e.g. ?i64) when the operation may fail, or match on plain values instead",
				subjectName, subjType),
		})
	}
	return results
}

// plainSubjectVars 組出某函式可見的變數型別表（全域 VarTypes + 本函式 FuncVarTypes），
// 供內聯算術主語的運算元型別推斷使用。全域表只作背景、函式局部覆蓋，與型別解析口徑
// 一致（同 no_type.go 的 noTypeMatchSubjectIsNoOption）。
func plainSubjectVars(program *parser.Program, fn string) map[string]string {
	vars := map[string]string{}
	if program == nil || program.Sem == nil {
		return vars
	}
	for name, t := range program.Sem.VarTypes {
		if t != nil {
			vars[name] = t.Raw()
		}
	}
	if fn != "" {
		for name, t := range program.Sem.FuncVarTypes[fn] {
			if t != nil {
				vars[name] = t.Raw()
			}
		}
	}
	return vars
}

// plainExprSubjectType 回報一個內聯主語表達式能確定的 plain 型別，推不出回空。
//
// 為什麼需要它（2027-01-01）：原本只認頂層 Identifier（查語義副表）與內聯浮點
// 算術。位元／移位運算（`i & 255`）的結果是左運算元型別的 plain 整數，既不
// 溢出也不產生 option（見 parser/lowering.go isBitwiseOperator 與 inferBitwiseResult）；
// 寫 `i & 255: { ok -> it  -> 0 }` 時 ok 臂恆 false，過去被靜默送進兜底臂，
// 與 optmism1 要擋的 bug 完全同源。比較／邏輯運算是 plain bool，強轉是目標
// plain 型別，同理。
//
// 只認能確證的形狀：運算元型別未知、任一側是 option（走 nil/err 傳播）時
// 回空保守跳過，維持「寧可漏報、不可誤報」。
func plainExprSubjectType(e parser.Expression, vars map[string]string) string {
	for {
		g, ok := e.(*parser.GroupedExpression)
		if !ok || g == nil {
			break
		}
		e = g.Expression
	}
	switch v := e.(type) {
	case *parser.Identifier:
		t := vars[v.Value]
		if t == "" || ty.IsOptionRaw(t) || ty.IsViewRaw(t) {
			return ""
		}
		return t
	case *parser.FloatLiteral:
		return "f64"
	case *parser.CastExpression:
		if v.Type == nil {
			return ""
		}
		t := v.Type.String()
		if t == "" || ty.IsOptionRaw(t) || ty.IsViewRaw(t) || !isBuiltinType(t) {
			return ""
		}
		return t
	case *parser.InfixExpression:
		switch v.Operator {
		case "==", "!=", "<", ">", "<=", ">=", "&&", "||":
			return "bool"
		case "&", "|", "^", "<<", ">>":
			lt := plainIntOperandType(v.Left, vars)
			if lt == "" || lt == "int" {
				return ""
			}
			rt := plainIntOperandType(v.Right, vars)
			if rt == "" {
				return ""
			}
			// 與 lowering 的 inferBitwiseResult 同口徑：取較寬一側的整數型別。
			if plainIntWidth(rt) > plainIntWidth(lt) {
				if rt == "int" {
					return "i64"
				}
				return rt
			}
			return lt
		case "+", "-", "*", "/", "%":
			return plainFloatArithSubjectType(e, vars)
		}
	}
	return ""
}

// plainIntOperandType 回報位元運算元是否為「確定 plain 整數」及其型別；
// 整數字面量回 "int" 佔位（寬度按 64 位計）。未知、字串、選項一律回空。
func plainIntOperandType(e parser.Expression, vars map[string]string) string {
	for {
		g, ok := e.(*parser.GroupedExpression)
		if !ok || g == nil {
			break
		}
		e = g.Expression
	}
	switch v := e.(type) {
	case *parser.IntegerLiteral:
		return "int"
	case *parser.PrefixExpression:
		if v.Operator == "-" || v.Operator == "+" {
			// 只有字面量取負才確定是 plain（`-x` 對整數變數可能走 option）。
			inner := v.Right
			for {
				g, ok := inner.(*parser.GroupedExpression)
				if !ok || g == nil {
					break
				}
				inner = g.Expression
			}
			if _, isLit := inner.(*parser.IntegerLiteral); isLit {
				return "int"
			}
			return ""
		}
		if v.Operator == "~" {
			// 前綴 `~` 在 checker 的 isArithmeticExpr 裡歸 option 族，不猜 plain。
			return ""
		}
		return ""
	case *parser.Identifier:
		t := vars[v.Value]
		if t == "" || ty.IsOptionRaw(t) || ty.IsViewRaw(t) || !isPlainIntTypeName(t) {
			return ""
		}
		return t
	case *parser.CastExpression:
		if v.Type == nil {
			return ""
		}
		if t := v.Type.String(); isPlainIntTypeName(t) {
			return t
		}
		return ""
	case *parser.InfixExpression:
		if v.Operator == "&" || v.Operator == "|" || v.Operator == "^" || v.Operator == "<<" || v.Operator == ">>" {
			lt := plainIntOperandType(v.Left, vars)
			rt := plainIntOperandType(v.Right, vars)
			if lt == "" || rt == "" {
				return ""
			}
			if plainIntWidth(rt) > plainIntWidth(lt) {
				return rt
			}
			return lt
		}
		return ""
	}
	return ""
}

// plainIntWidth 回報 plain 整數型別的位寬；"int" 佔位與別名按 i64 計。
func plainIntWidth(t string) int {
	if w := intTypeBits(t); w > 0 {
		return w
	}
	if t == "int" {
		return 64
	}
	return 0
}

// plainFloatArithSubjectType 回報內聯算術主語是否為「確定 plain 浮點」的結果，
// 是則回 f64 / f32，否則回空（保守跳過）。只認算術運算子 `+ - * / %`，運算元
// 必須型別已知且非 option（`?f64 + ?f64` 走 nil/err 傳播，不是 plain 值）；任一側
// 浮點即提升為浮點，另一側只接受已知整數（含整數字面量）或浮點，未知一律不猜。
func plainFloatArithSubjectType(e parser.Expression, vars map[string]string) string {
	inf, ok := e.(*parser.InfixExpression)
	if !ok || inf == nil {
		return ""
	}
	switch inf.Operator {
	case "+", "-", "*", "/", "%":
	default:
		return ""
	}
	lt := plainFloatOperandType(inf.Left, vars)
	rt := plainFloatOperandType(inf.Right, vars)
	if lt == "" || rt == "" {
		return ""
	}
	lf, rf := isFloatType(lt), isFloatType(rt)
	if !lf && !rf {
		return ""
	}
	if !lf && !isPlainIntTypeName(rt) {
		return ""
	}
	if !rf && !isPlainIntTypeName(lt) {
		return ""
	}
	if (lf && lt != "f32") || (rf && rt != "f32") {
		return "f64"
	}
	return "f32"
}

// plainFloatOperandType 回報算術運算元的靜態類別：f64 / f32 / "int"/""（未知或
// 非數字）。巢狀整數算術結果是 `?T` 不是 plain 整數，故回空——避免把
// `(a + b) * 1.0`（a/b 為整數）誤判成無失敗路的浮點運算。
func plainFloatOperandType(e parser.Expression, vars map[string]string) string {
	for {
		g, ok := e.(*parser.GroupedExpression)
		if !ok || g == nil {
			break
		}
		e = g.Expression
	}
	switch v := e.(type) {
	case *parser.FloatLiteral:
		return "f64"
	case *parser.IntegerLiteral:
		return "int"
	case *parser.PrefixExpression:
		if v.Operator == "-" || v.Operator == "+" {
			return plainFloatOperandType(v.Right, vars)
		}
		return ""
	case *parser.CastExpression:
		if v.Type == nil {
			return ""
		}
		t := v.Type.String()
		if t == "f64" || t == "float" {
			return "f64"
		}
		if t == "f32" {
			return "f32"
		}
		return ""
	case *parser.Identifier:
		t := vars[v.Value]
		if t == "" || ty.IsOptionRaw(t) || ty.IsViewRaw(t) {
			return ""
		}
		if t == "f64" || t == "float" {
			return "f64"
		}
		if t == "f32" {
			return "f32"
		}
		if isPlainIntTypeName(t) {
			return "int"
		}
		return ""
	case *parser.InfixExpression:
		switch v.Operator {
		case "+", "-", "*", "/", "%":
		default:
			return ""
		}
		lt := plainFloatOperandType(v.Left, vars)
		rt := plainFloatOperandType(v.Right, vars)
		if lt == "" || rt == "" {
			return ""
		}
		if lt == "int" && rt == "int" {
			return "" // 整數算術產生 ?T，不是 plain
		}
		if lt == "f32" && rt == "f32" {
			return "f32"
		}
		return "f64"
	}
	return ""
}

func isPlainIntTypeName(t string) bool {
	return signedIntTypeNames[t] || unsignedIntTypeNames[t] || intTypeBits(t) > 0
}
