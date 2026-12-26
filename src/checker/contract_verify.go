package checker

// contract_verify.go — 形式驗證註解（合約）校驗入口。
//
// 表面語法（L1 宣告層，只允許掛在函式/方法定義上）：
//
//	valid-limit = (src str, max-len u32) (ok bool) {
//	    ok = src.len-bytes() <= max-len
//	}
//
//	#{in='src.len-bytes() <= max-len'}
//	#{out='valid-limit(r, max-len)'}
//	truncate = (src str, max-len u32) (r str) {
//	    r = src
//	}
//
// 語義：編譯期靜態證明。把 in 視為入口假設，對函式體做符號執行，於每個出口
// （函式體末尾與各 return）證明 out 成立；證明不了即編譯錯誤。註解字串本身
// 是一段 Nolang 布林表達式：in 的作用域是參數（+ 方法的 self），out 的作用域
// 是參數（+ self）與具名結果參數；謂詞函式（如 valid-limit）會被內聯。
//
// 不變式：只做可靠（sound）的推導 —— 未建模的運算退化成不透明確定性函數，
// 求解器不做不可靠的假設；任何無法判定的情形一律報「無法證明」，絕不誤證。

import (
	"fmt"
	"strings"

	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

const (
	// ContractAnnotationTraceID：註解本身不合法（非字串值 / 掛錯位置）。
	ContractAnnotationTraceID = "cvrbadan"
	// ContractParseTraceID：註解字串無法解析為 Nolang 表達式。
	ContractParseTraceID = "cvrpars1"
	// ContractTypeTraceID：合約表達式無法型別檢查或結果不是 bool。
	ContractTypeTraceID = "cvrtype1"
	// ContractUnsupportedTraceID：被驗證函式含 v1 符號執行不支援的構件。
	ContractUnsupportedTraceID = "cvrunsp1"
	// ContractUnprovedTraceID：前置條件 + 函式體不足以推出後置條件。
	ContractUnprovedTraceID = "cvrprv01"
)

type contractAnnotNode interface {
	GetAnnotations() []*parser.AnnotationEntry
}

func contractNodePos(n parser.Node) (int, int) {
	if n == nil {
		return 0, 0
	}
	p := n.Pos()
	return p.Line, p.Column
}

func contractSourceFile(program *parser.Program, n parser.Node) string {
	if program == nil || program.Sem == nil || n == nil {
		return ""
	}
	return program.Sem.SourceFileOf(n)
}

func contractMakeResult(program *parser.Program, n parser.Node, entry *parser.AnnotationEntry, traceID, msg string) ValidateResult {
	line, col := contractNodePos(n)
	if entry != nil && entry.Token.Line > 0 {
		line, col = entry.Token.Line, entry.Token.Column
	}
	return ValidateResult{
		TraceID: traceID,
		File:    contractSourceFile(program, n),
		Line:    line,
		Column:  col,
		Message: msg,
	}
}

// ValidateContracts 驗證程式內所有函式上的 #{in=...} / #{out=...} 形式驗證註解。
// 應在模組合併前對入口程式呼叫（見 build/transpiler_validate.go 的
// validateEntryProgram）：那時函式體還是原始 AST，且尚未被模組前綴/扁平化改寫。
func ValidateContracts(program *parser.Program) []ValidateResult {
	if program == nil {
		return nil
	}
	var results []ValidateResult

	// 1) 掛錯位置的 in/out 註解：只允許函式定義。
	seen := make(map[parser.Node]bool)
	parser.WalkProgramNodes(program, func(n parser.Node) {
		if n == nil || seen[n] {
			return
		}
		seen[n] = true
		an, ok := n.(contractAnnotNode)
		if !ok {
			return
		}
		if _, isFn := n.(*parser.FunctionDefinition); isFn {
			return
		}
		for _, e := range an.GetAnnotations() {
			if e == nil || (e.Key != "in" && e.Key != "out") {
				continue
			}
			results = append(results, contractMakeResult(program, n, e, ContractAnnotationTraceID,
				i18n.T("cvrbadan", "invalid contract annotation: %s",
					fmt.Sprintf("'%s' is only allowed on a function or method definition", e.Key))))
		}
	})

	// 無合約注解時不建構驗證器（newContractVerifier 會掃描全程式建型別快取，
	// 對沒有合約的常規建置不應付出任何額外成本）。
	var v *contractVerifier
	for _, stmt := range program.Statements {
		fd, ok := stmt.(*parser.FunctionDefinition)
		if !ok || fd == nil {
			continue
		}
		hasContract := false
		if an, ok := interface{}(fd).(contractAnnotNode); ok {
			for _, e := range an.GetAnnotations() {
				if e != nil && (e.Key == "in" || e.Key == "out") {
					hasContract = true
					break
				}
			}
		}
		if !hasContract {
			continue
		}
		if v == nil {
			v = newContractVerifier(program)
		}
		results = append(results, v.verifyFunctionAnnotations(program, fd)...)
	}
	return results
}

func (v *contractVerifier) verifyFunctionAnnotations(program *parser.Program, fd *parser.FunctionDefinition) []ValidateResult {
	var inEntry, outEntry *parser.AnnotationEntry
	if an, ok := interface{}(fd).(contractAnnotNode); ok {
		for _, e := range an.GetAnnotations() {
			if e == nil {
				continue
			}
			switch e.Key {
			case "in":
				inEntry = e
			case "out":
				outEntry = e
			}
		}
	}
	if inEntry == nil && outEntry == nil {
		return nil
	}
	var results []ValidateResult
	report := func(traceID, msg string, entry *parser.AnnotationEntry) {
		results = append(results, contractMakeResult(program, fd, entry, traceID, msg))
	}

	// 2) 註解值必須是字串字面量（單引號字串表達式）。
	extract := func(kind string, e *parser.AnnotationEntry) (string, bool) {
		if e.Value == nil {
			report(ContractAnnotationTraceID,
				i18n.T("cvrbadan", "invalid contract annotation: %s",
					fmt.Sprintf("contract '%s' of function '%s' requires a string literal expression", kind, fd.Name)), e)
			return "", false
		}
		sv, ok := e.Value.(*parser.AnnotationStringValue)
		if !ok {
			report(ContractAnnotationTraceID,
				i18n.T("cvrbadan", "invalid contract annotation: %s",
					fmt.Sprintf("contract '%s' of function '%s' requires a string literal expression", kind, fd.Name)), e)
			return "", false
		}
		return sv.Value, true
	}

	var inSrc, outSrc string
	haveIn := false
	if inEntry != nil {
		s, ok := extract("in", inEntry)
		if !ok {
			return results
		}
		inSrc = s
		haveIn = true
	}
	haveOut := false
	if outEntry != nil {
		s, ok := extract("out", outEntry)
		if !ok {
			return results
		}
		outSrc = s
		haveOut = true
	}

	// 3) 解析註解字串為表達式。
	var inExpr, outExpr parser.Expression
	if haveIn {
		e, err := parseContractExprString(inSrc)
		if err != nil {
			report(ContractParseTraceID,
				i18n.T("cvrpars1", "cannot parse contract %s expression of function '%s': %s", "in", fd.Name, err.Error()), inEntry)
			return results
		}
		inExpr = e
	}
	if haveOut {
		e, err := parseContractExprString(outSrc)
		if err != nil {
			report(ContractParseTraceID,
				i18n.T("cvrpars1", "cannot parse contract %s expression of function '%s': %s", "out", fd.Name, err.Error()), outEntry)
			return results
		}
		outExpr = e
	}

	// 4) 入口環境：參數（+ 方法 self）綁定為新的符號原子，並套用型別值域。
	entryEnv := make(map[string]*cVal)
	for _, p := range fd.Parameters {
		if p == nil || p.Name == "" {
			continue
		}
		typ := ""
		if p.Type != nil {
			typ = p.Type.String()
		}
		entryEnv[p.Name] = v.freshAtom("param:"+fd.Name+":"+p.Name, typ)
	}
	if fd.IsMethodDef && len(fd.Results) > 0 && fd.Results[0] != nil && fd.Results[0].Name == "self" {
		typ := ""
		if fd.Results[0].Type != nil {
			typ = fd.Results[0].Type.String()
		}
		entryEnv["self"] = v.freshAtom("param:"+fd.Name+":self", typ)
	}
	resParams := declaredResults(fd)

	// 5) in：型別檢查（必須是 bool）+ 求值為入口假設。
	inTerm := v.pool.trueID
	if haveIn {
		val, err := v.evalExpr(inExpr, entryEnv, true)
		if err != nil {
			report(ContractTypeTraceID,
				i18n.T("cvrtype1", "contract %s expression of function '%s' must be a boolean expression: %s", "in", fd.Name, err.Error()), inEntry)
			return results
		}
		if val.sort != csBool {
			report(ContractTypeTraceID,
				i18n.T("cvrtype1", "contract %s expression of function '%s' must be a boolean expression: %s", "in", fd.Name,
					fmt.Sprintf("got type '%s'", val.typ)), inEntry)
			return results
		}
		inTerm = val.term
	}
	if !haveOut {
		// 只有 in：無需證明義務；已完成的解析/型別檢查即全部校驗。
		return results
	}

	// 6) out：先以佔位結果綁定做一次型別檢查，確認是布林表達式。
	checkEnv := make(map[string]*cVal, len(entryEnv)+len(resParams))
	for k, val := range entryEnv {
		checkEnv[k] = val
	}
	for _, rp := range resParams {
		if rp == nil || rp.Name == "" {
			continue
		}
		typ := ""
		if rp.Type != nil {
			typ = rp.Type.String()
		}
		checkEnv[rp.Name] = v.freshAtom("check:"+fd.Name+":"+rp.Name, typ)
	}
	if val, err := v.evalExpr(outExpr, checkEnv, true); err != nil {
		report(ContractTypeTraceID,
			i18n.T("cvrtype1", "contract %s expression of function '%s' must be a boolean expression: %s", "out", fd.Name, err.Error()), outEntry)
		return results
	} else if val.sort != csBool {
		report(ContractTypeTraceID,
			i18n.T("cvrtype1", "contract %s expression of function '%s' must be a boolean expression: %s", "out", fd.Name,
				fmt.Sprintf("got type '%s'", val.typ)), outEntry)
		return results
	}

	// 7) 符號執行函式體：結果參數入口是呼叫方借用槽（值未定），以新的符號
	//    原子起始（而非零值），使「某些路徑沒寫結果」的情形無法被誤證。
	execEnv := make(map[string]*cVal, len(entryEnv)+len(resParams))
	for k, val := range entryEnv {
		execEnv[k] = val
	}
	for _, rp := range resParams {
		if rp == nil || rp.Name == "" {
			continue
		}
		typ := ""
		if rp.Type != nil {
			typ = rp.Type.String()
		}
		execEnv[rp.Name] = v.freshAtom("res-in:"+fd.Name+":"+rp.Name, typ)
	}
	states, err := v.execBlock(fd.Body, []*symState{{env: execEnv}})
	if err != nil {
		report(ContractUnsupportedTraceID,
			i18n.T("cvrunsp1", "cannot verify contract on function '%s': %s", fd.Name, err.Error()), outEntry)
		return results
	}

	// 8) 對每個出口證明 out：in ∧ path ⇒ out。
	for _, st := range states {
		outEnv := make(map[string]*cVal, len(entryEnv)+len(resParams))
		for k, val := range entryEnv {
			outEnv[k] = val
		}
		for _, rp := range resParams {
			if rp == nil || rp.Name == "" {
				continue
			}
			if rv, ok := st.env[rp.Name]; ok {
				outEnv[rp.Name] = rv
			}
		}
		goal, err := v.evalExpr(outExpr, outEnv, true)
		if err != nil {
			report(ContractTypeTraceID,
				i18n.T("cvrtype1", "contract %s expression of function '%s' must be a boolean expression: %s", "out", fd.Name, err.Error()), outEntry)
			return results
		}
		if goal.sort != csBool {
			report(ContractTypeTraceID,
				i18n.T("cvrtype1", "contract %s expression of function '%s' must be a boolean expression: %s", "out", fd.Name,
					fmt.Sprintf("got type '%s'", goal.typ)), outEntry)
			return results
		}
		conjuncts := make([]int, 0, 1+len(st.path))
		conjuncts = append(conjuncts, inTerm)
		conjuncts = append(conjuncts, st.path...)
		assumption := v.pool.And(conjuncts...)
		if !v.pool.Prove(assumption, goal.term) {
			report(ContractUnprovedTraceID,
				i18n.T("cvrprv01", "cannot statically prove %s contract of function '%s': %s", "out", fd.Name,
					"postcondition does not follow from the precondition and function body"), outEntry)
			return results
		}
	}
	return results
}

// parseContractExprString 把合約字串解析為單一表達式。做法是套進一個合成
// 函式定義再呼叫標準 parser，確保與一般表達式語法完全一致。
func parseContractExprString(src string) (parser.Expression, error) {
	if strings.TrimSpace(src) == "" {
		return nil, fmt.Errorf("expression is empty")
	}
	wrapper := "contract-verify-probe = () (contract-verify-value bool) {\n    contract-verify-value = " + src + "\n}\n"
	p := parser.New(lexer.New(wrapper))
	prog := p.ParseProgram()
	if prog == nil {
		return nil, fmt.Errorf("parser returned no program")
	}
	if len(prog.Errors) > 0 {
		msg := strings.TrimSpace(prog.Errors[0])
		// 去掉合成檔前綴（若 parser 把 wrapper 行號帶出來）以保持訊息簡潔。
		msg = strings.TrimPrefix(msg, "line ")
		return nil, fmt.Errorf("%s", msg)
	}
	if len(prog.Statements) == 0 {
		return nil, fmt.Errorf("expression could not be parsed")
	}
	fd, ok := prog.Statements[0].(*parser.FunctionDefinition)
	if !ok || fd == nil || fd.Body == nil || len(fd.Body.Statements) == 0 {
		return nil, fmt.Errorf("expression could not be parsed")
	}
	ls, ok := fd.Body.Statements[0].(*parser.LetStatement)
	if !ok || ls == nil || ls.Value == nil {
		return nil, fmt.Errorf("expression could not be parsed")
	}
	return ls.Value, nil
}
