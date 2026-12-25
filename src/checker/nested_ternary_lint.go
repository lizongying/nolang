package checker

import (
	"reflect"

	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/parser"
)

// nestedTernaryTraceID 是「嵌套三元」可讀性警告的診斷碼。
//
// 嵌套三元（如 `a ? (b ? x : y) : z`）語法與執行期均合法，但層層 `? :`
// 很難一眼看出分支歸屬；拆成獨立語句或單層三元更易讀。只警告、不報錯。
const nestedTernaryTraceID = "nsttern1"

// ValidateNestedTernary 對每一條含更深層三元運算的 `? :` 鏈報一次 WARNING
// （`nsttern1`），提示把內層三元拆開。只報最外層，避免多層嵌套時同一行
// 連報多條重複警告。
func ValidateNestedTernary(program *parser.Program, mainFile string) []ValidateResult {
	if program == nil {
		return nil
	}
	var results []ValidateResult
	reported := map[*parser.ConditionalExpression]bool{}
	parser.WalkProgramNodes(program, func(n parser.Node) {
		ce, ok := n.(*parser.ConditionalExpression)
		if !ok || ce == nil || reported[ce] {
			return
		}
		nested := nestedConditionals(ce.Condition)
		nested = append(nested, nestedConditionals(ce.Consequence)...)
		nested = append(nested, nestedConditionals(ce.Alternative)...)
		if len(nested) == 0 {
			return
		}
		for _, inner := range nested {
			reported[inner] = true
		}
		file := ""
		if program.Sem != nil {
			file = program.Sem.SourceFileOf(ce)
		}
		if file == "" {
			file = mainFile
		}
		pos := ce.Pos()
		results = append(results, ValidateResult{
			Line:    pos.Line,
			Column:  pos.Column,
			File:    file,
			TraceID: nestedTernaryTraceID,
			Message: i18n.T("nsttern1",
				"nested ternary expression is hard to read: split the inner `? :` into a separate statement or a single-level ternary."),
		})
	})
	return results
}

// nestedConditionals 回傳表達式子樹內的所有三元運算（剝去括號後）。
// 用反射走查公開欄位，與 parser.WalkProgramNodes 同口徑，避免漏掉新增的
// 表達式節點種類。
func nestedConditionals(e parser.Expression) []*parser.ConditionalExpression {
	if e == nil {
		return nil
	}
	rv := reflect.ValueOf(e)
	if rv.Kind() == reflect.Ptr && rv.IsNil() {
		return nil
	}
	var out []*parser.ConditionalExpression
	collectConditionalsValue(rv, map[parser.Node]bool{}, &out)
	return out
}

func collectConditionalsValue(v reflect.Value, seen map[parser.Node]bool, out *[]*parser.ConditionalExpression) {
	switch v.Kind() {
	case reflect.Invalid:
		return
	case reflect.Interface, reflect.Ptr:
		if v.IsNil() {
			return
		}
		if v.CanInterface() {
			if n, ok := v.Interface().(parser.Node); ok {
				if ce, isCond := n.(*parser.ConditionalExpression); isCond {
					*out = append(*out, ce)
					return // 內層三元自身的子樹無需再收集
				}
				if seen[n] {
					return
				}
				seen[n] = true
			}
		}
		collectConditionalsValue(v.Elem(), seen, out)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if !v.Type().Field(i).IsExported() {
				continue
			}
			collectConditionalsValue(v.Field(i), seen, out)
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			collectConditionalsValue(v.Index(i), seen, out)
		}
	}
}
