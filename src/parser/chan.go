package parser

import (
	"strings"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/ty"
)

// chan.go — 通道語法的解析入口。
//
// 三個語法共用 `<-`：
//
//	ch <- v         發送（陳述）
//	v <- ch: { ... } 接收迴圈（每輪綁定三態 ?T；nil=已關閉、err=打開但空）
//	<- ch: { ... }   接收迴圈，丟棄迴圈變數（body 直接是 match 臂）
//
// 發送與接收的區分靠**左側宣告型別**：左側是 chan[T] 才是發送，其餘維持
// for-range 原義。型別不可知時退回語法判據（見 chanSendAhead）。

// synthesizeChanInit 為裸通道宣告補上初始值。
//
//	ch chan[i64]              →  ch chan[i64] = with-cap(0)
//	ch chan[i64] = with-cap(8)   原樣保留
//
// 零值的通道句柄是 null，`ch <- v` 在運行期會 panic；而 `chan` 沒有可供
// 「隱式零值」使用的字面量（null 不是 Nolang 的值），所以分配必須在宣告處
// 發生。容量 0 不額外分配緩衝，與 send 時按需增長（首次 4）配合。
func (p *Parser) synthesizeChanInit(stmt *LetStatement, tok lexer.Token) {
	if stmt.Value != nil {
		return
	}
	if _, isChan := stmt.Type.(*ChanType); !isChan {
		return
	}
	stmt.Value = &CallExpression{
		Token:    tok,
		Function: &Identifier{Token: tok, Value: "with-cap"},
		Arguments: []Expression{
			&IntegerLiteral{Token: tok, Value: 0, Raw: "0"},
		},
	}
	// 記下「這份初始值是合成的」：fmt 只印型別標註，不印 `= with-cap(0)`。
	p.fmtTrivia.SetRTFlag(stmt, RTChanDecl)
}

// chanVarType 回報變數宣告型別是否為 chan[T]，是則給出其結構型別。
// 先查函式作用域（區域變數/參數），再回退模組層。
func (p *Parser) chanVarType(name string) (*ty.Type, bool) {
	if name == "" || p.sem == nil {
		return nil, false
	}
	if t, ok := p.sem.FuncVarTypeRef(p.curFuncName, name); ok && t != nil && t.Kind == ty.Chan {
		return t, true
	}
	if t, ok := p.sem.VarTypes[name]; ok && t != nil && t.Kind == ty.Chan {
		return t, true
	}
	return nil, false
}

// parseChanSendStatement 解析 `ch <- value`。
// 前置條件：currentToken 是通道名 IDENT，peekToken 是 ARROW。
func (p *Parser) parseChanSendStatement() Statement {
	nameTok := p.currentToken
	chanExpr := &Identifier{Token: nameTok, Value: nameTok.Literal}
	p.nextToken() // IDENT -> ARROW
	arrowTok := p.currentToken
	p.nextToken() // skip ARROW
	value := p.parseExpression(LOWEST)
	if value == nil {
		return nil
	}
	if !p.ctx.contains(CTX_MATCH_ARM) && !p.ctx.contains(CTX_FOR_COND) {
		p.skipToStatementEnd()
	}
	return &ChanSendStatement{Token: arrowTok, Chan: chanExpr, Value: value}
}

// chanRecvVarName 是 `<- ch: { arms }` 脫糖時合成的迴圈變數名。
// 以 `__` 前綴與使用者識別字隔離（與 async 組的 `__ag0` 同慣例）。
const chanRecvVarName = "__chan_in"

// parseChanRecvSugar 解析 `<- ch: { arms }` 並就地脫糖成
//
//	__chan_in <- ch: {
//	    __chan_in: { arms }
//	}
//
// 前置條件：currentToken 是 ARROW，且語句以此開頭。
func (p *Parser) parseChanRecvSugar() Statement {
	arrowTok := p.currentToken // <-
	p.nextToken()              // skip <-
	srcs := p.parseChanRecvSources()
	if len(srcs) == 0 {
		return nil
	}
	chanExpr := srcs[0]
	if p.currentToken.Type != lexer.COLON {
		p.saveErrorf("chnrcvcl", "line %d, column %d: expected ':' after the channel in '<- ch: { ... }', got %s instead",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return nil
	}
	isSelect := len(srcs) > 1
	if len(srcs) == 1 {
		if id, ok := srcs[0].(*Identifier); ok &&
			p.chanSelectArmsAt(0, chanRecvVarName, id.Value) {
			p.saveErrorf("slctch01", "line %d, column %d: single-channel receive does not support channel arms ('%s ->'): there is no source-selection level; match ok/nil/err directly (or use the element form)",
				id.Token.Line, id.Token.Column, id.Value)
			isSelect = true
		}
	}
	if isSelect {
		p.checkSelectOptionArms(-1)
	}
	p.nextToken() // COLON -> LBRACE
	subj := &Identifier{Token: arrowTok, Value: chanRecvVarName}
	// 合成的 match 是**迴圈體**，永遠不是值：臂以賦值結尾（`ok -> r = it`）是常態。
	// 外層若在值語境（典型 `x = v: { 1 -> { … <- c: { ok -> r = it } … } }`），
	// CTX_EXPR 會一路帶著，validateMatchArmReturns 於是要求每臂以表達式結尾，
	// 誤報 9q9raufb 在 `<- c: {` 這一行上（臂體裡的語句其實沒錯）。
	savedCtx := p.ctx
	p.ctx = p.ctx.filterOut(CTX_EXPR)
	match := p.parseMatchExprFrom(subj)
	p.ctx = savedCtx
	if match == nil {
		return nil
	}
	if !p.ctx.contains(CTX_MATCH_ARM) && !p.ctx.contains(CTX_FOR_COND) {
		p.skipToStatementEnd()
	}
	body := &BlockStatement{
		Token: arrowTok,
		Statements: []Statement{
			&ExpressionStatement{Token: arrowTok, Expression: match},
		},
	}
	iter := &IterationExpr{
		Token:       arrowTok,
		Variable:    chanRecvVarName,
		RangeExpr:   chanExpr,
		IsChan:      true,
		IsSelect:    isSelect,
		ChanSources: srcs,
	}
	forStmt := &ForStatement{Token: arrowTok, IterRange: iter, Body: body}
	// fmt 據此印回 `<- ch: { ... }`（不印合成的迴圈變數與內層 match）。
	p.fmtTrivia.SetRTFlag(forStmt, RTChanRecv)
	return forStmt
}

// parseChanIterStatement 解析 `i <- c1 | c2 | ...: { ... }`（多通道 select），
// 以及单通道的 `i <- ch: { ... }`。
//
// 单通道时由 body 首层臂形态分流：`{ ok / nil / err -> ... }` 仍是三态接收
// 循环，其余按元素形态处理（见 parseChanLoopBody）。单通道没有来源通道选择层，
// 写成通道臂（`{ ch -> ... }` 或 `{ i: { ch -> ... } }`）会报 slctch01。
// 前置條件：currentToken 是 IDENT/UNDERSCORE，peekToken 是 ARROW。
func (p *Parser) parseChanIterStatement(labeled bool) Statement {
	ir := &IterationExpr{
		Variable: p.currentToken.Literal,
		Token:    p.peekToken,
	}
	srcIsSelect := p.currentToken.Type == lexer.IDENT && p.peekToken.Type == lexer.ARROW &&
		p.singleChanSelectAhead(ir.Variable)
	p.nextToken() // skip IDENT / UNDERSCORE
	p.nextToken() // skip ARROW (<-)
	stmt := &ForStatement{Token: ir.Token, IterRange: ir}
	if p.selectSourcesAhead() || srcIsSelect {
		srcs := p.parseChanRecvSources()
		if len(srcs) == 0 {
			return nil
		}
		if srcIsSelect && len(srcs) == 1 {
			if id, ok := srcs[0].(*Identifier); ok {
				p.saveErrorf("slctch01", "line %d, column %d: single-channel receive does not support channel arms ('%s ->'): there is no source-selection level; match ok/nil/err directly (or use the element form)",
					id.Token.Line, id.Token.Column, id.Value)
			}
		}
		ir.IsSelect = true
		ir.IsChan = true
		ir.ChanSources = srcs
		ir.RangeExpr = srcs[0]
		if p.currentToken.Type != lexer.COLON {
			p.saveErrorf("slctcl01", "line %d, column %d: expected ':' after the channels in select, got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}
		p.nextToken() // skip :
		stmt.Body = p.parseSelectLoopBody(stmt)
		return stmt
	}
	// 原有路徑：範圍 / 字串 / 切片 / 單通道，判據完全不變。
	p.parseForRange(ir)
	if p.currentToken.Type == lexer.COLON {
		p.nextToken() // skip :
	} else if labeled {
		p.saveWarningf("o7503w1f", "line %d, column %d: 'i <- range { }' is deprecated, use 'i <- range: { }' instead",
			ir.Token.Line, ir.Token.Column)
	} else {
		p.saveWarningf("zl7i0mx6", "line %d, column %d: 'i <- range { }' is deprecated, use 'i <- range: { }' instead",
			ir.Token.Line, ir.Token.Column)
	}
	if ir.IsChan {
		stmt.Body = p.parseChanLoopBody(stmt)
	} else {
		stmt.Body = p.parseLoopBody()
	}
	return stmt
}

// singleChanSelectAhead 在 `i <- ch: { ... }`（無 `|` 的單通道）中判斷 body
// 是否誤用 select 的兩層寫法（首層臂為通道名 `ch -> ...`，或顯式主語
// `i: { ch -> ... }`）。此形態已不允許（單通道只有單層三態/元素寫法），
// 解析器據此報 slctch01；`{ ok -> ... }` 等三態臂名不在此列，保持原接收循環。
// 呼叫時 currentToken 為迴圈變數 IDENT，peekToken 為 `<-`。
func (p *Parser) singleChanSelectAhead(varName string) bool {
	if p.peekToken.Type != lexer.ARROW {
		return false
	}
	src := p.peekAhead(1)
	if src.Type != lexer.IDENT || p.peekAhead(2).Type != lexer.COLON {
		return false
	}
	return p.chanSelectArmsAt(3, varName, src.Literal)
}

// chanSelectArmsAt 從相對 currentToken 的索引 colonIdx（須為 COLON）向後看
// body 的首層臂是否為通道臂。at(0) = currentToken，at(k>0) = peekAhead(k-1)。
func (p *Parser) chanSelectArmsAt(colonIdx int, varName, srcName string) bool {
	at := func(k int) lexer.Token {
		if k <= 0 {
			return p.currentToken
		}
		return p.peekAhead(k - 1)
	}
	if at(colonIdx).Type != lexer.COLON {
		return false
	}
	k := colonIdx + 1
	for at(k).Type == lexer.NEWLINE {
		k++
	}
	if at(k).Type != lexer.LBRACE {
		return false
	}
	k++
	for at(k).Type == lexer.NEWLINE {
		k++
	}
	t1 := at(k)
	if t1.Type == lexer.IDENT && t1.Literal == varName &&
		at(k+1).Type == lexer.COLON && at(k+2).Type == lexer.LBRACE {
		k += 3
		for at(k).Type == lexer.NEWLINE {
			k++
		}
		t1 = at(k)
	}
	return t1.Type == lexer.IDENT && t1.Literal == srcName && at(k+1).Type == lexer.RARROW
}

// selectSourcesAhead 在 `<-` 之後、`:` 之前向前掃描，回報是否存在頂層 `|`
// （即多通道 select）。不移動解析位置；只在沒有 `select` 關鍵字時用來分流，
// 避免影響 `i <- [0..n)` / `i <- arr[1..3]` 等既有遍歷形式。
func (p *Parser) selectSourcesAhead() bool {
	depth := 0
	for k := 0; ; k++ {
		t := p.peekAhead(k)
		switch t.Type {
		case lexer.EOF, lexer.NEWLINE, lexer.COLON, lexer.LBRACE, lexer.SEMICOLON:
			return false
		case lexer.LPAREN, lexer.LBRACKET:
			depth++
		case lexer.RPAREN, lexer.RBRACKET:
			if depth > 0 {
				depth--
			}
		case lexer.OR:
			if depth == 0 {
				return true
			}
		}
	}
}

// checkSelectOptionArms 檢查 select 第一層臂表是否出現 ok/nil/err。
// select 的臂主語是通道（chan[T]），不是單通道接收的 ?T，因此這三個臂名
// 在這裡是語義錯誤，必須明確告訴使用者「當前是通道」。
//
// start 是 peekAhead 的起點；-1 表示從 currentToken 開始（即 currentToken
// 本身就是臂表的 `{`）。函式會自動找到第一個 `{`，只掃描臂表最外層
// （depth==1），不誤傷臂體內的 match。
func (p *Parser) checkSelectOptionArms(start int) {
	at := func(k int) lexer.Token {
		if k < 0 {
			return p.currentToken
		}
		return p.peekAhead(k)
	}
	depth := 0
	braceSeen := false
	for k := start; ; k++ {
		t := at(k)
		if t.Type == lexer.EOF {
			return
		}
		if !braceSeen {
			if t.Type == lexer.LBRACE {
				braceSeen = true
				depth = 1
			}
			continue
		}
		switch t.Type {
		case lexer.LBRACE:
			depth++
			continue
		case lexer.RBRACE:
			depth--
			if depth == 0 {
				return
			}
			continue
		}
		if depth == 1 && (t.Type == lexer.IDENT || t.Type == lexer.NIL) {
			name := t.Literal
			if t.Type == lexer.NIL {
				name = "nil"
			}
			if name == "ok" || name == "nil" || name == "err" {
				if at(k+1).Type == lexer.RARROW {
					p.saveErrorf("slctarm1", "line %d, column %d: '%s ->' cannot be a first-level arm of a multi-channel receive: first select the source channel; use 'URLS -> { ... }' / 'URLS2 -> { ... }' branches, then match ok/nil/err inside the channel branch",
						t.Line, t.Column, name)
				}
			}
		}
	}
}

// rewriteSelectStatusBodies 在降糖前改寫多通道 select 的第一層通道臂：
//
//	<- URLS | URLS2: {
//	    URLS -> { ok -> ...  nil -> ...  err -> ... }
//	    URLS2 -> { ... }
//	}
//
// 第一層回答「哪個通道就緒」，第二層回答「這次接收的結果狀態」。通道臂 body
// 若是裸 `{ ok / nil / err -> ... }`，改寫成對「該通道接收結果 ?T」的 match：
// 主語是合成的 `<變數>.try-recv()`（Synthetic 標記，lint 會跳過），ok 臂的
// `it` 是收到的值；外層若寫了接收變數（`i <- ...`），ok 臂再把它綁成同一個
// 值（MatchArm.StatusAlias，由 buildMatchDesugar 補上帶型別的合成 let）。
//
// 在 LowerSurface（SkipLowering=false 或明確 LowerSurface）跑，兩條解析路徑
// 才看到同一棵樹；formatter 走 SkipLowering、不跑 LowerSurface，因此原樣看到
// 使用者寫的 `{ ok -> ... }`。
func (p *Parser) rewriteSelectStatusBodies(program *Program) {
	if program == nil {
		return
	}
	WalkProgramNodes(program, func(n Node) {
		fs, ok := n.(*ForStatement)
		if !ok || fs.IterRange == nil || !fs.IterRange.IsSelect || fs.Body == nil {
			return
		}
		varName := fs.IterRange.Variable
		for _, stmt := range fs.Body.Statements {
			es, ok := stmt.(*ExpressionStatement)
			if !ok {
				continue
			}
			sm, ok := es.Expression.(*SurfaceMatch)
			if !ok || sm.Matched == nil {
				continue
			}
			if id, ok := sm.Matched.(*Identifier); !ok || id.Value != varName {
				continue
			}
			p.rewriteSelectStatusMatchArms(sm, varName)
		}
	})
}

// rewriteSelectStatusMatchArms 走 select 第一層 match 的臂，找出通道臂 body
// 內的裸三態 match 並改寫。
func (p *Parser) rewriteSelectStatusMatchArms(sm *SurfaceMatch, varName string) {
	for i := range sm.Arms {
		arm := &sm.Arms[i]
		if arm.Body == nil || len(arm.Body.Statements) != 1 {
			continue
		}
		if arm.IsWildcard && !arm.IsDotVal {
			continue // `->` 兜底臂：不是通道，沒有接收結果可匹配
		}
		es, ok := arm.Body.Statements[0].(*ExpressionStatement)
		if !ok {
			continue
		}
		inner, ok := es.Expression.(*SurfaceMatch)
		if !ok || inner.Matched != nil || !isBareStatusArms(inner.Arms) {
			continue
		}
		p.rewriteSelectStatusMatch(inner, varName)
	}
}

// isBareStatusArms 回報裸 match 的臂表是否為三態狀態分派（ok / nil / err，
// 可帶 `->` 兜底）。其他裸 match（`{ cond -> ... }` 通常是獨立判斷）不在此列，
// 不能被 select 改寫誤吃。
func isBareStatusArms(arms []MatchArm) bool {
	if len(arms) == 0 {
		return false
	}
	sawStatus := false
	for i := range arms {
		a := &arms[i]
		if a.IsTypeArm || a.BindingVariant != "" || a.BindingName != "" ||
			len(a.MultiOptionPatterns) > 0 || len(a.MultiValuePatterns) > 0 {
			return false
		}
		if a.IsWildcard && !a.IsDotVal {
			if a.Condition != nil {
				return false
			}
			continue
		}
		switch c := a.Condition.(type) {
		case *Identifier:
			if c.Value == "ok" || c.Value == "nil" || c.Value == "err" {
				sawStatus = true
				continue
			}
			return false
		case *NilLiteral:
			sawStatus = true
		default:
			return false
		}
	}
	return sawStatus
}

// rewriteSelectStatusMatch 把裸三態 match 就地改成對接收結果的 option match。
func (p *Parser) rewriteSelectStatusMatch(inner *SurfaceMatch, varName string) {
	tok := inner.Token
	inner.Matched = &CallExpression{
		Token: tok,
		Function: &DotExpression{
			Token:    tok,
			Receiver: &Identifier{Token: tok, Value: varName},
			Property: "try-recv",
		},
		Synthetic: true,
	}
	for j := range inner.Arms {
		a := &inner.Arms[j]
		if id, ok := a.Condition.(*Identifier); ok && id.Value == "ok" && (a.IsDotVal || a.IsWildcard) {
			// 裸 match 的 `ok ->` 把識別字留在 Condition 上；帶主語的 option
			// match 的 val 臂 Condition 為空。統一成後者。
			a.IsWildcard = true
			a.IsDotVal = true
			a.Condition = nil
		}
		if a.IsDotVal && a.Condition == nil && a.BindingName == "" &&
			varName != "" && varName != "_" && varName != chanRecvVarName {
			a.StatusAlias = varName
		}
	}
}

// parseChanRecvSources 解析 `<-` 之後、`:` 之前以 `|` 分隔的一組通道名。
func (p *Parser) parseChanRecvSources() []Expression {
	var srcs []Expression
	for {
		e := p.parseChanRecvSource()
		if e == nil {
			return nil
		}
		srcs = append(srcs, e)
		if p.currentToken.Type != lexer.OR {
			break
		}
		p.nextToken() // skip |
	}
	return srcs
}

// parseSelectLoopBody 解析 select 循環的 body，並在解析前定形三態/元素形態。
//
//	{ i: { U -> ... } }   顯式主語：三態 ?T，body 自己 match 迴圈變數
//	{ U -> ... -> ... }   簡寫：body 的裸臂就是對 i 的 match（三態 ?T）
//	{ print(i) }          元素形態 T，只有取到值的輪次才跑 body
//
// 判據必須在解析 body 之前用 token 取得（理由同 parseChanLoopBody）。
func (p *Parser) parseSelectLoopBody(stmt *ForStatement) *BlockStatement {
	for p.currentToken.Type == lexer.NEWLINE {
		p.nextToken()
	}
	ir := stmt.IterRange
	if p.currentToken.Type != lexer.LBRACE || ir.Variable == "" {
		ir.ChanValue = true
		return p.parseLoopBody()
	}
	subjectForm, bareArms := p.selectLoopBodyAhead(ir.Variable)
	if subjectForm {
		// `i: { arms }`：第一層主語是通道，禁止 ok/nil/err 臂。
		p.checkSelectOptionArms(2)
		return p.parseLoopBody()
	}
	if !bareArms {
		// 普通陳述體：select 的第一層仍是通道（i 是 chan[T]）。
		return p.parseLoopBody()
	}
	p.checkSelectOptionArms(-1)
	ir.SelectBareArms = true
	tok := p.currentToken // {
	p.nextToken()         // skip {
	subj := &Identifier{Token: tok, Value: ir.Variable}
	savedCtx := p.ctx
	p.ctx = p.ctx.filterOut(CTX_EXPR)
	match := p.parseMatchExprFrom(subj)
	p.ctx = savedCtx
	body := &BlockStatement{Token: tok}
	if match != nil {
		body.Statements = []Statement{&ExpressionStatement{Token: tok, Expression: match}}
	}
	return body
}

// selectLoopBodyAhead 在不移動解析位置的前提下回報 body 開頭是否為顯式主語
// 或裸臂 match。currentToken 必須在 `{` 上。
func (p *Parser) selectLoopBodyAhead(varName string) (subjectForm, bareArms bool) {
	if p.currentToken.Type != lexer.LBRACE || varName == "" {
		return false, false
	}
	i := 0
	t1 := p.peekAhead(i)
	for t1.Type == lexer.NEWLINE {
		i++
		t1 = p.peekAhead(i)
	}
	t2 := p.peekAhead(i + 1)
	t3 := p.peekAhead(i + 2)
	if t1.Type == lexer.IDENT && t1.Literal == varName &&
		t2.Type == lexer.COLON && t3.Type == lexer.LBRACE {
		return true, false
	}
	// `-> ...` 或 `U -> ...` 等裸臂：select 的 body 裸臂一律是對 i 的 match。
	if t1.Type == lexer.RARROW || t2.Type == lexer.RARROW {
		return false, true
	}
	return false, false
}

// parseChanRecvSource 解析 `<-` 之後、`:` 之前的接收源。
//
// 刻意不用通用的 parseExpression：`<- ch: { ... }` 的 `ch` 後面緊跟 `:`，
// 而 `ch: { arms }` 正是 match 的拼法，通用解析會把整段 match 當成接收源吃掉，
// 於是 `:` 永遠等不到（症狀：「expected ':' after the channel in '<- ch: {...}'，
// got NEWLINE」）。這裡只認識別字（含 `a.b` 點號鏈）——通道一定是個名字，
// 不是需要完整優先級解析的表達式。
func (p *Parser) parseChanRecvSource() Expression {
	if p.currentToken.Type != lexer.IDENT {
		p.saveErrorf("chnrcvex", "line %d, column %d: expected the channel name after '<-', got %s instead",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return nil
	}
	var expr Expression = &Identifier{Token: p.currentToken, Value: p.currentToken.Literal}
	p.nextToken()
	for p.currentToken.Type == lexer.DOT {
		p.nextToken() // skip .
		if p.currentToken.Type != lexer.IDENT {
			p.saveErrorf("chnrcvdt", "line %d, column %d: expected a field name after '.', got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}
		expr = &DotExpression{Token: p.currentToken, Receiver: expr, Property: p.currentToken.Literal}
		p.nextToken()
	}
	return expr
}

// parseChanLoopBody 解析通道接收迴圈 `v <- ch: { ... }` 的 body，並定形三態 /
// 元素兩種形態。
//
// 判據必須在**解析 body 之前**用 token 取得，不能等 body 解析完再看 AST：
// 區塊裡第一條陳述如果是 match（顯式主語 `v: { ... }` 或裸 `{ ok -> ... }`），
// parseBlockStatement 會立刻把它降糖成 IfExpression 鏈，SurfaceMatch 已經不在，
// 事後再也認不出原意（歷史症狀：`i <- ch:` 永遠被當成元素形態）。
//
//	{ co bar(i) }           元素 T：body 是普通陳述
//	{ print(i) }            元素 T
//	{ i: { ok -> ... } }    三態 ?T：body 自己 match 迴圈變數
//	{ ok -> ... nil -> ... } 三態 ?T：省掉 `v:` 的簡寫
//
// 最後一種與 `<- ch: { ... }` 同義，主語就是迴圈變數——這裡直接把 body 當成
// 「對 `v` 的 match」解析（等同 parseChanRecvSugar 對無變數形式做的事）。少了
// 這一步，裸 match 沒有被匹配者：臂上的 ok/nil/err 退化成獨立 guard（每輪全跑），
// `it` 綁到空值，`co f(it)` 的實參被降成 void。
//
// 呼叫時 currentToken 必須在 body 的 `{` 上。
func (p *Parser) parseChanLoopBody(stmt *ForStatement) *BlockStatement {
	for p.currentToken.Type == lexer.NEWLINE {
		p.nextToken()
	}
	ir := stmt.IterRange
	if p.currentToken.Type != lexer.LBRACE {
		return p.parseLoopBody()
	}
	subjectForm, bareArms := p.chanLoopBodyAhead(ir.Variable)
	if !subjectForm {
		ir.ChanValue = true
		return p.parseLoopBody()
	}
	ir.ChanValue = false
	if !bareArms {
		// 顯式主語：body 自己就是 match，照常解析。
		return p.parseLoopBody()
	}
	tok := p.currentToken // {
	p.nextToken()         // skip {
	subj := &Identifier{Token: tok, Value: ir.Variable}
	// 與 parseChanRecvSugar 同一個理由：合成的 match 是迴圈體，不是值。
	savedCtx := p.ctx
	p.ctx = p.ctx.filterOut(CTX_EXPR)
	match := p.parseMatchExprFrom(subj)
	p.ctx = savedCtx
	body := &BlockStatement{Token: tok}
	if match != nil {
		body.Statements = []Statement{&ExpressionStatement{Token: tok, Expression: match}}
	}
	// 這裡的 `}` 由 parseMatchExprFrom 吃掉；與 parseLoopBody 的約定一致
	//（後者呼叫 parseBlockStatement 後自己 nextToken 跳過 `}`），呼叫端看到的
	// currentToken 都是 body 之後的第一個 token。
	return body
}

// chanLoopBodyAhead 在不移動解析位置的前提下，回報 body 開頭是否為三態寫法，
// 以及它是否為「只有臂、沒有主語」的簡寫形式。currentToken 必須在 `{` 上。
func (p *Parser) chanLoopBodyAhead(varName string) (subjectForm, bareArms bool) {
	if p.currentToken.Type != lexer.LBRACE || varName == "" {
		return false, false
	}
	i := 0
	t1 := p.peekAhead(i)
	for t1.Type == lexer.NEWLINE {
		i++
		t1 = p.peekAhead(i)
	}
	t2 := p.peekAhead(i + 1)
	t3 := p.peekAhead(i + 2)
	// `v: { ... }`——顯式主語。
	if t1.Type == lexer.IDENT && t1.Literal == varName &&
		t2.Type == lexer.COLON && t3.Type == lexer.LBRACE {
		return true, false
	}
	// `ok -> ...` / `nil -> ...` / `err -> ...`——省略主語的三態簡寫。
	// 只認這三個臂名：`{ i > 5 -> ... }` 是元素形態下合法的獨立 guard，
	// 不能被誤判成三態。臂的箭頭是 RARROW（`->`），與迴圈的 ARROW（`<-`）不同。
	if t2.Type == lexer.RARROW || t2.Type == lexer.ARROW {
		switch t1.Literal {
		case "ok", "nil", "err":
			return true, true
		}
	}
	return false, false
}

// peekAhead 取 currentToken 之後第 k 個 token（k=0 是 peekToken），
// 與 p.look 的 0 基約定對齊（look(0) 是 currentToken 之後的第 2 個）。
func (p *Parser) peekAhead(k int) lexer.Token {
	if k <= 0 {
		return p.peekToken
	}
	return p.look(k - 1)
}

// chanIterIsChan 判斷 `v <- X:` 的 X 是否為通道，是則把迭代標記為通道接收。
// 只認識別字形式的接收源（`v <- ch`），與 for-range 的既有分派保持一致。
func (p *Parser) chanIterIsChan(ir *IterationExpr) bool {
	if ir == nil {
		return false
	}
	id, ok := ir.RangeExpr.(*Identifier)
	if !ok {
		return false
	}
	_, isChan := p.chanVarType(id.Value)
	return isChan
}

// chanElemTypeString 由 chan[T] 的原始拼寫取出元素型別拼寫（`chan[i64]` → `i64`）。
// 用於把接收迴圈的變數型別登記成 `?T`（三態）。
func chanElemTypeString(chanType string) string {
	if !strings.HasPrefix(chanType, "chan[") || !strings.HasSuffix(chanType, "]") {
		return ""
	}
	return chanType[len("chan[") : len(chanType)-1]
}
