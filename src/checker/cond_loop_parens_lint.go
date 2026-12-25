package checker

import (
	"fmt"
	"strings"

	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/parser"
)

// condLoopParensTraceID 是「複合條件前置循環缺少外層括號」歧義警告的診斷碼。
//
// `(i < 3) && (i >= 0) { i ?= i + 1 }` 在 parser 已修復為複合條件循環
// （等價於 `((i < 3) && (i >= 0)) { ... }`），但寫法仍容易與「表達式語句 +
// 裸區塊」混淆；警告使用者把整個條件用一對括號括起來，例如
// `(i < 3 && i >= 0) { ... }`。只警告、不報錯。
const condLoopParensTraceID = "cmpndw01"

// ValidateCondLoopParens 從 Program.Warnings 挑出 parser 期的
// W_COND_LOOP_PARENS 警告，升格為 checker 的 WARNING（cmpndw01）。
//
// 之所以經由 Program.Warnings 而非重掃 AST：外層括號在 parseCondLoopPrefix
// 已被消耗，AST 上 `((a) && (b)) { ... }` 與 `(a) && (b) { ... }` 的
// Condition 形狀相同，唯有 parser 當下知道兩者差別；而 Program.Warnings
// 會隨 AST 進 gob 快取，因此快取命中時這條警告依然保留。
func ValidateCondLoopParens(program *parser.Program, mainFile string) []ValidateResult {
	if program == nil {
		return nil
	}
	tag := "[" + condLoopParensTraceID + "]"
	var results []ValidateResult
	for _, w := range program.Warnings {
		if !strings.Contains(w, tag) {
			continue
		}
		stripped := w
		if idx := strings.Index(stripped, "line "); idx > 0 {
			stripped = stripped[idx:]
		}
		var line, col int
		fmt.Sscanf(stripped, "line %d, column %d:", &line, &col)
		results = append(results, ValidateResult{
			Line:    line,
			Column:  col,
			File:    mainFile,
			TraceID: condLoopParensTraceID,
			Message: i18n.T("cmpndw01",
				"compound condition in prefix loop is ambiguous; wrap the whole condition in parentheses, e.g. `(a && b) { ... }` or `((a) && (b)) { ... }`"),
		})
	}
	return results
}
