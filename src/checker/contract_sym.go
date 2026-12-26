package checker

// contract_sym.go — 形式驗證註解（#{in=...} / #{out=...}）的符號執行與表達式求值。
//
// 支援的子集（v1，刻意保守）：
//   - 表達式：布林常量/整數/字串字面量、變數、布林與比較運算、整數算術
//     （建模為不透明的確定性未解釋函數）、`len-bytes()`/`byte-length()`/
//     `len()`/`cap()`（長度函數）、同程式使用者函式/謂詞（嘗試內聯；
//     分支結果不一致時退化為未解釋函式呼叫，保持可靠性）。
//   - 陳述：`x = expr`、`cond -> { } [-> { }]`、`return`、區塊。
//     迴圈、match、`?=`、多賦值、欄位/索引寫入等一律回報「不支援」。
//
// 可靠過近似：所有未建模的運算都退回不透明、對參數確定的原子項；不可判時
// 回報「無法證明」而非「證明成功」。

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/lizongying/nolang/parser"
)

type cVal struct {
	term int
	sort cSort
	typ  string
}

type symState struct {
	env  map[string]*cVal
	path []int
	done bool
}

func (s *symState) clone() *symState {
	env := make(map[string]*cVal, len(s.env))
	for k, v := range s.env {
		env[k] = v
	}
	path := make([]int, len(s.path))
	copy(path, s.path)
	return &symState{env: env, path: path, done: s.done}
}

const (
	contractMaxStates = 256
	contractMaxSteps  = 20000
)

type contractVerifier struct {
	pool          *cPool
	prog          *parser.Program
	funcs         map[string][]*parser.FunctionDefinition
	constLets     map[string]*parser.LetStatement
	constCache    map[string]*cVal
	constBusy     map[string]bool
	globalAtoms   map[string]*cVal
	funcTypeCache map[string]string
	structFields  map[string]map[string]string
	freshN        int
	callStack     map[string]bool
	callDepth     int
	steps         int
}

func newContractVerifier(prog *parser.Program) *contractVerifier {
	v := &contractVerifier{
		pool:        newCPool(),
		prog:        prog,
		funcs:       make(map[string][]*parser.FunctionDefinition),
		constLets:   make(map[string]*parser.LetStatement),
		constCache:  make(map[string]*cVal),
		constBusy:   make(map[string]bool),
		globalAtoms:  make(map[string]*cVal),
		structFields: make(map[string]map[string]string),
		callStack:    make(map[string]bool),
	}
	if prog != nil {
		for _, stmt := range prog.Statements {
			switch s := stmt.(type) {
			case *parser.FunctionDefinition:
				if s.Name != "" {
					v.funcs[s.Name] = append(v.funcs[s.Name], s)
				}
			case *parser.LetStatement:
				if s.Name != nil && s.Name.Value != "" {
					if _, exists := v.constLets[s.Name.Value]; !exists {
						v.constLets[s.Name.Value] = s
					}
				}
			case *parser.StructDefinition:
				if s.Name == "" {
					continue
				}
				fields := make(map[string]string, len(s.Fields))
				for _, f := range s.Fields {
					if f == nil || f.Name == "" {
						continue
					}
					ft := ""
					if f.Type != nil {
						ft = f.Type.String()
					}
					if f.ArraySize > 0 {
						ft = "[" + strconv.FormatInt(f.ArraySize, 10) + "]" + ft
					} else if f.IsSlice {
						ft = "[]" + ft
					}
					fields[f.Name] = ft
				}
				v.structFields[s.Name] = fields
			}
		}
	}
	v.funcTypeCache = localFuncTypes(prog)
	return v
}

func contractTrimOpt(t string) string { return strings.TrimPrefix(t, "?") }

func contractIsIntType(t string) bool {
	switch contractTrimOpt(t) {
	case "i8", "i16", "i32", "i64", "i128",
		"u8", "u16", "u32", "u64", "u128",
		"int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64",
		"byte", "char":
		return true
	}
	return false
}

func contractSortOfType(t string) cSort {
	if t == "" {
		return csVal
	}
	switch contractTrimOpt(t) {
	case "bool":
		return csBool
	}
	if contractIsIntType(t) {
		return csInt
	}
	return csVal
}

// contractBoundsOfType 回傳整數型別的值域。約定：min == MinInt64 表示「無下界」
// 哨兵，max == MaxInt64 表示「無上界」哨兵（求解器跳過哨兵端的約束）——超出
// int64 可表示範圍的端點（如 u64 上界 2^64-1）必須放寬成無界，絕不可夾成
// MaxInt64，否則會收窄值域變成假公理而誤證。
func contractBoundsOfType(t string) (int64, int64, bool) {
	switch contractTrimOpt(t) {
	case "u8", "byte", "uint8":
		return 0, 255, true
	case "u16", "uint16":
		return 0, 65535, true
	case "u32", "uint32":
		return 0, 4294967295, true
	case "u64", "uint64", "u128", "uint":
		return 0, math.MaxInt64, true
	case "char":
		return 0, 0x10FFFF, true
	case "i8", "int8":
		return -128, 127, true
	case "i16", "int16":
		return -32768, 32767, true
	case "i32", "int32":
		return math.MinInt32, math.MaxInt32, true
	case "i64", "int64", "int", "i128":
		return math.MinInt64, math.MaxInt64, true
	}
	return 0, 0, false
}

func contractIsContainerType(t string) bool {
	t = contractTrimOpt(t)
	if strings.HasPrefix(t, "[]") {
		return true
	}
	if strings.HasPrefix(t, "[") && strings.Contains(t, "]") {
		return true
	}
	return false
}

func (v *contractVerifier) freshAtom(prefix string, typ string) *cVal {
	v.freshN++
	sort := contractSortOfType(typ)
	id := v.pool.Atom(prefix+"#"+strconv.Itoa(v.freshN), sort)
	if mn, mx, ok := contractBoundsOfType(typ); ok {
		v.pool.SetBounds(id, mn, mx)
	}
	return &cVal{term: id, sort: sort, typ: typ}
}

func (v *contractVerifier) zeroVal(typ string) *cVal {
	switch contractSortOfType(typ) {
	case csInt:
		return &cVal{term: v.pool.Int(0), sort: csInt, typ: typ}
	case csBool:
		return &cVal{term: v.pool.Bool(false), sort: csBool, typ: typ}
	}
	if contractTrimOpt(typ) == "str" {
		return &cVal{term: v.pool.StrLiteral(""), sort: csVal, typ: typ}
	}
	id := v.pool.Atom("zero:"+typ, csVal)
	return &cVal{term: id, sort: csVal, typ: typ}
}

func (v *contractVerifier) lookupFunc(name string, argc int) *parser.FunctionDefinition {
	for _, fd := range v.funcs[name] {
		if len(fd.Parameters) == argc {
			return fd
		}
	}
	return nil
}

func (v *contractVerifier) lookupMethod(recvType, prop string, argc int) *parser.FunctionDefinition {
	if recvType != "" {
		if fd := v.lookupFunc(recvType+"."+prop, argc); fd != nil {
			return fd
		}
	}
	// 型別名可能帶模組前綴（a.b）而宣告的方法名按原樣；後綴唯一匹配兜底。
	var found *parser.FunctionDefinition
	for name, list := range v.funcs {
		if !strings.HasSuffix(name, "."+prop) {
			continue
		}
		for _, fd := range list {
			if len(fd.Parameters) != argc {
				continue
			}
			if found != nil && found != fd {
				return nil
			}
			found = fd
		}
	}
	return found
}

func (v *contractVerifier) resolveConst(name string) *cVal {
	if ev, ok := v.constCache[name]; ok {
		return ev
	}
	ls, ok := v.constLets[name]
	if !ok || ls.Value == nil {
		return nil
	}
	if v.constBusy[name] {
		return nil
	}
	v.constBusy[name] = true
	val, err := v.evalExpr(ls.Value, map[string]*cVal{}, true)
	delete(v.constBusy, name)
	if err != nil {
		return nil
	}
	v.constCache[name] = val
	return val
}

func envTypeMap(env map[string]*cVal) map[string]string {
	m := make(map[string]string, len(env))
	for k, val := range env {
		if val.typ != "" {
			m[k] = val.typ
		}
	}
	return m
}

func (v *contractVerifier) inferTypeOf(e parser.Expression, env map[string]*cVal) string {
	t := inferExprType(e, envTypeMap(env), v.funcTypeCache, "")
	if t != "" {
		return t
	}
	// 常見 Nolang 浮點/內建方法補漏：本驗證器只關心 int/bool/val 大類。
	switch x := e.(type) {
	case *parser.InfixExpression:
		switch x.Operator {
		case "&&", "||", "==", "!=", "<", "<=", ">", ">=":
			return "bool"
		case "+", "-", "*", "/", "%", "&", "|", "^", "<<", ">>":
			return "i64"
		}
	case *parser.PrefixExpression:
		if x.Operator == "!" {
			return "bool"
		}
		return v.inferTypeOf(x.Right, env)
	case *parser.CallExpression:
		if dot, ok := x.Function.(*parser.DotExpression); ok {
			if recv, ok := dot.Receiver.(*parser.Identifier); ok {
				if rv, ok := env[recv.Value]; ok {
					switch dot.Property {
					case "len-bytes", "byte-length", "len", "cap":
						return "i64"
					}
					_ = rv
				}
			}
		}
	}
	return ""
}

func (v *contractVerifier) evalArgs(args []parser.Expression, env map[string]*cVal, strict bool) ([]*cVal, error) {
	out := make([]*cVal, 0, len(args))
	for _, a := range args {
		val, err := v.evalExpr(a, env, strict)
		if err != nil {
			return nil, err
		}
		out = append(out, val)
	}
	return out, nil
}

func (v *contractVerifier) evalExpr(e parser.Expression, env map[string]*cVal, strict bool) (*cVal, error) {
	if e == nil {
		return nil, fmt.Errorf("empty expression")
	}
	switch x := e.(type) {
	case *parser.GroupedExpression:
		return v.evalExpr(x.Expression, env, strict)
	case *parser.IntegerLiteral:
		return &cVal{term: v.pool.Int(x.Value), sort: csInt, typ: "i64"}, nil
	case *parser.BooleanLiteral:
		return &cVal{term: v.pool.Bool(x.Value), sort: csBool, typ: "bool"}, nil
	case *parser.StringLiteral:
		return &cVal{term: v.pool.StrLiteral(x.Value), sort: csVal, typ: "str"}, nil
	case *parser.CharLiteral:
		r, _ := utf8.DecodeRuneInString(x.Value)
		return &cVal{term: v.pool.Int(int64(r)), sort: csInt, typ: "char"}, nil
	case *parser.NilLiteral:
		return &cVal{term: v.pool.Atom("nil", csVal), sort: csVal, typ: ""}, nil
	case *parser.Identifier:
		if val, ok := env[x.Value]; ok {
			return val, nil
		}
		if cv := v.resolveConst(x.Value); cv != nil {
			return cv, nil
		}
		if strict {
			return nil, fmt.Errorf("unknown identifier '%s'", x.Value)
		}
		if gv, ok := v.globalAtoms[x.Value]; ok {
			return gv, nil
		}
		typ := v.inferTypeOf(x, env)
		sort := contractSortOfType(typ)
		id := v.pool.Atom("glob:"+x.Value, sort)
		if mn, mx, ok := contractBoundsOfType(typ); ok {
			v.pool.SetBounds(id, mn, mx)
		}
		gv := &cVal{term: id, sort: sort, typ: typ}
		v.globalAtoms[x.Value] = gv
		return gv, nil
	case *parser.PrefixExpression:
		return v.evalPrefix(x, env, strict)
	case *parser.InfixExpression:
		return v.evalInfix(x, env, strict)
	case *parser.CallExpression:
		return v.evalCall(x, env, strict)
	case *parser.DotExpression:
		return v.evalDot(x, env, strict)
	case *parser.CastExpression:
		inner, err := v.evalExpr(x.Expr, env, strict)
		if err != nil {
			return nil, err
		}
		target := ""
		if x.Type != nil {
			target = x.Type.String()
		}
		if contractSortOfType(target) == csInt && inner.sort == csInt {
			out := *inner
			out.typ = target
			if mn, mx, ok := contractBoundsOfType(target); ok {
				v.pool.SetBounds(inner.term, mn, mx)
			}
			return &out, nil
		}
		return nil, fmt.Errorf("unsupported cast '%s as %s' in contract verification", inner.typ, target)
	case *parser.ConditionalExpression:
		return nil, fmt.Errorf("unsupported ternary expression in contract verification")
	case *parser.IndexExpression:
		return nil, fmt.Errorf("unsupported index expression in contract verification")
	case *parser.SliceExpression:
		return nil, fmt.Errorf("unsupported slice expression in contract verification")
	case *parser.FloatLiteral:
		return nil, fmt.Errorf("unsupported float literal in contract verification")
	default:
		return nil, fmt.Errorf("unsupported expression %T in contract verification", e)
	}
}

func (v *contractVerifier) evalPrefix(x *parser.PrefixExpression, env map[string]*cVal, strict bool) (*cVal, error) {
	right, err := v.evalExpr(x.Right, env, strict)
	if err != nil {
		return nil, err
	}
	switch x.Operator {
	case "!":
		if right.sort != csBool {
			return nil, fmt.Errorf("operator '!' requires a boolean operand, got '%s'", right.typ)
		}
		return &cVal{term: v.pool.Not(right.term), sort: csBool, typ: "bool"}, nil
	case "+":
		return right, nil
	case "-":
		if right.sort != csInt {
			return nil, fmt.Errorf("unary '-' requires an integer operand, got '%s'", right.typ)
		}
		// 語言級一元負號與算術一樣受 option/溢位影響：以不透明函數建模。
		id := v.pool.Atom("neg", csInt, right.term)
		return &cVal{term: id, sort: csInt, typ: right.typ}, nil
	case "~":
		if right.sort != csInt {
			return nil, fmt.Errorf("operator '~' requires an integer operand, got '%s'", right.typ)
		}
		id := v.pool.Atom("bitnot", csInt, right.term)
		return &cVal{term: id, sort: csInt, typ: right.typ}, nil
	}
	return nil, fmt.Errorf("unsupported prefix operator '%s' in contract verification", x.Operator)
}

func (v *contractVerifier) evalInfix(x *parser.InfixExpression, env map[string]*cVal, strict bool) (*cVal, error) {
	left, err := v.evalExpr(x.Left, env, strict)
	if err != nil {
		return nil, err
	}
	right, err := v.evalExpr(x.Right, env, strict)
	if err != nil {
		return nil, err
	}
	op := x.Operator
	switch op {
	case "&&", "||":
		if left.sort != csBool || right.sort != csBool {
			return nil, fmt.Errorf("operator '%s' requires boolean operands, got '%s' and '%s'", op, left.typ, right.typ)
		}
		if op == "&&" {
			return &cVal{term: v.pool.And(left.term, right.term), sort: csBool, typ: "bool"}, nil
		}
		return &cVal{term: v.pool.Or(left.term, right.term), sort: csBool, typ: "bool"}, nil
	case "==", "!=":
		if left.sort != right.sort {
			return nil, fmt.Errorf("cannot compare '%s' with '%s'", left.typ, right.typ)
		}
		switch left.sort {
		case csBool:
			eq := v.pool.Or(v.pool.And(left.term, right.term), v.pool.And(v.pool.Not(left.term), v.pool.Not(right.term)))
			if op == "!=" {
				eq = v.pool.Not(eq)
			}
			return &cVal{term: eq, sort: csBool, typ: "bool"}, nil
		default:
			var term int
			if op == "==" {
				term = v.pool.Eq(left.term, right.term)
			} else {
				term = v.pool.Ne(left.term, right.term)
			}
			return &cVal{term: term, sort: csBool, typ: "bool"}, nil
		}
	case "<", "<=", ">", ">=":
		if left.sort != csInt || right.sort != csInt {
			return nil, fmt.Errorf("comparison '%s' requires integer operands, got '%s' and '%s'", op, left.typ, right.typ)
		}
		var term int
		switch op {
		case "<":
			term = v.pool.Lt(left.term, right.term)
		case "<=":
			term = v.pool.Le(left.term, right.term)
		case ">":
			term = v.pool.Lt(right.term, left.term)
		case ">=":
			term = v.pool.Le(right.term, left.term)
		}
		return &cVal{term: term, sort: csBool, typ: "bool"}, nil
	case "+", "-", "*", "/", "%", "&", "|", "^", "<<", ">>":
		if left.sort != csInt || right.sort != csInt {
			return nil, fmt.Errorf("operator '%s' requires integer operands, got '%s' and '%s'", op, left.typ, right.typ)
		}
		name := map[string]string{
			"+": "add", "-": "sub", "*": "mul", "/": "div", "%": "mod",
			"&": "band", "|": "bor", "^": "bxor", "<<": "shl", ">>": "shr",
		}[op]
		// 語言級整數算術是 option 語義（溢位/除零走 err 分支），其值不能
		// 當作無溢位的數學整數來推理：建模為對參數確定的不透明函數，
		// 只保留同余（相同輸入 → 相同結果），不強加任何代數律。
		id := v.pool.Atom(name, csInt, left.term, right.term)
		typ := v.inferTypeOf(x, env)
		if typ == "" || typ == "bool" {
			typ = left.typ
		}
		return &cVal{term: id, sort: csInt, typ: typ}, nil
	}
	return nil, fmt.Errorf("unsupported operator '%s' in contract verification", op)
}

func (v *contractVerifier) evalDot(x *parser.DotExpression, env map[string]*cVal, strict bool) (*cVal, error) {
	// 模組限定常量（例如 mod.CONST）不在本驗證器支援範圍；先看接收者是否為值。
	recv, err := v.evalExpr(x.Receiver, env, strict)
	if err != nil {
		return nil, err
	}
	switch x.Property {
	case "len-bytes", "byte-length":
		if recv.typ != "str" && recv.typ != "txt" {
			return nil, fmt.Errorf("'%s' is only supported on str, got '%s'", x.Property, recv.typ)
		}
		return v.lenOp(recv, "len"), nil
	case "len":
		if recv.typ == "str" || recv.typ == "txt" {
			return v.lenOp(recv, "cp-len"), nil
		}
		if contractIsContainerType(recv.typ) {
			return v.lenOp(recv, "len"), nil
		}
		return nil, fmt.Errorf("'.len' is not supported on '%s'", recv.typ)
	case "cap":
		if recv.typ == "str" || recv.typ == "txt" || contractIsContainerType(recv.typ) {
			return v.lenOp(recv, "cap"), nil
		}
		return nil, fmt.Errorf("'.cap' is not supported on '%s'", recv.typ)
	}
	// 結構體欄位讀取：建模為對接收者確定的不透明欄位函數（同余：同一接收者
	// 項 → 同一欄位值）。驗證函式不支援欄位寫入，故無狀態變動的可靠性問題。
	typ := ""
	if fields, ok := v.structFields[contractTrimOpt(recv.typ)]; ok {
		typ = fields[x.Property]
	}
	if typ == "" {
		typ = v.inferTypeOf(x, env)
	}
	if typ == "" {
		return nil, fmt.Errorf("unsupported property '.%s' on '%s' in contract verification", x.Property, recv.typ)
	}
	if recv.typ == "str" || recv.typ == "txt" || contractIsContainerType(recv.typ) {
		return nil, fmt.Errorf("unsupported property '.%s' on '%s' in contract verification", x.Property, recv.typ)
	}
	sort := contractSortOfType(typ)
	id := v.pool.Atom("field:"+x.Property, sort, recv.term)
	if mn, mx, ok := contractBoundsOfType(typ); ok {
		v.pool.SetBounds(id, mn, mx)
	}
	return &cVal{term: id, sort: sort, typ: typ}, nil
}

func (v *contractVerifier) lenOp(recv *cVal, kind string) *cVal {
	if kind == "len" {
		if n, ok := v.pool.strLitLen[recv.term]; ok {
			return &cVal{term: v.pool.Int(n), sort: csInt, typ: "i64"}
		}
	}
	if kind == "cp-len" {
		if s, ok := v.strLitValue(recv.term); ok {
			return &cVal{term: v.pool.Int(int64(utf8.RuneCountInString(s))), sort: csInt, typ: "i64"}
		}
	}
	id := v.pool.Atom(kind, csInt, recv.term)
	v.pool.SetBounds(id, 0, math.MaxInt64)
	return &cVal{term: id, sort: csInt, typ: "i64"}
}

// strLitValue 找回字面量原子的原始字串（供碼點數折疊）。
func (v *contractVerifier) strLitValue(term int) (string, bool) {
	if _, ok := v.pool.strLitLen[term]; !ok {
		return "", false
	}
	name := v.pool.node(term).name
	if !strings.HasPrefix(name, "lit:") {
		return "", false
	}
	quoted := strings.TrimPrefix(name, "lit:")
	s, err := strconv.Unquote(quoted)
	if err != nil {
		return "", false
	}
	return s, true
}

func (v *contractVerifier) evalCall(ce *parser.CallExpression, env map[string]*cVal, strict bool) (*cVal, error) {
	if ce.Function == nil {
		return nil, fmt.Errorf("call expression has no function")
	}
	if dot, ok := ce.Function.(*parser.DotExpression); ok {
		// 先判斷「模組名.函式」形態：接收者是識別符、不在作用域常數中、且
		// 組合名在程式函式表內有定義。
		if recvIdent, ok := dot.Receiver.(*parser.Identifier); ok {
			_, inEnv := env[recvIdent.Value]
			if !inEnv && v.resolveConst(recvIdent.Value) == nil {
				combined := recvIdent.Value + "." + dot.Property
				if fd := v.lookupFunc(combined, len(ce.Arguments)); fd != nil {
					args, err := v.evalArgs(ce.Arguments, env, strict)
					if err != nil {
						return nil, err
					}
					return v.callUserFunction(fd, args, nil)
				}
			}
		}
		recv, err := v.evalExpr(dot.Receiver, env, strict)
		if err != nil {
			return nil, err
		}
		args, err := v.evalArgs(ce.Arguments, env, strict)
		if err != nil {
			return nil, err
		}
		return v.evalMethodCall(dot.Property, recv, args)
	}
	if ident, ok := ce.Function.(*parser.Identifier); ok {
		name := ident.Value
		args, err := v.evalArgs(ce.Arguments, env, strict)
		if err != nil {
			return nil, err
		}
		if name == "len" && len(args) == 1 {
			kind := "len"
			if args[0].typ == "str" || args[0].typ == "txt" {
				kind = "len"
			}
			return v.lenOp(args[0], kind), nil
		}
		if fd := v.lookupFunc(name, len(args)); fd != nil {
			return v.callUserFunction(fd, args, nil)
		}
		return nil, fmt.Errorf("unknown function '%s'", name)
	}
	return nil, fmt.Errorf("unsupported call target %T in contract verification", ce.Function)
}

func (v *contractVerifier) evalMethodCall(prop string, recv *cVal, args []*cVal) (*cVal, error) {
	switch prop {
	case "len-bytes", "byte-length":
		if len(args) != 0 {
			return nil, fmt.Errorf("method '%s' takes no arguments", prop)
		}
		if recv.typ != "str" && recv.typ != "txt" {
			return nil, fmt.Errorf("method '%s' is only supported on str, got '%s'", prop, recv.typ)
		}
		return v.lenOp(recv, "len"), nil
	case "len":
		if len(args) != 0 {
			return nil, fmt.Errorf("method 'len' takes no arguments")
		}
		if recv.typ == "str" || recv.typ == "txt" {
			return v.lenOp(recv, "cp-len"), nil
		}
		if contractIsContainerType(recv.typ) {
			return v.lenOp(recv, "len"), nil
		}
		return nil, fmt.Errorf("method 'len' is not supported on '%s'", recv.typ)
	case "cap":
		if len(args) != 0 {
			return nil, fmt.Errorf("method 'cap' takes no arguments")
		}
		if recv.typ == "str" || recv.typ == "txt" || contractIsContainerType(recv.typ) {
			return v.lenOp(recv, "cap"), nil
		}
		return nil, fmt.Errorf("method 'cap' is not supported on '%s'", recv.typ)
	}
	fd := v.lookupMethod(recv.typ, prop, len(args))
	if fd == nil {
		return nil, fmt.Errorf("unknown method '%s' on type '%s'", prop, recv.typ)
	}
	return v.callUserFunction(fd, args, recv)
}

func (v *contractVerifier) callUserFunction(fd *parser.FunctionDefinition, args []*cVal, recv *cVal) (*cVal, error) {
	if fd.BuiltinStub {
		return nil, fmt.Errorf("function '%s' is a compiler builtin and cannot be inlined", fd.Name)
	}
	if len(args) != len(fd.Parameters) {
		return nil, fmt.Errorf("function '%s' expects %d argument(s), got %d", fd.Name, len(fd.Parameters), len(args))
	}
	if v.callStack[fd.Name] {
		return nil, fmt.Errorf("recursive call to '%s' is not supported in contract verification", fd.Name)
	}
	if v.callDepth >= 32 {
		return nil, fmt.Errorf("function inlining depth limit exceeded at '%s'", fd.Name)
	}
	env := make(map[string]*cVal, len(fd.Parameters)+8)
	for i, p := range fd.Parameters {
		arg := *args[i]
		if arg.typ == "" && p.Type != nil {
			arg.typ = p.Type.String()
			arg.sort = contractSortOfType(arg.typ)
		}
		env[p.Name] = &arg
	}
	if recv != nil {
		env["self"] = recv
	}
	resParams := declaredResults(fd)
	for _, rp := range resParams {
		typ := ""
		if rp.Type != nil {
			typ = rp.Type.String()
		}
		env[rp.Name] = v.freshAtom("res-in:"+fd.Name+":"+rp.Name, typ)
	}
	v.callStack[fd.Name] = true
	v.callDepth++
	states, err := v.execBlock(fd.Body, []*symState{{env: env}})
	v.callDepth--
	delete(v.callStack, fd.Name)
	if err != nil {
		return nil, err
	}
	if len(resParams) == 0 {
		return nil, fmt.Errorf("function '%s' has no result value", fd.Name)
	}
	rp := resParams[0]
	typ := ""
	if rp.Type != nil {
		typ = rp.Type.String()
	}
	if len(states) == 0 {
		return nil, fmt.Errorf("function '%s' has no exit path", fd.Name)
	}
	term := -1
	for _, st := range states {
		rv := st.env[rp.Name]
		if rv == nil {
			return nil, fmt.Errorf("internal: result '%s' lost while inlining '%s'", rp.Name, fd.Name)
		}
		if term < 0 {
			term = rv.term
		} else if term != rv.term {
			// 分支導致不同結果：退化為不透明呼叫（對輸入確定），保持可靠。
			appArgs := make([]int, 0, len(args))
			for _, a := range args {
				appArgs = append(appArgs, a.term)
			}
			id := v.pool.Atom("call:"+fd.Name, contractSortOfType(typ), appArgs...)
			if mn, mx, ok := contractBoundsOfType(typ); ok {
				v.pool.SetBounds(id, mn, mx)
			}
			return &cVal{term: id, sort: contractSortOfType(typ), typ: typ}, nil
		}
	}
	return &cVal{term: term, sort: contractSortOfType(typ), typ: typ}, nil
}

// execBareSurfaceMatch 符號執行裸 if 組（`{ cond -> body ... -> else }`）。
// 只支援布林條件臂 + 可選的單一偏好 else 臂；其餘 match 形態（帶主體 match、
// 值/option 模式、範圍、型別解構、多模式）一律回報不支援（v1）。
func (v *contractVerifier) execBareSurfaceMatch(sm *parser.SurfaceMatch, st *symState) ([]*symState, error) {
	if sm == nil || sm.Matched != nil {
		return nil, fmt.Errorf("match statement is not supported in verified functions (v1)")
	}
	if len(sm.Arms) == 0 {
		return []*symState{st}, nil
	}
	type bareArm struct {
		cond    parser.Expression
		body    *parser.BlockStatement
		wild    bool
	}
	arms := make([]bareArm, 0, len(sm.Arms))
	for _, a := range sm.Arms {
		if a.Body == nil {
			return nil, fmt.Errorf("if-group arm without a body is not supported in verified functions (v1)")
		}
		if a.MultiOptionPatterns != nil || a.MultiValuePatterns != nil ||
			a.IsTypeArm || a.BindingName != "" || len(a.BindingNames) > 0 ||
			a.IsDotVal || a.IsRawCond || a.BindingVariant != "" || a.BindingFields != nil {
			return nil, fmt.Errorf("pattern match arms are not supported in verified functions (v1)")
		}
		if a.IsWildcard {
			arms = append(arms, bareArm{body: a.Body, wild: true})
			continue
		}
		if a.Condition == nil {
			return nil, fmt.Errorf("if-group arm without a condition is not supported in verified functions (v1)")
		}
		if _, isRange := a.Condition.(*parser.RangeExpression); isRange {
			return nil, fmt.Errorf("range match arms are not supported in verified functions (v1)")
		}
		arms = append(arms, bareArm{cond: a.Condition, body: a.Body})
	}
	hasWild := false
	for i, a := range arms {
		if a.wild {
			if hasWild || i != len(arms)-1 {
				return nil, fmt.Errorf("else arm must be the last arm in verified functions (v1)")
			}
			hasWild = true
		}
	}
	if !hasWild {
		// 無 else：各臂是獨立的 `cond -> body`（解析器的獨立守衛快路）：順序執行，
		// 每臂對所有到達狀態分裂為 cond 真（執行 body）與 cond 假（跳過）兩路。
		states := []*symState{st}
		for _, a := range arms {
			var next []*symState
			for _, cur := range states {
				cond, err := v.evalExpr(a.cond, cur.env, false)
				if err != nil {
					return nil, err
				}
				if cond.sort != csBool {
					return nil, fmt.Errorf("condition must be boolean, got '%s'", cond.typ)
				}
				thenSt := cur.clone()
				thenSt.path = append(thenSt.path, cond.term)
				thenOut, err := v.execBlock(a.body, []*symState{thenSt})
				if err != nil {
					return nil, err
				}
				elseSt := cur.clone()
				elseSt.path = append(elseSt.path, v.pool.Not(cond.term))
				next = append(next, thenOut...)
				next = append(next, elseSt)
				if len(next) > contractMaxStates {
					return nil, fmt.Errorf("branch explosion (more than %d symbolic states)", contractMaxStates)
				}
			}
			states = next
		}
		return states, nil
	}
	// 含 else：elif 鏈，前面臂依序判斷，全部為假才走 else。
	var elif func(idx int, cur *symState) ([]*symState, error)
	elif = func(idx int, cur *symState) ([]*symState, error) {
		a := arms[idx]
		if a.wild {
			return v.execBlock(a.body, []*symState{cur})
		}
		cond, err := v.evalExpr(a.cond, cur.env, false)
		if err != nil {
			return nil, err
		}
		if cond.sort != csBool {
			return nil, fmt.Errorf("condition must be boolean, got '%s'", cond.typ)
		}
		thenSt := cur.clone()
		thenSt.path = append(thenSt.path, cond.term)
		thenOut, err := v.execBlock(a.body, []*symState{thenSt})
		if err != nil {
			return nil, err
		}
		elseSt := cur.clone()
		elseSt.path = append(elseSt.path, v.pool.Not(cond.term))
		rest, err := elif(idx+1, elseSt)
		if err != nil {
			return nil, err
		}
		out := append(thenOut, rest...)
		if len(out) > contractMaxStates {
			return nil, fmt.Errorf("branch explosion (more than %d symbolic states)", contractMaxStates)
		}
		return out, nil
	}
	return elif(0, st)
}

func (v *contractVerifier) execBlock(blk *parser.BlockStatement, states []*symState) ([]*symState, error) {
	if blk == nil {
		return states, nil
	}
	return v.execStmts(blk.Statements, states)
}

func (v *contractVerifier) execStmts(stmts []parser.Statement, states []*symState) ([]*symState, error) {
	for _, stmt := range stmts {
		var next []*symState
		for _, st := range states {
			if st.done {
				next = append(next, st)
				continue
			}
			outs, err := v.execStmt(stmt, st)
			if err != nil {
				return nil, err
			}
			next = append(next, outs...)
			if len(next) > contractMaxStates {
				return nil, fmt.Errorf("branch explosion (more than %d symbolic states)", contractMaxStates)
			}
		}
		states = next
	}
	return states, nil
}

func (v *contractVerifier) execStmt(stmt parser.Statement, st *symState) ([]*symState, error) {
	v.steps++
	if v.steps > contractMaxSteps {
		return nil, fmt.Errorf("symbolic execution step limit exceeded")
	}
	switch s := stmt.(type) {
	case *parser.EmptyStatement:
		return []*symState{st}, nil
	case *parser.LetStatement:
		if s.Name == nil || s.Name.Value == "" {
			return nil, fmt.Errorf("unsupported assignment without a target name")
		}
		val, err := v.evalExpr(s.Value, st.env, false)
		if err != nil {
			return nil, err
		}
		// 若目標有顯式型別標註，套用其型別值域（型別已保證值在範圍內）。
		if s.Type != nil {
			typ := s.Type.String()
			val = &cVal{term: val.term, sort: contractSortOfType(typ), typ: typ}
			if mn, mx, ok := contractBoundsOfType(typ); ok {
				v.pool.SetBounds(val.term, mn, mx)
			}
		}
		st.env[s.Name.Value] = val
		return []*symState{st}, nil
	case *parser.ReturnStatement:
		st.done = true
		return []*symState{st}, nil
	case *parser.BlockStatement:
		return v.execBlock(s, []*symState{st})
	case *parser.ExpressionStatement:
		if s.Expression == nil {
			return nil, fmt.Errorf("unsupported empty expression statement")
		}
		switch e := s.Expression.(type) {
		case *parser.IfExpression:
			cond, err := v.evalExpr(e.Condition, st.env, false)
			if err != nil {
				return nil, err
			}
			if cond.sort != csBool {
				return nil, fmt.Errorf("condition must be boolean, got '%s'", cond.typ)
			}
			thenSt := st.clone()
			thenSt.path = append(thenSt.path, cond.term)
			thenOut, err := v.execBlock(e.Consequence, []*symState{thenSt})
			if err != nil {
				return nil, err
			}
			elseSt := st.clone()
			elseSt.path = append(elseSt.path, v.pool.Not(cond.term))
			var elseOut []*symState
			if e.Alternative != nil {
				elseOut, err = v.execBlock(e.Alternative, []*symState{elseSt})
				if err != nil {
					return nil, err
				}
			} else {
				elseOut = []*symState{elseSt}
			}
			return append(thenOut, elseOut...), nil
		case *parser.SurfaceMatch:
			return v.execBareSurfaceMatch(e, st)
		default:
			return nil, fmt.Errorf("unsupported statement expression %T", s.Expression)
		}
	case *parser.UnwrapAssignStatement:
		return nil, fmt.Errorf("`?=` is not supported in verified functions (v1)")
	case *parser.MultiAssignStatement:
		return nil, fmt.Errorf("multi-assignment is not supported in verified functions (v1)")
	case *parser.BlockMatchStatement:
		return nil, fmt.Errorf("match statement is not supported in verified functions (v1)")
	default:
		return nil, fmt.Errorf("unsupported statement %T in verified function (v1)", stmt)
	}
}
