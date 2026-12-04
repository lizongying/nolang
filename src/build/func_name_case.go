package build

import (
	"fmt"
	"strings"

	"github.com/lizongying/nolang/parser"
)

// checkUppercaseFunctionNames 落實語言規範：函式名必須小寫 kebab-case。
//
// 全大寫是模組級常數的合法命名（checker.isAllCapsConst），但函式綁定
// （FunctionDefinition，或值為 FunctionLiteral 的頂層 LetStatement）不是資料
// 綁定，不得以大寫開頭。checker 的命名 lint 已由 x6swm2kk 抓到這類違規，
// 但 build 路徑不執行 RunAllLints；實測 `no vet` 報錯而 `no build` 卻編譯
// 成功並執行，故在此補上與 checkLowercaseGlobals 對稱的硬錯誤檢查。
//
// 與 checkLowercaseGlobals 一樣跑在 merged program 上，因此 `#` 導入模組內
// 的違規也能診斷到。豁免與 checkNaming 對齊：
//   - 編譯器合成函式（IsSkipNamingCheck / 名字含底線 / `__` 前綴）跳過；
//   - 方法名（含 `.`）只檢查最後一段；
//   - 合成綁定（IsSynthetic）跳過。
func checkUppercaseFunctionNames(merged *parser.Program) []string {
	if merged == nil {
		return nil
	}

	isUpper := func(b byte) bool { return b >= 'A' && b <= 'Z' }
	var errs []string
	seen := make(map[string]bool)
	addErr := func(line int, name, suggestion string) {
		key := fmt.Sprintf("%d:%s", line, name)
		if seen[key] {
			return
		}
		seen[key] = true
		errs = append(errs, fmt.Sprintf(
			"line %d: function name '%s' starts with an uppercase letter: "+
				"function names must be lowercase kebab-case; uppercase names are reserved for module-level constants. "+
				"Rename it to '%s' (and update all references).",
			line, name, suggestion))
	}

	// suggestion 只求「小寫開頭」：全大寫名整體轉小寫（ADD -> add），
	// 其餘情況僅降首字符（MyFn -> myFn），與 checker 的 kebab 建議保持同向。
	suggestFor := func(name string) string {
		if strings.ToUpper(name) == name {
			return strings.ToLower(name)
		}
		return strings.ToLower(name[:1]) + name[1:]
	}

	checkName := func(raw string, line int, skip bool) {
		if skip || raw == "" {
			return
		}
		name := raw
		if dot := strings.LastIndex(name, "."); dot >= 0 {
			name = name[dot+1:]
		}
		if name == "" || strings.Contains(name, "_") || strings.HasPrefix(name, "__") || !isUpper(name[0]) {
			return
		}
		addErr(line, raw, suggestFor(name))
	}

	for _, stmt := range merged.Statements {
		switch s := stmt.(type) {
		case *parser.FunctionDefinition:
			checkName(s.Name, s.Token.Line, s.IsSkipNamingCheck)
		case *parser.LetStatement:
			if s.IsSynthetic || s.Name == nil || s.Value == nil {
				continue
			}
			if _, isFn := s.Value.(*parser.FunctionLiteral); !isFn {
				continue
			}
			checkName(s.Name.Value, s.Token.Line, false)
		}
	}
	return errs
}
