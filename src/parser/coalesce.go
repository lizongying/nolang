// coalesce.go — option 兜底运算符 `?`（仅补 nil、保留 err）与 `??`（nil+err 全兜底）。
//
// 语义（AST 保留糖节点给 fmt / LSP，编译路径在 ParseProgram 降糖前展开）：
//
//	a = value ? 0     // ?T：ok(v) -> ok(v), nil -> ok(0), err -> err
//	a = value ?? 0    //  T：ok(v) -> v,      nil -> 0,      err -> 0
//	a ?= value ? 0    // 先补 nil，再把剩余 err 上抛
//	a ?= value ?? 0   // 类型错误：?? 结果已无 err，?= 无可传播对象
//
// 为避免复杂度与可读性失控，当前禁止 `?` / `??` 互相嵌套（解析期报 c0nlc001）。
package parser

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/ty"
)

// isTernaryQuestion 在 currentToken == QUESTION 时判定它是三元 `cond ? a : b`
// 还是 nil 兜底 `value ? default`。向前扫描到同层 `:` ⇒ 三元；先遇到语句边界
// （换行 / EOF / `,` / `->` / `)` / `}` 等）⇒ nil 兜底。括号/方括号/花括号
// 内部出现的 `:` 属于 map / struct 字面量或嵌套三元，不构成外层分隔符。
//
// 注意 p.look(0) 是 currentToken 之后**第二个**非注释 token（跳过 peekToken），
// 因此必须从 p.peekToken 起扫，否则 `a ? (b ? x : y) : z` 会漏掉开括号，
// 把内层 `?` 误判为语句边界。
func (p *Parser) isTernaryQuestion() bool {
	depth := 0
	// 返回 (是否终止扫描, 是否为三元)
	step := func(t lexer.Token) (bool, bool) {
		switch t.Type {
		case lexer.EOF:
			return true, false
		case lexer.LPAREN, lexer.LBRACKET, lexer.LBRACE:
			depth++
		case lexer.RPAREN, lexer.RBRACKET, lexer.RBRACE:
			if depth == 0 {
				return true, false
			}
			depth--
		case lexer.COLON:
			if depth == 0 {
				return true, true
			}
		case lexer.NEWLINE, lexer.SEMICOLON, lexer.RARROW, lexer.COMMA,
			lexer.QUESTION, lexer.QUESTION_QUESTION, lexer.QUESTION_ASSIGN, lexer.ASSIGN:
			if depth == 0 {
				return true, false
			}
		}
		return false, false
	}
	if stop, yes := step(p.peekToken); stop {
		return yes
	}
	for k := 0; ; k++ {
		if stop, yes := step(p.look(k)); stop {
			return yes
		}
	}
}

// parseCoalesceExpression 消费 currentToken（`?` 或 `??`）并解析右侧兜底值。
func (p *Parser) parseCoalesceExpression(left Expression) Expression {
	tok := p.currentToken
	op := "?"
	if tok.Type == lexer.QUESTION_QUESTION {
		op = "??"
	}
	p.nextToken() // 跳过运算符

	p.ctx.push(CTX_EXPR)
	right := p.parseExpression(CONDITIONAL)
	p.ctx.pop()

	if left == nil || right == nil {
		return nil
	}
	if exprContainsCoalesce(left) || exprContainsCoalesce(right) {
		p.saveErrorf("c0nlc001",
			"line %d, column %d: '%s' / '??' cannot be nested; write a single fallback per expression (or use an explicit match) for readability",
			tok.Line, tok.Column, op)
		return left
	}
	return &CoalesceExpression{Token: tok, Operator: op, Left: left, Right: right}
}

// exprContainsCoalesce 递归检查表达式树（含括号）是否含任意 `?` / `??` 糖节点。
func exprContainsCoalesce(e Expression) bool {
	visited := map[uintptr]bool{}
	var walk func(v reflect.Value) bool
	walk = func(v reflect.Value) bool {
		if !v.IsValid() {
			return false
		}
		switch v.Kind() {
		case reflect.Ptr:
			if v.IsNil() {
				return false
			}
			ptr := v.Pointer()
			if visited[ptr] {
				return false
			}
			visited[ptr] = true
			if _, ok := v.Interface().(*CoalesceExpression); ok {
				return true
			}
			return walk(v.Elem())
		case reflect.Interface:
			if v.IsNil() {
				return false
			}
			return walk(v.Elem())
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				if f := v.Field(i); f.CanInterface() && walk(f) {
					return true
				}
			}
		case reflect.Slice, reflect.Array:
			for i := 0; i < v.Len(); i++ {
				if walk(v.Index(i)) {
					return true
				}
			}
		}
		return false
	}
	return walk(reflect.ValueOf(e))
}

// unwrapCoalesceExpr 穿透括号，回傳最外層的 CoalesceExpression（若無則 nil）。
func unwrapCoalesceExpr(e Expression) *CoalesceExpression {
	for {
		g, ok := e.(*GroupedExpression)
		if !ok {
			break
		}
		e = g.Expression
	}
	ce, _ := e.(*CoalesceExpression)
	return ce
}

// expandCoalesce 在 ParseProgram 的 lowering 之前把 `?` / `??` 展开成核心 AST
// 语句前置序列，并把原表达式替换为合成结果临时变量：
//
//	?：  __coN = <left>
//	     __coOutN = __coN
//	     __coN: { ok -> __coOutN = __coN
//	              nil -> __coOutN = <right>
//	              err -> __coOutN = __coN }
//	     → __coOutN（?T，err 原文完整保留）
//
//	??： __coN = <left>
//	     __coOutN = __coN: { ok -> it
//	                         -> <right> }
//	     → __coOutN（裸 T，已无 err）
//
// err 臂刻意走「同型 option 赋值」而非 `err(it)` 构造：err 载荷是带文件/行号
// 的盒装 %err_err，match 臂值路径不保留盒指针，而同型 option 赋值原样搬运。
// rebuildCoalesceTypes 从**已展开**的 AST 重建合成 `__co_N` / `__co_out_N`
// 的 FuncVarTypes 条目。gob 快照记的是解析期表（不含 LowerSurface 期间登记
// 的合成绑定），BuildSemViews 重建语义视图时必须补回，否则解码后的 AST 在
// lowerProgram 中推不出 `?= __co_out_N` 的 `?T`，HIR 与 fresh parse 分叉。
func rebuildCoalesceTypes(p *Parser, prog *Program) {
	if p == nil || prog == nil || prog.Sem == nil {
		return
	}
	exp := &coalesceExpander{p: p}
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		if !v.IsValid() {
			return
		}
		switch v.Kind() {
		case reflect.Ptr:
			if v.IsNil() {
				return
			}
			if v.Type() == functionDefPtrType {
				fd := v.Interface().(*FunctionDefinition)
				saved := exp.curFunc
				savedFunc := p.curFuncName
				exp.curFunc = fd.Name
				p.curFuncName = fd.Name
				walk(v.Elem())
				exp.curFunc = saved
				p.curFuncName = savedFunc
				return
			}
			walk(v.Elem())
		case reflect.Interface:
			if !v.IsNil() {
				walk(v.Elem())
			}
		case reflect.Struct:
			if ls, ok := v.Interface().(LetStatement); ok && ls.IsSynthetic && ls.Name != nil {
				name := ls.Name.Value
				if strings.HasPrefix(name, "__co_") && !strings.HasPrefix(name, "__co_out_") {
					if t := p.coalesceExprType(exp.curFunc, ls.Value); ty.IsOptionRaw(t) {
						exp.registerType(name, t)
					}
				} else if strings.HasPrefix(name, "__co_out_") {
					subj := "__co_" + strings.TrimPrefix(name, "__co_out_")
					if subjType, ok := prog.Sem.FuncVarType(exp.curFunc, subj); ok && ty.IsOptionRaw(subjType) {
						if _, isValueMatch := ls.Value.(*SurfaceMatch); isValueMatch {
							// `??`：__co_out_N 是裸 T（已无 err）
							exp.registerType(name, ty.StripOptionRaw(subjType))
						} else {
							// `?`：__co_out_N 仍是 ?T（保留 err）
							exp.registerType(name, subjType)
						}
					}
				}
			}
			for i := 0; i < v.NumField(); i++ {
				if f := v.Field(i); f.CanInterface() {
					walk(f)
				}
			}
		case reflect.Slice, reflect.Array:
			for i := 0; i < v.Len(); i++ {
				walk(v.Index(i))
			}
		}
	}
	walk(reflect.ValueOf(prog))
}

func (p *Parser) expandCoalesce(prog *Program) {
	if prog == nil {
		return
	}
	savedProg := p.prog
	p.prog = prog
	defer func() { p.prog = savedProg }()
	e := &coalesceExpander{p: p}
	prog.Statements = e.expandStmts(prog.Statements)
}

type coalesceExpander struct {
	p       *Parser
	seq     int
	curFunc string
}

var statementSliceType = reflect.TypeOf([]Statement{})
var functionDefPtrType = reflect.TypeOf((*FunctionDefinition)(nil))

// expandStmts 对语句序列逐条展开：coalesce 的前置语句必须插在**最近的**语句
// 序列里（函数体 / 块 / 臂体），不能提到函数定义之外。
func (e *coalesceExpander) expandStmts(stmts []Statement) []Statement {
	out := make([]Statement, 0, len(stmts))
	for _, s := range stmts {
		pre, rewritten := e.collect(s)
		out = append(out, pre...)
		out = append(out, rewritten)
		e.expandNested(rewritten, map[uintptr]bool{})
	}
	return out
}

// expandNested 递归改写 s 内部各嵌套语句序列（函数体、块、match 臂体等）。
func (e *coalesceExpander) expandNested(root interface{}, visited map[uintptr]bool) {
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		if !v.IsValid() {
			return
		}
		switch v.Kind() {
		case reflect.Ptr:
			if v.IsNil() {
				return
			}
			if v.Type() == functionDefPtrType {
				fd := v.Interface().(*FunctionDefinition)
				saved := e.curFunc
				savedFuncName := e.p.curFuncName
				e.curFunc = fd.Name
				e.p.curFuncName = fd.Name
				walk(v.Elem())
				e.curFunc = saved
				e.p.curFuncName = savedFuncName
				return
			}
			ptr := v.Pointer()
			if visited[ptr] {
				return
			}
			visited[ptr] = true
			walk(v.Elem())
		case reflect.Interface:
			if v.IsNil() {
				return
			}
			walk(v.Elem())
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				if f := v.Field(i); f.CanInterface() {
					walk(f)
				}
			}
		case reflect.Slice, reflect.Array:
			if v.Type() == statementSliceType && v.CanSet() {
				var list []Statement
				if !v.IsNil() {
					list = v.Interface().([]Statement)
				}
				v.Set(reflect.ValueOf(e.expandStmts(list)))
				return
			}
			for i := 0; i < v.Len(); i++ {
				walk(v.Index(i))
			}
		}
	}
	walk(reflect.ValueOf(root))
}

// collect 展开单条语句自身表达式内所有 coalesce，返回前置语句与改写后的语句。
// 采用「函数式重建」而非原地反射写入：从介面取出的子树不可定址（CanSet=false），
// 因此只重建发生变化的路径，再交回上层语句序列。
func (e *coalesceExpander) collect(stmt Statement) ([]Statement, Statement) {
	var pre []Statement
	v, changed := e.rewrite(reflect.ValueOf(stmt), &pre)
	if !changed {
		return nil, stmt
	}
	return pre, v.Interface().(Statement)
}

func (e *coalesceExpander) rewrite(v reflect.Value, pre *[]Statement) (reflect.Value, bool) {
	if !v.IsValid() {
		return v, false
	}
	switch v.Kind() {
	case reflect.Interface:
		if v.IsNil() {
			return v, false
		}
		inner := v.Elem()
		if inner.Kind() == reflect.Ptr && inner.Type() == coalescePtrType {
			ce := inner.Interface().(*CoalesceExpression)
			out := e.emit(ce, pre)
			nv := reflect.New(v.Type()).Elem()
			nv.Set(reflect.ValueOf(out))
			return nv, true
		}
		nv, ch := e.rewrite(inner, pre)
		if !ch {
			return v, false
		}
		res := reflect.New(v.Type()).Elem()
		res.Set(nv)
		return res, true
	case reflect.Ptr:
		if v.IsNil() {
			return v, false
		}
		nv, ch := e.rewrite(v.Elem(), pre)
		if !ch {
			return v, false
		}
		res := reflect.New(v.Type().Elem())
		res.Elem().Set(nv)
		return res, true
	case reflect.Struct:
		nv := reflect.New(v.Type()).Elem()
		nv.Set(v)
		changed := false
		for i := 0; i < v.NumField(); i++ {
			if f := v.Field(i); f.CanInterface() {
				nf, ch := e.rewrite(f, pre)
				if ch {
					nv.Field(i).Set(nf)
					changed = true
				}
			}
		}
		return nv, changed
	case reflect.Slice, reflect.Array:
		if v.Type() == statementSliceType {
			return v, false
		}
		changed := false
		var nv reflect.Value
		if v.Kind() == reflect.Slice {
			nv = reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		} else {
			nv = reflect.New(v.Type()).Elem()
		}
		for i := 0; i < v.Len(); i++ {
			ni, ch := e.rewrite(v.Index(i), pre)
			if ch {
				changed = true
			}
			nv.Index(i).Set(ni)
		}
		return nv, changed
	}
	return v, false
}

var coalescePtrType = reflect.TypeOf((*CoalesceExpression)(nil))

// coalesceExprType 推导 coalesce 两侧表达式的型别；只返回有把握的型别，
// 推不出时回空（宁可放过，不误报）。用于 c0nlc003 / c0nlc004 的解析期校验
// 以及合成 `__co_N` 的 FuncVarTypes 登记。
func (p *Parser) coalesceExprType(funcName string, e Expression) string {
	switch v := e.(type) {
	case *IntegerLiteral:
		return "i64"
	case *FloatLiteral:
		return "f64"
	case *BooleanLiteral:
		return "bool"
	case *StringLiteral:
		return "str"
	case *CharLiteral:
		return "char"
	case *CallExpression:
		return p.returnTypeFromCallExpr(v)
	case *Identifier:
		if t, ok := p.funcVarType(funcName, v.Value); ok && t != "" {
			return t
		}
		return p.astLocalVarType(funcName, v.Value)
	case *GroupedExpression:
		return p.coalesceExprType(funcName, v.Expression)
	case *IndexExpression:
		if elem := p.inferIndexElemType(v); elem != "" {
			return "?" + ty.StripOptionRaw(elem)
		}
	case *SurfaceMatch:
		if inner := p.optionSubjectElemType(funcName, v.Matched); inner != "" {
			return "?" + inner
		}
	case *InfixExpression:
		// 有號整數算術（+ - * / %）的結果是 ?T（溢出走 err），
		// 與 inferOptionArith 的發布型別同口徑；位元/移位是 plain。
		if isOptionArithOperator(v.Operator) {
			if base, ok := p.coalesceSignedIntBase(funcName, v); ok {
				return "?" + base
			}
		}
	}
	return ""
}

// coalesceSignedIntBase 推导表达式的有符号整数基型别（不区分 option 包装），
// 供 coalesceExprType 判断算术后缀 `??` 的左侧是否为 `?T`。
func (p *Parser) coalesceSignedIntBase(funcName string, e Expression) (string, bool) {
	switch x := e.(type) {
	case *IntegerLiteral:
		return "i64", true
	case *GroupedExpression:
		return p.coalesceSignedIntBase(funcName, x.Expression)
	case *Identifier:
		t := ""
		if tt, ok := p.funcVarType(funcName, x.Value); ok {
			t = tt
		}
		if t == "" {
			t = p.astLocalVarType(funcName, x.Value)
		}
		return lowerSignedIntName(ty.StripOptionRaw(t))
	case *InfixExpression:
		if isBitwiseOperator(x.Operator) {
			return p.coalesceSignedIntBase(funcName, x.Left)
		}
		if !isOptionArithOperator(x.Operator) {
			return "", false
		}
		lt, ok1 := p.coalesceSignedIntBase(funcName, x.Left)
		rt, ok2 := p.coalesceSignedIntBase(funcName, x.Right)
		if !ok1 || !ok2 {
			return "", false
		}
		if len(rt) > len(lt) {
			return rt, true
		}
		return lt, true
	case *CallExpression:
		rt := p.returnTypeFromCallExpr(x)
		return lowerSignedIntName(ty.StripOptionRaw(rt))
	case *DotExpression:
		ft := p.astFieldAccessType(funcName, x)
		return lowerSignedIntName(ty.StripOptionRaw(ft))
	}
	return "", false
}

// coalesceSubjectType 推导 `ce.Left` 的 option 型别（`?T`）。合成 `__co_N` /
// `__co_out_N` 必须把推导结果写进 FuncVarTypes：Resolver 跳过 IsSynthetic 绑定，
// 而后续 `?=` 降糖（lowerUnwrapAssign 的识别符后备推断）与 match desugar
// （buildMatchDesugar 的 matchedVarType）都靠这张表判断 `__co_out_N` 是 `?T`，
// 才能正确发出 `it` 解包臂。推不出时回空，不猜型别。
func (p *Parser) coalesceSubjectType(funcName string, e Expression) string {
	t := p.coalesceExprType(funcName, e)
	if ty.IsOptionRaw(t) {
		return t
	}
	return ""
}

// validateCoalesceTypes 校验 `?` / `??` 的两侧型别：
//   - 左操作数必须是 option `?T`（c0nlc003）；
//   - 兜底值必须是裸 `T`，不能是 option（c0nlc004）：`?` 只补 nil、`??`
//     补 nil 和 err，两者结果都是裸值；想继续传播 err 应写 `a ?= value ? T`。
func (p *Parser) validateCoalesceTypes(funcName string, ce *CoalesceExpression) {
	if ce == nil || ce.Left == nil || ce.Right == nil {
		return
	}
	tok := ce.Token
	leftType := p.coalesceExprType(funcName, ce.Left)
	if leftType != "" && !ty.IsOptionRaw(leftType) {
		p.saveErrorf("c0nlc003",
			"line %d, column %d: '%s' left operand must be an option `?T`, got `%s`",
			tok.Line, tok.Column, ce.Operator, leftType)
		return
	}
	rightType := p.coalesceExprType(funcName, ce.Right)
	if rightType != "" && ty.IsOptionRaw(rightType) {
		p.saveErrorf("c0nlc004",
			"line %d, column %d: '%s' fallback must be a plain value `T`, not an option `%s` — '%s' replaces only nil, '??' replaces nil and err; both yield a bare value",
			tok.Line, tok.Column, ce.Operator, rightType, ce.Operator)
	}
}

func (e *coalesceExpander) registerType(name, typeStr string) {
	if typeStr == "" || e.p == nil || e.p.sem == nil {
		return
	}
	e.p.sem.SetFuncVarType(e.curFunc, name, typeStr)
}

func (e *coalesceExpander) emit(ce *CoalesceExpression, pre *[]Statement) *Identifier {
	e.seq++
	tok := ce.Token
	e.p.validateCoalesceTypes(e.curFunc, ce)
	subj := fmt.Sprintf("__co_%d", e.seq)
	out := fmt.Sprintf("__co_out_%d", e.seq)
	subjIdent := func() *Identifier { return &Identifier{Token: tok, Value: subj} }
	outIdent := func() *Identifier { return &Identifier{Token: tok, Value: out} }
	synth := func() lexer.Token {
		t := tok
		t.Type = lexer.IDENT
		t.Literal = ""
		return t
	}

	// 推导 option 型别并登记合成变量，供后续 ?= / match 降糖使用。
	// 刻意不给合成 let 挂显式 Type 节点：nil 臂 `__co_out_N = <right>` 赋的是
	// 裸 T，挂了 ?T 会触发 checker 的 1mf3x79l；型别信息走 FuncVarTypes 即可。
	subjType := e.p.coalesceSubjectType(e.curFunc, ce.Left)
	e.registerType(subj, subjType)

	// __co_N = <left>：先求值一次，选项型别由 <left> 自然推导。
	*pre = append(*pre, &LetStatement{
		Token:       tok,
		Name:        &Identifier{Token: tok, Value: subj},
		Value:       ce.Left,
		IsSynthetic: true,
	})

	if ce.Operator == "??" {
		// __co_out_N = __co_N: { ok -> it  -> <right> }
		// ok 臂与真实解析器保持一致：用 IsWildcard+IsDotVal 表示 val 臂，
		// 不能留 Identifier{"ok"}，否则会被当成对顶层 `ok` 的引用。
		arms := []MatchArm{
			{
				IsWildcard:  true,
				IsDotVal:    true,
				Body:        &BlockStatement{Token: tok, IsInline: true, Statements: []Statement{&ExpressionStatement{Token: tok, Expression: &Identifier{Token: tok, Value: "it"}}}},
				IsBlockBody: true,
				Pos:         posFromToken(tok),
			},
			{
				IsWildcard:    true,
				Body:          &BlockStatement{Token: tok, IsInline: true, Statements: []Statement{&ExpressionStatement{Token: tok, Expression: ce.Right}}},
				IsBlockBody:   true,
				Pos:           posFromToken(tok),
				SkipItBinding: true,
			},
		}
		e.registerType(out, ty.StripOptionRaw(subjType))
		*pre = append(*pre, &LetStatement{
			Token:       tok,
			Name:        outIdent(),
			Value:       &SurfaceMatch{Token: tok, Matched: subjIdent(), Arms: arms},
			IsSynthetic: true,
		})
		return outIdent()
	}

	// `?`：__co_out_N = __co_N，随后语句级 match 仅覆盖 nil 臂。
	e.registerType(out, subjType)
	*pre = append(*pre, &LetStatement{
		Token:       tok,
		Name:        outIdent(),
		Value:       subjIdent(),
		IsSynthetic: true,
	})
	assignOut := func(val Expression) Statement {
		return &ExpressionStatement{
			Token: tok,
			Expression: &AssignExpression{
				Token:       synth(),
				Left:        outIdent(),
				Value:       val,
				IsSynthetic: true,
			},
		}
	}
	arm := func(cond string, val Expression, skipIt bool) MatchArm {
		ma := MatchArm{
			Body:          &BlockStatement{Token: tok, IsInline: true, Statements: []Statement{assignOut(val)}},
			IsBlockBody:   true,
			Pos:           posFromToken(tok),
			SkipItBinding: skipIt,
		}
		if cond == "ok" {
			// 与真实解析器一致：ok 臂是 val 臂（IsWildcard+IsDotVal），
			// 不留 Identifier{"ok"} 以免被当成顶层 `ok` 引用。
			ma.IsWildcard = true
			ma.IsDotVal = true
		} else {
			ma.Condition = &Identifier{Token: tok, Value: cond}
		}
		return ma
	}
	arms := []MatchArm{
		arm("ok", subjIdent(), true),
		arm("nil", ce.Right, true),
		arm("err", subjIdent(), true),
	}
	*pre = append(*pre, &ExpressionStatement{
		Token:      tok,
		Expression: &SurfaceMatch{Token: tok, Matched: subjIdent(), Arms: arms},
	})
	return outIdent()
}
