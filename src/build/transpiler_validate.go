package build

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/lizongying/nolang/checker"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"

	"github.com/lizongying/nolang/i18n"
)

// buildVarTypes 從程式的頂層陳述句中收集變數型別映射。
// 用於在模組合併後重新建構 varTypes，使 validateArrayBounds 等檢查能應用於 merged 程式。
func buildVarTypes(program *parser.Program) map[string]string {
	varTypes := make(map[string]string)
	// declared mirrors collectVarTypesFromBodyIn's bookkeeping for module-level
	// statements: a later `x = <literal>` is a REASSIGNMENT of an already typed
	// top-level variable, not a redeclaration, so it must not retype it
	// (a byte variable reassigned from 0 would otherwise be recorded as i64 and
	// union-method dispatch would pick `byte.to-str__i64`).
	declared := make(map[string]bool)
	for _, stmt := range program.Statements {
		if ls, ok := stmt.(*parser.LetStatement); ok {
			if ov := program.Sem.TypeOverrideOf(ls); ov != "" {
				// S5 stage 5：裝配期有效型別覆蓋（具現化/具象化）優先於宣告型別——
				// 舊版就地寫 ls.Type 使這裡讀到的就是覆寫後的值，搬進 Sem 後必須
				// 显式解析，否則 devirtualizeInterfaceVars 的結果會被此重建覆蓋回介面名。
				varTypes[ls.Name.Value] = ov
				declared[ls.Name.Value] = true
			} else if ls.Type != nil {
				if !declared[ls.Name.Value] || varTypes[ls.Name.Value] == "" {
					varTypes[ls.Name.Value] = ls.Type.String()
				}
				declared[ls.Name.Value] = true
			} else if ls.Value != nil {
				if t := inferTypeFromExpr(ls.Value); t != "" {
					if !declared[ls.Name.Value] || varTypes[ls.Name.Value] == "" {
						varTypes[ls.Name.Value] = t
					}
					declared[ls.Name.Value] = true
				}
			}
		}
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			for _, p := range fd.Parameters {
				if p.Type != nil {
					varTypes[p.Name] = p.Type.String()
				}
			}
			for _, r := range fd.Results {
				if r.Type != nil {
					varTypes[r.Name] = r.Type.String()
				}
			}
			collectVarTypesFromBody(fd.Body, varTypes, program.Sem)
		}
	}
	return varTypes
}

// buildSizeMaps 單次遍歷 AST 同時收集陣列、切片、字串的大小映射。
// 替代原本獨立呼叫 buildArraySizeMap + buildSliceSizeMap + buildStringSizeMap 的 3 次遍歷。
func buildSizeMaps(program *parser.Program) *sizeMaps {
	sm := &sizeMaps{
		arraySizes:     make(map[string]int64),
		sliceSizes:     make(map[string]int64),
		stringSizes:    make(map[string]int64),
		funcStrReturns: make(map[string]bool),
	}
	// Pre-scan: collect names of user-defined functions whose single result
	// type is str. This allows isStringExprForCollect to recognize calls to
	// str-returning functions (e.g., s = get-str() where get-str returns str)
	// so that the variable is tracked in stringSizes. Without this, s - 'x'
	// is misidentified as byte arithmetic instead of string concatenation.
	for _, stmt := range program.Statements {
		switch s := stmt.(type) {
		case *parser.FunctionDefinition:
			if len(s.Results) == 1 && s.Results[0].Type != nil && s.Results[0].Type.String() == "str" {
				sm.funcStrReturns[s.Name] = true
			}
		case *parser.LetStatement:
			// Method definitions: str.my-method = (self str) (out str) { ... }
			if fl, ok := s.Value.(*parser.FunctionLiteral); ok {
				if s.Name != nil && len(fl.Results) == 1 && fl.Results[0].Type != nil && fl.Results[0].Type.String() == "str" {
					sm.funcStrReturns[s.Name.Value] = true
				}
			}
		}
	}
	for _, stmt := range program.Statements {
		collectSizesFromStmt(stmt, sm)
	}
	return sm
}

// collectSizesFromStmt 遞迴遍歷 AST 節點，同時收集三種大小映射。
// 合併自 collectArraySizesFromStmt / collectSliceSizeMapFromStmt / collectStringSizeMapFromStmt。
func collectSizesFromStmt(stmt parser.Statement, sm *sizeMaps) {
	switch s := stmt.(type) {
	case *parser.LetStatement:
		// 陣列大小收集
		if at, ok := s.Type.(*parser.ArrayType); ok {
			var arraySize int64
			if at.Size != nil {
				if intLit, ok := at.Size.(*parser.IntegerLiteral); ok {
					arraySize = intLit.Value
				}
			} else if arrLit, ok := s.Value.(*parser.ArrayLiteral); ok {
				if intLit, ok := arrLit.Size.(*parser.IntegerLiteral); ok && intLit.Value > 0 {
					arraySize = intLit.Value
				}
			}
			if arraySize > 0 {
				sm.arraySizes[s.Name.Value] = arraySize
			}
		}
		// 切片大小收集
		collectSliceBindingSize(sm.sliceSizes, s)
		// 字串大小收集
		if s.Type != nil && (s.Type.String() == "str") {
			if sl, ok := s.Value.(*parser.StringLiteral); ok {
				sm.stringSizes[s.Name.Value] = int64(len(sl.Value))
			} else {
				sm.stringSizes[s.Name.Value] = 0 // unknown size, mark as string but no bound check
			}
		} else if s.Type == nil || isStringLikeTypeName(s.Type.String()) {
			// 顯式宣告為非 str 的變數（bigint / txt / 自訂 struct…）不得靠
			// 「表達式看起來像字串」推測登記：funcStrReturns 是以函式裸名為
			// 鍵的全域表，merged program 裡另一個模組的 str.copy 會讓
			// bigint.div-mod 的 `r = .copy()` 被誤判成 str，進而使合法的
			// `r.len = 1`（r 已宣告為 bigint）誤報 qon2wsev。顯式型別優先。
			// Also detect string from inferred expression (StringLiteral, string concatenation,
			// string method calls like slice/repeat, char-to-str, copy from known string var,
			// or calls to user-defined functions returning str)
			if isStringExprForCollect(s.Value, sm.stringSizes, sm.funcStrReturns) {
				if sl, ok := s.Value.(*parser.StringLiteral); ok {
					sm.stringSizes[s.Name.Value] = int64(len(sl.Value))
				} else {
					sm.stringSizes[s.Name.Value] = 0 // unknown size, mark as string but no bound check
				}
			}
		}
	case *parser.FunctionDefinition:
		// 字串參數與返回值收集（僅 buildStringSizeMap 有此邏輯）
		for _, p := range s.Parameters {
			if p.Type != nil && (p.Type.String() == "str") {
				sm.stringSizes[p.Name] = 0
			}
		}
		for _, p := range s.Results {
			if p.Type != nil && (p.Type.String() == "str") {
				sm.stringSizes[p.Name] = 0
			}
		}
		if s.Body != nil {
			for _, ss := range s.Body.Statements {
				collectSizesFromStmt(ss, sm)
			}
		}
	case *parser.ExpressionStatement:
		// if/else 表達式中的局部变量也需收集
		if ifExpr, ok := s.Expression.(*parser.IfExpression); ok {
			if ifExpr.Consequence != nil {
				for _, ss := range ifExpr.Consequence.Statements {
					collectSizesFromStmt(ss, sm)
				}
			}
			if ifExpr.Alternative != nil {
				for _, ss := range ifExpr.Alternative.Statements {
					collectSizesFromStmt(ss, sm)
				}
			}
		} else if smNode, ok := s.Expression.(*parser.SurfaceMatch); ok {
			for _, arm := range smNode.Arms {
				if arm.Body != nil {
					for _, ss := range arm.Body.Statements {
						collectSizesFromStmt(ss, sm)
					}
				}
			}
		} else {
			invalidateSliceSizeFromExpr(sm.sliceSizes, s.Expression)
		}
	case *parser.UnwrapAssignStatement:
		if s.Name != nil {
			invalidateSliceSize(sm.sliceSizes, s.Name.Value)
		}
	case *parser.MultiAssignStatement:
		for _, tgt := range s.Targets {
			if id, ok := tgt.(*parser.Identifier); ok {
				invalidateSliceSize(sm.sliceSizes, id.Value)
			}
		}
	case *parser.ForStatement:
		if s.Init != nil {
			collectSizesFromStmt(s.Init, sm)
		}
		if s.Body != nil {
			for _, ss := range s.Body.Statements {
				collectSizesFromStmt(ss, sm)
			}
		}
	case *parser.BlockStatement:
		for _, ss := range s.Statements {
			collectSizesFromStmt(ss, sm)
		}
	}
}

func buildArraySizeMap(program *parser.Program) map[string]int64 {
	sizes := make(map[string]int64)
	for _, stmt := range program.Statements {
		collectArraySizesFromStmt(stmt, sizes)
	}
	return sizes
}

func collectArraySizesFromStmt(stmt parser.Statement, sizes map[string]int64) {
	switch s := stmt.(type) {
	case *parser.LetStatement:
		if at, ok := s.Type.(*parser.ArrayType); ok {
			var arraySize int64
			if at.Size != nil {
				if intLit, ok := at.Size.(*parser.IntegerLiteral); ok {
					arraySize = intLit.Value
				}
			} else if arrLit, ok := s.Value.(*parser.ArrayLiteral); ok {
				if intLit, ok := arrLit.Size.(*parser.IntegerLiteral); ok && intLit.Value > 0 {
					arraySize = intLit.Value
				}
			}
			if arraySize > 0 {
				sizes[s.Name.Value] = arraySize
			}
		}
	case *parser.ExpressionStatement:
		// if/else 表達式中的局部变量也需收集
		if ifExpr, ok := s.Expression.(*parser.IfExpression); ok {
			if ifExpr.Consequence != nil {
				for _, ss := range ifExpr.Consequence.Statements {
					collectArraySizesFromStmt(ss, sizes)
				}
			}
			if ifExpr.Alternative != nil {
				for _, ss := range ifExpr.Alternative.Statements {
					collectArraySizesFromStmt(ss, sizes)
				}
			}
		} else if smNode, ok := s.Expression.(*parser.SurfaceMatch); ok {
			for _, arm := range smNode.Arms {
				if arm.Body != nil {
					for _, ss := range arm.Body.Statements {
						collectArraySizesFromStmt(ss, sizes)
					}
				}
			}
		}
	case *parser.FunctionDefinition:
		if s.Body != nil {
			for _, ss := range s.Body.Statements {
				collectArraySizesFromStmt(ss, sizes)
			}
		}
	case *parser.ForStatement:
		if s.Init != nil {
			collectArraySizesFromStmt(s.Init, sizes)
		}
		if s.Body != nil {
			for _, ss := range s.Body.Statements {
				collectArraySizesFromStmt(ss, sizes)
			}
		}
	case *parser.BlockStatement:
		for _, ss := range s.Statements {
			collectArraySizesFromStmt(ss, sizes)
		}
	}
}

// buildSliceSizeMap collects names of slice variables and their initial element count
func buildSliceSizeMap(program *parser.Program) map[string]int64 {
	slices := make(map[string]int64)
	for _, stmt := range program.Statements {
		collectSliceSizeMapFromStmt(stmt, slices)
	}
	return slices
}

// collectSliceBindingSize 记录 let 声明/重赋对 slice 大小映射的影响。
// 同一名字再次出现且右值不是可静态定长的 SliceLiteral 时，长度降级为未知（0）：
// 否则初值 `v = [0]` 记下的长度 1 会一路沿用，把后续 `v = it`（任意长度）之后的
// 合法 `v[1]` 误判成越界（uqby2pvs）。
func collectSliceBindingSize(slices map[string]int64, s *parser.LetStatement) {
	if _, ok := s.Type.(*parser.SliceType); ok {
		if sl, ok := s.Value.(*parser.SliceLiteral); ok {
			slices[s.Name.Value] = int64(len(sl.Elements))
		} else {
			slices[s.Name.Value] = 0 // unknown size
		}
		return
	}
	if sl, ok := s.Value.(*parser.SliceLiteral); ok {
		// Also detect slice from SliceLiteral value (inferred type, no [] annotation)
		slices[s.Name.Value] = int64(len(sl.Elements))
		return
	}
	// 重新赋予未知长度的值 → 长度不再可由初值推出
	invalidateSliceSize(slices, s.Name.Value)
}

func invalidateSliceSize(slices map[string]int64, name string) {
	if _, exists := slices[name]; exists {
		slices[name] = 0
	}
}

func invalidateSliceSizeFromExpr(slices map[string]int64, expr parser.Expression) {
	for {
		g, ok := expr.(*parser.GroupedExpression)
		if !ok {
			break
		}
		expr = g.Expression
	}
	if ae, ok := expr.(*parser.AssignExpression); ok {
		if id, ok := ae.Left.(*parser.Identifier); ok {
			invalidateSliceSize(slices, id.Value)
		}
	}
}

func collectSliceSizeMapFromStmt(stmt parser.Statement, slices map[string]int64) {
	switch s := stmt.(type) {
	case *parser.LetStatement:
		collectSliceBindingSize(slices, s)
	case *parser.UnwrapAssignStatement:
		if s.Name != nil {
			invalidateSliceSize(slices, s.Name.Value)
		}
	case *parser.MultiAssignStatement:
		for _, tgt := range s.Targets {
			if id, ok := tgt.(*parser.Identifier); ok {
				invalidateSliceSize(slices, id.Value)
			}
		}
	case *parser.ExpressionStatement:
		// if/else 表達式中的局部变量也需收集
		if ifExpr, ok := s.Expression.(*parser.IfExpression); ok {
			if ifExpr.Consequence != nil {
				for _, ss := range ifExpr.Consequence.Statements {
					collectSliceSizeMapFromStmt(ss, slices)
				}
			}
			if ifExpr.Alternative != nil {
				for _, ss := range ifExpr.Alternative.Statements {
					collectSliceSizeMapFromStmt(ss, slices)
				}
			}
		} else if smNode, ok := s.Expression.(*parser.SurfaceMatch); ok {
			for _, arm := range smNode.Arms {
				if arm.Body != nil {
					for _, ss := range arm.Body.Statements {
						collectSliceSizeMapFromStmt(ss, slices)
					}
				}
			}
		} else {
			invalidateSliceSizeFromExpr(slices, s.Expression)
		}
	case *parser.FunctionDefinition:
		if s.Body != nil {
			for _, ss := range s.Body.Statements {
				collectSliceSizeMapFromStmt(ss, slices)
			}
		}
	case *parser.ForStatement:
		if s.Init != nil {
			collectSliceSizeMapFromStmt(s.Init, slices)
		}
		if s.Body != nil {
			for _, ss := range s.Body.Statements {
				collectSliceSizeMapFromStmt(ss, slices)
			}
		}
	case *parser.BlockStatement:
		for _, ss := range s.Statements {
			collectSliceSizeMapFromStmt(ss, slices)
		}
	}
}

// buildStringSizeMap collects names of string variables and their literal length
func buildStringSizeMap(program *parser.Program) map[string]int64 {
	strSizes := make(map[string]int64)
	for _, stmt := range program.Statements {
		collectStringSizeMapFromStmt(stmt, strSizes)
	}
	return strSizes
}

func collectStringSizeMapFromStmt(stmt parser.Statement, strSizes map[string]int64) {
	switch s := stmt.(type) {
	case *parser.LetStatement:
		if s.Type != nil && (s.Type.String() == "str") {
			if sl, ok := s.Value.(*parser.StringLiteral); ok {
				strSizes[s.Name.Value] = int64(len(sl.Value))
			} else {
				strSizes[s.Name.Value] = 0 // unknown size, mark as string but no bound check
			}
		} else if s.Type == nil || isStringLikeTypeName(s.Type.String()) {
			// 與 collectSizesFromStmt 同一口徑：顯式非 str 的宣告不由表達式推測覆寫。
			// Also detect string from inferred expression (StringLiteral, string concatenation,
			// string method calls like slice/repeat, char-to-str, copy from known string var,
			if isStringExprForCollect(s.Value, strSizes, validateFuncStrReturns) {
				if sl, ok := s.Value.(*parser.StringLiteral); ok {
					strSizes[s.Name.Value] = int64(len(sl.Value))
				} else {
					strSizes[s.Name.Value] = 0 // unknown size, mark as string but no bound check
				}
			}
		}
	case *parser.FunctionDefinition:
		// Add str parameters and results to stringSizes so they're recognized as strings
		for _, p := range s.Parameters {
			if p.Type != nil && (p.Type.String() == "str") {
				strSizes[p.Name] = 0
			}
		}
		for _, p := range s.Results {
			if p.Type != nil && (p.Type.String() == "str") {
				strSizes[p.Name] = 0
			}
		}
		if s.Body != nil {
			for _, ss := range s.Body.Statements {
				collectStringSizeMapFromStmt(ss, strSizes)
			}
		}
	case *parser.ExpressionStatement:
		// if/else 表達式中的局部变量也需收集
		if ifExpr, ok := s.Expression.(*parser.IfExpression); ok {
			if ifExpr.Consequence != nil {
				for _, ss := range ifExpr.Consequence.Statements {
					collectStringSizeMapFromStmt(ss, strSizes)
				}
			}
			if ifExpr.Alternative != nil {
				for _, ss := range ifExpr.Alternative.Statements {
					collectStringSizeMapFromStmt(ss, strSizes)
				}
			}
		} else if smNode, ok := s.Expression.(*parser.SurfaceMatch); ok {
			for _, arm := range smNode.Arms {
				if arm.Body != nil {
					for _, ss := range arm.Body.Statements {
						collectStringSizeMapFromStmt(ss, strSizes)
					}
				}
			}
		}
	case *parser.ForStatement:
		if s.Init != nil {
			collectStringSizeMapFromStmt(s.Init, strSizes)
		}
		if s.Body != nil {
			for _, ss := range s.Body.Statements {
				collectStringSizeMapFromStmt(ss, strSizes)
			}
		}
	case *parser.BlockStatement:
		for _, ss := range s.Statements {
			collectStringSizeMapFromStmt(ss, strSizes)
		}
	}
}

// isSliceTypeOrOptionSlice reports whether a type is a slice ([]T) or an
// option wrapping a slice (?[]T). Used to track slice-typed parameters and
// results so that .len = assignments are rejected.
func isSliceTypeOrOptionSlice(t parser.Type) bool {
	if t == nil {
		return false
	}
	if _, ok := t.(*parser.SliceType); ok {
		return true
	}
	if nt, ok := t.(*parser.NullableType); ok {
		if _, ok := nt.Type.(*parser.SliceType); ok {
			return true
		}
	}
	return false
}

// isStringLikeTypeName reports whether an explicit type annotation denotes a
// string-like value (as opposed to txt / bigint / a user struct, whose `.len`
// field may be writable). It is used to make explicit annotations take
// precedence over the "expression looks like a string" heuristic: the latter
// consults funcStrReturns, a program-wide map keyed by bare function name, so
// a same-named str-returning function in another module can otherwise make a
// non-string local look like a string (see TestStrLenReadOnlyExplicitType).
func isStringLikeTypeName(t string) bool {
	switch t {
	case "str", "?str", "string":
		return true
	}
	return false
}

// isStringExprForCollect is a stricter version of isStringExpr used during the
// string size map collection phase. Unlike isStringExpr (which defers unknown
// types to LLVM), this function only returns true for expressions that are
// DEFINITELY strings, avoiding false positives like struct field access (DotExpression)
// or array element access (IndexExpression) which may be non-string types.
func isStringExprForCollect(expr parser.Expression, strSizes map[string]int64, funcStrReturns map[string]bool) bool {
	switch e := expr.(type) {
	case *parser.StringLiteral:
		return true
	case *parser.Identifier:
		_, exists := strSizes[e.Value]
		return exists
	case *parser.GroupedExpression:
		return isStringExprForCollect(e.Expression, strSizes, funcStrReturns)
	case *parser.InfixExpression:
		// String concatenation: when both sides are strings, the result is a string
		if e.Operator == "-" {
			return isStringExprForCollect(e.Left, strSizes, funcStrReturns) && isStringExprForCollect(e.Right, strSizes, funcStrReturns)
		}
	case *parser.CallExpression:
		// Check if it's a method call on a known string receiver (e.g., s.slice(), s.repeat())
		if dot, ok := e.Function.(*parser.DotExpression); ok {
			if ident, ok := dot.Receiver.(*parser.Identifier); ok {
				if _, exists := strSizes[ident.Value]; exists {
					return true // method call on known string variable
				}
				// Module-prefixed call to a user-defined function returning str
				// (e.g., my-mod.get-str() where get-str returns str)
				fullName := ident.Value + "." + dot.Property
				if funcStrReturns[fullName] || funcStrReturns[dot.Property] {
					return true
				}
			}
			// 'literal'.method() — method call on string literal
			if _, ok := dot.Receiver.(*parser.StringLiteral); ok {
				return true
			}
		}
		// Check if it's a global builtin function call that returns str (e.g., char-to-str)
		if ident, ok := e.Function.(*parser.Identifier); ok {
			switch ident.Value {
			case "char-to-str":
				return true
			}
			// Check if it's a user-defined function that returns str
			if funcStrReturns[ident.Value] {
				return true
			}
		}
	}
	return false
}

// isStringExpr checks if an expression is a string type.
//
// varTypes is only consulted for the infix case: `-`/`+`/`*` with a str on one
// side concatenates (or repeats), and the OTHER operand is rendered as a
// string whenever it is provably not an integer/char. Without the type table
// `'x' - flag` (a bool variable) is indistinguishable from `'x' - c` (a char
// variable), and only the latter is byte arithmetic.
func isStringExpr(expr parser.Expression, stringSizes map[string]int64, varTypes map[string]string) bool {
	switch e := expr.(type) {
	case *parser.StringLiteral:
		return true
	case *parser.NilLiteral:
		// nil can be assigned to ?str (option string) variables
		return true
	case *parser.Identifier:
		_, exists := stringSizes[e.Value]
		return exists
	case *parser.GroupedExpression:
		return isStringExpr(e.Expression, stringSizes, varTypes)
	case *parser.InfixExpression:
		// `*` is string REPEAT: `'x' * 5` is "xxxxx". The count stays an
		// integer, so a str on either side is enough.
		if e.Operator == "*" {
			return isStringExpr(e.Left, stringSizes, varTypes) || isStringExpr(e.Right, stringSizes, varTypes)
		}
		// `-` and `+` are the concatenation operators. Both sides a string is
		// the classic form (`'a' - 'b'` is "ab"); one side a string plus an
		// operand that is provably not an integer/char is the auto-to-str form
		// (`'x' - flag` is "xtrue"). Everything else — `'x' - 1`, `c - '0'`,
		// `'x' - c` — is byte arithmetic and must stay a non-string, because
		// that is what makes the digit-to-value idiom work.
		//
		// The old rule required BOTH sides, which also rejected `'a' + 'b'`.
		if e.Operator == "-" || e.Operator == "+" {
			l := isStringExpr(e.Left, stringSizes, varTypes)
			r := isStringExpr(e.Right, stringSizes, varTypes)
			if l && r {
				return true
			}
			if l || r {
				other := e.Right
				if r {
					other = e.Left
				}
				return isDefinitelyNonArithOperand(other, varTypes)
			}
		}
	case *parser.SurfaceMatch:
		// 值語境的 match——`k str = keys[i]: { ok -> it  -> '' }` 是
		// `#{index-out}` / `?=` 脫糖後的目標形態（見 cmd/no 的 index-out fixer
		// 與 fmt 的「全臂同一目標賦值」摺疊）。產出型別由各臂的值決定，本驗證
		// 器沒有型別推導，故與下面的呼叫 / 欄位 / 索引**同一口徑**：延後給 LLVM
		// 檢查。缺這個分支時，這類完全合法的 str 賦值會被誤報成
		// cannot assign non-string value（2026-11-06 std/net/url.no url-build-query
		// 實測）。
		return true
	case *parser.CallExpression:
		// Function/method calls (e.g., i64-to-str, s.to-upper) may return strings.
		// Return type cannot be determined at validation time; defer to LLVM type checking.
		return true
	case *parser.DotExpression:
		// Struct field access (e.g., fp.path) may return a string.
		// Return type cannot be determined at validation time; defer to LLVM type checking.
		return true
	case *parser.IndexExpression:
		// Array element access (e.g., req.headers[i], arr[i]) may return a string.
		// Return type cannot be determined at validation time; defer to LLVM type checking.
		return true
	case *parser.SliceExpression:
		// `s[1..3]` on a str yields a str (code-point sliced — see
		// docs/docs/lang/str.md), so it is a valid initializer for a str
		// variable. Slicing a []T / [N]T yields a []T instead; the validator
		// cannot tell the two apart without type inference, and an explicit
		// `x str = a[1..3]` over a non-str container is still rejected by the
		// checker.
		return true
	}
	return false
}

// isIntOrCharTypeName reports whether a varTypes entry names an integer or
// char type — the operand kinds that keep a single-character `'...'` literal
// in BYTE-arithmetic mode (`c - '0'` is 5, `'x' - c` is 23).
func isIntOrCharTypeName(t string) bool {
	if t == "char" || t == "int" {
		return true
	}
	switch t {
	case "i8", "i16", "i32", "i64", "i128",
		"u8", "u16", "u32", "u64", "u128",
		"byte", "usize", "isize", "runesize":
		return true
	}
	return false
}

// isDefinitelyNonArithOperand reports whether expr is PROVABLY not an
// integer/char value, so that a string concatenation with it must render it
// through to-str instead of folding the `'...'` literal to a byte.
//
// Deliberately conservative: anything this pass cannot classify — a call, a
// field access, an untyped or unknown name — returns false and keeps the
// previous rejection. Widening only the certain cases is what keeps
// `'a' + 1` (98) and `c - '0'` (5) out of the str path while letting
// `'x' - flag` ("xtrue") in.
func isDefinitelyNonArithOperand(expr parser.Expression, varTypes map[string]string) bool {
	switch e := expr.(type) {
	case *parser.BooleanLiteral, *parser.FloatLiteral,
		*parser.StructLiteral, *parser.MapLiteral:
		return true
	case *parser.GroupedExpression:
		return isDefinitelyNonArithOperand(e.Expression, varTypes)
	case *parser.Identifier:
		t, known := varTypes[e.Value]
		if !known || t == "" {
			return false
		}
		if isIntOrCharTypeName(t) || t == "str" {
			return false
		}
		// Containers and options are not byte-arithmetic either, but their
		// string form is not settled here — keep the old rejection.
		if strings.HasPrefix(t, "?") || strings.HasPrefix(t, "[") ||
			strings.HasPrefix(t, "map") || strings.HasPrefix(t, "fn(") {
			return false
		}
		return true
	}
	return false
}

// isCharOrUntypedValue reports whether a `x str = <expr>` initializer is a plain
// identifier that is either known to be a `char` or not typed by this pass at
// all. Both are legal initializers for a str:
//
//   - `char` converts to `str` implicitly (the code point is UTF-8 encoded) —
//     see checker.isArgTypeCompatible and docs/docs/lang/str.md. That covers
//     `c char = "A"` followed by `s str = c`, and the iteration variable of
//     `for ch <- s` once it has been declared.
//   - an untyped name is a `for ch <- s` iteration variable (loop variables are
//     not registered by collectVarTypesFromBody) or a global. The checker's own
//     compatibility pass is the authority for those: it rejects a genuine
//     i64/bool/struct initializer with "cannot assign <T> value to str
//     variable". This front-end guard exists only to catch a scalar LITERAL or a
//     variable whose non-string type this pass already knows.
//
// Slicing and indexing (`s[1..3]`, `s[0]`) are accepted by isStringExpr
// directly, so they never reach here.
func isCharOrUntypedValue(expr parser.Expression, varTypes map[string]string) bool {
	id, ok := expr.(*parser.Identifier)
	if !ok {
		return false
	}
	t, known := varTypes[id.Value]
	if !known {
		return true
	}
	return t == "char"
}

// validateDuplicates checks for duplicate variable declarations
func validateDuplicates(program *parser.Program) error {
	seen := make(map[string]bool)
	moduleVals := collectModuleValueBindings(program)
	for _, stmt := range program.Statements {
		if err := validateStmtDuplicates(program.Sem, stmt, seen, moduleVals); err != nil {
			return err
		}
	}
	return nil
}

// collectModuleValueBindings 收集頂層**值綁定**的名字（排除函數字面量）。
//
// 頂層 `G = v` 是「對模組存儲 G 的賦值」，不是宣告：首次出現即定義，後續出現
// 一律是重新賦值（與函式體內的 `g = v` 完全同義）。MIR 的全局回寫門
// （docs/design/NOLANG-OWNERSHIP-MODEL.md §1.3.2）把這些寫進 @G。若本檢查把它
// 當宣告，同一份源碼裡連寫兩句 `GSTR = a` / `GSTR = b` 就報 duplicate variable
// （sm7rjfcm）——語法合法、MIR 也處理得了，屬誤報。頂層與函式體內同口徑放行。
func collectModuleValueBindings(program *parser.Program) map[string]bool {
	names := make(map[string]bool)
	for _, stmt := range program.Statements {
		ls, ok := stmt.(*parser.LetStatement)
		if !ok || ls.Name == nil {
			continue
		}
		if _, isFunc := ls.Value.(*parser.FunctionLiteral); isFunc {
			continue
		}
		names[ls.Name.Value] = true
	}
	return names
}

// dupGlobalDecl 記錄一個頂層可變綁定的首次出現位置，供跨模塊重名診斷定位。
type dupGlobalDecl struct {
	file string
	line int
}

// validateCrossModuleDuplicateGlobals 攔截「跨模組同名頂層可變綁定」。
//
// mergeModules 只對常量做裸名先贏去重；非常量的頂層 let 即使重名也會全部併入
// merged（入口文件已有的名字才跳過）。MIR 的 globals 以裸名為鍵，於是後一個
// 宣告靜默綁到先聲明的槽位：另一模組對該名字的讀寫都拿到先導入模組的值，且
// 結果隨導入順序改變（真案例：兩個模組各自 `shared i64 = ...`，兩邊各自
// `get = () shared` 都回傳先導入的那個值）。這裡在合併後驗證階段報硬錯誤，
// 並給出兩個宣告的位置。
//
// 邊界（刻意不查，避免誤傷既有語義）：
//   - 大寫常量：既有的「裸名先贏」去重是明文設計；
//   - 函數字面量：走重載/mangling 體系（finalizeMonomorphization），不是本檢查對象；
//   - 同一檔案內重複：不在本函數範圍（那是 Entry 的重複變數檢查與模組自身問題）。
func validateCrossModuleDuplicateGlobals(merged *parser.Program) []checker.ValidateResult {
	// 同一名字的所有宣告位置。merge 的常量先贏去重與 MIR 裸名槽位都只看名字，
	// 所以只要兩個不同檔案各自宣告同名值綁定，就必然有一方被靜默改綁。
	decls := make(map[string][]dupGlobalDecl)
	var results []checker.ValidateResult
	for _, stmt := range merged.Statements {
		ls, ok := stmt.(*parser.LetStatement)
		if !ok || ls.Name == nil || ls.IsSynthetic {
			continue
		}
		name := ls.Name.Value
		// 大寫常量按命名慣例是「共享常量」，merge 的先贏去重是既有明文語義
		// （std 內部如 FNV-OFFSET 確實跨模組重名共存），不在此攔。
		if checker.IsConstantName(name) {
			continue
		}
		// 函數字面量走重載/mangling 體系（finalizeMonomorphization），不是本檢查對象。
		if _, isFunc := ls.Value.(*parser.FunctionLiteral); isFunc {
			continue
		}
		file := merged.Sem.SourceFileOf(ls)
		if file == "" {
			continue
		}
		line := 1
		if ls.Name.Token.Line > 0 {
			line = ls.Name.Token.Line
		}
		for _, prev := range decls[name] {
			if prev.file == file {
				continue
			}
			// 兩個都在 std：沿用既有先贏去重（lib 內部约定，禁止改動）。
			if checker.IsStdPath(prev.file) && checker.IsStdPath(file) {
				continue
			}
			results = append(results, checker.ValidateResult{
				Line:    line,
				Column:  ls.Name.Token.Column,
				File:    file,
				Message: fmt.Sprintf("cross-module duplicate global '%s': also declared in %s:%d; the bindings silently alias each other (import order decides which one wins). Rename one of them, or import with an alias.", name, prev.file, prev.line),
				TraceID: "dup-global-xmod",
			})
			break
		}
		decls[name] = append(decls[name], dupGlobalDecl{file: file, line: line})
	}
	return results
}

func validateStmtDuplicates(sem *parser.SemanticContext, stmt parser.Statement, seen map[string]bool, moduleVals map[string]bool) error {
	switch s := stmt.(type) {
	case *parser.LetStatement:
		// In nolang, first assignment is definition, subsequent are reassignments
		// Check for duplicates when:
		//   1. There's an explicit type annotation in source (e.g., `i i64 = 0`), OR
		//   2. The name follows uppercase constant convention (e.g., `A = 0`, `SBOX = 1`)
		// — UNLESS the name is an existing module-level value binding (see below):
		// re-assigning it is a store into the single module slot, not a new variable.
		// Parser-inferred types (Type.Token position == Name.Token position) are treated as
		// "no explicit annotation" — but uppercase constants still trigger duplicate detection.
		hasExplicitType := s.Type != nil
		if hasExplicitType {
			if nt, ok := s.Type.(*parser.NamedType); ok {
				if nt.Token.Line == s.Name.Token.Line && nt.Token.Column == s.Name.Token.Column {
					// Parser-inferred type, not explicit annotation
					hasExplicitType = false
				}
			}
			// SliceType/ArrayType：parser 自動推導時 Token 與 nameToken 相同（同行同列），
			// 用戶顯式標註時 Token 是 '[' 位置。比較 Token 來區分推導 vs 顯式標註。
			// 這允許 slice/array 重新賦值（如 `local = [1, 2, 3]` 在已宣告後）。
			if st, ok := s.Type.(*parser.SliceType); ok {
				if st.Token.Line == s.Name.Token.Line && st.Token.Column == s.Name.Token.Column {
					hasExplicitType = false
				}
			}
			if at, ok := s.Type.(*parser.ArrayType); ok {
				if at.Token.Line == s.Name.Token.Line && at.Token.Column == s.Name.Token.Column {
					hasExplicitType = false
				}
			}
			// NullableType（?T）：lowering 的捕獲 pass 與 inferOptionDivMod 會就地
			// 合成推斷出的 `?T` 註解（IsInferred: true，Token 取陳述的 name token）。
			// 這與用戶手寫的 `?T`（Token 在 `?` 位置）語義不同：前者是推斷，重新
			// 賦值（`e0 = v[0]` 之後再 `e0 = v[1]`）必須放行。少了這一項，推斷出的
			// `?T` 會被當成顯式標註，同一變數的第二次賦值就報 duplicate variable。
			// 判定方式鏡像上面的 NamedType/SliceType/ArrayType：Token 與 name 同行
			// 同列即為 parser 推斷。
			if nt, ok := s.Type.(*parser.NullableType); ok {
				if nt.Token.Line == s.Name.Token.Line && nt.Token.Column == s.Name.Token.Column {
					hasExplicitType = false
				}
			}
			if s.Type.String() == s.Name.Value {
				// Parser artifact: Type.String() == Name.Value
				hasExplicitType = false
			}
		}
		isConst := checker.IsConstantName(s.Name.Value)
		if !hasExplicitType && !isConst {
			return nil
		}
		// 模組值綁定的重新賦值不是宣告。名字已在頂層宣告為值綁定 ⇒ 這句是對那個
		// 模組存儲的**重新賦值**（首次賦值即定義，後續即寫回），不是又宣告了一個
		// 同名變數（模組存儲只有一份，MIR 的全局回寫門按 global-style 名字 / main
		// 判定）。缺少這一條時，連寫兩句 `GSTR = a` / `GSTR = b` 會報 duplicate
		// variable（sm7rjfcm），而它正是「先算再覆寫」最自然的寫法。頂層同理：
		// `GN = 0` 之後 `GN = 100` 是對同一個全域槽的兩次賦值。
		//
		// 兩處刻意收窄：
		//   - 只認無顯式型別的寫法：`GSTR str = 'x'` 使用者明確寫了型別，兩遍仍報
		//     （顯式型別重複算「重複宣告」，duplicates_test.go 釘住）；
		//   - 只認頂層真的宣告過的名字：函式內首次出現的 `SBOX = 1` 不在此列。
		if !hasExplicitType && moduleVals[s.Name.Value] {
			return nil
		}
		// 使用複合 key：name + "\x00" + platformKey（無平台註解則 suffix 為空）
		// 同名 + 同平台才算衝突；不同平台或通用 vs 平台特定不衝突
		sPlatformKeys := sem.PlatformKeysOf(s)
		var dupKeys []string
		if len(sPlatformKeys) == 0 {
			dupKeys = []string{s.Name.Value + "\x00"}
		} else {
			dupKeys = make([]string, 0, len(sPlatformKeys))
			for _, pk := range sPlatformKeys {
				dupKeys = append(dupKeys, s.Name.Value+"\x00"+pk)
			}
		}
		for _, k := range dupKeys {
			if seen[k] {
				// 結構化返回（攜帶 Fixes 修復建議），Error() 渲染與舊 i18n.Errorf 字串一致，
				// 指紋門禁零漂移；同時補上原本缺失的行列位置，使 no vet 輸出更精準。
				return &DiagnosticError{
					Lints: []checker.LintResult{{
						Line:     s.Name.Token.Line,
						Column:   s.Name.Token.Column,
						Severity: checker.LintError,
						Source:   "nolang-compile",
						Message:  i18n.T("sm7rjfcm", "duplicate variable '%s'", s.Name.Value),
						TraceID:  "sm7rjfcm",
						Fixes: []parser.DiagnosticFix{{
							Description: "rename the duplicate declaration, or remove it if it is redundant",
						}},
					}},
					Prefix: "validation errors",
				}
			}
		}
		for _, k := range dupKeys {
			seen[k] = true
		}
	case *parser.FunctionDefinition:
		if s.Body != nil {
			bodySeen := make(map[string]bool)
			for _, bStmt := range s.Body.Statements {
				if err := validateStmtDuplicates(sem, bStmt, bodySeen, moduleVals); err != nil {
					return err
				}
			}
		}
	case *parser.BlockStatement:
		for _, bStmt := range s.Statements {
			if err := validateStmtDuplicates(sem, bStmt, seen, moduleVals); err != nil {
				return err
			}
		}
	case *parser.ForStatement:
		if s.Body != nil {
			for _, bStmt := range s.Body.Statements {
				if err := validateStmtDuplicates(sem, bStmt, seen, moduleVals); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// validateLoopScopedVars detects variables that are first declared inside a
// ForStatement body and then used after the loop exits. Because the loop might
// execute zero iterations, such variables would be undef at the point of use,
// leading to undefined behavior (e.g. infinite loops after LLVM optimization).
func validateLoopScopedVars(program *parser.Program) error {
	moduleVals := collectModuleValueBindings(program)
	for _, stmt := range program.Statements {
		if fd, ok := stmt.(*parser.FunctionDefinition); ok && fd.Body != nil {
			// Pre-populate definedBeforeLoop with all function parameters and
			// result parameters, since they are always initialized by the caller
			// or at function entry.
			preDefined := make(map[string]bool)
			for _, p := range fd.Parameters {
				preDefined[p.Name] = true
			}
			for _, r := range fd.Results {
				if r.Name != "" {
					preDefined[r.Name] = true
				}
			}
			// 頂層值綁定在函式進入前就有初值：迴圈裏的 `G = v` 是給模塊存儲
			// 重新賦值（MIR 的全局回寫門），不是「在迴圈內宣告」——它有初值，
			// 循環 0 次也讀得到。少了這一條，`1 * { GSTR = s }` 後面讀 GSTR
			// 會誤報 sjuueqqo。
			for name := range moduleVals {
				preDefined[name] = true
			}
			if err := validateLoopScopedStmts(fd.Body.Statements, preDefined); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateLoopScopedStmts walks a statement list sequentially, tracking which
// variables are first declared inside a ForStatement body. After a ForStatement,
// it checks ALL subsequent statements for uses of those loop-only variables.
func validateLoopScopedStmts(stmts []parser.Statement, preDefined map[string]bool) error {
	// definedBeforeLoop: variables defined at top level before any loop
	definedBeforeLoop := make(map[string]bool)
	// Pre-populate with function parameters and results
	for k, v := range preDefined {
		definedBeforeLoop[k] = v
	}
	// loopOnlyVars: variables first declared inside a preceding loop body.
	// These might be undef if the loop executed zero iterations.
	loopOnlyVars := make(map[string]bool)
	for _, stmt := range stmts {
		// Check if this statement reads a loop-only variable in an expression
		usedNames := collectExprIdentifiers(stmt)
		for name := range usedNames {
			if loopOnlyVars[name] && !definedBeforeLoop[name] {
				// 結構化返回：攜帶 Fixes 修復建議，Error() 渲染與舊 i18n.Errorf 字串一致
				// （含 "line %d:" 前綴），指紋門禁零漂移；同時補上原本缺失的行列位置。
				return &DiagnosticError{
					Lints: []checker.LintResult{{
						Line:     stmt.Pos().Line,
						Column:   stmt.Pos().Column,
						Severity: checker.LintError,
						Source:   "nolang-compile",
						Message:  i18n.T("sjuueqqo", "line %d: variable '%s' is declared inside a loop body and may be uninitialized when used here (loop might execute zero iterations)", stmtPosLine(stmt), name),
						TraceID:  "sjuueqqo",
						Fixes: []parser.DiagnosticFix{{
							Description: "declare the variable before the loop, or initialize it inside the loop body before use",
						}},
					}},
					Prefix: "validation errors",
				}
			}
		}
		// Check if a ForStatement's loop variable reuses a loop-only variable name.
		// This is the exact pattern that caused the md5 hang: a variable declared
		// inside a loop body (c u32 = h2) was reused as a range-for loop variable
		// (c <- (dremain..56)), causing LLVM to generate undef PHI nodes.
		if fs, ok := stmt.(*parser.ForStatement); ok {
			if fs.IterRange != nil && fs.IterRange.Variable != "" {
				v := fs.IterRange.Variable
				if loopOnlyVars[v] && !definedBeforeLoop[v] {
					// 結構化返回：攜帶 Fixes 修復建議，Error() 渲染與舊 i18n.Errorf 字串一致
					// （含 "line %d:" 前綴），指紋門禁零漂移；同時補上原本缺失的行列位置。
					return &DiagnosticError{
						Lints: []checker.LintResult{{
							Line:     fs.Pos().Line,
							Column:   fs.Pos().Column,
							Severity: checker.LintError,
							Source:   "nolang-compile",
							Message:  i18n.T("h9cfkf84", "line %d: variable '%s' is declared inside a loop body and may be uninitialized when reused as loop variable here (loop might execute zero iterations)", fs.Token.Line, v),
							TraceID:  "h9cfkf84",
							Fixes: []parser.DiagnosticFix{{
								Description: "use a distinct name for the loop variable, or declare the variable outside the loop",
							}},
						}},
						Prefix: "validation errors",
					}
				}
			}
		}
		// Track top-level variable declarations
		if ls, ok := stmt.(*parser.LetStatement); ok && ls.Name != nil {
			definedBeforeLoop[ls.Name.Value] = true
			// Once re-declared at top level, it's no longer "loop-only"
			delete(loopOnlyVars, ls.Name.Value)
		}
		// ForStatement: loop variable is always initialized
		if fs, ok := stmt.(*parser.ForStatement); ok {
			if fs.IterRange != nil && fs.IterRange.Variable != "" {
				definedBeforeLoop[fs.IterRange.Variable] = true
				delete(loopOnlyVars, fs.IterRange.Variable)
			}
			// Collect variables declared inside the loop body
			bodyVars := collectLoopBodyVarDecls(fs)
			for v := range bodyVars {
				if !definedBeforeLoop[v] {
					loopOnlyVars[v] = true
				}
			}
			// Recursively validate nested statements inside the loop body.
			// Pass current definedBeforeLoop as preDefined so that variables
			// defined before this loop are still recognized inside the body.
			if fs.Body != nil {
				if err := validateLoopScopedStmts(fs.Body.Statements, definedBeforeLoop); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func collectLoopBodyVarDecls(fs *parser.ForStatement) map[string]bool {
	vars := make(map[string]bool)
	if fs.Body == nil {
		return vars
	}
	collectVarDeclsFromStmts(fs.Body.Statements, vars)
	if fs.IterRange != nil && fs.IterRange.Variable != "" {
		delete(vars, fs.IterRange.Variable)
	}
	return vars
}

func collectVarDeclsFromStmts(stmts []parser.Statement, vars map[string]bool) {
	for _, stmt := range stmts {
		switch s := stmt.(type) {
		case *parser.LetStatement:
			if s.Name != nil {
				vars[s.Name.Value] = true
			}
		case *parser.BlockStatement:
			collectVarDeclsFromStmts(s.Statements, vars)
		case *parser.ForStatement:
			if s.Body != nil {
				collectVarDeclsFromStmts(s.Body.Statements, vars)
			}
		}
	}
}

func collectExprIdentifiers(stmt parser.Statement) map[string]bool {
	idents := make(map[string]bool)
	switch s := stmt.(type) {
	case *parser.LetStatement:
		if s.Value != nil {
			collectIdentsFromExpr(s.Value, idents)
		}
	case *parser.ExpressionStatement:
		if s.Expression != nil {
			collectIdentsFromExpr(s.Expression, idents)
		}
	case *parser.ReturnStatement:
		if s.ReturnValue != nil {
			collectIdentsFromExpr(s.ReturnValue, idents)
		}
	case *parser.ForStatement:
		if s.IterRange != nil {
			if s.IterRange.Range != nil {
				if s.IterRange.Range.Start != nil {
					collectIdentsFromExpr(s.IterRange.Range.Start, idents)
				}
				if s.IterRange.Range.End != nil {
					collectIdentsFromExpr(s.IterRange.Range.End, idents)
				}
			}
			if s.IterRange.RangeExpr != nil {
				collectIdentsFromExpr(s.IterRange.RangeExpr, idents)
			}
			for _, src := range s.IterRange.ChanSources {
				collectIdentsFromExpr(src, idents)
			}
		}
		if s.Condition != nil {
			collectIdentsFromExpr(s.Condition, idents)
		}
		if s.CountExpr != nil {
			collectIdentsFromExpr(s.CountExpr, idents)
		}
	case *parser.MultiAssignStatement:
		for _, target := range s.Targets {
			collectIdentsFromExpr(target, idents)
		}
		if s.Value != nil {
			collectIdentsFromExpr(s.Value, idents)
		}
	}
	return idents
}

func collectIdentsFromExpr(expr parser.Expression, idents map[string]bool) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *parser.Identifier:
		idents[e.Value] = true
	case *parser.PrefixExpression:
		collectIdentsFromExpr(e.Right, idents)
	case *parser.InfixExpression:
		collectIdentsFromExpr(e.Left, idents)
		collectIdentsFromExpr(e.Right, idents)
	case *parser.CallExpression:
		collectIdentsFromExpr(e.Function, idents)
		for _, arg := range e.Arguments {
			collectIdentsFromExpr(arg, idents)
		}
		for _, ga := range e.GenericArgs {
			collectIdentsFromExpr(ga, idents)
		}
	case *parser.DotExpression:
		collectIdentsFromExpr(e.Receiver, idents)
	case *parser.IndexExpression:
		collectIdentsFromExpr(e.Left, idents)
		collectIdentsFromExpr(e.Index, idents)
	case *parser.SliceExpression:
		collectIdentsFromExpr(e.Left, idents)
		if e.Range != nil {
			collectIdentsFromExpr(e.Range.Start, idents)
			collectIdentsFromExpr(e.Range.End, idents)
		}
	case *parser.AssignExpression:
		collectIdentsFromExpr(e.Left, idents)
		collectIdentsFromExpr(e.Value, idents)
	case *parser.ConditionalExpression:
		collectIdentsFromExpr(e.Condition, idents)
		collectIdentsFromExpr(e.Consequence, idents)
		collectIdentsFromExpr(e.Alternative, idents)
	case *parser.SurfaceMatch:
		// S1：糖形態 match。collectIdentsFromExpr 只收 condition 等價子樹
		// （降糖 IfExpression 僅走 Condition，其已內嵌 subject 比較與模式值），
		// 故用 WalkSurfaceMatchChildren 只傳 onExpr（nil onStmt 跳過臂體）。
		parser.WalkSurfaceMatchChildren(e,
			func(x parser.Expression) { collectIdentsFromExpr(x, idents) }, nil)
	case *parser.IfExpression:
		collectIdentsFromExpr(e.Condition, idents)
	case *parser.CastExpression:
		collectIdentsFromExpr(e.Expr, idents)
	case *parser.GroupedExpression:
		collectIdentsFromExpr(e.Expression, idents)
	case *parser.ArrayLiteral:
		for _, elem := range e.Elements {
			collectIdentsFromExpr(elem, idents)
		}
	case *parser.SliceLiteral:
		for _, elem := range e.Elements {
			collectIdentsFromExpr(elem, idents)
		}
	case *parser.MapLiteral:
		for _, pair := range e.Pairs {
			collectIdentsFromExpr(pair.Key, idents)
			collectIdentsFromExpr(pair.Value, idents)
		}
	case *parser.StructLiteral:
		for _, field := range e.Fields {
			collectIdentsFromExpr(field.Value, idents)
		}
	case *parser.RangeExpression:
		collectIdentsFromExpr(e.Start, idents)
		collectIdentsFromExpr(e.End, idents)
	}
}

func stmtPosLine(stmt parser.Statement) int {
	if stmt == nil {
		return 0
	}
	return stmt.Pos().Line
}

// validateArrayBounds 編譯期陣列邊界檢查
// 檢查所有 IndexExpression 中的常數索引是否超出陣列長度
func validateArrayBounds(program *parser.Program, arraySizes map[string]int64, sliceSizes map[string]int64, stringSizes map[string]int64, varTypes map[string]string) error {
	for _, stmt := range program.Statements {
		if err := validateStmtArrayBounds(stmt, arraySizes, sliceSizes, stringSizes, varTypes, program.Sem); err != nil {
			return err
		}
	}
	return nil
}

func validateStmtArrayBounds(stmt parser.Statement, arraySizes map[string]int64, sliceSizes map[string]int64, stringSizes map[string]int64, varTypes map[string]string, sem *parser.SemanticContext) error {
	switch s := stmt.(type) {
	case *parser.ExpressionStatement:
		return validateExprArrayBounds(s.Expression, arraySizes, sliceSizes, stringSizes, varTypes, sem)
	case *parser.LetStatement:
		if s.Value != nil {
			// Skip validation for synthetic `it` bindings injected by match desugar.
			// These have sentinel types ("err", "nil") or element types ("str", "i64")
			// but their value is an option variable, not a direct string/integer.
			if s.IsSynthetic {
				return validateExprArrayBounds(s.Value, arraySizes, sliceSizes, stringSizes, varTypes, sem)
			}
			// Skip string type check for array/slice variables
			isArrayVar := false
			if at, ok := s.Type.(*parser.ArrayType); ok {
				isArrayVar = at != nil
			}
			if !isArrayVar {
				// Only check explicitly str-typed variables (not inferred ones).
				// Inferred string variables (from StringLiteral, etc.) may later be
				// assigned from struct field access or cross-module calls whose
				// return type is unknown at vet time; deferring to LLVM is safer.
				isExplicitStr := s.Type != nil && (s.Type.String() == "str")
				if isExplicitStr {
					if !isStringExpr(s.Value, stringSizes, varTypes) && !isCharOrUntypedValue(s.Value, varTypes) {
						// 結構化返回：攜帶 Fixes 修復建議，Error() 渲染與舊 i18n.Errorf 字串一致。
						return &DiagnosticError{
							Lints: []checker.LintResult{{
								Line:     s.Pos().Line,
								Column:   s.Pos().Column,
								Severity: checker.LintError,
								Source:   "nolang-compile",
								Message:  i18n.T("5jsd564o", "cannot assign non-string value to string variable '%s'", s.Name.Value),
								TraceID:  "5jsd564o",
								Fixes: []parser.DiagnosticFix{{
									Description: "change the variable's declared type to match the assigned value, or assign a string value",
								}},
							}},
							Prefix: "validation errors",
						}
					}
				}
			}
			return validateExprArrayBounds(s.Value, arraySizes, sliceSizes, stringSizes, varTypes, sem)
		}
	case *parser.FunctionDefinition:
		// Build a fresh per-function stringSizes map to avoid variable name
		// collisions between functions (e.g., 'pos' may be str in one function
		// and i64 in another). Only include this function's parameters, results,
		// and local variables — not global constants or other functions' variables.
		funcStringSizes := make(map[string]int64)
		funcSliceSizes := make(map[string]int64)
		funcArraySizes := make(map[string]int64)
		// Build a per-function varTypes: start empty, then add this function's
		// params, results, and local variables. We intentionally do NOT copy
		// from the global varTypes (which contains local variables from ALL
		// merged functions, causing cross-function type leakage such as
		// fs.open's local 'm file-mode' shadowing a test file's 'm [str]i64').
		// However, we do need top-level constants for resolving global refs
		// inside function bodies, so we pass the global varTypes separately
		// and fall back to it for unknown variables.
		funcVarTypes := make(map[string]string)
		for _, p := range s.Parameters {
			if p.Type != nil {
				funcVarTypes[p.Name] = p.Type.String()
				if p.Type.String() == "str" {
					funcStringSizes[p.Name] = 0
				}
			}
			// Track slice-typed parameters ([]T and ?[]T) so that .len =
			// assignments are rejected. Skip 'self' to allow vec.truncate/extend
			// and other low-level slice methods to modify .len internally.
			if p.Name != "self" && isSliceTypeOrOptionSlice(p.Type) {
				funcSliceSizes[p.Name] = 0
			}
		}
		for _, p := range s.Results {
			if p.Type != nil {
				funcVarTypes[p.Name] = p.Type.String()
				if p.Type.String() == "str" {
					funcStringSizes[p.Name] = 0
				}
			}
			// Skip 'self' (now in Results) to allow vec.truncate/extend
			// and other low-level slice methods to modify .len internally.
			if p.Name != "self" && isSliceTypeOrOptionSlice(p.Type) {
				funcSliceSizes[p.Name] = 0
			}
		}
		if s.Body != nil {
			collectVarTypesFromBody(s.Body, funcVarTypes, sem)
			for _, ss := range s.Body.Statements {
				collectStringSizeMapFromStmt(ss, funcStringSizes)
				collectSliceSizeMapFromStmt(ss, funcSliceSizes)
				collectArraySizesFromStmt(ss, funcArraySizes)
			}
			// 顯式宣告為非 str 的參數 / 結果，不能被函數體內「無型別標註的
			// 重新賦值」推測成字串。merged program 的 funcStrReturns 以函式
			// 裸名為鍵：另一個模組的 str.copy 會讓 bigint.div-mod 裡的
			// `r = .copy()` 被判為 str，進而使 `r.len = 1`（r bigint，合法
			// 欄位寫入）誤報 qon2wsev。顯式宣告優先於推測，這裡最終收口。
			for _, p := range s.Parameters {
				if p.Type != nil && !isStringLikeTypeName(p.Type.String()) {
					delete(funcStringSizes, p.Name)
				}
			}
			for _, p := range s.Results {
				if p.Type != nil && !isStringLikeTypeName(p.Type.String()) {
					delete(funcStringSizes, p.Name)
				}
			}
			for _, ss := range s.Body.Statements {
				if err := validateStmtArrayBounds(ss, funcArraySizes, funcSliceSizes, funcStringSizes, funcVarTypes, sem); err != nil {
					return err
				}
			}
		}
	case *parser.ForStatement:
		if s.Init != nil {
			if err := validateStmtArrayBounds(s.Init, arraySizes, sliceSizes, stringSizes, varTypes, sem); err != nil {
				return err
			}
		}
		if s.Body != nil {
			for _, ss := range s.Body.Statements {
				if err := validateStmtArrayBounds(ss, arraySizes, sliceSizes, stringSizes, varTypes, sem); err != nil {
					return err
				}
			}
		}
	case *parser.BlockStatement:
		for _, ss := range s.Statements {
			if err := validateStmtArrayBounds(ss, arraySizes, sliceSizes, stringSizes, varTypes, sem); err != nil {
				return err
			}
		}
	case *parser.ReturnStatement:
		if s.ReturnValue != nil {
			return validateExprArrayBounds(s.ReturnValue, arraySizes, sliceSizes, stringSizes, varTypes, sem)
		}
	}
	return nil
}

// tryEvalConstInt 嘗試在編譯期求值整數常數表達式。
// 支援：IntegerLiteral、PrefixExpression(-)、InfixExpression(+,-,*)、GroupedExpression。
// 若成功求值回傳 (value, true)，否則回傳 (0, false)。
func tryEvalConstInt(expr parser.Expression) (int64, bool) {
	switch e := expr.(type) {
	case *parser.IntegerLiteral:
		return e.Value, true
	case *parser.PrefixExpression:
		if e.Operator == "-" {
			if v, ok := tryEvalConstInt(e.Right); ok {
				return -v, true
			}
		}
		if e.Operator == "+" {
			return tryEvalConstInt(e.Right)
		}
	case *parser.InfixExpression:
		lv, lok := tryEvalConstInt(e.Left)
		rv, rok := tryEvalConstInt(e.Right)
		if lok && rok {
			switch e.Operator {
			case "+":
				return lv + rv, true
			case "-":
				return lv - rv, true
			case "*":
				return lv * rv, true
			}
		}
	case *parser.GroupedExpression:
		return tryEvalConstInt(e.Expression)
	}
	return 0, false
}

// checkConstIndexBounds 檢查常數索引是否越界（負數或 >= size）。
// 若索引非常數或 size <= 0 則跳過。回傳錯誤或 nil。
func checkConstIndexBounds(idxExpr parser.Expression, size int64, varName string, typeName string) error {
	if size <= 0 {
		return nil
	}
	idx, ok := tryEvalConstInt(idxExpr)
	if !ok {
		return nil
	}
	if idx < 0 {
		return &DiagnosticError{
			Lints: []checker.LintResult{{
				Line:     idxExpr.Pos().Line,
				Column:   idxExpr.Pos().Column,
				Severity: checker.LintError,
				Source:   "nolang-compile",
				Message:  i18n.T("uqby2pvs", "index %d out of bounds for %s '%s' of size %d", idx, typeName, varName, size),
				TraceID:  "uqby2pvs",
				Fixes: []parser.DiagnosticFix{{
					Description: "use a non-negative index within the bounds of the container",
				}},
			}},
			Prefix: "validation errors",
		}
	}
	if idx >= size {
		return &DiagnosticError{
			Lints: []checker.LintResult{{
				Line:     idxExpr.Pos().Line,
				Column:   idxExpr.Pos().Column,
				Severity: checker.LintError,
				Source:   "nolang-compile",
				Message:  i18n.T("uqby2pvs", "index %d out of bounds for %s '%s' of size %d", idx, typeName, varName, size),
				TraceID:  "uqby2pvs",
				Fixes: []parser.DiagnosticFix{{
					Description: "use an index strictly less than the container size",
				}},
			}},
			Prefix: "validation errors",
		}
	}
	return nil
}

// isArrOrSliceTypeName reports whether a resolved type name denotes a fixed array
// ([N x T]), a slice ([]T), or a vec (%vec). These are the container types whose
// .len property is being deprecated in favour of the .len() method.
func isArrOrSliceTypeName(t string) bool {
	return t == "%vec" || isBuiltinContainer(t)
}

func validateExprArrayBounds(expr parser.Expression, arraySizes map[string]int64, sliceSizes map[string]int64, stringSizes map[string]int64, varTypes map[string]string, sem *parser.SemanticContext) error {
	switch e := expr.(type) {
	case *parser.IndexExpression:
		// 檢查索引是否為常數且超出陣列長度
		if ident, ok := e.Left.(*parser.Identifier); ok {
			if size, exists := arraySizes[ident.Value]; exists {
				if err := checkConstIndexBounds(e.Index, size, ident.Value, "array"); err != nil {
					return err
				}
			}
			// Also check slice bounds
			if size, exists := sliceSizes[ident.Value]; exists {
				if err := checkConstIndexBounds(e.Index, size, ident.Value, "slice"); err != nil {
					return err
				}
			}
			// Also check string index bounds.
			// CODE-POINT indexing made a constant over-the-end index DEFINED
			// behavior rather than UB: a read decodes to -1 (@nolang.utf8_cp_at)
			// and a write clamps to an append (@nolang.utf8_cp_put maintains the
			// byte length), so the upper bound is no longer a compile error — and
			// the collected size is a BYTE length anyway, which cannot decide a
			// CODE-POINT index. Only a negative constant stays an error: no index
			// is negative under either semantics.
			if size, exists := stringSizes[ident.Value]; exists {
				if idx, ok := tryEvalConstInt(e.Index); ok && idx < 0 {
					// 結構化返回：攜帶 Fixes 修復建議，Error() 渲染與舊 i18n.Errorf 字串一致。
					return &DiagnosticError{
						Lints: []checker.LintResult{{
							Line:     ident.Pos().Line,
							Column:   ident.Pos().Column,
							Severity: checker.LintError,
							Source:   "nolang-compile",
							Message:  i18n.T("gyuohhum", "index %d out of bounds for string '%s' of size %d", idx, ident.Value, size),
							TraceID:  "gyuohhum",
							Fixes: []parser.DiagnosticFix{{
								Description: "use a non-negative string index (code-point indices start at 0)",
							}},
						}},
						Prefix: "validation errors",
					}
				}
			}
		}
		// 遞迴檢查 Left 和 Index（Index 自身也可能有巢狀索引）
		if err := validateExprArrayBounds(e.Left, arraySizes, sliceSizes, stringSizes, varTypes, sem); err != nil {
			return err
		}
		return validateExprArrayBounds(e.Index, arraySizes, sliceSizes, stringSizes, varTypes, sem)
	case *parser.AssignExpression:
		// array.len = val / slice.len = val / string.len = val → 不允許修改唯讀的 len 欄位
		// 使用 str.truncate(n) 或 []t.truncate(n) 替代直接修改 .len
		if dot, ok := e.Left.(*parser.DotExpression); ok {
			if dot.Property == "len" {
				if ident, ok := dot.Receiver.(*parser.Identifier); ok {
					if _, exists := arraySizes[ident.Value]; exists {
						// 結構化返回：攜帶 Fixes 修復建議，Error() 渲染與舊 i18n.Errorf 字串一致。
						return &DiagnosticError{
							Lints: []checker.LintResult{{
								Line:     ident.Pos().Line,
								Column:   ident.Pos().Column,
								Severity: checker.LintError,
								Source:   "nolang-compile",
								Message:  i18n.T("xo6e53hm", "cannot modify read-only field 'len' of array '%s'", ident.Value),
								TraceID:  "xo6e53hm",
								Fixes: []parser.DiagnosticFix{{
									Description: "do not assign to '.len'; it is computed automatically (use a fresh container or truncate instead)",
								}},
							}},
							Prefix: "validation errors",
						}
					}
					if _, exists := sliceSizes[ident.Value]; exists {
						return &DiagnosticError{
							Lints: []checker.LintResult{{
								Line:     ident.Pos().Line,
								Column:   ident.Pos().Column,
								Severity: checker.LintError,
								Source:   "nolang-compile",
								Message:  i18n.T("xlppn81m", "cannot modify read-only field 'len' of slice '%s'", ident.Value),
								TraceID:  "xlppn81m",
								Fixes: []parser.DiagnosticFix{{
									Description: "do not assign to '.len'; it is computed automatically (use a fresh container or truncate instead)",
								}},
							}},
							Prefix: "validation errors",
						}
					}
					if _, exists := stringSizes[ident.Value]; exists {
						return &DiagnosticError{
							Lints: []checker.LintResult{{
								Line:     ident.Pos().Line,
								Column:   ident.Pos().Column,
								Severity: checker.LintError,
								Source:   "nolang-compile",
								Message:  i18n.T("qon2wsev", "cannot modify read-only field 'len' of string '%s'", ident.Value),
								TraceID:  "qon2wsev",
								Fixes: []parser.DiagnosticFix{{
									Description: "do not assign to '.len'; it is computed automatically (use str.truncate or build a new string instead)",
								}},
							}},
							Prefix: "validation errors",
						}
					}
				}
			}
		}
		// Note: string type check for reassignments is intentionally omitted.
		// Inferred string variables may be reassigned from struct field access or
		// cross-module calls whose return type is unknown at vet time.
		// The LetStatement check for explicitly str-typed variables is sufficient.
		// a[i] = val → 檢查 Left 中的 IndexExpression
		// （slice 的索引檢查已在 IndexExpression case 中處理）
		return validateExprArrayBounds(e.Left, arraySizes, sliceSizes, stringSizes, varTypes, sem)
	case *parser.InfixExpression:
		if err := validateExprArrayBounds(e.Left, arraySizes, sliceSizes, stringSizes, varTypes, sem); err != nil {
			return err
		}
		return validateExprArrayBounds(e.Right, arraySizes, sliceSizes, stringSizes, varTypes, sem)
	case *parser.PrefixExpression:
		return validateExprArrayBounds(e.Right, arraySizes, sliceSizes, stringSizes, varTypes, sem)
	case *parser.CallExpression:
		if e.Function != nil {
			if err := validateExprArrayBounds(e.Function, arraySizes, sliceSizes, stringSizes, varTypes, sem); err != nil {
				return err
			}
		}
		for _, arg := range e.Arguments {
			if err := validateExprArrayBounds(arg, arraySizes, sliceSizes, stringSizes, varTypes, sem); err != nil {
				return err
			}
		}
	case *parser.ArrayLiteral:
		for _, elem := range e.Elements {
			if err := validateExprArrayBounds(elem, arraySizes, sliceSizes, stringSizes, varTypes, sem); err != nil {
				return err
			}
		}
	case *parser.SliceLiteral:
		for _, elem := range e.Elements {
			if err := validateExprArrayBounds(elem, arraySizes, sliceSizes, stringSizes, varTypes, sem); err != nil {
				return err
			}
		}
	case *parser.SurfaceMatch:
		// S1：糖形態 match。對應 IfExpression 分支：只校 Condition 與各臂體，
		// 不校 Matched（與降糖 IfExpression 不校 MatchedExpr 一致）。
		for i := range e.Arms {
			arm := &e.Arms[i]
			if arm.Condition != nil {
				if err := validateExprArrayBounds(arm.Condition, arraySizes, sliceSizes, stringSizes, varTypes, sem); err != nil {
					return err
				}
			}
			if arm.Body != nil {
				for _, ss := range arm.Body.Statements {
					if err := validateStmtArrayBounds(ss, arraySizes, sliceSizes, stringSizes, varTypes, sem); err != nil {
						return err
					}
				}
			}
		}
	case *parser.IfExpression:
		if e.Condition != nil {
			if err := validateExprArrayBounds(e.Condition, arraySizes, sliceSizes, stringSizes, varTypes, sem); err != nil {
				return err
			}
		}
		if e.Consequence != nil {
			for _, ss := range e.Consequence.Statements {
				if err := validateStmtArrayBounds(ss, arraySizes, sliceSizes, stringSizes, varTypes, sem); err != nil {
					return err
				}
			}
		}
		if e.Alternative != nil {
			for _, ss := range e.Alternative.Statements {
				if err := validateStmtArrayBounds(ss, arraySizes, sliceSizes, stringSizes, varTypes, sem); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// buildArraySizeMap 構建變數名 → 陣列大小的映射
// 從所有 LetStatement 中收集 ArraySize
// sizeMaps 儲存陣列、切片、字串的大小映射，由 buildSizeMaps 單次遍歷填充。
// 合併三個原本各自獨立遍歷 AST 的函數（buildArraySizeMap/buildSliceSizeMap/buildStringSizeMap），
// 將遍歷次數從 3 次降至 1 次，顯著減少大型程序的校驗開銷。
type sizeMaps struct {
	arraySizes     map[string]int64
	sliceSizes     map[string]int64
	stringSizes    map[string]int64
	funcStrReturns map[string]bool // user-defined functions returning str
}

// validateFuncStrReturns is a package-level variable that holds the
// funcStrReturns map from buildSizeMaps. It is set before validateArrayBounds
// runs so that collectStringSizeMapFromStmt (which is called from the
// FunctionDefinition case of validateStmtArrayBounds with a fresh per-function
// stringSizes map) can access funcStrReturns without a signature change.
var validateFuncStrReturns map[string]bool

// validateEntryProgram 入口程序（模組合併前）的編譯期驗證。依序執行：
//
//  1. 編譯期陣列邊界檢查（單次遍歷同時收集陣列、切片、字串大小映射）
//  2. 編譯期重複變數檢查
//  3. 頂層語句標記來源檔（使 .len 廢棄檢查等能豁免內建實作檔）
//  4. 型別檢查七驗證器彙總（收集所有錯誤後統一報告，而非遇錯即返）
//
// 第 4 步的錯誤彙總語意：用戶在 no build 時能一次看到所有型別錯誤，
// 而非逐個修復後才能看到下一個。Stage 6D：validator 已遷移至 THIR
// 型別副表視圖（BuildTHIRView，含 H0 副作用隔離）。
func validateEntryProgram(program *parser.Program, sourcePath string, varTypes map[string]string) error {
	// 編譯期陣列邊界檢查（單次遍歷同時收集陣列、切片、字串大小映射）
	sizeMap := buildSizeMaps(program)
	validateFuncStrReturns = sizeMap.funcStrReturns
	if err := validateArrayBounds(program, sizeMap.arraySizes, sizeMap.sliceSizes, sizeMap.stringSizes, varTypes); err != nil {
		return err
	}
	// 編譯期重複變數檢查
	if err := validateDuplicates(program); err != nil {
		return err
	}
	// Tag top-level statements with their source path BEFORE type-checking so
	// validation passes (e.g. the .len deprecation check) can exempt builtin
	// implementation files (vec.no / byte.no / str.no) by filename. SourceFile
	// is otherwise only set later (after module merge), which is too late for
	// the validation phase.
	for _, stmt := range program.Statements {
		program.Sem.SetSourceFileOf(stmt, sourcePath)
	}
	// 型別檢查（收集所有錯誤後統一報告，而非遇錯即返）
	// 這樣用戶在 no build 時能一次看到所有型別錯誤，而非逐個修復後才能看到下一個。
	// Stage 6D：已遷移 validator 經 THIR 型別副表視圖（BuildTHIRView，含 H0
	// 副作用隔離——validators 看到的 program 狀態與 legacy 路徑完全一致）。
	var lints []checker.LintResult
	// `#{buildin}` 佈局聲明與內建型別名的配對檢查（見 checker/builtin_struct_decl.go）。
	// 放在 THIR 視圖之前：它只看聲明形態，不需要型別推斷，越早報越不容易被
	// 後續「影子佈局」的二次症狀蓋掉（真正的崩點會遠在 MIR codegen）。
	if builtinStructErrs := checker.ValidateBuiltinStructDecls(program); len(builtinStructErrs) > 0 {
		for _, e := range builtinStructErrs {
			lints = append(lints, validateResultToLint(e))
		}
	}
	// 形式驗證註解（#{in='...'} / #{out='...'}）：編譯期靜態證明。
	// 入口程式（合併前）保留原始函式體與註解，最適合做符號執行；證明失敗
	// 或註解不合法一律是編譯硬錯誤（不變式：絕不誤證）。導入模組的函式由
	// 各自編譯單元校驗。
	if contractErrs := checker.ValidateContracts(program); len(contractErrs) > 0 {
		for _, e := range contractErrs {
			lints = append(lints, validateResultToLint(e))
		}
	}
	// value-match 只能作赋值右值顶层（纯语法，不依赖 THIR）。出现在操作数/实参/
	// 比较等表达式位置时 MIR 不产出值、codegen 报 NoVal（zodppsnm），故在此
	// 按 TraceID 汇入硬错误，越早报越不易被后续 codegen 症状掩盖。
	if vmErrs := checker.ValidateValueMatchPosition(program); len(vmErrs) > 0 {
		for _, e := range vmErrs {
			if e.TraceID != checker.ValueMatchExprTraceID {
				continue
			}
			lints = append(lints, validateResultToLint(e))
		}
	}
	// `_ = <bare local>` 是 no-op（owned local 在退出路徑自動釋放，discard 既不
	// free 也不 consume），該語法已從語言移除：純語法檢查，不需 THIR。
	// `_ = <call>` / `_ = arr[i]` 等表達式形態不受影響。
	if blkErrs := checker.ValidateBlankVarDiscard(program); len(blkErrs) > 0 {
		for _, e := range blkErrs {
			lints = append(lints, validateResultToLint(e))
		}
	}
	thirView := checker.BuildTHIRView(program)
	if typeErrs := checker.ValidateTypesTHIR(program, thirView); len(typeErrs) > 0 {
		for _, e := range typeErrs {
			lints = append(lints, validateResultToLint(e))
		}
	}
	// 函數呼叫引數型別檢查（包括 newtype 語義：fd 變量不能傳給 i64 參數）
	if funcArgErrs := checker.ValidateFuncArgsTHIR(program, filepath.Dir(sourcePath), thirView); len(funcArgErrs) > 0 {
		for _, e := range funcArgErrs {
			lints = append(lints, validateResultToLint(e))
		}
	}
	// 循環體內宣告、循環外使用：checker.ValidateUndefinedVars 只看到作用域外的
	// 讀取，會先報泛化的 4bek3xc6，讓本函式在抵達 merged 階段的
	// validateLoopScopedVars（sjuueqqo，帶修復建議）之前就返回。入口 program
	// 先跑一次精準檢查，命中時以它的診斷取代未定義變數檢查；merged 階段仍
	// 保留同一檢查，以覆蓋 `#` 導入模組中的循環體（見 validateMergedProgram）。
	loopScopedErr := validateLoopScopedVars(program)
	if loopScopedErr == nil {
		// 未定義變數檢查（包括 struct 類型名直接賦值欄位，如 s.x = 7 而非 s0.x = 7）
		if undefErrs := checker.ValidateUndefinedVars(program, filepath.Dir(sourcePath), sourcePath); len(undefErrs) > 0 {
			for _, e := range undefErrs {
				lints = append(lints, validateResultToLint(e))
			}
		}
	} else if diag, ok := loopScopedErr.(*DiagnosticError); ok {
		lints = append(lints, diag.Lints...)
	}
	// 關係運算子（< <= > >=）的多字元字串運算元（編譯硬錯誤）：nolang 沒有字串
	// 字典序比較，codegen 的 str 分支只有 @str_eq（相等），`a >= b`（a/b 為 str）
	// 會靜默退化成恆假。單字元字串字面量（'a'）隱式當 char，仍合法。
	if strOrderErrs := checker.ValidateStrOrderingTHIR(program, thirView); len(strOrderErrs) > 0 {
		for _, e := range strOrderErrs {
			lints = append(lints, validateResultToLint(e))
		}
	}
	// char 與非數值運算元（bool / f64 / 結構體 / 容器）的算術（編譯硬錯誤）：
	// char 是 i32 碼點，只能與整數 / char / str 組合。舊行為把 bool 當成 1、把
	// f64 截成 1，`"x" - flag` 靜默得到 119 —— 看似合理、實則毫無意義。字串拼接
	// 要用字串字面量：`'x' - flag` 會把 flag 按 to-str 渲染成 "xtrue"。
	if charArithErrs := checker.ValidateCharArithTHIR(program, thirView); len(charArithErrs) > 0 {
		for _, e := range charArithErrs {
			lints = append(lints, validateResultToLint(e))
		}
	}
	// option 生命週期檢查（D2 分級）。同一趟 ValidateUnhandledOverflow 產出兩種 trace：
	//   - ovfhndld（HINT）：整數運算產生 option 並綁定到變數。統一 option 規則（D6）下
	//     這是常態，只提示「該變數是 ?T，記得 match 或 ?=」——**不是**硬錯誤。
	//   - optunuse（HINT，2026-12-04 由 ERROR 降級）：該 option 既沒上拋也沒解包。
	//     降級理由：釋放由內存分析按 owned local 在退出路徑插入，與是否寫 `_ = x`
	//     無關（實測兩版 MIR 的 OpDrop 數相同），該規則不提供內存保證；且 `_ = x`
	//     一行即可繞過，本質上只是「表態檢查」。留給 vet 提示，不再阻斷建置。
	// 兩者都不入 lints（硬錯誤集），建置不再因 option 未消費失敗。
	// 裸索引 option 當值用（D11）→ ERROR `idxbruse`，**阻斷建置**。
	// arr/vec/slice 索引 `a[i]` 恆回傳 ?T；D11 移除 `#{index-out=DEF}` 註解後，
	// 若它被放在中綴 / 呼叫引數 / return 等巢狀「值位置」而未經任何顯式消費者
	// （`?=` / 值 match / place·block match / ?T 綁定 / `_ =`），舊檢查完全不遍歷
	// 這些位置、optunuse 也只兜底 overflow，形成沉默漏洞。
	// ValidateUnhandledIndexTHIR 同時產出兩種 TraceID：idxhndld（產生處 HINT，
	// 含 std 的 223 處 place-match 臂）與 idxbruse（本硬錯誤）。此處**只過濾
	// idxbruse** 匯入硬錯誤，切不可整批接入（否則 std 無法 build）。
	if bareErrs := checker.ValidateUnhandledIndexTHIR(program, sourcePath, thirView); len(bareErrs) > 0 {
		for _, e := range bareErrs {
			if e.TraceID != checker.BareIndexUseTraceID {
				continue
			}
			lints = append(lints, validateResultToLint(e))
		}
	}
	//
	// 對 option 值取 len/cap 或下標（D6）→ ERROR `qwl2enr7` / `qwl2idx4`，
	// **阻斷建置**。`?T` 是 {tag,payload} 標籤結構，`p.len()` / `p[i]` 對它
	// 沒有語意；過去一路活到 MIR，由 emitLenCap 的 default 分支拋
	// t5qq2leo（只有 codegen 內部訊息、無原始碼位置，vet 也看不到）。
	// 修法是先解包再取成員，故在此擋在建置前。
	if optErrs := checker.ValidateOptionMemberAccess(program); len(optErrs) > 0 {
		for _, e := range optErrs {
			if e.TraceID != checker.OptionLenCapRecvTraceID && e.TraceID != checker.OptionIndexRecvTraceID {
				continue
			}
			lints = append(lints, validateResultToLint(e))
		}
	}
	//
	// 下標直寫 `a[i] = v`（D9）→ ERROR `idxwrite`，**阻斷建置**。
	// 與上面「讀側只提示」相反：寫側走 emitIndexStore 的原始 GEP+store，
	// **沒有任何邊界檢查**，越界即 raw OOB write，是記憶體安全洞而非風格問題。
	// 必須先用 place-match 解包（多行形式；match 臂以换行分隔）或 `a[i] ?= v`
	// 上拋，故在此逐條過濾 TraceID 後匯入硬錯誤。
	if writeErrs := checker.ValidateIndexWriteTHIR(program, sourcePath, thirView); len(writeErrs) > 0 {
		for _, e := range writeErrs {
			if e.TraceID != checker.IndexWriteTraceID {
				continue
			}
			lints = append(lints, validateResultToLint(e))
		}
	}
	// ?T 輸出參數未初始化檢查（case6）
	if uninitErrs := checker.ValidateUninitOutputParams(program); len(uninitErrs) > 0 {
		for _, e := range uninitErrs {
			lints = append(lints, validateResultToLint(e))
		}
	}
	if len(lints) > 0 {
		return &DiagnosticError{Lints: lints}
	}
	return nil
}

// validateMergedProgram 模組合併後（單態化收斂、第二階段解析完成後）的編譯期
// 驗證。此時 merged 包含全部主程式與模組陳述句，可檢測跨模組問題：
//
//  1. D16：重新執行 validateArrayBounds（導入模組內的邊界錯誤不再被靜默吞掉）
//  2. 編譯期未初始化變數檢查（循環體內聲明、循環外使用）
//  3. Bug 22：跨模組 with-len/with-cap/with-len-cap 無類型標註漏撿
//  4. 問題 8：合併後重新執行函數引數數量檢查（只檢查數量不檢查型別，
//     避免標準庫內部複雜型別推斷產生的誤報）
//  5. 字面零除數檢查（整數 / 與 % 的除數為字面常數 0 會觸發 LLVM UB）
//  6. 方法未宣告 `(self)` 卻修改接收者（build 路徑不跑 lint，見 self_mut.go）
//  7. `pr` 落在沒有 fork(2) 的目標上（windows / wasi，`eacpsx01`）
//
// sourcePath 只供第 6 項過濾 std 歸屬用（與 `no vet` 的 finalize 同口徑）。
// targetGOOS 是本次编译的目标平台（"" = 未指定，不判平台）：只有第 7 项需要它。
func validateMergedProgram(merged *parser.Program, sourcePath, targetGOOS string) error {
	// `pr` 在没有 fork(2) 的目标上必须编译期就停（§7.8）。放在所有 AST 级检查
	// 之前：它是纯粹的「这个目标没有这个能力」，与程序其它部分的对错无关。
	if err := validateProcessForkTarget(merged, targetGOOS); err != nil {
		return err
	}
	// D16: 模組合併後重新執行 validateArrayBounds。
	// 原本僅在主程式合併前執行，導入模組內的錯誤（如 out.len = 1
	// 違反 str.len 只讀約束）被靜默吞掉，直到連結期才以 undefined symbol 報錯。
	// 必須在所有轉換 pass 完成後執行，此時 merged 包含全部主程式與模組陳述句。
	mergedVarTypes := buildVarTypes(merged)
	mergedSizeMap := buildSizeMaps(merged)
	validateFuncStrReturns = mergedSizeMap.funcStrReturns
	if err := validateArrayBounds(merged, mergedSizeMap.arraySizes, mergedSizeMap.sliceSizes, mergedSizeMap.stringSizes, mergedVarTypes); err != nil {
		return err
	}
	// 編譯期未初始化變數檢查：循環體內聲明的變數在循環外使用
	// 必須在模組合併後執行，才能檢查到導入模組（如 md5.no）中的問題
	if err := validateLoopScopedVars(merged); err != nil {
		return err
	}
	// `#{buildin}` 佈局聲明與內建型別名的配對（同 validateEntryProgram）。
	// 合併後再跑一次是因為導入模組的 struct 聲明此刻才進 merged：使用者若在
	// 自己的模組檔裡宣告 `struct txt`，前綴階段會把它變成 `m.txt`，只有在
	// 合併後的整份程式裡才看得到「裸名仍是內建名」這件事。
	if builtinStructErrs := checker.ValidateBuiltinStructDecls(merged); len(builtinStructErrs) > 0 {
		var lints []checker.LintResult
		for _, e := range builtinStructErrs {
			lints = append(lints, validateResultToLint(e))
		}
		return &DiagnosticError{Lints: lints}
	}
	// 声明位上写了不存在的型别名（`x zz = 1` / `p { d zz }`）。
	//
	// 只能在这里跑：本语言允许跨模组裸名引用型别（`# std/database/sql` 之后写
	// `d db`），合并阶段 prefixTypeName 才把裸名改写成 `sql.db`。单档检查看不到
	// 被导入模组的型别定义，会把 `db` / `rows` / `stmt` 全判成未知（实测
	// tests/database-sql.no 21 条假错误）。合并后的树里，定义（带模块前缀）与
	// 引用同处一份，判据才完备。见 checker/unknown_type_refs.go。
	if unkTypeErrs := checker.ValidateUnknownTypeRefs(merged); len(unkTypeErrs) > 0 {
		var lints []checker.LintResult
		for _, e := range unkTypeErrs {
			lints = append(lints, validateResultToLint(e))
		}
		return &DiagnosticError{Lints: lints, Prefix: "unknown type references"}
	}
	// value-match 只能是赋值右值顶层。validateEntryProgram 只看入口文件的 AST，
	// import 模块的错误写法此前一路流到 codegen 才以 NoVal 暴露；merged 阶段
	// 已经包含全部模块函数体，在这里按同一 TraceID 再跑一次即可提前报准位置。
	if vmErrs := checker.ValidateValueMatchPosition(merged); len(vmErrs) > 0 {
		var lints []checker.LintResult
		for _, e := range vmErrs {
			if e.TraceID == checker.ValueMatchExprTraceID {
				lints = append(lints, validateResultToLint(e))
			}
		}
		if len(lints) > 0 {
			return &DiagnosticError{Lints: lints, Prefix: "value match position errors"}
		}
	}
	// Bug 22: 跨模組 with-len/with-cap/with-len-cap 無類型標註漏檢。
	// 單文件時 ValidateTypes/ValidateFuncArgs 會檢查，但模組合併發生在驗證之後，
	// 導入模組函數體內的 with-len 無類型標註不會被檢查到。
	// 在模組合併後對 merged 程式執行專門的 LHS-inferred builtin 檢查。
	if lhsInfErrs := checker.ValidateLHSInferredBuiltins(merged); len(lhsInfErrs) > 0 {
		var lints []checker.LintResult
		for _, e := range lhsInfErrs {
			lints = append(lints, validateResultToLint(e))
		}
		return &DiagnosticError{Lints: lints}
	}
	// Negative literal cap/len passed to the allocation builtins (with-cap /
	// with-len / with-len-cap) is a compile error. The codegen runtime guard
	// catches non-literal negatives; this pass rejects literals at vet/build.
	if negSizeErrs := checker.ValidateAllocSizeNonNegative(merged); len(negSizeErrs) > 0 {
		var lints []checker.LintResult
		for _, e := range negSizeErrs {
			lints = append(lints, validateResultToLint(e))
		}
		return &DiagnosticError{Lints: lints}
	}
	// 問題 8: 模組合併後重新執行函數引數數量檢查。
	// ValidateFuncArgs 在模組合併前執行，此時標準庫函數（如
	// sha1.sha1-hex）的函數定義尚未被合併到 program 中，sigs 中沒有它們的
	// 簽名，因此參數數量不匹配（如 sha1-hex() 缺少參數）不會被檢測到。
	// 在模組合併後對 merged 程式重新執行參數數量檢查，使標準庫函數的
	// 參數數量也能被檢查。只檢查數量不檢查型別，避免標準庫內部複雜型別
	// 推斷（泛型、單態化）產生的誤報。
	if mergedArgCountErrs := checker.ValidateFuncArgCount(merged); len(mergedArgCountErrs) > 0 {
		var lints []checker.LintResult
		for _, e := range mergedArgCountErrs {
			lints = append(lints, validateResultToLint(e))
		}
		return &DiagnosticError{Lints: lints, Prefix: "function argument errors"}
	}
	// 字面零除數檢查：整數 / 與 % 的除數為字面常數 0 會觸發 LLVM UB，編譯期攔截。
	// 6C-optional 第三批型別精化：被除數確定為浮點時跳過（fdiv 非 UB），判據走
	// THIRView 表達式級型別表 —— 與 lint 軌道（ValidateDivByZeroTHIR）同步精化，
	// 兩條管道口徑一致。
	if divZeroErrs := checker.ValidateDivByZero(merged, checker.BuildTHIRView(merged)); len(divZeroErrs) > 0 {
		var lints []checker.LintResult
		for _, e := range divZeroErrs {
			lints = append(lints, validateResultToLint(e))
		}
		return &DiagnosticError{Lints: lints}
	}
	// nil 比較硬錯誤：`nil` 只能與 option（`?T`）比較。
	// 非 option 的 `T == nil` / `T != nil` 一律攔下：
	//   - `str == nil` 恆為 false（拿 `%str-long` 結構體與 0 比），靜默給錯答案；
	//   - `[]i64 == nil` 掉進整數比較路徑，產生 `icmp eq i64 %vec, i64` 這種非法
	//     LLVM，只有後端 clang 才炸，錯誤訊息完全看不出原因。
	// 對應的 lint 步（option-comparison / q4nilcmp）只在 vet/LSP 可見，
	// build 不跑 lint（見 transpiler.go 的 vetMode 分支），故必須在此獨立接線。
	if nilCmpErrs := checker.ValidateNilComparison(merged); len(nilCmpErrs) > 0 {
		var lints []checker.LintResult
		for _, e := range nilCmpErrs {
			lints = append(lints, validateResultToLint(e))
		}
		return &DiagnosticError{Lints: lints}
	}
	// 跨模組同名頂層可變綁定：合并後兩條 let 都在，MIR 裸名槽位先贏，
	// 必須在 codegen 之前攔成硬錯誤（否則靜默拿到別模組的值）。
	if dupGlobalErrs := validateCrossModuleDuplicateGlobals(merged); len(dupGlobalErrs) > 0 {
		var lints []checker.LintResult
		for _, e := range dupGlobalErrs {
			lints = append(lints, validateResultToLint(e))
		}
		return &DiagnosticError{Lints: lints, Prefix: "duplicate globals"}
	}
	// 方法未宣告 `(self)` 卻修改接收者：build 路徑不跑 RunAllLints，這條
	// 規則原本只有 vet / fmt 看得見，這裡補成硬錯誤（見 checkSelfMutation）。
	if err := checkSelfMutation(merged, sourcePath); err != nil {
		return err
	}
	// `#` 導入的模組硬錯誤檢查見 (*Transpiler).checkImportedModuleHardErrors：
	// 它在模組 AST 剛解析時執行，不能放在合併後，也不能放在本函式裡提前回傳，
	// 否則會截斷 RunAllLints 的 overflow / 未用變數等既有診斷。
	return nil
}

// checkSelfMutation 把「方法未宣告 `(self)` 卻修改接收者」接成 build 的硬錯誤。
//
// 這條規則原本只在 `no vet`（RunAllLints 的 self-mutation 步）與 `no fmt`
// （fmtflow 的 SelfMutFormatErrors）可見，`no build` 直接放行：MIR 把接收者
// 當唯讀借用傳進來，寫入落在他人的槽位上，行為未定義卻靜默通過。實測
// `m.bump = (by i64) { .n = .n + by }` 能 build 成功並執行，只有 `no fmt`
// 報 0ik1j9cf（parse error）與 `no vet` 報 selfmut1。
//
// 位置選在 validateMergedProgram 而非 secondStageResolution：此時單態化
// 與方法呼叫改寫都已完成，`Type.m(self, ...)` 的 merged 形態穩定，
// 與 vet 掃描的是同一份 AST。
func checkSelfMutation(merged *parser.Program, sourcePath string) error {
	lints := checker.SelfMutationBuildErrors(merged, sourcePath)
	if len(lints) == 0 {
		return nil
	}
	return &DiagnosticError{Lints: lints, Prefix: "self mutation errors"}
}

// checkImportedModuleHardErrors 對剛解析完成的用戶模組補跑硬錯誤檢查：
// 型別錯誤與 optunuse。validateEntryProgram 只看入口 AST，vet 對 merged
// 跑 RunAllLints 時又 SkipTypeChecks=true —— 兩條路徑都看不到模組函數體：
//   - `r = 'not-an-int'` 在入口 build 成功、執行時靜默降級（型別錯誤）
//   - `x = 1 + 1` 未消費只在 no vet 可見，no build 成功（optunuse）
//
// 🔴 必須在模組 AST 剛 clone、尚未 Merge / prefixModuleStatements 時呼叫：
// 合併後的 merged 會丟失模組的 Sem 注解側表，`#{overflow=wrap}` 查不到，
// 合法的 `i = i + 1` 會被誤報成 15w45dqk（lib_export_sem_test 的失效形态）。
// std 模組不檢查：它由 `no vet src/std` 單獨守護，且其泛型 / 單態化程式碼
// 在沒有 entry 語境的單檔檢查下會產生既有誤報。
func (t *Transpiler) checkImportedModuleHardErrors(prog *parser.Program, modFile, usePath string) {
	if prog == nil || prog.Sem == nil || modFile == "" {
		return
	}
	if usePath == "std" || strings.HasPrefix(usePath, "std/") {
		return
	}
	if t.importHardSeen == nil {
		t.importHardSeen = make(map[string]bool)
	}
	if t.importHardSeen[modFile] {
		return
	}
	t.importHardSeen[modFile] = true
	// 型別診斷本身不帶位置歸因；先把來源檔寫到語句級 SideTable，
	// runTypesCore 會把它帶到 ValidateResult.File（見 checker.go）。
	for _, stmt := range prog.Statements {
		prog.Sem.SetSourceFileOf(stmt, modFile)
	}
	view := checker.BuildTHIRView(prog)
	for _, e := range checker.ValidateTypesTHIR(prog, view) {
		t.appendImportDiagnostic(e, modFile)
	}
	// 模組內的函式呼叫實參（型別/個數，含 #{c} extern 與跨模組 mod.fn）：
	// ValidateFuncArgs 只在模組合併前對入口程式執行，模組函數體看不到；
	// 注入本次編譯已解析的用戶模組簽名與 struct 欄位後，對獨立 AST 做全量校驗。
	for _, e := range checker.ValidateFuncArgsWithImports(prog, "", view, t.importedFuncSigs, t.importedStructFields) {
		t.appendImportDiagnostic(e, modFile)
	}
	// `_ = <bare local>` 是 no-op，語法已移除：導入模組同樣是硬錯誤。
	for _, e := range checker.ValidateBlankVarDiscard(prog) {
		t.appendImportDiagnostic(e, modFile)
	}
	// 形式驗證註解（#{in=...} / #{out=...}）：與入口程式同一口徑，在模組
	// AST 尚未合併 / 加前綴前對原始函式體做靜態證明；證明失敗或註解不合法
	// 一律是硬錯誤。
	for _, e := range checker.ValidateContracts(prog) {
		t.appendImportDiagnostic(e, modFile)
	}
	// option 未消費（optunuse）自 2026-12-04 起是 HINT，不再作為導入模組的
	// 硬錯誤匯入；入口側同口徑見 validateEntryProgram（該處已整段移除）。
}

// appendImportDiagnostic 把模組診斷轉為帶精確 File 歸因的 LintResult。
func (t *Transpiler) appendImportDiagnostic(e checker.ValidateResult, modFile string) {
	file := e.File
	if file == "" {
		file = modFile
	}
	lint := validateResultToLint(e)
	lint.File = file
	t.importHardLints = append(t.importHardLints, lint)
}

// validateProcessForkTarget 在**没有 fork(2)** 的目标上拒绝 `pr`（§7.8，`eacpsx01`）。
//
// 为什么需要这道关卡：`pr` 的降糖产物第一句就是 `process.process-fork()`。机器
// 层面这件事只有两种下场：
//
//   - windows：mingw 的头文件与导入库里都没有 `fork`，一路走到 `lld-link:
//     undefined symbol: fork`。mangling 之后这个名字与用户写的 `pr worker(ep)`
//     几乎没有可辨认的关系，用户看不出是自己哪一行引起的。
//   - wasi：`wasi-libc` 没有 fork / waitpid，同样在链接期才炸（而且 playground
//     里表现为运行时实例化失败，比链接错误更难读）。
//
// 判据落在**降糖产物**上而不是 `ProcessSpawnStatement` 上：本函数拿到的树已经过
// `LowerSurface`，`pr` 本身不在了。好在 `expandOneProcess` 给每条合成语句用的
// 都是**原 `pr` 的 token**，所以诊断位置正好落在用户写的那一行。
//
// 只认 `process.process-fork` 这个**限定名调用**，不认裸名 `process-fork`：
// `std/process` 内部（`spawn` 的 POSIX 变体）就是裸名调用，而那份定义在合并后
// 的树里与非 POSIX 变体并存（平台变体到 MIR 才筛）。把裸名也算进来，windows
// 目标会连「只用 Win32 后端」的程序一起误杀。
//
// 手写的 `process.process-fork()` 同样命中 —— 那是对的：这个目标上它就是不可用，
// 报在这里远比报在链接器友好。
func validateProcessForkTarget(program *parser.Program, goos string) error {
	if goos != "windows" && goos != "wasi" {
		return nil
	}
	sites := collectProcessForkCalls(program)
	if len(sites) == 0 {
		return nil
	}
	// 文案对两个目标通用：事实（这个平台没有 fork(2)）+ 出路（为该目标构建时
	// 去掉这个组）。「windows 可以用 process.spawn（有 Win32 后端）、wasi 连
	// spawn 都没有」这层差异写进 docs/design/nolang-ipc-task.md §7.8 —— 塞进
	// 诊断正文会变成一句对两个目标都只对一半的话，而一个 message id 只能有
	// 一种文案（genen 会拒）。
	msg := i18n.T("eacpsx01",
		"'pr' starts a child process through fork(2), and the '%s' target provides no fork(2): drop this 'pr' group when building for it",
		goos)
	lints := make([]checker.LintResult, 0, len(sites))
	for _, tok := range sites {
		lints = append(lints, checker.LintResult{
			Line:     tok.Line,
			Column:   tok.Column,
			Severity: checker.LintError,
			Source:   "nolang-compile",
			Message:  msg,
			TraceID:  "eacpsx01",
		})
	}
	return &DiagnosticError{Lints: lints, Prefix: "process spawn target errors"}
}

// collectProcessForkCalls 找出树里每一处 `process.process-fork()`，返回它们的 token。
//
// 走反射而不是逐类型手写分支：AST 有 70 多种节点，手写会随节点增删慢慢漏；这里
// 只关心一种形状，反射的成本（几个毫秒）只在 windows / wasi 目标上付。
func collectProcessForkCalls(program *parser.Program) []lexer.Token {
	var out []lexer.Token
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		if !v.IsValid() {
			return
		}
		switch v.Kind() {
		case reflect.Ptr, reflect.Interface:
			if v.IsNil() {
				return
			}
			walk(v.Elem())
		case reflect.Struct:
			// 判据先看结构体本身：`(*parser.CallExpression)` 只有取到具体值
			// 之后才认得出来。
			if ce, ok := v.Addr().Interface().(*parser.CallExpression); ok {
				if de, ok := ce.Function.(*parser.DotExpression); ok &&
					de.Property == "process-fork" {
					if id, ok := de.Receiver.(*parser.Identifier); ok && id.Value == "process" {
						out = append(out, ce.Token)
					}
				}
			}
			for i := 0; i < v.NumField(); i++ {
				if f := v.Field(i); f.CanInterface() {
					walk(f)
				}
			}
		case reflect.Slice:
			for i := 0; i < v.Len(); i++ {
				walk(v.Index(i))
			}
		}
	}
	walk(reflect.ValueOf(program))
	return out
}
