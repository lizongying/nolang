// process_ep.go — `pr` 端点交接的共享型别/移动名判据与 pr-step 标记。
//
// 标记为什么写在既有的 gob 字段上：AST 磁盘缓存缓存的是 `LowerSurface` **之后**
// 的树（`pr` 已经展开成 fork 序列），缓存命中时不再跑 expandProcessSpawns，
// 而 `SemanticContext` 侧表不进 gob。`LetStatement.ItArmType`（非 match 臂时
// 不被消费）与 `ExpressionStatement.TimeoutMs == -1`（非 `co` 语句时 tohir 不读）
// 都能随 gob 原样往返；tohir 在转换时把它们译成 HIR 的 `FlagPrStep` 并清掉哨兵值，
// 使 HIR 树本身不带内部标记字符串。
package parser

import (
	"fmt"
	"sort"
	"strings"

	"github.com/lizongying/nolang/lexer"
)

// prStepLetMarker 写在 `pr` 展开的合成 LetStatement 的 ItArmType 上。
const prStepLetMarker = "__prstep"

// prStepExprTimeout 写在 `pr` 展开的合成 ExpressionStatement（非 co）的 TimeoutMs 上。
const prStepExprTimeout int64 = -1

// prStepMarkLet 标记一条刚构造、尚未挂进用户树的合成 let 为 pr-step。
func prStepMarkLet(ls *LetStatement) *LetStatement {
	if ls != nil {
		ls.ItArmType = prStepLetMarker
	}
	return ls
}

// prStepMarkExpr 标记一条刚构造、尚未挂进用户树的合成表达式语句为 pr-step。
func prStepMarkExpr(es *ExpressionStatement) *ExpressionStatement {
	if es != nil {
		es.TimeoutMs = prStepExprTimeout
	}
	return es
}

// prTypeBare 归一化型别字符串用于分类（剥一层 ?）。
func prTypeBare(t string) string {
	return strings.TrimPrefix(strings.TrimSpace(t), "?")
}

// prVarTypeString 解析局部变量/形参型别字符串：先查 fn 显式参数/结果声明
// （覆盖刚提升、尚未进 prog/sem 的 `__acN` 提升函数），再查解析期 sem 表，
// 最后回退 AST let 链推导。
func (p *Parser) prVarTypeString(curFunc, name string, fn *FunctionDefinition) string {
	if name == "" {
		return ""
	}
	if fn != nil {
		for _, list := range [][]*Parameter{fn.Parameters, fn.Results} {
			for _, prm := range list {
				if prm != nil && prm.Name == name && prm.Type != nil {
					return prm.Type.String()
				}
			}
		}
	}
	if t, ok := p.funcVarType(curFunc, name); ok && t != "" {
		return t
	}
	if t := p.astLocalVarType(curFunc, name); t != "" {
		return t
	}
	return ""
}

// prExprTypeString 推导 `pr` 实参/捕获表达式的静态型别字符串（用于识别
// `ipc.ep`、`[]ipc.ep` 与含 `ipc.ep` 字段的 struct）。未知时返回空串。
func (p *Parser) prExprTypeString(e Expression, curFunc string, fn *FunctionDefinition, selfType string) string {
	if e == nil {
		return ""
	}
	switch x := e.(type) {
	case *Identifier:
		if x.Value == "self" && selfType != "" {
			return selfType
		}
		return p.prVarTypeString(curFunc, x.Value, fn)
	case *GroupedExpression:
		return p.prExprTypeString(x.Expression, curFunc, fn, selfType)
	case *DotExpression:
		rt := prTypeBare(p.prExprTypeString(x.Receiver, curFunc, fn, selfType))
		if rt != "" {
			if fields, ok := p.structFieldsOf(rt); ok && fields != nil {
				if ft, hit := fields[x.Property]; hit {
					return ft
				}
			}
			if fields := p.structFieldTable(rt); fields != nil {
				if ft, hit := fields[x.Property]; hit {
					return ft
				}
			}
		}
		return ""
	case *IndexExpression:
		bt := prTypeBare(p.prExprTypeString(x.Left, curFunc, fn, selfType))
		if strings.HasPrefix(bt, "[]") {
			return bt[2:]
		}
		saved := p.curFuncName
		p.curFuncName = curFunc
		t := p.inferIndexElemType(x)
		p.curFuncName = saved
		return t
	case *CallExpression:
		saved := p.curFuncName
		p.curFuncName = curFunc
		t := p.returnTypeFromCallExpr(x)
		p.curFuncName = saved
		return t
	}
	return ""
}

// prIsEpType 判断型别字符串是否为 `ipc.ep`（不含 `?ipc.ep`）。
func prIsEpType(t string) bool {
	return strings.TrimSpace(t) == "ipc.ep"
}

// prIsEpSliceType 判断型别字符串是否为 `[]ipc.ep`。
func prIsEpSliceType(t string) bool {
	t = strings.TrimSpace(t)
	return strings.HasPrefix(t, "[]") && prIsEpType(strings.TrimPrefix(t[2:], "?"))
}

// prStructEpFields 返回非 `ipc.ep` 结构体中直接为 `ipc.ep` 型的字段名（排序，保证 gob 字节确定性）。
func (p *Parser) prStructEpFields(t string) []string {
	rt := prTypeBare(t)
	if rt == "" || prIsEpType(rt) {
		return nil
	}
	fields := p.structFieldTable(rt)
	if fields == nil {
		if f, ok := p.structFieldsOf(rt); ok {
			fields = f
		}
	}
	if len(fields) == 0 {
		return nil
	}
	var out []string
	for name, ft := range fields {
		if prIsEpType(ft) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// prMoveNames 返回这条 pr 按**移动**语义交出的裸 `ipc.ep` 名字。
// 与 expandOneProcess 的 drop 候选同源：调用形态只认型别为 `ipc.ep` 的裸标识符
// 实参；块形态只认型别为 `ipc.ep` 的裸捕获。字段访问（`h.e`）、下标、切片与
// struct 容器都不是移动（父侧仍持有它们），不在此列。
func (p *Parser) prMoveNames(as *ProcessSpawnStatement, curFunc string, fn *FunctionDefinition, caps []*Parameter) []string {
	if as == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	if as.Body != nil {
		for _, c := range caps {
			if c != nil && c.Name != "" && c.Type != nil && prIsEpType(c.Type.String()) && !seen[c.Name] {
				seen[c.Name] = true
				out = append(out, c.Name)
			}
		}
		return out
	}
	ce, ok := as.Call.(*CallExpression)
	if !ok || ce == nil {
		return nil
	}
	selfType := selfTypeOfFunc(fn)
	for _, a := range ce.Arguments {
		id, ok := a.(*Identifier)
		if !ok || id == nil || id.Value == "" || seen[id.Value] {
			continue
		}
		if prIsEpType(p.prExprTypeString(id, curFunc, fn, selfType)) {
			seen[id.Value] = true
			out = append(out, id.Value)
		}
	}
	return out
}

// prKeepStmtsFor 造把 valueExpr（型别 t）加入 child-reset keep 集的父侧语句。
//   - `ipc.ep`：直接 push（一次值拷贝）；
//   - `[]ipc.ep`：通过区间循环把每个元素解包 push（child-reset 只认 []ipc.ep）；
//   - 含 `ipc.ep` 字段的 struct：逐个 push 其 ep 字段。
//
// 所有返回的顶层语句都带 pr-step 标记，不会成为 `awy` 组内 co/th 的屏障。
func (p *Parser) prKeepStmtsFor(tok lexer.Token, keepName string, valueExpr Expression, t string, g, k, seq int) []Statement {
	var out []Statement
	if prIsEpType(t) {
		out = append(out, prStepMarkExpr(&ExpressionStatement{
			Token:      tok,
			Expression: p.synthCall(tok, p.synthDot(tok, keepName, "push"), []Expression{valueExpr}),
		}))
		return out
	}
	if prIsEpSliceType(t) {
		if _, ok := valueExpr.(*Identifier); ok {
			out = append(out, prStepMarkExpr(p.prEpSliceKeepExprStmt(tok, keepName, valueExpr, g, k, seq)))
		}
		return out
	}
	if fs := p.prStructEpFields(t); len(fs) > 0 {
		base, ok := valueExpr.(*Identifier)
		if !ok {
			return out
		}
		for _, f := range fs {
			dot := &DotExpression{
				Token:    tok,
				Receiver: &Identifier{Token: tok, Value: base.Value},
				Property: f,
			}
			out = append(out, prStepMarkExpr(&ExpressionStatement{
				Token:      tok,
				Expression: p.synthCall(tok, p.synthDot(tok, keepName, "push"), []Expression{dot}),
			}))
		}
	}
	return out
}

// prEpSliceKeepExprStmt 造一条顶层 pr-step 语句，内部循环把 sliceTmp 的每个
// ipc.ep 元素 push 进 keepName。包一层 IfExpression 使其成为 ExpressionStatement，
// 从而能直接携带 TimeoutMs=-1 的 pr-step 标记。
func (p *Parser) prEpSliceKeepExprStmt(tok lexer.Token, keepName string, sliceTmp Expression, g, k, seq int) *ExpressionStatement {
	idxVar := fmt.Sprintf("__ackepi%d_%d_%d", g, k, seq)
	sliceId, _ := sliceTmp.(*Identifier)
	pushBody := &BlockStatement{Token: tok, Statements: []Statement{
		&ExpressionStatement{
			Token:      tok,
			Expression: p.synthCall(tok, p.synthDot(tok, keepName, "push"), []Expression{&Identifier{Token: tok, Value: "it"}}),
		},
	}}
	emptyBody := func() *BlockStatement {
		return &BlockStatement{Token: tok, Statements: nil}
	}
	m := &SurfaceMatch{
		Token: tok,
		Matched: &IndexExpression{
			Token: tok,
			Left:  &Identifier{Token: tok, Value: sliceId.Value},
			Index: &Identifier{Token: tok, Value: idxVar},
		},
		Arms: []MatchArm{
			{Condition: &Identifier{Token: tok, Value: "ok"}, Body: pushBody, IsBlockBody: true, Pos: posFromToken(tok)},
			{Condition: &Identifier{Token: tok, Value: "nil"}, Body: emptyBody(), IsBlockBody: true, Pos: posFromToken(tok), SkipItBinding: true},
			{Condition: &Identifier{Token: tok, Value: "err"}, Body: emptyBody(), IsBlockBody: true, Pos: posFromToken(tok), SkipItBinding: true},
		},
	}
	forStmt := &ForStatement{
		Token: tok,
		IterRange: &IterationExpr{
			Token:    tok,
			Variable: idxVar,
			Range: &RangeExpression{
				Token:    tok,
				Start:    &IntegerLiteral{Token: tok, Value: 0},
				End:      p.synthCall(tok, p.synthDot(tok, sliceId.Value, "len"), nil),
				LeftInc:  true,
				RightInc: false,
			},
		},
		Body: &BlockStatement{Token: tok, Statements: []Statement{
			&ExpressionStatement{Token: tok, Expression: m},
		}},
	}
	return &ExpressionStatement{
		Token: tok,
		Expression: &IfExpression{
			Token:       tok,
			Condition:   &BooleanLiteral{Token: tok, Value: true},
			Consequence: &BlockStatement{Token: tok, Statements: []Statement{forStmt}},
		},
	}
}

// prBareRebindNames 返回一条顶层语句直接重绑定的裸标识符名字（不含字段/下标写）。
// 供组内 last-handover 反向扫描判断「旧 fd 与新 fd 不是同一个值」。
func prBareRebindNames(st Statement) []string {
	var out []string
	add := func(id *Identifier) {
		if id != nil && id.Value != "" {
			out = append(out, id.Value)
		}
	}
	switch s := st.(type) {
	case *LetStatement:
		add(s.Name)
	case *MultiAssignStatement:
		for _, t := range s.Targets {
			if id, ok := t.(*Identifier); ok {
				add(id)
			}
		}
	case *UnwrapAssignStatement:
		add(s.Name)
		if id, ok := s.Target.(*Identifier); ok {
			add(id)
		}
	case *ExpressionStatement:
		if as, ok := s.Expression.(*AssignExpression); ok {
			if id, ok := as.Left.(*Identifier); ok {
				add(id)
			}
		}
	}
	return out
}
