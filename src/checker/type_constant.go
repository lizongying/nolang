package checker

import (
	"fmt"

	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/parser"
)

// 內建型別常數的宣告（`i8.MIN = -128` / `u64.MAX = 0 - 1`）。
//
// 背景：這些陳述是**文件級重述**——讀取 `i8.MAX` 從不走這條陳述，而是查
// MIR 的編譯期常數表（typeConstantValue / typeConstantText128）。std 的
// number.no 為了讓模組文件把每個寬度的範圍列成成員才這樣寫，降級時
// lowerAssignNode 直接把陳述丟掉（左側是型別名，沒有 slot；此前降成
// OpSetField → codegen 中止 "setfield receiver has no slot in func 1"，
// 整個 std 編不出來）。
//
// 為什麼需要這條檢查：丟掉陳述的**前提**是右側為常數。若右側是執行期
// 運算（`i8.MIN = bump()`），丟掉它等於連副作用一起丟——此前只有 MIR 的
// `typeconst` 在 build 期硬失敗，vet / LSP 完全靜默。這條規則把同一判據
// 前移到檢查器：常數右側靜音，非常數右側報 ERROR。
//
// 刻意**不**比對宣告值與表值：number.no 把 u64.MAX 寫成全 1 位型（`0 - 1`），
// 而表是權威（u64.to-str 印 18446744073709551615）。宣告是文件，表是值。

// isTypeConstantType 報告 name 是否是擁有 MIN/MAX 編譯期常數的內建整數型別名。
// 這份名單必須與 mir.typeConstantValue / typeConstantText128 的 key 集合一致；
// 多認一個會把普通變數的欄位寫入誤報成型別常數宣告。
func isTypeConstantType(name string) bool {
	switch name {
	case "i8", "u8", "byte", "i16", "u16", "i32", "u32", "i64", "u64", "i128", "u128":
		return true
	}
	return false
}

// typeConstantAssignTarget 判斷 `T.MIN = ...` / `T.MAX = ...` 的賦值目標，
// 回傳型別名與欄位名。
func typeConstantAssignTarget(e parser.Expression) (string, string, bool) {
	ae, ok := e.(*parser.AssignExpression)
	if !ok || ae == nil || ae.IsSynthetic {
		// IsSynthetic 是編譯器自己合成的寫回（place-match 等），不是作者宣告。
		return "", "", false
	}
	dot, ok := ae.Left.(*parser.DotExpression)
	if !ok || dot == nil {
		return "", "", false
	}
	if dot.Property != "MIN" && dot.Property != "MAX" {
		return "", "", false
	}
	recv, ok := dot.Receiver.(*parser.Identifier)
	if !ok || recv == nil || !isTypeConstantType(recv.Value) {
		return "", "", false
	}
	return recv.Value, dot.Property, true
}

// isComptimeConstExpr 報告 e 是否是 MIR 能折的常數表達式（保守子集）。
//
// 與 mir.evalConst 同口徑但不求完備：只認字面量、括號、前綴與算術中綴。
// 認不得的形態一律回 false——寧可讓 build 的 `typeconst` 兜底，也不要把
// 執行期運算誤判成常數而放過一條會丟掉副作用的陳述。
func isComptimeConstExpr(e parser.Expression) bool {
	switch x := e.(type) {
	case *parser.IntegerLiteral, *parser.FloatLiteral, *parser.StringLiteral,
		*parser.CharLiteral, *parser.BooleanLiteral:
		return true
	case *parser.GroupedExpression:
		if x == nil {
			return false
		}
		return isComptimeConstExpr(x.Expression)
	case *parser.PrefixExpression:
		if x == nil {
			return false
		}
		switch x.Operator {
		case "-", "!", "~":
			return isComptimeConstExpr(x.Right)
		}
		return false
	case *parser.InfixExpression:
		if x == nil {
			return false
		}
		switch x.Operator {
		case "+", "-", "*", "/", "%", "&&", "||", "&", "|", "^", "<<", ">>":
			return isComptimeConstExpr(x.Left) && isComptimeConstExpr(x.Right)
		}
		return false
	}
	return false
}

// ValidateTypeConstantAssignments 報告 `T.MIN = <非常數>` / `T.MAX = <非常數>`：
// 這類陳述只是文件重述，會被降級丟棄，執行期右側的運算與副作用都會消失。
func ValidateTypeConstantAssignments(program *parser.Program) []ValidateResult {
	if program == nil {
		return nil
	}
	sem := program.Sem
	var results []ValidateResult
	seen := map[string]bool{}

	parser.WalkProgramNodes(program, func(n parser.Node) {
		expr, ok := n.(parser.Expression)
		if !ok {
			return
		}
		typeName, field, ok := typeConstantAssignTarget(expr)
		if !ok {
			return
		}
		ae := expr.(*parser.AssignExpression)
		if isComptimeConstExpr(ae.Value) {
			return
		}
		pos := ae.Pos()
		file := ""
		if sem != nil {
			file = sem.SourceFileOf(ae)
		}
		key := fmt.Sprintf("%s|%d:%d", file, pos.Line, pos.Column)
		if seen[key] {
			return
		}
		seen[key] = true
		results = append(results, ValidateResult{
			File: file, Line: pos.Line, Column: pos.Column,
			TraceID: "typcasgn",
			Message: i18n.T("typcasgn",
				"`%s.%s` is a built-in compile-time constant: this statement is documentation only and its right-hand side must be a constant expression (literals or constant arithmetic). A run-time value here would be evaluated and then discarded, so reads of `%s.%s` would still come from the compiler's constant table.",
				typeName, field, typeName, field),
		})
	})
	return results
}
