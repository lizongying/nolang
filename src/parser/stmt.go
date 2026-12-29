// stmt.go — 语句解析：let/return/use/export/for/loop/break/continue/label/block 等。
package parser

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/ty"
)

func (p *Parser) parseStatement() Statement {
	// A reserved keyword immediately followed by an assignment operator is an
	// attempted declaration, not keyword syntax. Report it at the keyword so
	// the diagnostic does not drift to a later, unrelated token.
	// `match` is deliberately excluded: it doubles as a plain identifier in
	// this grammar (`match = true`), so warning here would be a false positive.
	if p.currentToken.Type != lexer.MATCH &&
		isReservedWordToken(p.currentToken.Type) &&
		(p.peekToken.Type == lexer.ASSIGN || p.peekToken.Type == lexer.QUESTION_ASSIGN) {
		p.warnReservedWordAsIdentifier(p.currentToken)
	}

	switch p.currentToken.Type {
	case lexer.NEWLINE:
		return nil

	case lexer.ELLIPSIS3:
		return p.parseEmptyStatement()

	case lexer.QUESTION_ASSIGN:
		// ?= expr — bare unwrap-and-propagate: evaluate expr, propagate on
		// nil/err, discard the ok payload.
		stmt := p.parseUnwrapAssignStatement()
		if stmt == nil {
			return nil
		}
		if !p.ctx.contains(CTX_MATCH_ARM) && !p.ctx.contains(CTX_FOR_COND) {
			p.skipToStatementEnd()
		}
		return stmt

	case lexer.IF:
		stmt := p.parseExpressionStatement()
		p.skipToStatementEnd()
		return stmt

	case lexer.FOR:
		return p.parseForStatement()
	case lexer.SWITCH:
		return p.parseSwitchStatement()
	case lexer.TILDE:
		if p.peekToken.Type == lexer.MATCH {
			return p.parseTildeMatchStatement()
		}
		return p.parseExpressionStatement()
	case lexer.BREAK:
		stmt := p.parseBreakStatement()
		p.skipToStatementEnd()
		return stmt
	case lexer.CONTINUE:
		stmt := p.parseContinueStatement()
		p.skipToStatementEnd()
		return stmt
	case lexer.USE:
		return p.parseUseStatement()
	case lexer.AWY:
		// `awy { ... }` 协程组（新语法，取代旧的语句位置裸块）。
		return p.parseAwaitGroupStatement()
	case lexer.HASH_LBRACE:
		return p.parseAnnotationStatement()
	case lexer.LABEL:
		return p.parseLabeledStatement()
	case lexer.AT:
		return p.parseExportStatement()
	case lexer.ARROW:
		// `<- ch: { ok -> ... }` — 接收迴圈並丟棄迴圈變數（body 直接是 match 臂）
		return p.parseChanRecvSugar()
	case lexer.IDENT, lexer.TRUE, lexer.FALSE, lexer.NIL, lexer.MATCH, lexer.UNDERSCORE:
		// `th` 与 `pr` 同样是**上下文关键字**：语句开头 + `th f(...)` / `th { ... }`
		// 形状才按 OS 线程 spawn 解析；其余位置的 `th`（`th = kk.kind`、
		// `th.to-str()`、`'th'`）仍是普通标识符。自举 compiler/src/h2m.no 就有
		// `th = kk.kind`，故绝不能把 `th` 变成词法关键字。
		if p.currentToken.Type == lexer.IDENT && p.currentToken.Literal == "th" &&
			(p.peekToken.Type == lexer.LBRACE ||
				(p.peekToken.Type == lexer.IDENT &&
					(p.look(0).Type == lexer.LPAREN || p.look(0).Type == lexer.DOT ||
						p.look(0).Type == lexer.LBRACE))) {
			tok := p.currentToken
			return &ExpressionStatement{
				Token:      tok,
				Expression: p.parseCoOrThreadSpawn(true),
			}
		}
		// `pr` 是**上下文关键字**：只有在语句开头、且形状是「调用」或「块」时才
		// 按子进程启动解析（`pr worker(ep)` / `pr { ... }`）。其余位置的 `pr`
		//（`pr = 0`、`x * pr`、`pr.to-str()`）仍是普通变量 —— std/tests 里就有
		// 这么多用法。判定放在这里而不是 lexer，正是为了保住它们。
		//
		// 门限比旧 `pr` 更紧：还要求 `pr` 后面的标识符再后面是 `(` / `.` / `{`。
		// 这样「带型别前缀的声明」`pr i64 = 0` 不会被误判成进程启动（旧写法
		// `pr h = ctr{}` 已随 Actor 退场，与声明同形，只能二选一保住声明）。
		if p.currentToken.Type == lexer.IDENT && p.currentToken.Literal == "pr" &&
			(p.peekToken.Type == lexer.LBRACE ||
				(p.peekToken.Type == lexer.IDENT &&
					(p.look(0).Type == lexer.LPAREN || p.look(0).Type == lexer.DOT ||
						p.look(0).Type == lexer.LBRACE))) {
			return p.parseProcessSpawnStatement()
		}
		// `pool = actor(...)` 实体模板随 Actor 模型退场（2026-12-10）：模板存在
		// 的唯一目的是给 `pr h pool { ... }` 提供默认值，而那个形状已经报错。
		// 这里显式拒绝而不是留给通用赋值 —— `actor(...)` 会解析成对 std 模块
		// `actor` 的调用，得到一个「类型不对」的错误，离用户写的东西太远。
		if p.currentToken.Type == lexer.IDENT && p.peekToken.Type == lexer.ASSIGN {
			if k := p.look(0); k.Type == lexer.IDENT &&
				k.Literal == "actor" &&
				p.look(1).Type == lexer.LPAREN {
				p.errorf(p.currentToken, "entgone1", "E_ENTITY_GONE",
					"actor templates are gone: 'pr' now takes a call or a block, with no template")
				p.skipToStatementEnd()
				return nil
			}
		}
		// 布林字面量循環：`true { }` 恆真（無限循環）、`false { }` 恆假（不執行）。
		// 只有 `{` 緊接字面量時才算循環；`true -> ...`、`x = true` 等不受影響。
		if (p.currentToken.Type == lexer.TRUE || p.currentToken.Type == lexer.FALSE) &&
			p.isBoolLiteralLoopFirst() {
			return p.parseBoolLiteralLoop()
		}
		// `match` keyword followed by an expression is the deprecated
		// `match expr { ... }` syntax — skip the keyword and let the
		// expression be parsed normally (same as the old default path).
		// `match` used as a variable name (`match = true`, `match -> body`)
		// falls through to the normal IDENT handling below.
		if p.currentToken.Type == lexer.MATCH && p.peekToken.Type == lexer.IDENT {
			p.nextToken() // skip deprecated `match` keyword
			return p.parseExpressionStatement()
		}
		// 檢查介面實作/繼承：user json, fmt { name str } 或 db enter, leave { close() }
		// 也支援跨模組限定名：stmt-mysql sql.stmt { ... }
		if p.peekToken.Type == lexer.IDENT {
			// 用 look 掃過介面名列表，找到 { 後分類區塊型別
			// 支援 dotted 型別名（sql.stmt）和逗號分隔列表（json, fmt）
			skip := 0
			for {
				tok := p.look(skip)
				// dotted 型別名：sql.stmt, http.request 等
				if tok.Type == lexer.DOT {
					skip++
					if p.look(skip).Type != lexer.IDENT {
						break
					}
					skip++
					continue
				}
				if tok.Type == lexer.COMMA {
					skip++
					if p.look(skip).Type != lexer.IDENT {
						break
					}
					skip++
					continue
				}
				break
			}
			// look(skip) 應為 { 或其他
			if p.look(skip).Type == lexer.LBRACE {
				// 找到 {，往後看分類區塊內容
				contentSkip := skip + 1
				for {
					tok := p.look(contentSkip)
					if tok.Type != lexer.NEWLINE {
						break
					}
					contentSkip++
				}
				tok1 := p.look(contentSkip)
				tok2 := p.look(contentSkip + 1)

				// 介面繼承：method() 或 t.method() 形式。
				// 另接受「體內合併項」開頭（`db enter, leave { json⏎ }`）與空介面體：
				// 裸名 + NEWLINE 不可能是 struct 欄位（欄位要求同行有型別），
				// 而 `{}` 空體已在 classifyBlock 中判為介面。
				if tok1.Type == lexer.IDENT &&
					(tok2.Type == lexer.LPAREN || tok2.Type == lexer.DOT || tok2.Type == lexer.NEWLINE) {
					return p.parseInterfaceDefinition()
				}
				if tok1.Type == lexer.RBRACE {
					return p.parseInterfaceDefinition()
				}
				// 結構體實作
				return p.parseStructDefinition()
			}
		}

		if p.peekToken.Type == lexer.IDENT || p.peekToken.Type == lexer.UNDERSCORE {
			// Check for labeled bare range-for: outer i <- (a..b] { }
			// （含丟棄式 `outer _ <- xs: { }`）
			state := p.saveState()
			p.nextToken() // skip label
			if (p.currentToken.Type == lexer.IDENT || p.currentToken.Type == lexer.UNDERSCORE) &&
				p.peekToken.Type == lexer.ARROW {
				p.restoreState(state)
				return p.parseForStatement()
			}
			p.restoreState(state)
			stmt := p.parseLetStatement()
			if stmt != nil {
				if !p.ctx.contains(CTX_MATCH_ARM) && !p.ctx.contains(CTX_FOR_COND) {
					p.skipToStatementEnd()
				}
				return stmt
			}
		} else if p.peekToken.Type == lexer.CHAN {
			// 通道宣告：ch chan[i64] / buf chan[i64] = with-cap(8)
			stmt := p.parseLetStatement()
			if stmt != nil {
				if !p.ctx.contains(CTX_MATCH_ARM) && !p.ctx.contains(CTX_FOR_COND) {
					p.skipToStatementEnd()
				}
				return stmt
			}
		} else if p.peekToken.Type == lexer.QUESTION_ASSIGN {
			// v ?= expr — unwrap-and-propagate assignment
			stmt := p.parseUnwrapAssignStatement()
			if stmt != nil {
				if !p.ctx.contains(CTX_MATCH_ARM) && !p.ctx.contains(CTX_FOR_COND) {
					p.skipToStatementEnd()
				}
				return stmt
			}
		} else if compoundAssignOps[p.peekToken.Type] != "" && p.currentToken.Type == lexer.IDENT {
			// a += 1 一族（已廢棄，見 parseCompoundAssignStatement）
			stmt := p.parseCompoundAssignStatement()
			if stmt != nil {
				if !p.ctx.contains(CTX_MATCH_ARM) && !p.ctx.contains(CTX_FOR_COND) {
					p.skipToStatementEnd()
				}
				return stmt
			}
		} else if p.peekToken.Type == lexer.ASSIGN {
			// 先檢查是否為函數定義：name = (params) { ... }
			if p.isFunctionDefinition() {
				return p.parseFunctionDefinition()
			}
			// 再檢查是否為具名函式型別定義：name = (params)(results)?
			// 僅在 `(` 開頭且非函式定義（無 { body }）時嘗試
			if p.isFunctionTypeAlias() {
				stmt := p.parseFunctionTypeAlias()
				if stmt != nil {
					p.skipToStatementEnd()
				}
				return stmt
			}
			// 等號語法型別別名：name = []type 或 name = ?type
			// 例：bytes = []byte
			if p.looksLikeEqualsTypeAlias() {
				stmt := p.parseTypeAlias()
				if stmt != nil {
					p.skipToStatementEnd()
				}
				return stmt
			}
			stmt := p.parseLetStatement()
			if stmt != nil {
				if !p.ctx.contains(CTX_MATCH_ARM) && !p.ctx.contains(CTX_FOR_COND) {
					p.skipToStatementEnd()
				}
				return stmt
			}
		} else if p.peekToken.Type == lexer.LBRACKET {
			// 检查是否为索引 a[i]、切片 a[..] 或数组类型标注 a [3] / a [3]u16
			// Nolang 类型标注使用 "name [N]T"（name 和 [ 之间有空格），
			// 而索引使用 "name[i]"（name 和 [ 紧连）。
			// 通过比较 IDENT 结束列和 LBRACKET 列来区分。
			state := p.saveState()
			identTok := p.currentToken    // save IDENT before skipping
			p.nextToken()                 // skip IDENT
			lbracketTok := p.currentToken // save LBRACKET position
			p.nextToken()                 // skip LBRACKET
			// hasSpaceBetweenIdentAndBracket: true when "name [" (type annotation form)
			hasSpaceBeforeBracket := lbracketTok.Column > identTok.Column+len(identTok.Literal)
			isRange := p.currentToken.Type == lexer.ELLIPSIS ||
				((p.currentToken.Type == lexer.INT || p.currentToken.Type == lexer.IDENT) && p.peekToken.Type == lexer.ELLIPSIS)
			// Check for array declaration: [N]type followed by =, or [N] followed by = [...]
			isArrayDecl := false
			if !isRange && (p.currentToken.Type == lexer.INT || p.currentToken.Type == lexer.IDENT) {
				p.nextToken() // skip first token
				// Handle simple infix expression: 160+16, n*2, etc.
				if p.currentToken.Type == lexer.ADD || p.currentToken.Type == lexer.SUB ||
					p.currentToken.Type == lexer.MUL || p.currentToken.Type == lexer.QUO ||
					p.currentToken.Type == lexer.MOD || p.currentToken.Type == lexer.AND ||
					p.currentToken.Type == lexer.OR || p.currentToken.Type == lexer.XOR ||
					p.currentToken.Type == lexer.SHL || p.currentToken.Type == lexer.SHR {
					p.nextToken() // skip operator
					if p.currentToken.Type == lexer.INT || p.currentToken.Type == lexer.IDENT {
						p.nextToken() // skip second operand
					}
				}
				if p.currentToken.Type == lexer.RBRACKET {
					p.nextToken() // skip ]
					if p.currentToken.Type == lexer.IDENT {
						// Has element type: a [3]u16 = [...] or a [3]u16 (type annotation)
						p.nextToken() // skip element type
						isArrayDecl = true
						if p.currentToken.Type == lexer.ASSIGN {
							// Has assignment: name [N]type = value
						}
					} else if p.currentToken.Type == lexer.QUESTION && hasSpaceBeforeBracket {
						// `name [N]?T` —— 可選元素型別的定長陣列宣告（`[N]?i64`、
						// `[N]?[]str`…）。漏了這一支時 `b [4]?i64 = ...` 會落進
						// 「不是宣告」的兜底，交給表達式解析，於是 `b[4]` 之後的
						// `?` 被當成三元運算符，報 `expected colon in conditional
						// expression`。
						//
						// 必須靠 hasSpaceBeforeBracket 把真正的三元 `a[0]?x:y`
						// （姓名與 `[` 緊連）排除在外。
						for p.currentToken.Type != lexer.ASSIGN &&
							p.currentToken.Type != lexer.NEWLINE &&
							p.currentToken.Type != lexer.EOF &&
							p.currentToken.Type != lexer.SEMICOLON {
							p.nextToken()
						}
						isArrayDecl = true
					} else if p.currentToken.Type == lexer.ASSIGN && p.peekToken.Type == lexer.LBRACKET {
						// No element type but RHS is array literal: a [3] = [1, 2, 3]
						isArrayDecl = true
					} else if p.currentToken.Type == lexer.LBRACKET || p.currentToken.Type == lexer.IDENT {
						// Could be nested type: a [N][M]T, a [str][]str, a [][]str, etc.
						// OR multi-dimensional index: a[idx][j] = value
						// Distinguish: type annotation has space before bracket
						// (e.g. "data [][]i64"), while index access does not
						// (e.g. "names[count][j]").
						if hasSpaceBeforeBracket {
							// Skip remaining type tokens to confirm it's a type annotation
							// Stop at ASSIGN, NEWLINE, EOF, or SEMICOLON
							for p.currentToken.Type != lexer.ASSIGN &&
								p.currentToken.Type != lexer.NEWLINE &&
								p.currentToken.Type != lexer.EOF &&
								p.currentToken.Type != lexer.SEMICOLON {
								p.nextToken()
							}
							isArrayDecl = true
						}
						// else: treat as index expression, not array decl
					}
				}
			}
			// 檢查是否為索引 a[i]：[ 後是 expr，沒有 ..
			isIndex := !isRange && !isArrayDecl && p.currentToken.Type != lexer.RBRACKET
			p.restoreState(state)

			if isIndex || isRange {
				// 索引 a[i] 或切片 a[..] — 交給表達式解析
				// 不在此處處理
			} else {
				// a [3] = [...] 或 v []u8 = [...]
				stmt := p.parseLetStatement()
				if stmt != nil {
					if !p.ctx.contains(CTX_MATCH_ARM) {
						p.skipToStatementEnd()
					}
					return stmt
				}
			}
		}

		if p.peekToken.Type == lexer.QUESTION {
			state := p.saveState()
			p.nextToken()
			if p.peekToken.Type == lexer.ASSIGN || p.peekToken.Type == lexer.IDENT || p.peekToken.Type == lexer.LBRACKET {
				// currentToken = ?，parseLetStatement 內會用 prevToken 當變數名
				// LBRACKET handles ?[]T (option of slice) and ?[N]T (option of array)
				stmt := p.parseLetStatement()
				if stmt != nil {
					for p.currentToken.Type == lexer.IDENT || p.currentToken.Type == lexer.NEWLINE {
						if p.currentToken.Type == lexer.NEWLINE {
							break
						}
						p.nextToken()
					}
				}
				return stmt
			}
			p.restoreState(state) // 恢復到 name，交給表達式解析
		}

		if p.peekToken.Type == lexer.FOR {
			return p.parseForStatement()
		}
		if (p.peekToken.Type == lexer.ASSIGN || p.peekToken.Type == lexer.LESS) && p.isFunctionDefinition() {
			return p.parseFunctionDefinition()
		}
		if p.peekToken.Type == lexer.LBRACE {
			// 檢查 { 內的第一個 token 決定型別：枚舉/介面/結構體/標籤列舉
			switch p.classifyBlock() {
			case blockEnum:
				return p.parseEnumDefinition()
			case blockTaggedEnum:
				return p.parseTaggedEnumDefinition()
			case blockIface:
				return p.parseInterfaceDefinition()
			case blockStruct:
				return p.parseStructDefinition()
			}
		}

		// 方法定義：user.foo: (a int) \{ ... \}
		if p.peekToken.Type == lexer.DOT {
			state := p.saveState()
			structToken := p.currentToken
			p.nextToken() // skip IDENT (struct name)
			if p.currentToken.Type == lexer.DOT {
				p.nextToken() // skip DOT
				if p.currentToken.Type == lexer.IDENT && (p.peekToken.Type == lexer.ASSIGN || p.peekToken.Type == lexer.LESS) {
					if p.isFunctionDefinition() {
						p.restoreState(state)
						return p.parseMethodDefinition(structToken)
					}
				}
				// 方法定義冒號語法：user.foo: (a int) { ... }
				if p.currentToken.Type == lexer.IDENT && p.peekToken.Type == lexer.COLON {
					p.restoreState(state)
					return p.parseColonMethodDefinition(structToken)
				}
				// 點號欄位型別宣告 `recv.field []T` / `[N]T` / `[K]V`（可帶 `= value`）
				// 已被移除，不再接受。欄位型別只能在型別定義中宣告；在函式體內
				// 再寫一次既不生效（欄位不會重建、值不會重置），又容易被誤讀為
				// 指派 `recv.field = []`。過去它會構造出名字是合成字串
				// "recv.field" 的 LetStatement：命名檢查因此誤報 2dhoris2，而欄位
				// 不存在時能一路通過 checker、直到 MIR codegen 才以
				// `EmitLLVM: setfield field` 失敗。
				//
				// 這裡保留偵測只為給出針對性診斷：直接刪掉本分支的話，該行會掉進
				// 一般表達式解析，報出與真正病因無關的泛用錯誤。
				if p.currentToken.Type == lexer.IDENT && p.peekToken.Type == lexer.LBRACKET {
					if p.isDotExprTypeDecl() {
						propTok := p.currentToken
						p.saveErrorf("tb2zxq0f",
							"line %d, column %d: '%s.%s []T' is not allowed: the field type belongs in the type definition of '%s'. To store into the field write '%s.%s = ...'",
							structToken.Line, structToken.Column,
							structToken.Literal, propTok.Literal, structToken.Literal,
							structToken.Literal, propTok.Literal)
						p.restoreState(state)
						// 整行吞掉：skipToStatementEnd 在遇到「陳述起始邊界」(IDENT `p`)
						// 時是 no-op，導致 `[]byte` 的元素型別 `byte` 被當成下一條陳述
						// 重新走一遍 parseExpression，誤觸發後綴 cast 診斷
						// (tlwmf1le)。nolang 以 NEWLINE / `;` 分隔陳述，
						// 所以直接吃到行尾，避免殘餘 token 被二次解析。
						for p.currentToken.Type != lexer.NEWLINE && p.currentToken.Type != lexer.EOF && p.currentToken.Type != lexer.SEMICOLON {
							p.nextToken()
						}
						return nil
					}
				}
			}
			p.restoreState(state)
		}

		// Type-only declaration with same name: i64, i8, etc. on its own line or followed by ;
		if p.peekToken.Type == lexer.NEWLINE || p.peekToken.Type == lexer.SEMICOLON {
			if isTypeName(p.currentToken.Literal) {
				stmt := p.parseLetStatement()
				if stmt != nil {
					if !p.ctx.contains(CTX_MATCH_ARM) {
						p.skipToStatementEnd()
					}
					return stmt
				}
			}
		}

		// 冒號語法函數定義：foo: (a int) { ... }
		if p.peekToken.Type == lexer.COLON {
			state := p.saveState()
			p.nextToken() // skip IDENT → COLON
			if p.peekToken.Type == lexer.LPAREN {
				p.restoreState(state) // back to IDENT
				stmt := p.parseColonFunctionDefinition()
				if !p.ctx.contains(CTX_MATCH_ARM) {
					p.skipToStatementEnd()
				}
				return stmt
			}
			p.restoreState(state)
		}

		// 範圍遍歷：i <- (a..b] { 或 i <- [a..b] { ；左側為通道時是發送 ch <- v
		if p.peekToken.Type == lexer.ARROW && !p.ctx.contains(CTX_FOR_COND) {
			if _, isChan := p.chanVarType(p.currentToken.Literal); isChan {
				return p.parseChanSendStatement()
			}
			return p.parseForStatement()
		}

		// 多重賦值：existing, exist-n = read-file(path)
		if p.peekToken.Type == lexer.COMMA {
			return p.parseMultiAssignStatement()
		}

		return p.parseExpressionStatement()

	case lexer.RETURN:
		return p.parseReturnStatement()

	case lexer.LPAREN:
		// (cond) { body } 前置條件循環（與後綴式 `{ body } (cond)` 同義）
		if p.isCondLoopPrefix() {
			return p.parseCondLoopPrefix()
		}
		return p.parseExpressionStatement()

	case lexer.INT, lexer.SUB:
		// N * { body } 前置計數循環（N 為整數字面量，可帶負號）
		if p.isCountLoopPrefix() {
			return p.parseCountLoopPrefix()
		}
		return p.parseExpressionStatement()

	case lexer.LBRACE:
		// { body } * N 計數循環（新式語法，取代舊的 N * { }）
		if p.isCountedLoopBlockFirst() {
			return p.parseCountedLoopBlockFirst()
		}
		// { body } (cond) 條件循環 或 { body } (true) 無限循環（新式語法，取代 !! { } 與 for cond { }）
		if p.isCondLoopBlockFirst() {
			return p.parseCondLoopBlockFirst()
		}
		bt := p.classifyBlockAtCurrent()
		if bt == blockMatch {
			// Check if the block is { name: { ... } } — a match expression
			// wrapped in a block statement. classifyBlock returns blockMatch
			// for this pattern (because { IDENT: looks like a match arm), but
			// it should be parsed as a block containing a match expression
			// statement, not as a bare match where IDENT is a condition.
			// currentToken is the outer {, peekToken is the first token after.
			// Skip NEWLINEs between { and the first real token.
			// look(k) returns the (k+2)th non-COMMENT token from currentToken.
			// peekToken is the 1st, look(0) is the 2nd, look(1) is the 3rd, etc.
			skip1 := 0
			// Find the first non-NEWLINE token after {
			for p.look(skip1).Type == lexer.NEWLINE {
				skip1++
			}
			t1 := p.look(skip1)
			if t1.Type == lexer.IDENT {
				t2 := p.look(skip1 + 1)
				t3 := p.look(skip1 + 2)
				if t2.Type == lexer.COLON && t3.Type == lexer.LBRACE {
					block := p.parseBlockStatement()
					if p.currentToken.Type == lexer.RBRACE {
						p.nextToken()
					}
					if bm := p.parseBlockMatchTail(block); bm != nil {
						return bm
					}
					return block
				}
			}
			tok := p.currentToken
			// parseBareMatchExpr manages its own CTX_MATCH_ARM context (pushing
			// it for arm conditions and inline bodies, but NOT for block bodies).
			// If CTX_MATCH_ARM is already on the stack — leaked from an outer
			// bare match's arm-body parsing — it would prevent standalone
			// if-then (cond -> body) inside arm block bodies, causing
			// `bend < 0 -> return` to be mis-parsed as separate statements.
			// Temporarily strip CTX_MATCH_ARM so the inner bare match starts clean.
			state := p.saveState()
			diagMark := len(p.diags)
			savedCtx := p.ctx.copy()
			p.ctx = p.ctx.filterOut(CTX_MATCH_ARM)
			expr := p.parseBareMatchExpr()
			p.ctx = savedCtx
			if expr != nil {
				return &ExpressionStatement{Token: tok, Expression: expr}
			}
			// parseBareMatchExpr returned nil — the block was classified as
			// blockMatch (e.g. `IDENT ->` found at depth 0) but actually contains
			// mixed content: standalone if-then statements (cond -> { body })
			// followed by other statements or nested bare matches. Fall back to
			// parsing as a regular block statement so no content is lost.
			// 試探失敗：其間產生的診斷一律作廢——下面 parseBlockStatement 會把
			// 同一段原始碼按正確語法重新解析並自行報錯，試探的殘留只會誤導
			// （例如把 struct 欄位 `keys []i64` 當成臂條件求值，殘留的 `i64`
			// 撞上後綴 cast 診斷 tlwmf1le）。
			p.discardDiagnosticsRecordsSince(diagMark)
			p.restoreState(state)
			block := p.parseBlockStatement()
			// parseBlockStatement stops at } but does not consume it; advance
			// past so the caller sees the token after the block.
			if p.currentToken.Type == lexer.RBRACE {
				p.nextToken()
			}
			if bm := p.parseBlockMatchTail(block); bm != nil {
				return bm
			}
			return block
		}
		// A bare `{ ... }` at statement position that is neither a recognized
		// loop nor a match form per classifyBlockAtCurrent. Its 3-token lookahead
		// cannot always see that the block's contents ARE bare-match arms — e.g. a
		// guard block whose first arm starts with a `.method()` self-call
		// (`.len() == 0 -> { ... }`) or `IDENT == ... -> ...`. Routing such a block
		// straight to parseExpressionStatement only consumes the FIRST arm (as a
		// nil/If expression statement) and then the OUTER block terminates at this
		// block's own `}`, leaking the rest of the enclosing function body to
		// top level. Try a bare match first so the entire guard becomes a single
		// statement; fall back to a plain expression statement (struct literals,
		// grouping blocks, etc.) otherwise.
		//
		// A bare `{` at STATEMENT position is also never a DECLARATION. Enum /
		// interface / tagged-enum declarations all require a preceding NAME, and
		// that form is dispatched by classifyBlock() from the IDENT +
		// peekToken==LBRACE branch earlier in parseStatement. This function is
		// called when currentToken is ALREADY `{`, so the name-consuming answers
		// classifyBlockAtCurrent() can produce here (blockEnum / blockIface /
		// blockTaggedEnum) carry no meaning and must fall back to a statement
		// block. Concretely `{ x = 2 }` used to classify as blockEnum and
		// `{ print(2) }` as blockIface; both then reached parseExpressionStatement,
		// whose LBRACE case (expr.go) accepts only blockStruct / blockMatch and
		// otherwise does `p.nextToken(); return nil`. The result was that the `{`
		// was eaten, the block's inner statements became SIBLINGS of the enclosing
		// body, and the block's own `}` closed the ENCLOSING block — so every
		// statement after it leaked one level outward:
		//
		//     f = () {
		//       x = 1
		//       {
		//         x = 2
		//       }
		//       print(x)      ; leaked to top level; printed nothing
		//     }
		//     f()
		//
		// blockStruct deliberately stays on the expression path: `{ field: value }`
		// is a legitimate anonymous struct-literal expression statement.
		if bt == blockUnknown || bt == blockEnum || bt == blockIface || bt == blockTaggedEnum {
			tok := p.currentToken
			state := p.saveState()
			diagMark := len(p.diags)
			savedCtx := p.ctx.copy()
			p.ctx = p.ctx.filterOut(CTX_MATCH_ARM)
			expr := p.parseBareMatchExpr()
			p.ctx = savedCtx
			if expr != nil {
				return &ExpressionStatement{Token: tok, Expression: expr}
			}
			// 試探失敗：丟棄其間的診斷（理由同上一處：回退路徑會重新報錯，
			// 試探殘留會誤報，如 struct 欄位 `keys []i64`）。
			p.discardDiagnosticsRecordsSince(diagMark)
			p.restoreState(state)
			// parseBareMatchExpr couldn't handle this block (e.g. a leading
			// #{...} annotation sits before the first arm, which confuses its
			// lookahead). Fall back to parsing it as a plain block statement so
			// its contents are not dropped. Crucially, parseBlockStatement stops
			// at the closing '}' but does NOT consume it; advance past it so the
			// enclosing block's brace matching is not thrown off (otherwise the
			// outer block terminates early at this '}', orphaning the rest of the
			// function body and triggering spurious parse errors downstream).
			block := p.parseBlockStatement()
			if p.currentToken.Type == lexer.RBRACE {
				p.nextToken()
			}
			if bm := p.parseBlockMatchTail(block); bm != nil {
				return bm
			}
			return block
		}
		return p.parseExpressionStatement()

	case lexer.RBRACE:
		return nil

	case lexer.NOT:
		// ! { } → 不執行（`!` = 假）；!! { } → 無限循環（`!!` = 真）
		if p.peekToken.Type == lexer.LBRACE {
			return p.parseBangLoop(false)
		}
		return p.parseExpressionStatement()

	case lexer.BANG_BANG:
		// 無限循環 !! { }
		if p.peekToken.Type == lexer.LBRACE {
			return p.parseBangLoop(true)
		}
		return p.parseExpressionStatement()

	case lexer.MUL:
		// `*` 在語句起始位置時是 continue 簡寫（暫不推薦使用，建議用關鍵字）。
		// 與 `*` 作為指針解引用或乘法區分：只有當 `*` 出現在語句第一個
		// token 且後面是 NEWLINE/EOF/LABEL/IDENT/SEMICOLON 時視為 continue。
		return p.parseStarContinueOrExpr()

	case lexer.STAR_STAR:
		// `**` 是 break 簡寫（暫不推薦使用，建議用關鍵字）。形如 `** #1` 或 `**` 後接換行。
		return p.parseStarStarBreak()

	case lexer.LBRACKET:
		// [n]t.method-name(…) { — 陣列型別方法定義
		if p.isArrayTypeMethodDefinition() {
			return p.parseArrayTypeMethodDefinition()
		}
		return p.parseExpressionStatement()

	default:
		return p.parseExpressionStatement()
	}
}

func (p *Parser) parseUseStatement() Statement {
	stmt := &UseStatement{Token: p.currentToken}

	// use path.fn [alias]
	// path: std/math, github.com/utils/math, /mod (current package), /utils/math (legacy)
	// fn: add, println, etc.
	p.nextToken() // skip USE

	// 解析路徑：由 IDENT、/、. 組成的序列
	var parts []string

	// 處理前導 `/`：合法寫法是 `# /mod`（`#` 後**有空格**），'/' 只是
	// 「當前包」標記，不進 Path；無空格的 `#/mod` 一律保留前導 '/'，
	// 讓既有嚴格模式診斷攔截（不允許無空格形式）。
	if p.currentToken.Type == lexer.QUO {
		if stmt.Token.Raw == "#/" {
			parts = append(parts, "/")
		} else {
			stmt.CurrentPackage = true
		}
		p.nextToken()
	}

	for {
		// scoped package segment: AT immediately followed by an identifier is
		// one path segment ("@scope" in "# npm/@scope/pkg.get").
		if p.currentToken.Type == lexer.AT && isPathIdent(p.peekToken.Type) {
			p.nextToken() // skip @
			parts = append(parts, "@"+p.currentToken.Literal)
			p.nextToken() // skip the identifier after @
		} else {
			// use path 段接受 IDENT 及關鍵字 token（如 run、chan 等）
			if !isPathIdent(p.currentToken.Type) {
				p.saveErrorf("ew5qg77j", "line %d, column %d: expected identifier in use path, got %s",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return nil
			}
			parts = append(parts, p.currentToken.Literal)
			p.nextToken()
		}

		// 預期 / 或 .
		if p.currentToken.Type == lexer.QUO {
			// / → 繼續路徑
			parts = append(parts, "/")
			p.nextToken()
		} else if p.currentToken.Type == lexer.DOT {
			// DOT 後面是 IDENT/關鍵字 + (NEWLINE/EOF/IDENT) → 函數名分隔符
			// 否則（DOT + IDENT + /）→ 路徑的一部分（如 github.com）
			if isPathIdent(p.peekToken.Type) {
				// 向後看第二個 token
				state := p.saveState()
				p.nextToken() // skip .
				p.nextToken() // skip potential func name
				isFn := p.currentToken.Type == lexer.NEWLINE ||
					p.currentToken.Type == lexer.EOF ||
					isPathIdent(p.currentToken.Type) ||
					p.currentToken.Type == lexer.AS ||
					p.currentToken.Type == lexer.RBRACE
				p.restoreState(state)
				// currentToken 現在恢復到 DOT
				if isFn {
					// 這是函數名分隔符：消費 DOT + funcName
					p.nextToken() // skip .
					stmt.Function = p.currentToken.Literal
					p.nextToken() // skip funcName
					// 可選別名
					if isPathIdent(p.currentToken.Type) || p.currentToken.Type == lexer.AS {
						if p.currentToken.Type == lexer.AS {
							stmt.AsKeyword = true
							// # module.fn as alias → skip "as" and use next IDENT
							p.nextToken()
							if isPathIdent(p.currentToken.Type) {
								stmt.Alias = p.currentToken.Literal
								p.nextToken()
							}
						} else {
							// # module.fn alias → use directly
							stmt.Alias = p.currentToken.Literal
							p.nextToken()
						}
					}
					stmt.Path = joinPathParts(parts)
					return stmt
				}
			}
			// 路徑中的 DOT（如 github.com）
			parts = append(parts, ".")
			p.nextToken() // skip .
			continue
		} else {
			break
		}
	}

	// 只有路徑、沒有函數名的導入（如 `# /cfg/server as cfg` 或 `# std/err error`）。
	// 一般模組沒有函數可導入，別名只對 `.noml` 導入有意義（改寫頂層值
	// 綁定名，結構體名仍為文件名）；合併階段會拒絕其他情形。
	// 兼容兩種別名寫法：`as` 關鍵字與緊跟路徑的裸別名（陳述以換行結尾，
	// 故路徑同行緊跟的 path-ident 只能是別名，不會是下一條陳述）。
	if p.currentToken.Type == lexer.AS {
		stmt.AsKeyword = true
		p.nextToken()
		if isPathIdent(p.currentToken.Type) {
			stmt.Alias = p.currentToken.Literal
			p.nextToken()
		}
	} else if isPathIdent(p.currentToken.Type) {
		stmt.Alias = p.currentToken.Literal
		p.nextToken()
	}

	// 沒有函數名的情況（不應該發生，但兼容處理）
	stmt.Path = joinPathParts(parts)
	return stmt
}

func (p *Parser) parseExportStatement() Statement {
	stmt := &ExportStatement{Token: p.currentToken}

	// @ path.fn [alias]
	p.nextToken() // skip AT

	// 解析路徑：由 IDENT、/、. 組成的序列
	var parts []string

	// 處理前導 `/`：合法寫法是 `@ /mod`（`@` 後**有空格**），'/' 只是
	// 「當前包」標記，不進 Path；無空格的 `@/mod` 保留前導 '/'，讓既有
	// 嚴格模式診斷攔截（不允許無空格形式）。
	if p.currentToken.Type == lexer.QUO {
		if stmt.Token.Raw == "@/" {
			parts = append(parts, "/")
		} else {
			stmt.CurrentPackage = true
		}
		p.nextToken()
	}

	for {
		if !isPathIdent(p.currentToken.Type) {
			p.saveErrorf("cfoww4c7", "line %d, column %d: expected identifier in export path, got %s",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}
		parts = append(parts, p.currentToken.Literal)
		p.nextToken()

		// 預期 / 或 .
		if p.currentToken.Type == lexer.QUO {
			// / → 繼續路徑
			parts = append(parts, "/")
			p.nextToken()
		} else if p.currentToken.Type == lexer.DOT {
			// DOT 後面是 IDENT/關鍵字 + (NEWLINE/EOF/IDENT) → 函數名分隔符
			if isPathIdent(p.peekToken.Type) {
				state := p.saveState()
				p.nextToken() // skip .
				p.nextToken() // skip potential func name
				isFn := p.currentToken.Type == lexer.NEWLINE ||
					p.currentToken.Type == lexer.EOF ||
					isPathIdent(p.currentToken.Type) ||
					p.currentToken.Type == lexer.AS ||
					p.currentToken.Type == lexer.RBRACE
				p.restoreState(state)
				if isFn {
					p.nextToken() // skip .
					stmt.Function = p.currentToken.Literal
					p.nextToken() // skip funcName
					// 可選別名
					if isPathIdent(p.currentToken.Type) || p.currentToken.Type == lexer.AS {
						if p.currentToken.Type == lexer.AS {
							stmt.AsKeyword = true
							p.nextToken()
							if isPathIdent(p.currentToken.Type) {
								stmt.Alias = p.currentToken.Literal
								p.nextToken()
							}
						} else {
							stmt.Alias = p.currentToken.Literal
							p.nextToken()
						}
					}
					// 提醒：別名與函數名相同時不需要寫別名；語法合法，只給 warning。
					if stmt.Alias != "" && stmt.Alias == stmt.Function {
						p.saveWarningWithCodef(WarnExportAlias, "k0fwb241", "line %d, column %d: export alias '%s' is the same as the function name; the alias can be omitted",
							stmt.Token.Line, stmt.Token.Column, stmt.Alias)
					}
					stmt.Path = joinPathParts(parts)
					return stmt
				}
			}
			// 路徑中的 DOT（如 github.com）
			parts = append(parts, ".")
			p.nextToken() // skip .
			continue
		} else {
			break
		}
	}

	// 沒有函數名的情況（如 `@ mypkg/cfg/server as cfg`、`@ std/err err`、
	// `@ test/src/assert`、`@ test/src/assert test/assert`）。
	//
	// 裸別名：路徑同行緊跟的 path-ident 即別名（陳述以換行結尾，不會是下一條
	// 陳述）。別名容許多段模組名——`@ test/src/assert test/assert` 把模組以
	// `test/assert` 的名字導出，供 `# test/assert` 引入。
	if p.currentToken.Type == lexer.AS {
		stmt.AsKeyword = true
		p.nextToken()
	}
	if isPathIdent(p.currentToken.Type) {
		aliasParts := []string{p.currentToken.Literal}
		p.nextToken()
		// `/` + path-ident 是別名的後續段，直到換行 / EOF 為止。
		for p.currentToken.Type == lexer.QUO && isPathIdent(p.peekToken.Type) {
			aliasParts = append(aliasParts, "/")
			p.nextToken()
			aliasParts = append(aliasParts, p.currentToken.Literal)
			p.nextToken()
		}
		stmt.Alias = joinPathParts(aliasParts)
	}

	stmt.Path = joinPathParts(parts)

	// `@ path` 既無符號也無別名：這是「整包導出」，默認別名為路徑最後一段。
	// 例如 `test/lib.no` 的 `@ test/src/assert` 等價於
	// `@ test/src/assert assert`，讓 `# test/assert` 可以導入該模組。
	// 過去此寫法被解析期錯誤 lgxbfk9a 拒絕；全局放寬後由 checker / build 的
	// lib.no 解析鏈負責賦予語義（模組級導出，不註冊 callable alias）。
	return stmt
}

// joinPathParts 將解析出的路徑片段拼接為路徑字串
func joinPathParts(parts []string) string {
	var sb strings.Builder
	for _, part := range parts {
		sb.WriteString(part)
	}
	return sb.String()
}

// isPathIdent returns true if the token type can serve as an identifier in a
// use/export path. This includes the normal IDENT token as well as keyword
// tokens (AWY, CHAN, PTR, AS, MATCH, etc.) whose spelling may legitimately
// appear as a module or function name (e.g. `# /nonpm/src/run` — `run` is now
// a plain IDENT, so it is covered by the IDENT branch above). AT is
// accepted so scoped package names parse (`# npm/@scope/pkg.get`); the
// statement-level `@` export directive is dispatched before path parsing, so
// the two uses of AT never meet.
func isPathIdent(t lexer.TokenType) bool {
	if t == lexer.IDENT {
		return true
	}
	// Keywords that may appear as path segments. We accept all keyword tokens
	// whose lexical form is a plain identifier (letters/digits/underscores).
	switch t {
	case lexer.AWY, lexer.CO, lexer.CHAN, lexer.PTR, lexer.AS, lexer.AT,
		lexer.UNDERSCORE,
		lexer.SWITCH, lexer.CASE, lexer.DEFAULT, lexer.MATCH, lexer.MAP,
		lexer.IF, lexer.ELIF, lexer.ELSE, lexer.FOR, lexer.IN, lexer.BREAK,
		lexer.CONTINUE, lexer.RETURN, lexer.TRUE, lexer.FALSE, lexer.NIL,
		lexer.SUPER, lexer.SELF, lexer.IT, lexer.USE:
		return true
	}
	return false
}

// parseMultiAssignStatement parses multi-variable assignment:
//
//	existing, exist-n = read-file(path)
//	bit, probs[m] = decode-bit(probs[m])
//
// The left-side variables are treated as new definitions if not already defined.
// Targets can be simple identifiers (bit) or index expressions (probs[m]).
func (p *Parser) parseMultiAssignStatement() Statement {
	var targets []Expression

	// First variable name (already confirmed as IDENT by caller)
	targets = append(targets, p.parseAssignTarget())

	// Additional variables separated by commas
	for p.currentToken.Type == lexer.COMMA {
		p.nextToken() // skip COMMA
		// `_` 是丟棄佔位符，可出現在任意位置（`a, _ = f()` / `_, _ = f()`）。
		// 先前只放行 IDENT，導致首位的 `_` 可用、其餘位置報 8wckpc2l。
		if p.currentToken.Type != lexer.IDENT && p.currentToken.Type != lexer.UNDERSCORE {
			p.saveErrorfFix("8wckpc2l", []DiagnosticFix{{
				Description: "write a variable name (or `_`) after the comma",
			}}, "line %d, column %d: expected variable name after ',', got %s",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}
		targets = append(targets, p.parseAssignTarget())
	}

	if p.currentToken.Type != lexer.ASSIGN {
		p.saveErrorfFix("r60tokvf", []DiagnosticFix{{
			Description: "add '=' followed by the value(s) to assign",
		}}, "line %d, column %d: expected '=' after multi-variable list",
			p.currentToken.Line, p.currentToken.Column)
		return nil
	}
	tok := p.currentToken
	p.nextToken() // skip =

	value := p.parseExpression(LOWEST)
	if !p.ctx.contains(CTX_MATCH_ARM) {
		p.skipToStatementEnd()
	}

	return &MultiAssignStatement{
		Token:   tok,
		Targets: targets,
		Value:   value,
	}
}

// parseAssignTarget parses a single multi-assign target starting at the current
// IDENT token. The result is either a simple Identifier (bit) or an IndexExpression
// (probs[m]) if the identifier is followed by '['.
func (p *Parser) parseAssignTarget() Expression {
	ident := &Identifier{Token: p.currentToken, Value: p.currentToken.Literal}
	p.nextToken() // skip IDENT
	if p.currentToken.Type == lexer.LBRACKET {
		tok := p.currentToken // [
		p.nextToken()         // skip [
		index := p.parseExpression(LOWEST)
		if p.currentToken.Type == lexer.RBRACKET {
			p.nextToken() // skip ]
		}
		return &IndexExpression{Token: tok, Left: ident, Index: index}
	}
	return ident
}

// WarnExportAlias 是「export 別名與函數名相同」警告的穩定診斷碼。
// 此寫法語法合法（別名可省略），只提醒、不擋構建；vet 會把這條 parser warning
// 轉成 LintWarning 輸出（見 build/transpiler.go）。
const WarnExportAlias = "W_EXPORT_ALIAS"

// WarnCompoundAssign 是「複合賦算運算符已廢棄」警告的穩定診斷碼。
// `+=` / `-=` / `*=` / `/=` / `%=` 在統一 option 規則下等價於 `a ?= a + 1`，
// parser 已直接降糖；此警告在有 lowering 的管線（no vet / no build）裡補上
// surface AST 已被抹掉的那條提示。LSP 實時診斷走 surface AST，由 checker 的
// deprecated lint 負責（見 src/checker/deprecated.go），兩邊不會重複：
// p.Errors() 只回 ERROR 級，publishDocumentDiagnostics 不消費 parser warning。
const WarnCompoundAssign = "W_COMPOUND_ASSIGN"

// compoundAssignOps 把五個「算術複合賦算」token 映射回其二元運算符字面量。
// 這五個運算符（`+=` / `-=` / `*=` / `/=` / `%=`）已廢棄：統一 option 規則下
// `a + 1` 的型別是 `?i64`，`a += 1` 的語義就是「把 option 解包後賦值、失敗就上拋」，
// 與 `a ?= a + 1` 完全等價，故直接降糖過去。位元複合賦算（`&=` / `|=` / `<<=` …）
// 不在這張表裡：它們不產生 option，維持原樣（parser 本就不支援，仍是 parse error）。
var compoundAssignOps = map[lexer.TokenType]string{
	lexer.ADD_ASSIGN: "+",
	lexer.SUB_ASSIGN: "-",
	lexer.MUL_ASSIGN: "*",
	lexer.QUO_ASSIGN: "/",
	lexer.MOD_ASSIGN: "%",
}

// parseCompoundAssignStatement 解析已廢棄的 `a += 1` 一族（currentToken = IDENT，
// peekToken = 複合賦算 token），一律先降糖成 `a ?= a + 1`：
//
//   - 語義：UnwrapAssignStatement，與手寫 `?=` 同一條 lowering / codegen 路徑；
//   - 診斷：DeprecatedOp 記下原運算符，**等所屬函式解析完**才定案發言
//     （見 flushCompoundAssigns）—— 所在函式有 option 結果參數才是合法的上拋，
//     沒有就只能由用戶自己寫 match；
//   - 自動修復：no fmt 渲染 surface AST，輸出的正是重寫後的 `a ?= a + 1`
//     （僅在合法的那條路上；另一條路是 parse ERROR，fmt 整份不動）。
//
// 只支援識別字 LHS。`a[i] += 1` / `d.f += 1` 會重複求值下標（且下標自己現在就是
// option），不給它開降糖後門，維持原來的 parse error。
func (p *Parser) parseCompoundAssignStatement() Statement {
	// currentToken = IDENT (variable name), peekToken = compound assign token
	nameTok := p.currentToken
	opTok := p.peekToken
	op := compoundAssignOps[opTok.Type]
	p.nextToken() // skip IDENT → current = compound op
	p.nextToken() // skip compound op → current = start of expr

	p.ctx.push(CTX_EXPR)
	val := p.parseExpression(LOWEST)
	p.ctx.pop()

	if val == nil {
		return nil
	}

	stmt := &UnwrapAssignStatement{
		Token: opTok,
		Name:  &Identifier{Token: nameTok, Value: nameTok.Literal},
		Value: &InfixExpression{
			Token:    opTok,
			Operator: op,
			Left:     &Identifier{Token: nameTok, Value: nameTok.Literal},
			Right:    val,
		},
		DeprecatedOp: opTok.Literal,
	}
	// 先掛在 pending 上：警告還是錯誤、文案怎麼寫，取決於所屬函式的結果型別，
	// 而那要等函式定義（含結果參數）解析完才知道。
	p.pendingCompoundAssigns = append(p.pendingCompoundAssigns, stmt)
	return stmt
}

// flushCompoundAssigns 對「剛解析完的函式主體」收集到的複合賦算語句逐條定案：
//
//   - def 有 option 型別的結果參數 → 降糖成的 `a ?= a + 1` 合法（失敗即上拋），
//     發棄用 WARNING（W_COMPOUND_ASSIGN）；
//   - 否則 → **不代為降糖**：非 ok 分支怎麼處理（保留原值？歸零？記日誌？）只能
//     用戶自己決定，編譯器不能替她選。發 ERROR，並把兩種可寫法都印出來。
//
// def 為 nil 表示函式外的頂層程式碼（同樣沒有 option 結果可上拋）。
// 以 save/restore 包住每個函式主體的解析來保證歸屬正確（見 decl.go）。
func (p *Parser) flushCompoundAssigns(def *FunctionDefinition) {
	pending := p.pendingCompoundAssigns
	p.pendingCompoundAssigns = nil
	if len(pending) == 0 {
		return
	}

	hasOptionResult := false
	if def != nil {
		for _, res := range def.Results {
			if res != nil && res.Type != nil && ty.IsOptionRaw(typeString(res.Type)) {
				hasOptionResult = true
				break
			}
		}
	}

	for _, uas := range pending {
		target, op, rhs, ok := uas.CompoundParts()
		if !ok {
			continue
		}
		pos := lexer.Position{Line: uas.Token.Line, Column: uas.Token.Column}
		if uas.Name != nil {
			pos = lexer.Position{Line: uas.Name.Token.Line, Column: uas.Name.Token.Column}
		}
		if hasOptionResult {
			p.saveWarningWithCodefFix(WarnCompoundAssign, "mlm7xpcj",
				[]DiagnosticFix{{
					Description: fmt.Sprintf("rewrite as `%s ?= %s %s %s`", target, target, op, rhs),
				}},
				"line %d, column %d: `%s %s= %s` is deprecated; the enclosing function has an option result, so `no fmt` rewrites it to `?=` form on save (the right-hand side of a compound assignment is now `?T` and goes through `?=` to unwrap or propagate it)",
				pos.Line, pos.Column, target, op, rhs)
			continue
		}
		p.saveErrorfFix("985exavg",
			[]DiagnosticFix{{
				Description: fmt.Sprintf("rewrite as `%s %s %s: { ok -> %s = it, -> }`, or make the result parameter `?T` and write `%s ?= %s %s %s`", target, op, rhs, target, target, target, op, rhs),
			}},
			"line %d, column %d: `%s %s= %s` is deprecated and the enclosing function has no option result, so the failure cannot be propagated: rewrite it as `%s %s %s: { ok -> %s = it, -> }` (what the non-ok arm does is up to you), or make the result parameter `?T` and write `%s ?= %s %s %s`",
			pos.Line, pos.Column, target, op, rhs,
			target, op, rhs, target,
			target, target, op, rhs)
	}
}

func (p *Parser) parseUnwrapAssignStatement() Statement {
	// Two surface forms:
	//   currentToken = IDENT, peekToken = QUESTION_ASSIGN   → `v ?= expr`
	//   currentToken = QUESTION_ASSIGN                     → `?= expr` (bare)
	var name *Identifier
	var tok lexer.Token
	if p.currentToken.Type == lexer.QUESTION_ASSIGN {
		tok = p.currentToken
		p.nextToken() // skip ?= → current = start of expr
	} else {
		// currentToken = IDENT (variable name), peekToken = QUESTION_ASSIGN (?=)
		nameTok := p.currentToken
		p.warnReservedWordAsIdentifier(nameTok)
		p.nextToken() // skip IDENT → current = ?=
		tok = p.currentToken
		p.nextToken() // skip ?= → current = start of expr
		name = &Identifier{Token: nameTok, Value: nameTok.Literal}
	}

	p.ctx.push(CTX_EXPR)
	val := p.parseExpression(LOWEST)
	p.ctx.pop()

	if val == nil {
		return nil
	}

	// `a ?= value ?? 0` 在类型上非法：?? 已同时兜底 nil 与 err，结果是无错误的普通值，
	// ?= 没有可传播的错误。相比之下 `a ?= value ? 0` 合法：? 只补 nil、err 保留。
	if ce := unwrapCoalesceExpr(val); ce != nil && ce.Operator == "??" {
		p.saveErrorf("c0nlc002",
			"line %d, column %d: `?=` cannot be applied to `??` — `%s` already handles both nil and err and yields a plain value with no error to propagate; use `=` instead (or `?` if you want to keep err)",
			tok.Line, tok.Column, exprToString(val))
		// 不再产生 ?= 語句，避免降糖期再報一條多餘的 5l952ztl。
		return &EmptyStatement{Token: tok}
	}

	// 裸形態 `?= expr` 只接受「本身可失敗的表達式」（下標讀寫 `a[i]`、
	// 會溢出的算術 `x + 1` 等），不接受直接函數呼叫 `?= f()`：
	// 呼叫本身不會失敗——即使 f 回傳 nil/err，那也是它的正常返回值，
	// 不是這次求值出錯。裸 `?=` 若吃掉回傳的 option 並上拋、同時丟棄
	// 成功載荷，讀起來像「f() 拋錯了」，與語言語義衝突。要傳播回傳的
	// option 請綁定目標 `x ?= f()`，或顯式 match。
	if name == nil {
		if call := bareUnwrapCallOperand(val); call != nil {
			p.saveErrorAt("barcal01", tok.Line, tok.Column,
				"bare `?=` cannot take a call expression `%s`: a call returns a value (an option return is a normal value, not a failure) — bind it (`x ?= ...`) or match it explicitly",
				exprToString(val))
		}
	}

	return &UnwrapAssignStatement{
		Token: tok,
		Name:  name,
		Value: val,
	}
}

// bareUnwrapCallOperand 回傳裸 `?= expr` 的右值若本質上是呼叫時的 CallExpression
// （穿透括號 GroupedExpression），否則 nil。供 parseUnwrapAssignStatement 拒絕
// `?= f()` / `?= (f())` / `?= obj.m()` 這類歧義寫法。
func bareUnwrapCallOperand(e Expression) *CallExpression {
	for {
		g, ok := e.(*GroupedExpression)
		if !ok {
			break
		}
		e = g.Expression
	}
	if call, ok := e.(*CallExpression); ok {
		return call
	}
	return nil
}

func (p *Parser) parseLetStatement() Statement {
	// 保存当前令牌，用于变量名
	var nameToken lexer.Token
	var letIsOption bool
	var optToken lexer.Token // 透過 ? 前綴進入時記錄 `?` 令牌，供 NullableType 定位
	if p.currentToken.Type == lexer.QUESTION {
		// 可空类型的情况，使用前一个令牌作为变量名
		nameToken = p.prevToken
		letIsOption = true // entered via ? prefix (e.g. a ?[]i64 = nil)
		optToken = p.currentToken
	} else {
		// 普通情况，使用当前令牌作为变量名
		nameToken = p.currentToken
	}

	p.warnReservedWordAsIdentifier(nameToken)

	stmt := &LetStatement{Token: nameToken}

	// 直接使用当前的 IDENT 令牌作为变量名
	stmt.Name = &Identifier{
		Token: nameToken,
		Value: nameToken.Literal,
	}

	// 通道型別: ch chan[i64]。`chan` 是宣告位置上唯一帶方括號的**前置**型別
	// （`[]T` / `[K]V` 的方括號緊跟變數名，這裡緊跟 `chan`），因此必須在
	// 下方的切片/陣列分支之前處理，否則 `chan` 會被猜成裸型別名，留下
	// `[` 給賦值解析器，報出「expected assignment operator, got LBRACKET」。
	if p.peekToken.Type == lexer.CHAN {
		p.nextToken() // 名字 -> chan
		ct, ok := p.parseTypeExpression()
		if !ok {
			return nil
		}
		stmt.Type = ct
	}

	// 陣列/切片型別: a [3] / a [3]u16 / v []u8
	if p.peekToken.Type == lexer.LBRACKET {
		bracketToken := p.peekToken
		p.nextToken() // skip [ → current = LBRACKET
		p.nextToken() // consume [ → current = first content token

		// Check for map type: [K]V where K is a builtin or registered type name
		if p.currentToken.Type == lexer.IDENT && p.peekToken.Type == lexer.RBRACKET &&
			(isBuiltinTypeName(p.currentToken.Literal) || p.isRegisteredTypeName(p.currentToken.Literal)) {
			keyName := p.currentToken.Literal
			keyTok := p.currentToken
			p.nextToken() // skip K → current = ]
			p.nextToken() // skip ] → current = V
			// Value type can itself be a complex type (e.g. [str][]str, [str][N]byte)
			valType, ok := p.parseTypeExpression()
			if ok {
				stmt.Type = &MapType{
					Token: bracketToken,
					Key:   &NamedType{Token: keyTok, Value: keyName},
					Value: valType,
				}
			} else {
				// Fallback: treat as NamedType if parseTypeExpression fails
				if p.currentToken.Type == lexer.IDENT {
					valName := p.currentToken.Literal
					valTok := p.currentToken
					p.nextToken()
					stmt.Type = &MapType{
						Token: bracketToken,
						Key:   &NamedType{Token: keyTok, Value: keyName},
						Value: &NamedType{Token: valTok, Value: valName},
					}
				}
			}
		} else {
			hasSize := false
			var sizeExpr Expression
			if p.currentToken.Type == lexer.QUESTION {
				// [?] — infer array size from literal
				hasSize = true
				// Size stays nil (nil means inferred)
				p.nextToken() // skip ? → current = ]
			} else if p.currentToken.Type != lexer.RBRACKET {
				// Parse expression for array size (e.g., 160+16, n*2, 3, etc.)
				sizeExpr = p.parseExpression(LOWEST)
				hasSize = true
				// Advance past the last token of the expression to reach ]
				if p.currentToken.Type != lexer.RBRACKET {
					p.nextToken()
				}
			}
			// ] 關閉（無 INT 時 current 已是 ]）
			if p.currentToken.Type == lexer.RBRACKET {
				p.nextToken()
				// 可選元素型別: [3]u16 或 []u8
				//
				// 走 parseTypeExpression 而不是手搓 NamedType：元素型別同樣可以是
				// **模組限定名**（`[]ipc.ep`、`[4]net.conn`）。舊寫法只吃單個 IDENT，
				// 於是 `eps []ipc.ep = with-cap(2)` 在 `ipc` 之後撞上 `.`，被推到
				// 「expected assignment operator」（yh8904fm）—— 症狀看起來像少了
				// `=`，与实际原因无关。參數與結果位置的型別本來就走這個函式，所以
				// 只有宣言語句這一處壞掉，長期沒被發現。
				if p.currentToken.Type == lexer.IDENT {
					if elem, ok := p.parseTypeExpression(); ok {
						if hasSize {
							stmt.Type = &ArrayType{Token: bracketToken, Size: sizeExpr, Elem: elem}
						} else {
							stmt.Type = &SliceType{Token: bracketToken, Elem: elem}
						}
					}
				} else if p.currentToken.Type == lexer.LBRACKET {
					// Nested array type: [N][M]T — recursively parse element type
					elemType, ok := p.parseTypeExpression()
					if ok {
						if hasSize {
							stmt.Type = &ArrayType{Token: bracketToken, Size: sizeExpr, Elem: elemType}
						} else {
							stmt.Type = &SliceType{Token: bracketToken, Elem: elemType}
						}
					}
				} else if p.currentToken.Type == lexer.QUESTION {
					// 可選元素型別: []?T 或 [N]?T（如 `a []?str = [ok('x')]`）。
					//
					// 這個分支必須在下方「省略元素型別」的兜底之前：`?` 不是 IDENT
					// 也不是 LBRACKET，過去直接落進兜底，被偽造成
					// `[]i64`（Elem.IsInferred=true）。後果是使用者寫下的 `?str`
					// 被靜默丟棄——AST 型別是 `[]i64`，語義副表也是，於是
					// `a[i]: { ok -> it = 'z' }` 的元素寫回變成 str → i64 的
					// index-store（"no conversion exists"），而 `no fmt` 因為
					// IsInferred 把整個標註刪掉、印成 `a = []`。兩者都是同一個
					// 「?T 元素型別被吞掉」的根因，故在此補齊解析。
					qTok := p.currentToken
					p.nextToken() // skip ? → 內層型別起點
					if inner, ok := p.parseTypeExpression(); ok {
						elem := &NullableType{Token: qTok, Type: inner}
						if hasSize {
							stmt.Type = &ArrayType{Token: bracketToken, Size: sizeExpr, Elem: elem}
						} else {
							stmt.Type = &SliceType{Token: bracketToken, Elem: elem}
						}
					}
				} else {
					if hasSize {
						// 源碼顯式寫了 `[N]`（只是省略元素型別）：整個陣列型別
						// 不算「推斷」，formatter 必須印回 `[N]`；只有被補成
						// i64 的元素型別標 IsInferred，formatter 才不會多印
						// `i64`。否則 `a [3] = [1,2,3]` 會被格式化成
						// `a = [1,2,3]`，把定長陣列悄悄降級為切片（語意改變）。
						stmt.Type = &ArrayType{
							Token:      bracketToken,
							Size:       sizeExpr,
							Elem:       &NamedType{Token: bracketToken, Value: "i64", IsInferred: true},
							IsInferred: false,
						}
					} else {
						stmt.Type = &SliceType{
							Token:      bracketToken,
							Elem:       &NamedType{Token: bracketToken, Value: "i64", IsInferred: true},
							IsInferred: true,
						}
					}
				}
			}
		}
	}

	// 若透過 ? 前綴進入（如 a ?[]i64 = nil）且已解析出陣列/切片/map 型別，
	// 將其包裹為 NullableType，使型別為 ?[]i64 而非 []i64。
	if letIsOption && stmt.Type != nil {
		if _, isNullable := stmt.Type.(*NullableType); !isNullable {
			// Token 必須落在 `?`（型別註解起點），而非變數名 nameToken。
			// NullableType.Pos() 由 Token 決定，冗餘型別標註移除（checker 報告、
			// findRedundantTypeNode、computeRedundantTypeRemoval）全部以 Type.Pos()
			// 為掃描原點；若指向 nameToken，`p ?[]i64 = o` 會把變數名 `p` 當成標註
			// 起點而誤刪名字。與 buildType 的 `?T` 分支（Token=型別令牌）保持一致。
			tok := optToken
			if tok.Type != lexer.QUESTION {
				tok = nameToken
			}
			stmt.Type = &NullableType{Token: tok, Type: stmt.Type}
		}
	}

	// If variable name matches a builtin type name (e.g. i64 i64, i8 i8 = 3),
	// only set the implicit type when there is NO explicit type annotation
	// following (i.e. peek/current is not an IDENT type). This allows
	// `i64 i64` (redundant explicit annotation) and `i8 i8 = 3` to parse
	// correctly — the second IDENT is consumed as a type annotation below.
	if stmt.Type == nil &&
		p.peekToken.Type != lexer.IDENT &&
		p.currentToken.Type != lexer.IDENT &&
		slices.Contains([]string{"byte", "bool", "char", "str", "i8", "i16", "i32", "i64", "i128", "u8", "u16", "u32", "u64", "u128", "f32", "f64"}, stmt.Name.Value) {
		stmt.Type = &NamedType{
			Token: nameToken,
			Value: nameToken.Literal,
		}
	}

	// 检查是否是可空类型
	if p.currentToken.Type == lexer.QUESTION {
		letIsOption = true
		p.nextToken() // 跳过 ?
	} else if p.peekToken.Type == lexer.QUESTION {
		p.nextToken() // 跳过 ?
		if p.peekToken.Type == lexer.IDENT {
			letIsOption = true
		}
	}

	// 解析类型（支援 current 或 peek 為型別）
	typeToken := p.peekToken
	if typeToken.Type != lexer.IDENT && p.currentToken.Type == lexer.IDENT {
		typeToken = p.currentToken
	}
	// 如果當前已經是 =，則 peek 的 IDENT 是值（表達式）而不是型別
	// 例如: a = bigint{}  -> 這裡 bigint 是結構體字面量的型別名，不是型別註記
	// 而: a bigint       -> 這裡 bigint 是型別註記
	// 例外: a ?i64 = 42 — currentToken 為 i64，peekToken 為 =；typeToken 已設為 currentToken
	//      僅在 option（?type）解析路徑下允許此繞過，避免 `n = value` 把變數名 n 誤當型別
	if typeToken.Type == lexer.IDENT && stmt.Type == nil && (p.peekToken.Type != lexer.ASSIGN || (letIsOption && typeToken == p.currentToken)) {
		typeName := typeToken.Literal
		// Advance to the type token position
		if typeToken == p.peekToken {
			p.nextToken() // now p.currentToken = type token
		}
		// Advance past the type IDENT to check for dotted/qualified names
		p.nextToken()
		// Support dotted/qualified type names: tls.conn, sql.result, etc.
		for p.currentToken.Type == lexer.DOT {
			typeName += "."
			p.nextToken() // skip DOT
			if p.currentToken.Type == lexer.IDENT {
				typeName += p.currentToken.Literal
				p.nextToken() // skip IDENT part
			}
		}
		if typeName == "actor" && p.currentToken.Type == lexer.LBRACKET {
			// `actor[T]` 随 Actor 模型删除（2026-12-10）：宣告语句先累積型別名，
			// 這裡 currentToken 已在 `[` 上，吞掉整段并给专属诊断。
			p.errorf(typeToken, "actgone1", "E_ACTOR_TYPE_GONE",
				"'actor[T]' is gone with the Actor model: endpoints travel through 'ipc', tasks are started with 'pr' / 'co'")
			p.skipBracketedTail()
			return nil
		}
		if letIsOption {
			typeName = "?" + typeName
		}
		stmt.Type = buildType(typeName, typeToken)
	}

	// 解析赋值运算符
	if p.currentToken.Type == lexer.ASSIGN {
		// 陣列/切片註記後 current 已是 =，common push 會推進到值
	} else if p.currentToken.Type == lexer.NEWLINE || p.peekToken.Type == lexer.NEWLINE ||
		p.currentToken.Type == lexer.RBRACE || p.currentToken.Type == lexer.EOF {
		// 只有型別宣告，無賦值，直接返回
		if p.currentToken.Type == lexer.IDENT {
			p.nextToken()
		}
		if stmt.Type != nil {
			p.synthesizeChanInit(stmt, nameToken)
			p.setVarType(stmt.Name.Value, typeString(stmt.Type))
		}
		return stmt
	} else if p.peekToken.Type != lexer.ASSIGN {
		p.saveErrorfFix("yh8904fm", []DiagnosticFix{{
			Description: "use '=' to assign the value to the variable",
		}}, "line %d, column %d: expected assignment operator, got %s instead",
			p.currentToken.Line, p.currentToken.Column, p.peekToken.Type.String())
		return nil
	} else {
		p.nextToken() // 跳过 ASSIGN 令牌
	}

	p.nextToken()

	p.ctx.push(CTX_EXPR)
	// 若變數無顯式型別註記但已宣告過（如函數輸出參數 out），
	// 從 varDeclTypes 推斷型別。若為 map 型別 [K]V 且 RHS 是 { ... }，
	// 走 parseMapLiteral 路徑。
	if stmt.Type == nil && p.currentToken.Type == lexer.LBRACE {
		if varType, ok := p.sem.VarTypes[stmt.Name.Value]; ok {
			if mt := parseMapTypeString(varType.Raw(), nameToken); mt != nil {
				// 源碼未顯式標注型別（僅靠 VarTypes 推斷以正確解析 map 字面量）：
				// 標記為推斷，formatter 不會多渲染 `[K]V`，冗餘檢查也不會誤刪名字。
				stmt.Type = markInferred(mt)
			}
		}
	}
	if mt, isMap := stmt.Type.(*MapType); isMap && p.currentToken.Type == lexer.LBRACE {
		stmt.Value = p.parseMapLiteral(mt)
	} else {
		stmt.Value = p.parseExpression(LOWEST)
	}
	// `x = co f()` — `co` 不是值，賦值右側沒有東西可綁。atStatementStart 在
	// 同一行時已經攔下，這裡補的是「co 在下一行」的寫法（`x =\n    co f()`）。
	if co, ok := stmt.Value.(*CoExpression); ok {
		if co.IsThread {
			p.errorf(co.Token, "thnostmt", "E_CO_NOT_STATEMENT",
				"'th' spawns a procedure and produces no value; it must stand alone as a statement")
		} else {
			p.errorf(co.Token, "c0nostmt", "E_CO_NOT_STATEMENT",
				"'co' spawns a procedure and produces no value; it must stand alone as a statement")
		}
	}
	p.ctx.pop()

	// `x = A -> B -> V` — the WHOLE pipeline is the assignment's value, and the
	// pipeline's result is its trailing value expression. It is NOT
	// `(x = A) -> B -> V`, which is what used to happen (the `=` was parsed as
	// its own node and the arrows became a following standalone if-then, so
	// `x` ended up holding the first node instead of the last one).
	//
	// The chain is built exactly like parseExpressionStatement's standalone
	// if-then: `A -> B -> V` nests as `if A { if B { V } }`, so every node must
	// succeed for V to be produced. The one difference is RTStandalone, which
	// is deliberately NOT set here — this if-then is a VALUE, not a statement.
	// RTPipelineValue is set instead so the formatter round-trips the `->`
	// syntax back out; without it the generic IfExpression printer would emit
	// `cond: { body }`, which re-parses as a match-as-value and silently
	// changes the meaning of the code.
	if stmt.Value != nil && p.currentToken.Type == lexer.RARROW &&
		!p.ctx.contains(CTX_MATCH_ARM) && !p.ctx.contains(CTX_FOR_COND) {
		p.nextToken() // skip ->
		conseq := p.parseStandaloneBody(nameToken)
		conseq = p.wrapStandaloneChain(nameToken, conseq)
		var alt *BlockStatement
		if p.currentToken.Type == lexer.RARROW && p.prevToken.Type != lexer.NEWLINE {
			p.nextToken() // skip ->
			alt = p.parseStandaloneBody(nameToken)
			alt = p.wrapStandaloneChain(nameToken, alt)
		}
		stmt.Value = &IfExpression{
			Token:       nameToken,
			Condition:   stmt.Value,
			Consequence: conseq,
			Alternative: alt,
		}
		p.fmtTrivia.SetRTFlag(stmt.Value.(*IfExpression), RTPipelineValue)
	}

	if stmt.Value == nil {
		if stmt.Type != nil {
			typeStr := typeString(stmt.Type)

			// 使用默认值
			switch typeStr {
			case "i8", "i16", "i32", "i64", "i128", "u8", "u16", "u32", "u64", "u128", "byte":
				stmt.Value = &Identifier{
					Token: nameToken,
					Value: "0",
				}

			case "f32", "f64":
				stmt.Value = &Identifier{
					Token: nameToken,
					Value: "0.0",
				}

			case "str":
				stmt.Value = &Identifier{
					Token: nameToken,
					Value: "",
				}

			case "bool":
				stmt.Value = &Identifier{
					Token: nameToken,
					Value: "false",
				}

			case "char":
				// 零值 char：直接產生 CharLiteral（NUL 碼點），不再透過
				// 單字元 Identifier 騙過下方的 char 折疊邏輯——那條折疊曾經
				// 把 `cc char = <單字元變數>` 誤改寫成以變數名建字面值。
				stmt.Value = &CharLiteral{
					Token: nameToken,
					Value: "\x00",
				}

			default:

			}

		} else {
			// Only report "expected expression" if no error was already reported
			// (e.g. ILLEGAL token from lexer already reported its own error).
			if len(p.reportedIllegal) == 0 {
				p.saveErrorf("3ei0a0o0", "line %d, column %d: expected expression, got nil instead",
					p.currentToken.Line, p.currentToken.Column)
			}
			return nil
		}
	}

	// char 类型：将单字符 StringLiteral 转换为 CharLiteral。
	// 只折疊字面量（`cc char = "A"`）；裸 Identifier（`cc char = n`）是變數
	// 參照，必須保留為 Identifier 讓型別檢查與 codegen 按值處理，絕不能拿
	// 變數名去建 CharLiteral（那會把 `n=65; cc char = n` 誤算成 110='n'）。
	if stmt.Type != nil {
		typeStr := typeString(stmt.Type)
		if typeStr == "char" {
			if str, ok := stmt.Value.(*StringLiteral); ok && len([]rune(str.Value)) == 1 {
				stmt.Value = &CharLiteral{
					Token: str.Token,
					Value: str.Value,
				}
			}
		}
	}

	// 数组上下文：将 [1, 2, 3]（SliceLiteral）转为 ArrayLiteral
	if at, ok := stmt.Type.(*ArrayType); ok {
		if at.Size == nil {
			// [?] — infer size from literal
			if slice, ok := stmt.Value.(*SliceLiteral); ok {
				size := int64(len(slice.Elements))
				stmt.Value = &ArrayLiteral{
					Token:           slice.Token,
					Size:            &IntegerLiteral{Token: slice.Token, Value: size, Raw: "?"},
					Elements:        slice.Elements,
					WasSliceLiteral: true,
				}
			}
		} else if intLit, ok := at.Size.(*IntegerLiteral); ok && intLit.Value > 0 {
			if slice, ok := stmt.Value.(*SliceLiteral); ok {
				stmt.Value = &ArrayLiteral{
					Token:           slice.Token,
					Size:            &IntegerLiteral{Token: slice.Token, Value: intLit.Value, Raw: intLit.Raw},
					Elements:        slice.Elements,
					WasSliceLiteral: true,
				}
			}
		}
	}

	// 通道宣告即分配：`ch chan[i64]` 等價於 `ch chan[i64] = with-cap(0)`。
	// 少了這一步裸宣告只得到零值（null 句柄），隨後的 `ch <- v` 會中止進程。
	// 只有「宣告型別是通道且沒有初始值」這一種情況合成，顯式初始化的
	// `ch chan[i64] = with-cap(8)` 原樣保留。
	p.synthesizeChanInit(stmt, nameToken)

	// 記錄變數宣告型別供後續 match 完整性檢查使用
	if stmt.Type != nil {
		p.setVarType(stmt.Name.Value, typeString(stmt.Type))
	}

	if stmt.Type == nil {
		switch v := stmt.Value.(type) {
		case *IntegerLiteral:
			// 十六進位字面量（0xNN）的推斷寬度必須跟字面量真實取值走，不能
			// 無腦壓成 byte：一個寬常數（如 sha256/hmac/hkdf 裡的
			// 0x428a2f98）一旦被記成 i8，後續變數雖按字面量真實寬度存進
			// i64 全域槽，codegen 卻按 i8 讀取 → load 寬度不符 / 結果錯位，
			// 且在 `& 0xFFFFFFFF` 這類遮罩的 store 路徑對結果調
			// wrapIntToStorage（假定輸入是 i64）直接 IR 驗證崩潰（'%cN'
			// defined with type 'i8' but expected 'i64'）。MIR 把所有整數
			// 存在 i64 槽，所以「塞得進單 byte 才給 byte，否則給 i64」既
			// 保留 0xFF 這類 byte/char 既有語境（含下方 [0x50,0x4b,...] →
			// []byte 的簽名陣列推斷），又避免把多 byte 常數壓窄而破壞 crypto
			// 等依賴寬位模式的正整數演算法。
			inferredType := ValueTypeInt64.String()
			raw := v.Token.Literal
			if len(raw) > 2 && raw[0] == '0' && (raw[1] == 'x' || raw[1] == 'X') {
				if val, err := strconv.ParseUint(raw[2:], 16, 64); err == nil && val <= 0xFF {
					inferredType = ValueTypeByte.String()
				}
			}
			stmt.Type = &NamedType{
				Token:      nameToken,
				Value:      inferredType,
				IsInferred: true,
			}

		case *FloatLiteral:
			stmt.Type = &NamedType{
				Token:      nameToken,
				Value:      ValueTypeFloat64.String(),
				IsInferred: true,
			}

		case *StringLiteral:
			stmt.Type = &NamedType{
				Token:      nameToken,
				Value:      ValueTypeString.String(),
				IsInferred: true,
			}

		case *BooleanLiteral:
			stmt.Type = &NamedType{
				Token:      nameToken,
				Value:      ValueTypeBool.String(),
				IsInferred: true,
			}

		case *CharLiteral:
			stmt.Type = &NamedType{
				Token:      nameToken,
				Value:      ValueTypeChar.String(),
				IsInferred: true,
			}
			stmt.Value = &CharLiteral{
				Token: v.Token,
				Value: v.Value,
			}

		case *CoalesceExpression:
			// `x = opt ?? fallback` 的結果是裸 T；`x = opt ? fallback` 仍是 ?T。
			// 这里必须登记 x 的型别：否则后续 `x + 1` 的 inferOptionArith 查不到
			// x 的型别，退化成 plain 算术，再 `??` 就恒走兜底臂（slider 等）。
			lt := p.coalesceExprType(p.curFuncName, v.Left)
			if v.Operator == "??" {
				if ty.IsOptionRaw(lt) {
					if base := ty.StripOptionRaw(lt); base != "" {
						stmt.Type = markInferred(buildType(base, nameToken))
					}
				} else if rt := p.coalesceExprType(p.curFuncName, v.Right); rt != "" && !ty.IsOptionRaw(rt) {
					stmt.Type = markInferred(buildType(rt, nameToken))
				}
			} else {
				if ty.IsOptionRaw(lt) {
					stmt.Type = markInferred(buildType(lt, nameToken))
				} else if rt := p.coalesceExprType(p.curFuncName, v.Right); rt != "" && !ty.IsOptionRaw(rt) {
					stmt.Type = markInferred(buildType("?"+rt, nameToken))
				}
			}

		case *Identifier:
			// `x = y`（RHS 為識別符）：把 y 的已知型別傳播給 x。這是賦值鏈型別
			// 傳遞的一環 —— 例如 dec-valid 的 `i = 0`（i64）→ `j = i`；若 j 不
			// 登記型別，後續 `p-opt = j + 1` 的 signedIntOperandType 就查不到 j，
			// inferOptionArith 保守跳過，p-opt 退成 plain i64，ok arm 永不命中
			// （科學記數 1e3 被誤判 invalid）。
			//
			// 僅傳播有號整數（含 ?T）：這是 inferOptionArith 合成 ?T 唯一需要的
			// 型別類；刻意不碰 slice/struct/map 等聚合型別，避免改變 `x = y` 的
			// 拷貝／引用語意。僅在 LHS 尚無型別時登記（與 *IndexExpression 分支
			// 同口徑），不覆蓋既有的顯式型別。
			if t, ok := p.sem.FuncVarType(p.curFuncName, v.Value); ok {
				base := t
				if strings.HasPrefix(base, "?") {
					base = base[1:]
				}
				switch base {
				case "int", "i8", "i16", "i32", "i64":
					if existing, ok := p.sem.FuncVarType(p.curFuncName, stmt.Name.Value); !ok || existing == "" {
						stmt.Type = markInferred(buildType(t, nameToken))
						p.setVarType(stmt.Name.Value, t)
					}
				}
			}

		case *SliceLiteral:
			// An empty literal has no element type of its own. When it rebinds an
			// existing slice, inherit that binding's contextual type instead of
			// defaulting to []i64 and retyping earlier receiver uses in HIR/MIR.
			if len(v.Elements) == 0 {
				if existing, ok := p.funcVarType(p.curFuncName, stmt.Name.Value); ok && existing != "" {
					if existingType := tyPool.Parse(existing); existingType != nil && existingType.Kind == ty.Slice {
						stmt.Type = markInferred(buildType(existing, nameToken))
						break
					}
				}
			}
			// 从元素推断切片类型
			elemValue := "i64"
			if len(v.Elements) > 0 {
				elemValue = inferLiteralElemTypeName(v.Elements[0])
			}
			stmt.Type = markInferred(&SliceType{
				Token: nameToken,
				Elem:  buildType(elemValue, nameToken),
			})
			// 同时登记到语义表，使 `parts = [..]; parts[i]: { ok-> }` 这类
			// 索引主体 option-match 能被 isSafeIndexBase / inferIndexElemType
			// 识别为 slice 基底、归一化为安全索引（%option）。stmt.Type 已为
			// SliceType（codegen 据此産 []elem），此处仅补充匹配查询所需的型别表。
			p.setVarType(stmt.Name.Value, "[]"+elemValue)

		case *SliceExpression:
			// 切片表達式總是走 clone 路徑（generateSliceViewAssignment needClone=true），
			// 不再推斷 SliceType。型別由 varLLVMType 從 RHS 推導（%vec 或 %str-long）。

		case *IndexExpression:
			// 陣列/切片索引：lines[i] → ?元素型別（D11：索引讀取恆為 ?T，越界
			// 即 nil）。從 receiver 的 varType 推導元素型別；僅在變數首次宣告時
			// 推導，不覆蓋已有的顯式型別（如 ct i64 = buf[0] 不應被覆蓋）。
			//
			// 這裡必須帶 `?`：此分支只在基底命中全局 VarTypes 時觸發，也就是
			// **頂層語句**（函式內基底在 FuncVarTypes，分支跳過，由 lowering 的
			// synthesizeNullableType 補 ?elem）。若只標 inferred plain elem，
			// HIR 的 KLet 型別會取 s.Type（plain）而非 InferredType（?elem），
			// 後續 `v: { ok/nil/err }` 被降成值比較（元素 0 恰好 `v === nil` →
			// 假性 nil，noterm 復現 04）。
			if leftIdent, ok := v.Left.(*Identifier); ok {
				if recvType, ok := p.sem.VarTypes[leftIdent.Value]; ok {
					// 元素型別直接取自結構：切片、陣列、map 的 Elem 就是最外層括號之後
					// 的那段拼寫，不必再掃 `]` 的位置，也不會被巢狀括號干擾。
					elemType := ""
					switch recvType.Kind {
					case ty.Slice, ty.Array, ty.Map:
						if recvType.Elem != nil {
							elemType = recvType.Elem.Raw()
						}
					}
					if elemType != "" {
						// 僅在變數尚未有型別時設定（避免覆蓋已有的顯式型別如 i64）
						if existing, ok := p.sem.FuncVarType(p.curFuncName, stmt.Name.Value); !ok || existing == "" {
							stmt.Type = markInferred(buildType("?"+elemType, nameToken))
							p.setVarType(stmt.Name.Value, "?"+elemType)
						}
					}
				}
			}

		case *ArrayLiteral:
			// 从元素推断数组字面量元素型别并登记到语义表，使
			// `parts = ['a','b']; parts[i]: { ok-> ... }` 这类索引主体
			// option-match 能被 isSafeIndexBase / inferIndexElemType 识别为
			// arr/vec/slice 基底，从而归一化为安全索引（%option），走正确的
			// 识别符 option-match 路径（it 绑 payload、== ok/nil/err 走 tag 比较）。
			// 仅登记型别表、不改 stmt.Type：codegen 仍从 ArrayLiteral RHS 推導
			// []elem（与下方登记一致，见 tohir.go KArrayLit）。
			elemValue := "i64"
			if len(v.Elements) > 0 {
				elemValue = inferLiteralElemTypeName(v.Elements[0])
			}
			p.setVarType(stmt.Name.Value, "[]"+elemValue)
		case *StructLiteral:
			// Struct literal: record struct type in varDeclTypes so that
			// resolveReceiverType can resolve method calls on this variable
			// (e.g. srv = https-server{} → srv.accept() needs varDeclTypes["srv"]).
			if _, exists := p.sem.VarTypes[stmt.Name.Value]; !exists {
				p.setVarType(stmt.Name.Value, v.Type)
			}

		case *InfixExpression:
			// 運算符重載派發的「型別推斷」分支：對 `c = a + b`（其中 a 的
			// 靜態型別定義了 `_add` 等），把 c 的型別推斷為該方法的回傳型別
			// （payload T，去掉 `?`）。此處**只推斷型別、不改寫 AST 節點**——
			// 結構重寫 `a + b → a._add(b)` 發生在 build 路徑的 lowering walk，
			// 故 fmt / LSP 看到的仍是 `a + b`，格式化源碼不受影響。
			if t := p.OperatorOverloadReturnType(v); t != "" {
				if existing, ok := p.sem.FuncVarType(p.curFuncName, stmt.Name.Value); !ok || existing == "" {
					stmt.Type = markInferred(buildType(t, nameToken))
					p.setVarType(stmt.Name.Value, t)
				}
			}

		case *CallExpression:
			// 從函數/方法調用推斷返回型別（僅首次宣告，不覆蓋已有型別）
			// 例外：option 型別（?type）必須始終更新，因為 match desugar 依賴它
			// 來為 ok arm 生成正確的 it 型別窄化
			// Use function-scoped DeclaredVars to prevent same-named locals
			// in different functions from interfering with each other.
			isDeclared := p.sem.IsFuncDeclared(p.curFuncName, stmt.Name.Value)
			if !isDeclared {
				if inferred := p.inferTypeFromCallExpr(v); inferred != "" {
					stmt.Type = markInferred(buildType(inferred, nameToken))
					p.setVarType(stmt.Name.Value, inferred)
				}
			} else {
				// 已宣告過，但仍需更新型別以支援 match desugar 和 codegen
				// 對 option 型別（?type）必須始終更新，以支援 match desugar 的型別窄化
				// 對結構體型別也需更新：當同名變數在不同函數中出現時，
				// 全局 DeclaredVars 可能導致 isDeclared 誤判為已宣告，
				// 使結構體型別推斷被跳過，codegen 使用預設 i64 導致類型不匹配。
				if inferred := p.inferTypeFromCallExpr(v); inferred != "" {
					// 運算符重載結果是 `?T`。把 `?T` 重新賦值給
					// **已宣告為 payload T** 的變數（累加器 `c = c._add(…)`）是「消費
					// 位置」，型別表必須保留宣告的 T——覆寫成 `?T` 之後，下一輪 `c * 256`
					// 的接收者查表退化到預設 i64，運算符不再改寫，MIR 產出 bogus
					// `i64._add`（實測 src/std/crypto/chacha20-poly1305.no poly1305 的 `c`）。
					if ty.IsOptionRaw(inferred) && !p.preserveDeclaredPayloadForOperatorAssign(v, stmt.Name.Value) {
						p.setVarType(stmt.Name.Value, inferred)
					} else if !ty.IsOptionRaw(inferred) {
						// 非Option 型別（如結構體）：僅在當前無型別或型別為 i64 時更新
						if existing, ok := p.sem.FuncVarType(p.curFuncName, stmt.Name.Value); !ok || existing == "" || existing == "i64" {
							p.setVarType(stmt.Name.Value, inferred)
							stmt.Type = markInferred(buildType(inferred, nameToken))
						}
					}
				}
			}

		}
	}

	// 補登記：裸標量字面量推斷出的型別（i64/byte/f64/str/bool/char）此前只寫入
	// stmt.Type（IsInferred），卻未進語義表，導致 signedIntOperandType 對推斷
	// 出的有號整數區域變數查不到型別、inferOptionArith 保守跳過 → 統一 option
	// 語義（D1/D6）在沒有顯式型別標註的算術綁定上失效（見 nojq dec-valid 科學
	// 記數分支：j = 1; p-opt = j + 1 的 p-opt 應推為 ?i64 卻被推成 i64，ok arm
	// 永不命中而落到 fallback，1e3 等被誤判 invalid）。此處與上方 pre-switch 區
	// 塊、Slice/Array/Call/Index 分支一致，把（可能為推斷的）stmt.Type 補登記進
	// 語義表，使 FuncVarType 可見。ArrayLiteral/StructLiteral/SliceExpression 分支
	// 不改 stmt.Type，故不會被此處覆寫。
	if stmt.Type != nil {
		// 僅在變數尚未有型別時補登記。字面量推斷出的型別不是用戶意圖：對一個
		// 已宣告的變數（如 `?i64` 參數 `v`）再寫 `v = 1` 時若把型別覆寫成 `i64`，
		// 會讓 `v: { ok -> … }` 的 option 窮盡性檢查失去 option 基底
		// （TestOptionMatchRequiresErr）。與上方 *IndexExpression 分支同口徑。
		if existing, ok := p.sem.FuncVarType(p.curFuncName, stmt.Name.Value); !ok || existing == "" {
			p.setVarType(stmt.Name.Value, typeString(stmt.Type))
		}
	}

	// 記錄已宣告的變數（用於避免重複型別推斷）
	// Also record in per-function scope to prevent cross-function collisions.
	p.sem.DeclaredVars[stmt.Name.Value] = true
	p.sem.SetFuncDeclared(p.curFuncName, stmt.Name.Value)

	return stmt
}

// inferLiteralElemTypeName 從陣列/切片字面量的首元素推斷「元素型別名」。
// 口徑與 SliceLiteral/ArrayLiteral 推斷分支一致：整數按進位制判定
// （0xNN → byte、十進位 → i64），float/str/bool/char 各歸其位；
// 嵌套 SliceLiteral/ArrayLiteral **遞迴展開**（[[1,2],[3,4]] → "[]i64"）。
// 少了遞迴，嵌套字面量會被壓平成一級（[[1,2]] → 元素型別 i64），
// checker 的逐元素檢查把內層 []i64 誤判為與元素型別 i64 不符
// （"cannot assign []i64 value to i64 element in array"）。
func inferLiteralElemTypeName(e Expression) string {
	switch el := e.(type) {
	case *IntegerLiteral:
		raw := el.Token.Literal
		if len(raw) > 2 && raw[0] == '0' && (raw[1] == 'x' || raw[1] == 'X') {
			return ValueTypeByte.String()
		}
		return "i64"
	case *FloatLiteral:
		return "f64"
	case *StringLiteral:
		return "str"
	case *BooleanLiteral:
		return "bool"
	case *CharLiteral:
		return ValueTypeChar.String()
	case *SliceLiteral:
		if len(el.Elements) > 0 {
			return "[]" + inferLiteralElemTypeName(el.Elements[0])
		}
		return "i64"
	case *ArrayLiteral:
		if len(el.Elements) > 0 {
			return "[]" + inferLiteralElemTypeName(el.Elements[0])
		}
		return "i64"
	}
	return "i64"
}

func (p *Parser) parseReturnStatement() Statement {
	stmt := &ReturnStatement{Token: p.currentToken}

	// 跳过 RETURN 令牌
	p.nextToken()

	// return 后面不跟返回值，仅用于终止函数
	// 函数通过修改入参（具名结果参数 / out-param）来传递结果
	// 禁止 `return <value>`：RETURN 之后若紧跟表达式起始符（非语句结束符），
	// 说明写了「带返回值的 return」，而 Nolang 不允许返回值，必须报错。
	if !isReturnTerminator(p.currentToken.Type) {
		p.saveErrorfFix("tfwxqucs", []DiagnosticFix{{
			Description: "remove the value after `return`; assign the named result parameter inside the function body instead",
		}}, "line %d, column %d: `return` cannot be followed by a value; Nolang returns results through named result parameters (out-params), so use a bare `return` to exit early and assign the result parameter inside the function body",
			p.currentToken.Line, p.currentToken.Column)
	}
	stmt.ReturnValue = nil

	return stmt
}

// parseEmptyStatement 解析 `...` 佔位陳述（節點見 ast.go 的 EmptyStatement）。
//
// 語義只有一個：**什麼都不做**，build 時整條丟棄（ASTToHIR 不產生任何 HIR 節點）。
// 它不是 return 的別名——歷史上 `...` 曾被讀作「提前終止」，該語義已廢除。
//
// 文法約束：`...` 必須**獨佔一行**。同一行它前面不能有程式碼（`f = () { ... }` 違規）、
// 後面也不能有程式碼（`... x = 1` 違規），行尾接 `;` 註釋則允許（註釋不是程式碼）。
//
// 為什麼要這條約束：`...` 若可內嵌，就與 `[0..self.len)` 漏寫 self 的誤寫
// `[0...len)` 在視覺上完全相同，讀者無法判斷某個 `...` 是「這裡還有內容」還是
// 「打錯了」。限定獨佔一行後，`...` 在版面上一眼可辨，且任何非陳述位置的 `...`
// 都能給出「寫成獨立一行」的明確指引，而不是把 `..`+`.` 誤讀成範圍運算式。
func (p *Parser) parseEmptyStatement() Statement {
	tok := p.currentToken

	// 行首：前一個非註釋 token 不能在**同一行**（`{`/`;`/運算元都算違規）。
	if p.prevToken.Type != lexer.NEWLINE && p.prevToken.Line == tok.Line {
		p.errorf(tok, "elps0ln0", "E_GENERAL",
			"`...` must stand on its own line: no code may precede it on line %d; put it on a line of its own, or delete it", tok.Line)
	}
	p.nextToken()

	// 行尾：下一個非註釋 token 只能是換行 / 區塊結束 / 檔案結束。
	switch p.currentToken.Type {
	case lexer.NEWLINE, lexer.RBRACE, lexer.EOF:
	default:
		p.errorf(p.currentToken, "elps1ln1", "E_GENERAL",
			"`...` must stand on its own line: no code may follow it on line %d, got %s; `...` is a statement, so the rest of the line has to be a `;` comment",
			p.currentToken.Line, p.currentToken.Type.String())
	}

	return &EmptyStatement{Token: tok}
}

// parseSwitchStatement parses old-style switch:
//
//	switch x { case 1: ... case 2: ... default: ... }
//
// Desugars to match expression: x { 1-> ... 2-> ... -> ... }
func (p *Parser) parseSwitchStatement() Statement {
	p.saveWarningf("orjs902d", "line %d, column %d: 'switch/case/default' is deprecated, use 'x: { 1-> ... }' instead",
		p.currentToken.Line, p.currentToken.Column)

	tok := p.currentToken
	p.nextToken() // skip switch

	// Parse matched expression
	cond := p.parseExpression(LOWEST)

	// Expect {
	if p.currentToken.Type != lexer.LBRACE {
		p.saveErrorf("j3r9pdsp", "line %d, column %d: expected '{' after switch expression, got %s",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return nil
	}
	p.nextToken() // skip {

	// Parse case arms → desugar to if/elif/else chain
	var arms []MatchArm
	for p.currentToken.Type != lexer.RBRACE && p.currentToken.Type != lexer.EOF {
		for p.currentToken.Type == lexer.NEWLINE {
			p.nextToken()
		}
		if p.currentToken.Type == lexer.RBRACE || p.currentToken.Type == lexer.EOF {
			break
		}

		var ma MatchArm
		if p.currentToken.Type == lexer.CASE {
			p.nextToken() // skip case
			ma.Condition = p.parseExpression(LOWEST)
		} else if p.currentToken.Type == lexer.DEFAULT {
			ma.IsWildcard = true
			p.nextToken() // skip default
		} else {
			p.saveErrorf("efflaapc", "line %d, column %d: expected 'case' or 'default', got %s",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			p.skipToStatementEnd()
			continue
		}

		// Expect :
		if p.currentToken.Type == lexer.COLON {
			p.nextToken() // skip :
		}

		// Parse body until next case/default/}
		var bodyStmts []Statement
		for p.currentToken.Type != lexer.CASE && p.currentToken.Type != lexer.DEFAULT &&
			p.currentToken.Type != lexer.RBRACE && p.currentToken.Type != lexer.EOF {
			if p.currentToken.Type == lexer.NEWLINE {
				p.nextToken()
				continue
			}
			doc := p.collectDocComments()
			stmt := p.parseStatement()
			if stmt != nil {
				setDoc(stmt, doc)
				bodyStmts = append(bodyStmts, stmt)
			} else {
				p.nextToken()
			}
		}

		if len(bodyStmts) == 1 {
			if es, ok := bodyStmts[0].(*ExpressionStatement); ok {
				ma.Body = &BlockStatement{
					Token:      tok,
					Statements: bodyStmts,
				}
				_ = es
			} else {
				ma.Body = &BlockStatement{
					Token:      tok,
					Statements: bodyStmts,
				}
			}
		} else {
			ma.Body = &BlockStatement{
				Token:      tok,
				Statements: bodyStmts,
			}
		}

		arms = append(arms, ma)
	}

	// Skip }
	if p.currentToken.Type == lexer.RBRACE {
		p.nextToken()
	}

	if len(arms) == 0 {
		p.saveErrorf("0kf267f2", "line %d, column %d: empty switch statement", tok.Line, tok.Column)
		return nil
	}

	// 產出表層 AST（SurfaceMatch），desugar 延後到 lowering pass 執行。
	return &ExpressionStatement{Token: tok, Expression: p.newSurfaceMatch(tok, cond, arms)}
}

func (p *Parser) parseContinueStatement() Statement {
	stmt := &ContinueStatement{Token: p.currentToken}

	// 跳过 continue 关键字
	p.nextToken()

	// 可选的循环名称（#N 数字標籤或 IDENT 文本標籤）
	if p.currentToken.Type == lexer.LABEL || p.currentToken.Type == lexer.IDENT {
		stmt.Label = p.currentToken.Literal
		if p.currentToken.Type == lexer.LABEL {
			stmt.LabelKind = LabelNumeric
		} else {
			stmt.LabelKind = LabelText
		}
		p.nextToken()
	}

	return stmt
}

func (p *Parser) parseBreakStatement() Statement {
	stmt := &BreakStatement{Token: p.currentToken}

	// 跳过 break 关键字
	p.nextToken()

	// 可选的循环名称（#N 数字標籤或 IDENT 文本標籤）
	if p.currentToken.Type == lexer.LABEL || p.currentToken.Type == lexer.IDENT {
		stmt.Label = p.currentToken.Literal
		if p.currentToken.Type == lexer.LABEL {
			stmt.LabelKind = LabelNumeric
		} else {
			stmt.LabelKind = LabelText
		}
		p.nextToken()
	}

	return stmt
}

// parseStandaloneBody parses the body of a standalone if-then (cond -> body).
// It handles block bodies ({ stmts }), statement keywords (return, break, etc.),
// let/multi-assign bodies, and single expressions.
func (p *Parser) parseStandaloneBody(tok lexer.Token) *BlockStatement {
	if p.currentToken.Type == lexer.LBRACE {
		if os.Getenv("NOLANG_DEBUG_IT") != "" {
			fmt.Fprintf(os.Stderr, "[debug-it] parseStandaloneBody: LBRACE, calling parseBlockStatement\n")
		}
		bs := p.parseBlockStatement()
		if os.Getenv("NOLANG_DEBUG_IT") != "" {
			fmt.Fprintf(os.Stderr, "[debug-it] parseStandaloneBody: parseBlockStatement returned, cur=%s(%s)\n", p.currentToken.Type.String(), p.currentToken.Literal)
		}
		p.nextToken() // skip body's }
		if os.Getenv("NOLANG_DEBUG_IT") != "" {
			fmt.Fprintf(os.Stderr, "[debug-it] parseStandaloneBody: after nextToken, cur=%s(%s)\n", p.currentToken.Type.String(), p.currentToken.Literal)
		}
		return bs
	}
	if p.currentToken.Type == lexer.NEWLINE || p.currentToken.Type == lexer.RBRACE ||
		p.currentToken.Type == lexer.EOF || p.currentToken.Type == lexer.SEMICOLON {
		return &BlockStatement{Token: tok}
	}
	if p.currentToken.Type == lexer.RETURN || p.currentToken.Type == lexer.BREAK ||
		p.currentToken.Type == lexer.CONTINUE || p.currentToken.Type == lexer.MUL ||
		p.currentToken.Type == lexer.STAR_STAR || p.currentToken.Type == lexer.QUESTION_ASSIGN ||
		((p.currentToken.Type == lexer.IDENT || p.currentToken.Type == lexer.UNDERSCORE) &&
			(p.peekToken.Type == lexer.ASSIGN || p.peekToken.Type == lexer.COMMA ||
				// `cond -> x ?= rhs` 的 ?= 是**語句**運算子，parseExpression 不處理
				// bare IDENT 的 ?=。漏了這一支時 AST 會裂成 `x` / `nil` / `rhs`
				// 三條陳述：不報錯，但賦值永遠不生效（區塊寫法 `cond -> { x ?= rhs }`
				// 則正常）。必須交給 parseStatement 產生 UnwrapAssignStatement。
				p.peekToken.Type == lexer.QUESTION_ASSIGN)) {
		bodyStmt := p.parseStatement()
		if bodyStmt != nil {
			return &BlockStatement{Token: tok, Statements: []Statement{bodyStmt}, IsInline: true}
		}
		return &BlockStatement{Token: tok}
	}
	body := p.parseExpression(LOWEST)
	return &BlockStatement{
		Token:      tok,
		Statements: []Statement{&ExpressionStatement{Token: tok, Expression: body}},
		IsInline:   true,
	}
}

// wrapStandaloneChain handles chained -> in standalone if-then.
// When the body is a single expression and -> follows on the same line,
// the expression becomes the condition of a nested standalone if-then.
// e.g., a -> b -> c -> d is parsed as if(a){if(b){if(c){d}}}
//
// The recursion builds correctly nested IfExpressions: each link's condition
// becomes the consequent of the previous link, and the tail (last link) becomes
// the innermost body. The previous non-recursive single-level wrap produced a
// malformed structure where the last link was wrongly attached as an else branch
// of the previous one, silently generating incorrect code (see str.replace-n).
func (p *Parser) wrapStandaloneChain(tok lexer.Token, body *BlockStatement) *BlockStatement {
	return p.wrapStandaloneChainDepth(tok, body, 1)
}

// wrapStandaloneChainDepth 递归构建嵌套 if，正确实现 `a -> b -> c -> d` 的语义：
// if(a){if(b){if(c){d}}}。
//
// 注意：wrapStandaloneChain 由 parseExpressionStatement 在首个 `->` 之后调用，因此
// 传入的 body 已是「第 2 个条件」起的部分（例如 `a -> b -> c` 中传入的是 `b -> c`）。
// 故 linkIdx 是本子链的 1 基索引：b=1、c=2、d=3、…。当 linkIdx==2 时，意味着整条
// 链已达到第 3 个条件（总长度 >= 3），此时给出一次 lint 提示，提醒链式 if 容易引发
// 微妙的作用域/缩域问题（单条 `a -> b` 只是普通 if-then，不告警）。每条链只在此处
// 告警一次，与链长（3/4/5…）无关。
func (p *Parser) wrapStandaloneChainDepth(tok lexer.Token, body *BlockStatement, linkIdx int) *BlockStatement {
	for len(body.Statements) == 1 {
		es, ok := body.Statements[0].(*ExpressionStatement)
		if !ok {
			break
		}
		if p.currentToken.Type != lexer.RARROW || p.prevToken.Type == lexer.NEWLINE {
			break
		}

		// 链式 if（a -> b -> c -> ...）：本子链达到第 2 个条件（linkIdx==2，即整条链
		// 第 3 个条件，总长度 >= 3）时给出一次 lint 提示。
		if linkIdx == 2 {
			p.saveWarningWithCodef(WarnChainedIf, "4ewgvnbn", "line %d, column %d: chained '->' conditions (a -> b -> c) are discouraged; merge conditions with &&/|| or use '{ }' blocks to avoid subtle scoping bugs",
				tok.Line, tok.Column)
		}

		innerCond := es.Expression
		p.nextToken() // skip ->
		nextBody := p.parseStandaloneBody(tok)
		nextBody = p.wrapStandaloneChainDepth(tok, nextBody, linkIdx+1)
		chained := &IfExpression{
			Token:       tok,
			Condition:   innerCond,
			Consequence: nextBody,
		}
		p.fmtTrivia.SetRTFlag(chained, RTStandalone)
		body = &BlockStatement{
			Token: tok,
			Statements: []Statement{
				&ExpressionStatement{
					Token:      tok,
					Expression: chained,
				},
			},
			IsInline: true,
		}
	}
	return body
}

func (p *Parser) parseExpressionStatement() Statement {
	tok := p.currentToken

	// Standalone wildcard if-then: -> body (without preceding condition)
	// Must check before parseExpression, which would consume -> via its default case.
	if tok.Type == lexer.RARROW && !p.ctx.contains(CTX_MATCH_ARM) && !p.ctx.contains(CTX_FOR_COND) {
		p.nextToken() // skip ->

		conseq := p.parseStandaloneBody(tok)
		conseq = p.wrapStandaloneChain(tok, conseq)

		var altBody *BlockStatement
		if p.currentToken.Type == lexer.RARROW && p.prevToken.Type != lexer.NEWLINE {
			p.nextToken() // skip ->
			altBody = p.parseStandaloneBody(tok)
			altBody = p.wrapStandaloneChain(tok, altBody)
		}

		wildcardIf := &IfExpression{
			Token:       tok,
			Condition:   &IntegerLiteral{Token: tok, Value: 1}, // wildcard marker
			Consequence: conseq,
			Alternative: altBody,
		}
		p.fmtTrivia.SetRTFlag(wildcardIf, RTStandalone|RTMatchWildcard)
		return &ExpressionStatement{
			Token:      tok,
			Expression: wildcardIf,
		}
	}

	firstExpr := p.parseExpression(LOWEST)
	// 欄位/索引目標的 ?=（解析期在 parseExpression 中產生 UnwrapAssignStatement）
	// 必須作為獨立語句回傳，而非包進 ExpressionStatement——否則 lowering 時節點
	// 位於 Expression 介面欄位，無法就地以 BlockStatement 替換（reflect.Set panic）。
	// 此處與識別字 LHS 的 ?=（parseUnwrapAssignStatement）保持一致：直接回傳 Statement。
	if uas, ok := firstExpr.(*UnwrapAssignStatement); ok {
		if !p.ctx.contains(CTX_MATCH_ARM) && !p.ctx.contains(CTX_FOR_COND) {
			p.skipToStatementEnd()
		}
		return uas
	}
	stmt := &ExpressionStatement{
		Token:      tok,
		Expression: firstExpr,
	}

	// Multi-assign with expression target: expr, ident = call()
	// e.g., fields[n], pos = parse-field(s, pos)
	// Also supports: bit, probs[m] = decode-bit(probs[m])
	if p.currentToken.Type == lexer.COMMA {
		targets := []Expression{firstExpr}
		for p.currentToken.Type == lexer.COMMA {
			p.nextToken() // skip COMMA
			if p.currentToken.Type != lexer.IDENT {
				p.fatalf(p.currentToken, "q3v8kn2m", "E_EXPECTED_IDENT",
					"expected variable name after ',', got %s", p.currentToken.Type.String())
			}
			targets = append(targets, p.parseAssignTarget())
		}
		if p.currentToken.Type != lexer.ASSIGN {
			p.fatalf(p.currentToken, "w6zt4h9c", "E_EXPECTED_ASSIGN",
				"expected '=' after multi-variable list")
		}
		assignTok := p.currentToken
		p.nextToken() // skip =
		value := p.parseExpression(LOWEST)
		if !p.ctx.contains(CTX_MATCH_ARM) {
			p.skipToStatementEnd()
		}
		return &MultiAssignStatement{
			Token:   assignTok,
			Targets: targets,
			Value:   value,
		}
	}

	// cond: {} → 只解析為 struct literal 或 match expression，不再作為 for-loop
	// 條件循環必須使用 for 關鍵字；新式寫法僅保留 ! {}（無限循環）和 {} * n（次數循環）
	state := p.saveState()
	if p.currentToken.Type == lexer.COLON && p.peekToken.Type == lexer.LBRACE &&
		!p.ctx.contains(CTX_FOR_COND) && !p.ctx.contains(CTX_MATCH_COND) {
		p.nextToken() // skip :

		bt := p.classifyBlockAtCurrent()

		// Try struct literal first; if it fails, restore state and try match.
		if bt == blockStruct {
			structState := p.saveState()
			if result := p.parseStructLiteral(stmt.Expression); result != nil {
				return &ExpressionStatement{Token: tok, Expression: result}
			}
			p.restoreState(structState)
		}

		// Try match expression (always, since cond: {} is only match)
		matchState := p.saveState()
		if me := p.parseMatchExprFrom(stmt.Expression); me != nil {
			return &ExpressionStatement{Token: tok, Expression: me}
		}
		p.restoreState(matchState)

		// struct/match 都失敗，嘗試解析為 while-loop: cond: { body }
		// 或 if-else: cond: { body } else: { else_body }（舊式語法向後相容）
		// 此時 currentToken 應為 LBRACE（matchState 保存時的位置）
		if p.currentToken.Type == lexer.LBRACE {
			body := p.parseBlockStatement()
			p.nextToken() // skip body's }
			// 檢查 else: { } 分支（跳過可能的 NEWLINE）
			for p.currentToken.Type == lexer.NEWLINE {
				p.nextToken()
			}
			if p.currentToken.Type == lexer.ELSE {
				p.nextToken() // skip else
				if p.currentToken.Type == lexer.COLON {
					p.nextToken() // skip :
				}
				if p.currentToken.Type == lexer.LBRACE {
					elseBody := p.parseBlockStatement()
					p.nextToken() // skip else body's }
					return &ExpressionStatement{
						Token: tok,
						Expression: &IfExpression{
							Token:       tok,
							Condition:   stmt.Expression,
							Consequence: body,
							Alternative: elseBody,
						},
					}
				}
			}
			// while-loop: cond: { body }
			forStmt := &ForStatement{Token: tok}
			forStmt.Condition = stmt.Expression
			forStmt.Body = body
			return forStmt
		}

		// If all attempts failed, restore and fall through
		p.restoreState(state)
	}

	// Standalone if-then: cond -> body (without enclosing { })
	//
	// `->` is ALWAYS the short-circuit pipeline operator — its meaning never
	// depends on whether an outer `var`/assignment is present. A node that is a
	// side-effect call (no return value, e.g. `print("A")`) runs and leaves the
	// pipeline state untouched, so the chain always proceeds to the next node;
	// only a node returning `?T` can flip the state to Err and skip the rest.
	//
	// CTX_MATCH_ARM used to disable this branch, which silently truncated an
	// INLINE arm body after its first node: `ok -> print('A') -> print('B')`
	// printed only 'A' and the leftover `-> print('B')` was re-parsed as a new
	// catch-all arm that never fires. The guard is not needed for that: arms are
	// separated by NEWLINE (or by an option pattern start, see
	// isOptionPatternStart), and `currentToken == RARROW` here already means the
	// arrow is on the SAME line as the body — a NEWLINE token would be current
	// otherwise. CTX_FOR_COND is still excluded: there `->` is the for-in
	// separator.
	if p.currentToken.Type == lexer.RARROW && !p.ctx.contains(CTX_FOR_COND) {
		p.nextToken() // skip ->

		conseq := p.parseStandaloneBody(tok)
		conseq = p.wrapStandaloneChain(tok, conseq)

		// Check for else: -> elseBody (only if -> immediately follows body, not on a new line)
		var altBody *BlockStatement
		if p.currentToken.Type == lexer.RARROW && p.prevToken.Type != lexer.NEWLINE {
			p.nextToken() // skip ->
			altBody = p.parseStandaloneBody(tok)
			altBody = p.wrapStandaloneChain(tok, altBody)
		}

		standaloneIf := &IfExpression{
			Token:       tok,
			Condition:   stmt.Expression,
			Consequence: conseq,
			Alternative: altBody,
		}
		p.fmtTrivia.SetRTFlag(standaloneIf, RTStandalone)
		return &ExpressionStatement{
			Token:      tok,
			Expression: standaloneIf,
		}
	}

	return stmt
}

// isDotExprTypeDecl 检查当前位置是否为点号表达式后跟类型声明。
// 前提：currentToken 是 IDENT（属性名），peekToken 是 LBRACKET。
// 模式：IDENT.IDENT []TYPE 或 IDENT.IDENT []TYPE = value
// 通过前瞻扫描确认 [ 后面是 ]（空括号）或 [N] 后跟 ]，且 ] 后面是 IDENT（类型名）。
func (p *Parser) isDotExprTypeDecl() bool {
	// currentToken = IDENT (property), peekToken = LBRACKET
	// look(k) returns the (k+2)-th non-comment token after currentToken.
	// look(0) = first token after peekToken ([), i.e., first token inside []
	depth := 1
	for i := 0; i < 20; i++ {
		t := p.look(i)
		switch t.Type {
		case lexer.LBRACKET:
			depth++
		case lexer.RBRACKET:
			depth--
			if depth == 0 {
				// ] 后面应该是 IDENT（类型名）
				next := p.look(i + 1)
				return next.Type == lexer.IDENT
			}
		case lexer.NEWLINE, lexer.EOF, lexer.SEMICOLON:
			return false
		}
	}
	return false
}

// isReturnTerminator reports whether t is a valid token to immediately follow a
// bare `return` statement (end-of-line, end-of-file, closing brace, or semicolon).
// Anything else (e.g. INT, IDENT, LPAREN) means the source wrote
// `return <value>`, which Nolang forbids — results must be communicated through
// named result parameters (out-params), not a value return.
func isReturnTerminator(t lexer.TokenType) bool {
	return t == lexer.NEWLINE || t == lexer.EOF || t == lexer.RBRACE || t == lexer.SEMICOLON
}

// isStatementBoundary returns true if the token type marks the start of a new statement.
func isStatementBoundary(t lexer.TokenType) bool {
	switch t {
	case lexer.IF, lexer.IDENT, lexer.RBRACE, lexer.FOR,
		lexer.RETURN, lexer.BREAK, lexer.CONTINUE,
		lexer.LPAREN, lexer.LBRACE, lexer.SEMICOLON,
		// `-` 必須是語句邊界，否則 skipToStatementEnd 會跨過換行把下一行開頭的
		// `-` 吃掉 —— 這正是 `-N * { }` 前置計數循環被讀成 `N * { }`（負號丟失，
		// 靜默地多跑 N 次）的原因。語料庫中沒有以 `-` 續行的多行運算式。
		lexer.DOT, lexer.NOT, lexer.INT, lexer.STRING, lexer.SUB,
		lexer.TRUE, lexer.FALSE, lexer.NIL, lexer.USE, lexer.AT,
		lexer.SWITCH, lexer.TILDE, lexer.FLOAT,
		lexer.LBRACKET, lexer.HASH_LBRACE,
		lexer.REGEX,
		// Shorthand forms and loop labels that can begin a statement
		// (without these, `skipToStatementEnd` swallows them after a
		// preceding `break`/`continue`/`return`).
		lexer.MUL, lexer.STAR_STAR, lexer.BANG_BANG, lexer.LABEL,
		// -> can begin a standalone wildcard if-then (-> body)
		lexer.RARROW,
		// match can be used as a variable name (keyword used as ident)
		lexer.MATCH,
		// `?=` 是語句運算子（UnwrapAssignStatement）：它既可緊接在 IDENT 之後
		// （`v ?= expr`），也可作為裸陳述的開頭（`?= expr`）。兩者都必須視為邊界，
		// 避免 skipToStatementEnd 跨過換行把它連同右值一起吞掉。
		lexer.QUESTION_ASSIGN,
		// in can be used as a variable name (keyword used as ident), e.g.
		// `f = (in []byte) (…) { … }` in std/crypto. Without this,
		// skipToStatementEnd (called after a preceding let/return/etc.)
		// swallows the leading `in` of the NEXT statement and resumes at the
		// following `.`, silently rewriting `in.len()` into `self.len()`
		// (implicit-receiver form) — a semantic change, and the formatted
		// output is non-idempotent.
		//
		// `_` 必須是語句邊界，否則 `_ = expr` 捨棄陳述在「緊接於另一條陳述之後」
		// 時被 skipToStatementEnd 吃掉開頭的 `_` 與 `=`，只剩右值被當成裸表達式
		// 陳述（`_ = 1 / zz` 靜默退化成 `1 / zz`）。UNDERSCORE 不是 IDENT，
		// 沒有這一項就無法在 `_` 上停下。
		lexer.IN, lexer.UNDERSCORE,
		// `awy` 是协程组的**起始关键字**（`awy { ... }`），`co` 是组内 spawn
		// 的前缀关键字（`co worker(1)`）——两者都只能开始一条陈述/表达式，
		// 永远不会续接上一条表达式。少了它们时：
		//
		//     awy {
		//       x = 1
		//       co worker(2)    ; `co` 被吃掉 ⇒ 靜默退化成同步呼叫 worker(2)
		//     }
		//
		// 上一條陳述（`x = 1`）解析完會呼叫 skipToStatementEnd()，它一路前進到
		// 「能開始下一條陳述」的 token 才停。NEWLINE 不是邊界，`co`/`awy` 也不是
		// ⇒ 連同換行一起被吞掉，停在後面的 IDENT 上。症狀因此只在
		// 「不是區塊第一條陳述」時出現（第一條不經過 skipToStatementEnd）。
		// 特別危險的是 `co`：吞掉後 `co worker(2)` 變成同步呼叫，編譯照過、
		// 輸出照印，只是**不再 spawn**——rc=0、無診斷的靜默錯誤。
		lexer.AWY, lexer.CO, lexer.ELLIPSIS3,
		// `<- ch: { ... }`（接收迴圈、丟棄迴圈變數）以 `<-` **開頭**一條陳述。
		// 它是唯一以 ARROW 起頭的陳述形式：其餘的 `<-` 都跟在左側名字之後
		// （`i <- arr:` 遍歷、`ch <- v` 發送），不可能出現在行首。
		// 少了這一項時，前一條 let 陳述收尾的 skipToStatementEnd 會連同換行把
		// `<-` 一起吞掉，停在後面的通道名上，於是
		//
		//     c chan[i64]
		//     <- c: { ok -> ... }
		//
		// 被靜默改讀成裸 match `c: { ok -> ... }`（rc=0，語意全非）。
		lexer.ARROW:
		return true
	}
	return false
}

func isForCompOp(t lexer.TokenType) bool {
	return t == lexer.LESS || t == lexer.GREATER ||
		t == lexer.LESS_EQUALS || t == lexer.GREATER_EQUALS ||
		t == lexer.EQUALS || t == lexer.NOT_EQUALS
}

// standaloneIfAt 判斷 stmts[i] 是否為「裸 if 陳述」（`cond -> body` 形態，由
// parseExpressionStatement 打上 RTStandalone 旗標）。
func (p *Parser) standaloneIfAt(stmts []Statement, i int) bool {
	es, ok := stmts[i].(*ExpressionStatement)
	if !ok {
		return false
	}
	ie, ok := es.Expression.(*IfExpression)
	return ok && p.fmtTrivia.HasRTFlag(ie, RTStandalone)
}

// bareIfRunStart 從 stmts 尾部往前找「連續裸 if 陳述」遊程的第一條下標；
// 尾部本身不是裸 if 時回傳 len(stmts)（空遊程）。用於判斷一條換行 `-> else`
// 的上游是否還有兄弟裸 if：有的話它的綁定是歧義的（只掛最近一條，其餘靜默被
// 忽略），提示語需要明確點名被丟掉的臂數。
func (p *Parser) bareIfRunStart(stmts []Statement) int {
	if len(stmts) == 0 || !p.standaloneIfAt(stmts, len(stmts)-1) {
		return len(stmts)
	}
	first := len(stmts) - 1
	for first-1 >= 0 && p.standaloneIfAt(stmts, first-1) {
		first--
	}
	return first
}

// parseBlockStatement 解析 `{ ... }` 區塊語句。被 classifyBlockAtCurrent 定為
// blockMatch 的區塊走 parseBareMatchExpr（if 組 / 裸 match，臂間互斥）；其餘
// 逐條解析，此時換行的 `->` 才會進入下方的裸 else 摺疊分支（那裡補 ERROR）。
// parseBlockMatchTail detects the postfix `: { arms }` of a statement-level
// block match. Callers invoke it AFTER parseBlockStatement returned and after
// the body's closing `}` has been consumed, so currentToken is the token that
// followed `}` — a COLON for `}: {`.
//
// On success it consumes the colon and the whole arm block and returns ONE
// BlockMatchStatement. On failure it restores the parser completely and returns
// nil, so the caller can return the plain block and normal parsing continues.
//
// Without this hook `}: {` silently parses into three unrelated statements
// (bare block / stray COLON ExpressionStatement with nil Expression / bare
// SurfaceMatch), which loses the user's intent with no diagnostic at all.
func (p *Parser) parseBlockMatchTail(body *BlockStatement) Statement {
	if body == nil || p.currentToken.Type != lexer.COLON || p.peekToken.Type != lexer.LBRACE {
		return nil
	}
	state := p.saveState()
	diagMark := len(p.diags)
	savedCtx := p.ctx.copy()
	p.ctx = p.ctx.filterOut(CTX_MATCH_ARM)
	p.nextToken() // consume ':' -> currentToken is the arms' LBRACE
	expr := p.parseBareMatchExpr()
	p.ctx = savedCtx
	sm, ok := expr.(*SurfaceMatch)
	if !ok || sm == nil {
		p.discardDiagnosticsRecordsSince(diagMark)
		p.restoreState(state)
		return nil
	}
	p.blockMatchSeq++
	return &BlockMatchStatement{
		Token:   body.Token,
		Body:    body,
		Match:   sm,
		Subject: fmt.Sprintf("__bm_%d", p.blockMatchSeq),
		RBrace:  sm.RBracePos,
	}
}

// parseProcessSpawnStatement 解析 `pr f(args...)` / `pr { ... }`。
//
// 只有这两个形状（docs/design/nolang-ipc-task.md §2）：`pr` 起一个**独立进程**，
// 能带过去的只有「启动那一刻的快照」和 ipc 端点。名字、模板、配置块属于已退场
// 的 Actor 模型 —— 它们在这里一律报 `acform01`，不是静默降级。
//
// 与 parseAwaitGroupStatement 的关系：`pr` 只在 `awy { ... }` 组内合法，判据是
// awaitGroupDepth（parser 在解析 awy 块体时 +1），与 `co` 用同一个计数器 ——
// 这样「组外写 co」与「组外写 pr」在同一个状态下判定，不会出现两条不一致的
// 作用域规则。
//
// `pr` 是**上下文关键字**：由 parseStatement 在「语句开头 + `pr` + 调用/块形状」
// 时分流到这里，其余位置的 `pr` 仍是普通变量（std/tests 里有 `pr = ...`、
// `pr []i64 = ...` 这类用法）。
func (p *Parser) parseProcessSpawnStatement() Statement {
	tok := p.currentToken // the `pr` token
	if !p.reportNestedSpawn(tok, spawnPr) && p.awaitGroupDepth == 0 {
		p.errorf(tok, "acgrp01a", "E_AC_OUTSIDE_GROUP",
			"'pr' starts a process and is only allowed inside an 'awy { ... }' group")
	}
	p.nextToken() // currentToken = '{' 或调用起点

	// ① `pr { ... }`：块正文是一个独立函数体，组深度归零并压入层级栈。
	//    parseBlockStatement 停在 `}` 上不消费，这里补一次 nextToken，位置约定
	//    与 co 闭包、parseFunctionLiteral 相同。
	if p.currentToken.Type == lexer.LBRACE {
		body := p.withSpawnScope(spawnPr, func() *BlockStatement { return p.parseBlockStatement() })
		if p.currentToken.Type == lexer.RBRACE {
			p.nextToken()
		}
		return &ProcessSpawnStatement{Token: tok, Form: "body", Body: body}
	}

	// ② `pr f(args...)`：必须是一条调用。先用两个 token 判定形状，把旧形态
	//    （`pr h { ... }` / `pr h = ctr{}` / `pr w pool { ... }`）挡在
	//    parseExpression 之前 —— 否则 `pr h { it.meta = ... }` 会被通用表达式
	//    解析当成一个结构体字面量，报出「expected field name」这种离题很远的
	//    错误，用户看不出自己写的是已退场的语法。
	callShape := p.currentToken.Type == lexer.IDENT &&
		(p.peekToken.Type == lexer.LPAREN || p.peekToken.Type == lexer.DOT)
	if callShape {
		call := p.parseExpression(LOWEST)
		if ce, ok := call.(*CallExpression); ok {
			return &ProcessSpawnStatement{Token: tok, Form: "call", Call: ce}
		}
	}
	p.errorf(tok, "acform01", "E_AC_FORM",
		"'pr' starts a process and takes a call or a block: write 'pr worker(ep)' or 'pr { ... }'")
	p.skipToStatementEnd()
	return nil
}

// parseAwaitGroupStatement 解析 `awy { ... }` 协程组（新语法）。
// `awy` 关键字后必须紧跟 `{`；块内允许 `r = co worker(...)`（由 expr.go 的
// CO 分支在 awaitGroupDepth>0 时接受）。产出一个带 IsAwaitGroup 标记的
// BlockStatement，tohir 据此打 FlagAwaitGroup，DesugarAsyncGroups 识别为协程组。
func (p *Parser) parseAwaitGroupStatement() Statement {
	tok := p.currentToken // the `awy` token
	if p.peekToken.Type == lexer.NEWLINE {
		// allow a newline between `awy` and `{`
		p.nextToken()
	}
	if p.peekToken.Type != lexer.LBRACE {
		p.errorf(tok, "c0grp1ab", "E_GENERAL",
			"expected '{' after 'awy' to start a coroutine group")
		return nil
	}
	p.nextToken() // currentToken = '{'
	p.awaitGroupDepth++
	block := p.parseBlockStatement()
	p.awaitGroupDepth--
	if block == nil {
		return nil
	}
	block.IsAwaitGroup = true
	// Pos of the group is the `awy` keyword, not the `{`.
	block.Token = tok
	// parseBlockStatement stops at '}' without consuming it; advance past so
	// the enclosing block's brace matching stays aligned.
	if p.currentToken.Type == lexer.RBRACE {
		p.nextToken()
	}
	// `awy { ... }: { arms }` — 协程组后接块 match 尾，捕捉组内 `?=` 的上抛。
	// 与 `{ body }: { arms }` 共用 BlockMatchStatement；Body 保留 IsAwaitGroup
	// 让下游 HIR 仍把它识别为协程组。
	if bm := p.parseBlockMatchTail(block); bm != nil {
		return bm
	}
	return block
}

func (p *Parser) parseBlockStatement() *BlockStatement {
	block := &BlockStatement{Token: p.currentToken, Statements: []Statement{}}
	openBraceLine := p.currentToken.Line
	if os.Getenv("NOLANG_DEBUG_SELF") != "" && p.curFuncName == "txt.from-hex" {
		fmt.Fprintf(os.Stderr, "[debug-self][block] ENTER body for %s, firstToken=%s\n", p.curFuncName, p.currentToken.Type)
	}

	p.nextToken()

	// Separate comments on the same line as { (opening brace comments)
	// from doc comments for the first statement.
	var openingComments *CommentGroup
	// A single-line empty block `{}`: the closing `}` sits on the same line
	// as the opening `{`, so any same-line comment actually follows the `}` and
	// is a suffix of the *enclosing statement* (e.g. `cond -> {}; comment`), not
	// an opening-brace comment. Skip collecting it here so attachInlineComment
	// can attach it to the statement instead. Without this guard the comment is
	// mis-emitted as `cond -> {; comment}`, corrupting the structure (broke the
	// notools/nogit repository.no module-level function detection).
	inlineEmptyClose := p.currentToken.Type == lexer.RBRACE && p.currentToken.Line == openBraceLine
	if !inlineEmptyClose && len(p.comments) > 0 && p.comments[0].Line == openBraceLine {
		group := &CommentGroup{}
		i := 0
		for i < len(p.comments) && p.comments[i].Line == openBraceLine {
			c := p.comments[i]
			comment := &Comment{
				Pos:    posFromToken(c),
				End:    lexer.Position{Line: c.Line, Column: c.Column + len(c.Literal)},
				Kind:   NormalComment,
				Text:   c.Literal,
				Marker: c.Marker,
			}
			group.List = append(group.List, comment)
			i++
		}
		if len(group.List) > 0 {
			group.Start = group.List[0].Pos
			group.End = group.List[len(group.List)-1].End
		}
		openingComments = group
		p.comments = p.comments[i:]
	}
	p.fmtTrivia.SetOpeningBraceComment(block, openingComments)

	for p.currentToken.Type != lexer.RBRACE && p.currentToken.Type != lexer.EOF {
		// If current token is `->` (RARROW) and the last statement in the block
		// was a standalone if-then without an else, attach the `-> body` as the
		// else arm of that if-then instead of parsing it as a separate statement.
		//
		// This handles the pattern:
		//   {
		//       x = 1
		//       cond -> print('MATCH')
		//       -> print('FALLBACK')
		//   }
		// where `-> print('FALLBACK')` on a new line should be the else
		// arm of `cond -> print('MATCH')`, not a separate always-true if-then.
		//
		// ⚠️ 但這個摺疊只綁「同一區塊裡最近的一條裸 if」——前面所有兄弟 `cond ->`
		// 臂的條件都不參與，於是「多條裸 if + 一條 `-> else`」會靜默編成與字面
		// 意圖完全不同的代碼（實例：std/str.no 指數符號掃描，`-> break` 只掛在
		// `c == 43` 上，`c == 45` 走完後仍被 break 掐斷）。
		//
		// 語言規則因此收緊為：**裸 if 可以不用 if 組，但只要出現 else 就必須
		// 用 `{ ... }` if 組包住所有臂**（if 組由 parseBareMatchExpr 處理，臂間
		// 互斥，`-> else` 才是真的兜底臂）。這裡仍照舊摺疊以保住後續解析與 LSP
		// 的結構完整性，只額外記一條 ERROR。
		if p.currentToken.Type == lexer.RARROW && len(block.Statements) > 0 {
			prevStmt := block.Statements[len(block.Statements)-1]
			if es, ok := prevStmt.(*ExpressionStatement); ok {
				if ie, ok := es.Expression.(*IfExpression); ok {
					if p.fmtTrivia.HasRTFlag(ie, RTStandalone) && ie.Alternative == nil {
						tok := p.currentToken
						// 上游兄弟裸 if 的數量決定這條 else 有多「歧義」：>=1 時作者
						// 極可能把整排 `cond ->` 當成互斥臂（實際只有最後一條參與），
						// 0 時只是把普通 if/else 寫在 if 組外面。兩者給不同的提示。
						armsBefore := len(block.Statements) - 1 - p.bareIfRunStart(block.Statements)
						if armsBefore > 0 {
							p.saveErrorf("m7vq3xrt",
								"line %d, column %d: bare '->' else arm outside an if-group binds only the nearest 'cond ->' arm; the %d 'cond ->' arm(s) above are ignored — wrap all of them in an if-group { ... } so the '->' is a real fallback arm",
								tok.Line, tok.Column, armsBefore)
						} else {
							p.saveErrorf("k3r7mbqd",
								"line %d, column %d: an else arm ('->' on its own line) must live inside an if-group; wrap the 'cond ->' arm and this '->' in { ... } (a lone 'cond ->' without else may stay ungrouped)",
								tok.Line, tok.Column)
						}
						p.nextToken() // skip ->
						altBody := p.parseStandaloneBody(tok)
						altBody = p.wrapStandaloneChain(tok, altBody)
						// Attach inline comment to the body statement (e.g. `-> return; comment`).
						// Without this, the comment is left in p.comments and ends up as
						// block TrailingComments, causing it to move to the next line on format.
						if altBody != nil && len(altBody.Statements) > 0 {
							p.attachInlineComment(altBody.Statements[len(altBody.Statements)-1])
						}
						ie.Alternative = altBody
						p.fmtTrivia.SetRTFlag(ie, RTElseNewline)
						continue
					}
				}
			}
		}

		// 尾隨註解（`stmt #{...}`，與上一條陳述同一行、位於其後方）屬於該陳述。
		// 不在這裡攔截的話，註解會退化成「下一條陳述的前置註解」：`#{index-out}`
		// 被套用到錯誤的目標（該行的越界索引仍被當成未處理），LSP 的
		// 「Add #{index-out = 0}」quickfix（在該行行尾追加尾隨註解）也就形同無效。
		if p.currentToken.Type == lexer.HASH_LBRACE && len(block.Statements) > 0 {
			if prev := block.Statements[len(block.Statements)-1]; prev != nil && (prev.EndPos().Line == p.currentToken.Line || p.annotationImmediatelyTrails()) {
				annLine := p.currentToken.Line
				if trailing := p.parseTrailingAnnotation(); len(trailing) > 0 {
					p.attachAnnotations(prev, trailing)
					// 尾隨註解之後、同一行的註釋仍屬於同一條陳述：輸出規範為
					// 「語句、註解、註釋」，註釋必須留在原行（見
					// attachInlineCommentOnLine），不能退化成下一條陳述的 Doc。
					p.attachInlineCommentOnLine(prev, annLine)
					continue
				}
			}
		}

		doc := p.collectDocComments()
		var stmt Statement
		// preserveInnerBlock：arm body 是「直接雙層」`{ { <bare match> } }` 時
		// （見 parseBareMatchExpr 的 directDouble 啟發式），內層那對大括號
		// 是**獨立的 if 組**，不是可以省略的敘述區塊。這裡把它包成人工的
		// BlockStatement{IsWrapper:true}：AST 保留下兩層結構，fmt 印出時跳過
		// wrapper 自己那一層（它沒有對應源碼大括號），由內層 chain 的節點負責
		// 印出真正的大括號 —— 否則格式化會把 if 組攤平進外層 chain。
		if p.preserveInnerBlock && p.currentToken.Type == lexer.LBRACE {
			bt := p.classifyBlockAtCurrent()
			if bt == blockMatch {
				tok := p.currentToken
				// 試探性解析：parseBareMatchExpr 碰到混合內容（standalone if 後接
				// 一般陳述／巢狀 if 組）會在半途 return nil。此時必須把 token 流、
				// context 與試探期間的診斷一併回滾，再交給下面的 parseStatement
				// （它自己有 saveState → fallback parseBlockStatement）。否則剩餘
				// token 會被當成「下一條陳述」接著解析，前面的陳述被靜默丟棄：
				// notools/src/awk.no 的 awk-find-eq 曾因此丟掉 `q = q2` 與
				// `qm1 = q - 1`，checker 接著報 `'qm1' is not defined'，而 no fmt
				// 只是把這份壞 AST 忠實印出來（看起來像 formatter 在刪程式碼）。
				state := p.saveState()
				diagMark := len(p.diags)
				expr := p.parseBareMatchExpr()
				if expr != nil {
					stmt = &BlockStatement{
						Token:     tok,
						IsWrapper: true,
						Statements: []Statement{
							&ExpressionStatement{Expression: expr},
						},
					}
				} else {
					p.discardDiagnosticsRecordsSince(diagMark)
					p.restoreState(state)
				}
			}
		}
		if stmt == nil {
			stmt = p.parseStatement()
		}
		if stmt != nil {
			setDoc(stmt, doc)
			p.attachInlineComment(stmt)
			if os.Getenv("NOLANG_DEBUG_SELF") != "" && p.curFuncName == "txt.from-hex" {
				fmt.Fprintf(os.Stderr, "[debug-self][block]   captured %T (cur=%s tok=%s)\n", stmt, p.curFuncName, p.currentToken.Type)
			}
			// 尾隨註解：`stmt #{...}`（同一行 stmt 之後的 #{...}）附加到剛解析的
			// stmt，支援 `x = v[5] #{index-out=zero}` 這類語法。前置註解由
			// parseAnnotationStatement 附加到後續 stmt，此處僅處理尾隨。
			// 關鍵：只有 #{...} 與 stmt 位於「同一行」才算尾隨；若 #{...} 在
			// 新行，應視為下一條陳述的前置註解（如 std/str.no 的
			// `#{overflow=wrap}` 後接裸配對臂），交給 parseAnnotationStatement
			// 附加到後續 stmt。否則新行 #{...} 會被誤併入上一條 stmt，導致
			// 溢出註解無法作用於其後的裸配對臂。
			//
			// 「同一行」以「前一個非註釋 token（= 陳述的最後一個 token）與 #{ 同
			// 行」判定（annotationImmediatelyTrails），而不是 stmt.Pos().Line：
			// 後者是陳述的**第一行**，多行陳述（值跨行、或收尾的 `}` 自成一行）的
			// 尾隨註解會被誤判成下一條陳述的前置註解，使 `#{index-out=zero}` 套用到
			// 錯誤目標。stmt.Pos().Line 的舊條件保留為超集（單行陳述時兩者等價）。
			if p.annotationImmediatelyTrails() || (p.currentToken.Type == lexer.HASH_LBRACE && p.currentToken.Line == stmt.Pos().Line) {
				annLine := p.currentToken.Line
				if trailing := p.parseTrailingAnnotation(); len(trailing) > 0 {
					p.attachAnnotations(stmt, trailing)
					// 同一行後方若還有註釋（`stmt #{ann} ; comment`），它屬於
					// 本陳述（輸出規範：語句、註解、註釋）。attachInlineComment
					// 已在上方（解析完 stmt、尚未見到 #{...} 時）執行過，故需
					// 在此再補掛一次。
					p.attachInlineCommentOnLine(stmt, annLine)
				}
			}
			block.Statements = append(block.Statements, stmt)
		} else {
			// 當陳述句為 nil（例如 NEWLINE）時，將 Doc 註釋還原供下一個陳述句使用
			if doc != nil {
				for _, c := range doc.List {
					p.comments = append(p.comments, lexer.Token{
						Type:    lexer.COMMENT,
						Literal: c.Text,
						Marker:  c.Marker,
						Line:    c.Pos.Line,
						Column:  c.Pos.Column,
					})
				}
			}
			p.nextToken()
		}
		// 交付多載掃描中已消費的後續同名定義（見 parseAnnotationStatement）。
		if len(p.pendingOverloadDefs) > 0 {
			block.Statements = append(block.Statements, p.pendingOverloadDefs...)
			p.pendingOverloadDefs = nil
		}
	}

	block.TrailingComments = p.collectDocComments()
	// Filter out comments that are not actually inside this block (between
	// the opening and closing braces). collectDocComments sweeps all remaining
	// buffered comments, which may include ones collected before the block's
	// opening brace was consumed — these belong to the preceding statement or
	// outer scope, not to this block's trailing comments. Put them back into
	// p.comments so the caller can pick them up.
	closeBraceLine := p.currentToken.Line
	// A single-line empty block `{}` (no statements, `{` and `}` on the same
	// line): a comment on that line is a suffix of the enclosing statement, not
	// block content. Treat it as outside so the caller attaches it to the
	// statement (mirrors the opening-brace guard above). This keeps
	// `cond -> {}; comment` stable instead of collapsing it into the block.
	emptyInline := len(block.Statements) == 0 && openBraceLine == closeBraceLine
	if block.TrailingComments != nil {
		var outside []*Comment
		var inside []*Comment
		for _, c := range block.TrailingComments.List {
			if c.Pos.Line >= openBraceLine && (closeBraceLine == 0 || c.Pos.Line <= closeBraceLine) &&
				!(emptyInline && c.Pos.Line == closeBraceLine) {
				inside = append(inside, c)
			} else {
				outside = append(outside, c)
			}
		}
		if len(outside) > 0 {
			for _, c := range outside {
				p.comments = append([]lexer.Token{{
					Type:    lexer.COMMENT,
					Literal: c.Text,
					Marker:  c.Marker,
					Line:    c.Pos.Line,
					Column:  c.Pos.Column,
				}}, p.comments...)
			}
		}
		if len(inside) > 0 {
			block.TrailingComments = &CommentGroup{List: inside}
		} else {
			block.TrailingComments = nil
		}
	}

	// Record the closing brace position so EndPos() returns an accurate
	// line number for blank-line detection in the formatter.
	block.RBrace = posFromToken(p.currentToken)

	// 區塊級溢出模式沿用：將 #{overflow=...} 沿用到其後（含巢狀區塊）的所有
	// 陳述，直到被下一個 #{overflow=...} 覆寫。使 std 函式「區塊前置一次
	// #{overflow=wrap}」即可涵蓋整個區塊整數運算的語意成立（見
	// propagateBlockScopedOverflow）。
	// 行注解語意：獨立的 `#{overflow=...}` 只作用於其緊跟的下一條陳述。
	p.applyLineOverflowAnnotations(block)
	// #{timeout = <ms>} 行注解：緊跟其後的 co 語句拿到 per-spawn deadline。
	p.applyLineTimeoutAnnotations(block)

	// 遺留的區塊級傳播（僅遷移/校驗工具啟用）。
	if p.LegacyBlockOverflowPropagation {
		p.propagateBlockScopedOverflow(block)
	}

	return block
}

// parseLoopBody parses a loop body which can be either:
//   - Block statement: { ... }
//   - Single statement: print(i)
func (p *Parser) parseLoopBody() *BlockStatement {
	if p.currentToken.Type == lexer.LBRACE {
		block := p.parseBlockStatement()
		p.nextToken() // skip body's }
		return block
	}
	// Skip leading newlines
	for p.currentToken.Type == lexer.NEWLINE {
		p.nextToken()
	}
	// Single-statement body
	stmt := p.parseStatement()
	if stmt == nil {
		p.saveErrorf("zm1ivicl", "line %d, column %d: expected loop body statement, got %s",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return &BlockStatement{Token: p.currentToken}
	}
	return &BlockStatement{
		Token:      p.currentToken,
		Statements: []Statement{stmt},
		IsInline:   true, // single-statement inline body (no braces)
	}
}

func (p *Parser) parseForStatement() Statement {
	stmt := &ForStatement{Token: p.currentToken}

	// Bare range-for: i <- (a..b]: { } — 不使用 for 關鍵字
	// Also handle labeled: outer i <- (a..b]: { }
	// `_ <- xs: { }` 是丟棄式遍歷：迴圈照跑，但體內不引用元素值。
	// UNDERSCORE 不是 IDENT，只放行 ARROW 的話會一路掉到「expected 'for'」。
	if (p.currentToken.Type == lexer.IDENT || p.currentToken.Type == lexer.UNDERSCORE) &&
		p.peekToken.Type == lexer.ARROW {
		ir := &IterationExpr{Variable: p.currentToken.Literal, Token: p.peekToken}
		p.nextToken() // skip IDENT (variable)
		p.nextToken() // skip ARROW (<-)
		p.parseForRange(ir)
		stmt.IterRange = ir
		if p.currentToken.Type == lexer.COLON {
			p.nextToken() // skip :
		} else {
			p.saveWarningf("zl7i0mx6", "line %d, column %d: 'i <- range { }' is deprecated, use 'i <- range: { }' instead",
				ir.Token.Line, ir.Token.Column)
		}
		// 通道接收迴圈（`i <- ch: { }`）的 body 必須在解析前定形三態/元素形態：
		// 區塊開頭若是 match，parseBlockStatement 會立刻把它降糖成 IfExpression，
		// 事後就再也認不出原意。見 parseChanLoopBody。
		if ir.IsChan {
			stmt.Body = p.parseChanLoopBody(stmt)
		} else {
			stmt.Body = p.parseLoopBody()
		}
		return stmt
	}
	if p.currentToken.Type == lexer.IDENT && (p.peekToken.Type == lexer.IDENT ||
		p.peekToken.Type == lexer.UNDERSCORE) {
		state := p.saveState()
		stmt.Label = p.currentToken.Literal
		p.nextToken() // skip label
		if (p.currentToken.Type == lexer.IDENT || p.currentToken.Type == lexer.UNDERSCORE) &&
			p.peekToken.Type == lexer.ARROW {
			ir := &IterationExpr{Variable: p.currentToken.Literal, Token: p.peekToken}
			p.nextToken() // skip IDENT (variable)
			p.nextToken() // skip ARROW (<-)
			p.parseForRange(ir)
			stmt.IterRange = ir
			if p.currentToken.Type == lexer.COLON {
				p.nextToken() // skip :
			} else {
				p.saveWarningf("o7503w1f", "line %d, column %d: 'i <- range { }' is deprecated, use 'i <- range: { }' instead",
					ir.Token.Line, ir.Token.Column)
			}
			// 同前：帶標籤的裸 `name i <- ch: { }` 也要在解析前定形。
			if ir.IsChan {
				stmt.Body = p.parseChanLoopBody(stmt)
			} else {
				stmt.Body = p.parseLoopBody()
			}
			return stmt
		}
		p.restoreState(state)
	}

	// 检查命名循环：label for ...
	// 此时 currentToken 可能是 label（IDENT）或 for（FOR）
	// 如果是 IDENT + 下一个是 FOR，则作为 label 处理
	if p.currentToken.Type == lexer.IDENT {
		stmt.Label = p.currentToken.Literal
		p.nextToken()
	}

	// 此时 currentToken 应该是 FOR
	if p.currentToken.Type != lexer.FOR {
		p.saveErrorf("o0p7ixno", "line %d, column %d: expected 'for', got %s",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return nil
	}

	p.nextToken() // 跳过 for 关键字

	// 检查是否是无限循环 for { }
	if p.currentToken.Type == lexer.LBRACE {
		stmt.Condition = &BooleanLiteral{Token: stmt.Token, Value: true}
		stmt.Body = p.parseBlockStatement()
		p.nextToken() // skip body's }
		p.saveWarningf("gr0jwheb", "line %d, column %d: 'for { }' is deprecated, use '{ } (true)' infinite loop instead",
			stmt.Token.Line, stmt.Token.Column)
		return stmt
	}

	p.ctx.push(CTX_FOR_COND)
	init := p.parseStatement()
	p.ctx.pop()

	// 檢查 range for: for i <- [a..b] / (a..b] / [a..b) / (a..b) 或 for i in ...
	if p.currentToken.Type == lexer.IN || p.currentToken.Type == lexer.ARROW {
		if p.currentToken.Type == lexer.IN {
			p.saveWarningf("0x41uhua", "line %d, column %d: 'for i in ...' is deprecated, use 'i <- ...' instead",
				p.currentToken.Line, p.currentToken.Column)
		}
		if es, ok := init.(*ExpressionStatement); ok {
			if ident, ok := es.Expression.(*Identifier); ok {
				ir := &IterationExpr{Variable: ident.Value, Token: p.currentToken}
				p.nextToken() // skip IN/ARROW
				p.parseForRange(ir)
				stmt.IterRange = ir
				// Nolang 的 range-for 只有 `v <- xs:` 一种写法；`for v <- xs:` /
				// `for v in xs:` 这种 for 关键字 + 容器遍历的形式不存在，必须报错。
				// 区分依据：容器遍历的操作数落在 RangeExpr（如 rep.repos），而区间
				// `for i <- [a..b)` 落在 Range、字符串 `for i <- 'abc'` 落在 RangeStr，
				// 后两者是旧语法兼容路径，仍合法。
				if ir.RangeExpr != nil {
					p.saveErrorf("r4ng3f0r", "line %d, column %d: 'for' keyword is invalid for container iteration; use '%s <- xs:' instead",
						ir.Token.Line, ir.Token.Column, ident.Value)
				}
				goto parseBody
			}
		}
	}

parseBody:
	// 消耗冒號 (for range-for and while/for with condition)
	hasColon := p.currentToken.Type == lexer.COLON
	if hasColon {
		p.nextToken() // skip :
	}

	// 檢查是否為比較運算子：for i < n: { }
	// 此時 init 是 "i"，currentToken 是 "<"
	if init != nil && !hasColon && p.currentToken.Type != lexer.LBRACE {
		if _, ok := init.(*ExpressionStatement); ok {
			if isForCompOp(p.currentToken.Type) {
				// 將 init + 比較運算子 + 右運算元 組合成條件
				// 回退到 init 的位置，重新解析完整條件
				if es, ok := init.(*ExpressionStatement); ok {
					if ident, ok := es.Expression.(*Identifier); ok {
						// init 是簡單標識符，用它作為左運算元
						leftExpr := ident
						compOp := p.currentToken.Literal
						p.nextToken() // skip < > <= >= == !=
						rightExpr := p.parseExpression(LOWEST)
						condExpr := &InfixExpression{
							Token:    leftExpr.Token,
							Left:     leftExpr,
							Operator: compOp,
							Right:    rightExpr,
						}
						stmt.Condition = condExpr
						if p.currentToken.Type == lexer.COLON {
							p.nextToken() // skip :
						}
						stmt.Init = nil
						// Skip newlines before {
						for p.currentToken.Type == lexer.NEWLINE {
							p.nextToken()
						}
						if p.currentToken.Type == lexer.LBRACE {
							stmt.Body = p.parseBlockStatement()
							p.nextToken() // skip body's }
							return stmt
						}
					} else {
						// init 是簡單標識符但不是 < n[:] { } 模式，回退
						// 重置 init 為完整的 i < n 表達式
						// 因為左邊已經被 parseStatement 消費了，我們需要重新構造
					}
				}
			}
		}
	}

	// 根據 currentToken 類型分流處理 init
	if p.currentToken.Type == lexer.SEMICOLON || p.currentToken.Type == lexer.COMMA {
		// C-style for: for init, cond, update { }（也接受 ; 向後相容）
		stmt.Init = init
		if p.currentToken.Type == lexer.SEMICOLON {
			p.saveWarningf("0tjeipjr", "line %d, column %d: 'for init; cond; update' is deprecated, use commas ',' instead",
				p.currentToken.Line, p.currentToken.Column)
		}
		p.nextToken() // skip ; or ,
		stmt.Condition = p.parseExpression(LOWEST)
		p.nextToken()
		// Use parseStatement (not parseExpressionStatement) for the update so
		// that assignment updates like `i = i + 1` are parsed as LetStatement
		// rather than truncated to just the identifier `i`.
		// CTX_FOR_COND prevents skipToStatementEnd from consuming past the loop body.
		p.ctx.push(CTX_FOR_COND)
		update := p.parseStatement()
		p.ctx.pop()
		if update != nil {
			stmt.Update = update
		}
	} else if p.currentToken.Type == lexer.LBRACE {
		// for condition { } or for { } — init 是完整表達式
		if es, ok := init.(*ExpressionStatement); ok {
			stmt.Condition = es.Expression
			// Warn only for 'while' (deprecated); 'for cond { }' is a valid form
			// for conditional loops where range-for (i <- [a..b]: {}) doesn't apply
			// (e.g. non-unit step or complex conditions).
			if stmt.IterRange == nil && !hasColon && stmt.Token.Literal == "while" {
				p.saveWarningf("0jdavdb8", "line %d, column %d: 'while condition { }' is deprecated, use 'for condition { }' instead",
					stmt.Token.Line, stmt.Token.Column)
			}
		}
		if stmt.Token.Literal == "for" && stmt.IterRange == nil {
			p.saveWarningf("16ltowfs", "line %d, column %d: 'for cond { }' is deprecated, use '{ } (cond)' loop instead",
				stmt.Token.Line, stmt.Token.Column)
		}
	} else {
		// for condition (NL) { } — condition 是完整表達式，後面有換行
		if init != nil {
			if es, ok := init.(*ExpressionStatement); ok {
				stmt.Condition = es.Expression
			}
		}
		// Warn only for 'while' (deprecated); 'for cond { }' is a valid form
		// for conditional loops where range-for doesn't apply.
		if stmt.Condition != nil && stmt.IterRange == nil &&
			stmt.Token.Literal == "while" && !hasColon {
			p.saveWarningf("gd7jpkzw", "line %d, column %d: 'while condition { }' is deprecated, use 'for condition { }' instead",
				stmt.Token.Line, stmt.Token.Column)
		}
		if stmt.Condition != nil && stmt.IterRange == nil &&
			stmt.Token.Literal == "for" && !hasColon {
			p.saveWarningf("nik0cll9", "line %d, column %d: 'for cond { }' is deprecated, use '{ } (cond)' loop instead",
				stmt.Token.Line, stmt.Token.Column)
		}
		// Skip newlines before {
		for p.currentToken.Type == lexer.NEWLINE {
			p.nextToken()
		}
	}

	// `for i in ch: { }` / `for i <- ch: { }` 也要在解析前定形（同前兩處）。
	if stmt.IterRange != nil && stmt.IterRange.IsChan {
		stmt.Body = p.parseChanLoopBody(stmt)
	} else {
		stmt.Body = p.parseLoopBody()
	}
	return stmt
}

// parseForRange 解析 <- 或 in 後的 range 表達式。支持全部 16 種區間寫法：
// 兩端都有值（[a..b] 等 4 種）、僅有下界（[a..] 等 4 種）、僅有上界
// （[..b] 等 4 種）、完全無界（[..] 等 4 種）。左端 `[` 含、`(` 不含；右端
// `]` 含、`)` 不含。省略的端點由 MIR 降低為類型最小/最大值。
func (p *Parser) parseForRange(ir *IterationExpr) {
	// 字串遍歷: for i in 'abc'
	if p.currentToken.Type == lexer.STRING {
		ir.RangeStr = p.currentToken.Literal
		p.nextToken() // skip string
		ir.Range = &RangeExpression{
			Token:    p.currentToken,
			LeftInc:  true,
			RightInc: false,
		}
		return
	}

	switch p.currentToken.Type {
	case lexer.LBRACKET:
		// Peek ahead to tell a range ([a..b] / [..b] / [a..] / [..]) apart from an
		// anonymous slice literal ([a, b] / [a]). Consume nothing permanently —
		// restore before the real parse.
		state := p.saveState()
		p.nextToken() // skip [
		kind := 0     // 0 = unclassified, 1 = range, 2 = slice literal
		// `...` 收成單一 token 後，`[0...count)` 只剩一種可能：寫的人把
		// `[0..self.count)` 的 `..` 與 `.count` 連寫成三點。先歸為 range 讓
		// parseRangeBody 給出「這不是範圍運算子」的精確診斷，而不是含糊的
		// 「expected '..' ..., got ELLIPSIS3(...)」。
		if p.currentToken.Type == lexer.ELLIPSIS || p.currentToken.Type == lexer.ELLIPSIS3 {
			kind = 1 // [..b] / [..] / 三點誤寫
		} else {
			p.parseExpression(LOWEST)
			switch p.currentToken.Type {
			case lexer.ELLIPSIS, lexer.ELLIPSIS3:
				kind = 1 // [a..b] / [a..] / [a...b)
			case lexer.COMMA, lexer.RBRACKET:
				kind = 2 // [a, b] / [a]
			}
		}
		p.restoreState(state)
		switch kind {
		case 1:
			tok := p.currentToken // [
			p.nextToken()         // skip [
			p.parseRangeBody(ir, tok, true)
			return
		case 2:
			// 匿名切片: [1, 2, 3]
			sliceExpr := p.parseSliceLiteral()
			if sliceLit, ok := sliceExpr.(*SliceLiteral); ok {
				ir.RangeExpr = sliceLit
			}
			return
		default:
			p.saveErrorf("0iodav1i", "line %d, column %d: expected '..' for range or ','/']' for slice, got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return
		}
	case lexer.LPAREN:
		tok := p.currentToken // (
		p.nextToken()         // skip (
		p.parseRangeBody(ir, tok, false)
		return
	case lexer.IDENT:
		// 陣列/切片遍歷: for i in a, for i in a[1..3], for i in a[0]
		// 使用 parseExpression 處理後綴操作（索引/切片/方法呼叫等），
		// 並 push CTX_FOR_COND 防止 { 被當作 struct literal 消耗。
		p.ctx.push(CTX_FOR_COND)
		expr := p.parseExpression(LOWEST)
		p.ctx.pop()
		if expr != nil {
			ir.RangeExpr = expr
			// 通道接收迴圈：v <- ch: { ... }（每輪綁定三態 ?T）
			ir.IsChan = p.chanIterIsChan(ir)
		}
		return
	default:
		p.saveErrorf("ttlxcrgt", "line %d, column %d: expected '[' or '(' or string in range expression, got %s instead",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return
	}
}

// parseRangeBody parses the interior of a for-range interval AFTER the opening
// bracket (`[` or `(`) has been consumed, with EITHER bound optional:
//
//	start .. end closing   |   .. end closing   |   start .. closing   |   .. closing
//
// `leftInc` reflects the already-consumed opening bracket. currentToken must be
// the first token inside the brackets. On success ir.Range is set and
// currentToken is left on the token following the closing bracket; on a syntax
// error the error is recorded and ir.Range is left nil.
func (p *Parser) parseRangeBody(ir *IterationExpr, tok lexer.Token, leftInc bool) {
	var start, end Expression
	// `...` 不是範圍運算子：三點只在**陳述**位置合法，且必須獨佔一行。
	// 這裡單獨攔一次，是為了讓 `[0...count)` 這種「`..` 與 `.count` 連寫」的誤寫
	// 拿到「範圍運算子是 `..`，上界請寫 self.count」這種能直接照著改的訊息，
	// 而不是落到 parseExpression 的「`...` cannot be used in expression position」。
	if p.currentToken.Type == lexer.ELLIPSIS3 {
		p.rangeTripleDotError(p.currentToken)
		return
	}
	// Optional lower bound: absent iff the first token inside is `..`.
	if p.currentToken.Type != lexer.ELLIPSIS {
		start = p.parseExpression(LOWEST)
		if _, ok := start.(*FloatLiteral); ok {
			p.saveErrorf("vhpiqfim", "line %d, column %d: float range boundary not supported, use integers",
				p.currentToken.Line, p.currentToken.Column)
			return
		}
		if p.currentToken.Type == lexer.ELLIPSIS3 {
			p.rangeTripleDotError(p.currentToken)
			return
		}
		if p.currentToken.Type != lexer.ELLIPSIS {
			p.saveErrorf("nkr30oz0", "line %d, column %d: expected '..' in range expression, got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return
		}
	}
	p.nextToken() // skip ..
	// Optional upper bound: absent iff a closing bracket immediately follows `..`.
	if p.currentToken.Type != lexer.RBRACKET && p.currentToken.Type != lexer.RPAREN {
		end = p.parseExpression(LOWEST)
		if _, ok := end.(*FloatLiteral); ok {
			p.saveErrorf("c48g377y", "line %d, column %d: float range boundary not supported, use integers",
				p.currentToken.Line, p.currentToken.Column)
			return
		}
	}
	rightInc := false
	switch p.currentToken.Type {
	case lexer.RBRACKET:
		rightInc = true
	case lexer.RPAREN:
		rightInc = false
	default:
		p.saveErrorf("gazt89uv", "line %d, column %d: expected ']' or ')' in range expression, got %s instead",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return
	}
	p.nextToken() // skip ] or )
	ir.Range = &RangeExpression{
		Token:    tok,
		Start:    start,
		End:      end,
		LeftInc:  leftInc,
		RightInc: rightInc,
	}
}

// rangeTripleDotError 報告「範圍上界寫成了三點」。——`[0...count)` 是
// `[0..` 與 `.count` 連寫的結果：`...` 現在是單一的佔位陳述 token，不再是
// `..` + `.`，所以這行必須給出可直接照改的寫法，而不是讓讀者猜為什麼壞了。
func (p *Parser) rangeTripleDotError(tok lexer.Token) {
	p.errorf(tok, "elps1rng", "E_GENERAL",
		"`...` is not a range operator (line %d): the range operator is `..`, and `...` on its own is the no-op placeholder statement; here it looks like `..` glued to an implicit-self member, so name the receiver explicitly, e.g. `[0..self.count)`",
		tok.Line)
	// 吃掉這個 `...`。否則上層同步時會把它當成一條獨立陳述，再由
	// parseEmptyStatement 報 elps0ln0 + elps1ln1 —— 同一個誤寫吐三條訊息。
	if p.currentToken.Type == lexer.ELLIPSIS3 {
		p.nextToken()
	}
}

// parseBangLoop 解析 `!! { }`（恆真、無限循環）與 `! { }`（恆假、不執行）。
// loop = true → Condition 為 BooleanLiteral{true}；loop = false → false。
// 符號約定見 docs/docs/lang/symbol.md：`!!` = 真，`!` = 假。
func (p *Parser) parseBangLoop(loop bool) Statement {
	bangTok := p.currentToken
	stmt := &ForStatement{Token: bangTok}
	// !! / ! 後直接接 {
	p.nextToken() // skip !! / !
	stmt.Body = p.parseBlockStatement()
	p.nextToken() // skip body's }
	stmt.Condition = &BooleanLiteral{Token: bangTok, Value: loop}
	return stmt
}

// parseBoolLiteralLoop 解析 `true { }`（恆真、無限循環）與
// `false { }`（恆假、不執行）。前提：currentToken 為 TRUE/FALSE 且
// 緊接 LBRACE（由 parseStatement / parseLabeledStatement 保證）。
func (p *Parser) parseBoolLiteralLoop() Statement {
	tok := p.currentToken
	stmt := &ForStatement{Token: tok}
	p.nextToken() // skip true / false
	stmt.Body = p.parseBlockStatement()
	p.nextToken() // skip body's }
	stmt.Condition = &BooleanLiteral{Token: tok, Value: tok.Type == lexer.TRUE}
	return stmt
}

// isBoolLiteralLoopFirst 報告當前位置是否為 `true { }` / `false { }` 布林字面量循環。
// 前提：p.currentToken.Type 為 lexer.TRUE 或 lexer.FALSE。
// 只有當 `{` 緊接字面量（同行）時才算循環；`true` 單獨一行後接區塊是別的語法
// （例如 match 臂或條件判斷），不能誤判。
func (p *Parser) isBoolLiteralLoopFirst() bool {
	return p.peekToken.Type == lexer.LBRACE
}

// isCondLoopPrefix 報告當前位置是否為前置條件循環 `(cond) { ... }`。
// 前提：p.currentToken.Type == LPAREN。
// 掃描匹配的右括號後，下一個 token 必須是 `{`（因此必然與 `)` 同行 ——
// peek/look 會回傳 NEWLINE token，所以「換行後的 `{`」不會被誤判為循環，
// 與既有後綴式 `{ } (cond)` 的同行約定一致）。
// 匿名函式字面量 `(a i64, b) { }` 不算循環，由 isFunctionLiteral 排除。
func (p *Parser) isCondLoopPrefix() bool {
	isLoop, _ := p.condLoopPrefixScan()
	return isLoop
}

// condLoopPrefixScan 判斷 currentToken(`(`) 是否為前置條件循環，並回報條件
// 是否為「複合條件」（第一個括號組之後尚有二元運算子鏈）。
//
// 除了簡單條件 `(cond) { ... }`，也支援 compound 寫法：
//
//	(i < 3) && (i >= 0) { i ?= i + 1 }
//
// 等價於 `((i < 3) && (i >= 0)) { i ?= i + 1 }`：整條二元運算鏈都是循環條件，
// 而不是「一個被丟棄的表達式語句 + 一個只執行一次的裸區塊」。
// 後續 `{` 必須與條件最後一個 token 同行（與既有前綴式約定一致），
// 換行後的 `{` 仍視為獨立裸區塊。
func (p *Parser) condLoopPrefixScan() (bool, bool) {
	// token at index k: k==0 → currentToken; k==1 → peekToken; k>=2 → look(k-2)
	tokAt := func(k int) lexer.Token {
		switch k {
		case 0:
			return p.currentToken
		case 1:
			return p.peekToken
		default:
			return p.look(k - 2)
		}
	}
	depth := 0
	k := 0
	var inner []lexer.Token // depth==1 內部的 token（即括號內容）
	for {
		t := tokAt(k)
		if t.Type == lexer.EOF {
			return false, false
		}
		if t.Type == lexer.LPAREN {
			depth++
		} else if t.Type == lexer.RPAREN {
			depth--
			if depth == 0 {
				break
			}
		} else if depth == 1 {
			inner = append(inner, t)
		}
		k++
	}
	// k 現在在匹配的 ) 處；接著可能是 `{`（簡單條件）或二元運算子鏈（複合條件）。
	// 排除匿名函式字面量 `(a i64, b) { }` / `(a, b) { }`。
	// 這裡不能用 isFunctionLiteral：它對 `(n < 3) { }` 也回傳 true（它只掃到
	// 匹配的 `)` 再看後面是否 `{`，不檢查括號內容是否像參數列），會把條件循環
	// 誤判成函式字面量。參數列只能由 IDENT（可帶一個型別 IDENT）與逗號組成，
	// 而條件式必然含有運算子，因此：
	//   - 括號內出現逗號 → 參數列
	//   - 括號內是「名字 + 型別」兩個 IDENT → 參數列（`(a i64)`）
	//   - 其餘（含空括號 `()` 與單一 IDENT `(flag)`）→ 條件
	//
	// ⚠️ 單一 IDENT `(flag) { }` **必須**算條件循環。Nolang 的函式字面量參數
	// 一律要寫型別（parseFunctionLiteral 對 `(x)` 會報 "expected parameter type"），
	// 所以 `(flag)` 根本不是合法的參數列；它在敘述位置唯一可能的意義就是條件
	// 循環（`while flag { ... }`）。而本函式只在敘述位置被呼叫（parseStatement
	// 與 parseLabeledStatement），因此不存在「這裡其實是函式字面量」的情況。
	//
	// 歷史：這裡曾有一條 `len(inner) == 1 && IDENT → return false`，把 `(flag) { }`
	// 判成參數列 → 解析成什麼都不做的函式字面量敘述（死碼），迴圈一次都不執行。
	// 這正是 2026-09-24 修掉的 bug：rsa.no 的長度修剪全數失效，未修剪的 rn 讓
	// rsa-modpow 越界讀取並在 tests/https-server.no 造成 SIGSEGV；net.no 的
	// option match 與 ws.no 的填緩衝迴圈也一併變成死碼。
	for _, t := range inner {
		if t.Type == lexer.COMMA {
			return false, false
		}
	}
	if len(inner) == 2 && inner[0].Type == lexer.IDENT && inner[1].Type == lexer.IDENT {
		return false, false
	}

	// 複合條件：第一個 ) 之後接二元運算子 + 運算元，直到遇到同行 `{`。
	// 遇到 -> / : / NEWLINE / EOF 等非二元運算子即放棄（交還給地表達式 /
	// 單次 if 語句解析），避免把 `(a) && (b) -> { ... }` 誤判成循環。
	compound := false
	for k < 512 {
		next := tokAt(k + 1)
		if next.Type == lexer.LBRACE {
			return true, compound
		}
		if !isBinaryOp(next.Type) {
			return false, false
		}
		compound = true
		k++ // 消耗二元運算子
		// 右運算元允許前綴一元運算子（! / - / + / ~）
		for {
			ut := tokAt(k + 1).Type
			if ut == lexer.NOT || ut == lexer.SUB || ut == lexer.ADD || ut == lexer.TILDE {
				k++
				continue
			}
			break
		}
		op := tokAt(k + 1)
		switch op.Type {
		case lexer.LPAREN:
			d := 1
			k++
			for d > 0 {
				k++
				t := tokAt(k)
				if t.Type == lexer.EOF {
					return false, false
				}
				if t.Type == lexer.LPAREN {
					d++
				} else if t.Type == lexer.RPAREN {
					d--
				}
			}
		case lexer.IDENT, lexer.INT, lexer.FLOAT, lexer.STRING, lexer.CHAR,
			lexer.TRUE, lexer.FALSE, lexer.NIL, lexer.QUESTION:
			k++
			// 運算元後綴：.field / [idx] / (args)
		operandLoop:
			for {
				switch tokAt(k + 1).Type {
				case lexer.DOT:
					if tokAt(k+2).Type != lexer.IDENT {
						return false, false
					}
					k += 2
				case lexer.LBRACKET, lexer.LPAREN:
					open, close := lexer.LBRACKET, lexer.RBRACKET
					if tokAt(k+1).Type == lexer.LPAREN {
						open, close = lexer.LPAREN, lexer.RPAREN
					}
					d := 1
					k++
					for d > 0 {
						k++
						t := tokAt(k)
						if t.Type == lexer.EOF {
							return false, false
						}
						if t.Type == open {
							d++
						} else if t.Type == close {
							d--
						}
					}
				default:
					break operandLoop
				}
			}
		default:
			return false, false
		}
	}
	return false, false
}

// WarnCondLoopParens 是「複合條件前置循環缺少外層括號」警告的穩定診斷碼。
const WarnCondLoopParens = "W_COND_LOOP_PARENS"

// parseCondLoopPrefix 解析 `(cond) { body }` 前置條件循環。
// 前提：p.currentToken.Type == LPAREN，且 isCondLoopPrefix() 為 true。
// `(true)` → 無限循環；`(false)` / `()` → 不執行；`(cond)` → 條件循環。
// 語義與後綴式 `{ body } (cond)` 完全相同（皆為先測條件再執行主體）。
func (p *Parser) parseCondLoopPrefix() Statement {
	stmt := &ForStatement{Token: p.currentToken} // (
	if _, compound := p.condLoopPrefixScan(); compound {
		// 複合條件 `(a) && (b) { ... }`：從 `(` 開始解析整條條件表達式，
		// 語義等同 `((a) && (b)) { ... }`。CTX_FOR_COND 避免把 `{` 當 match/struct。
		// 警告使用者把整個條件括起來，避免被誤讀成「表達式語句 + 裸區塊」；
		// 警告字串隨 Program.Warnings 進 AST 快取，replay 時仍能提示。
		p.warnf(stmt.Token, "cmpndw01", WarnCondLoopParens,
			"compound condition in prefix loop is ambiguous; wrap the whole condition in parentheses, e.g. `(a && b) { ... }` or `((a) && (b)) { ... }`")
		p.ctx.push(CTX_FOR_COND)
		stmt.Condition = p.parseExpression(LOWEST)
		p.ctx.pop()
		if p.currentToken.Type != lexer.LBRACE {
			p.saveErrorf("irnz2m56", "line %d, column %d: expected '{' to open loop body, got %s",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return stmt
		}
		stmt.Body = p.parseBlockStatement()
		p.nextToken() // skip body's }
		return stmt
	}
	p.nextToken() // skip (
	// 空括號 () → 視為 false（不執行）
	if p.currentToken.Type == lexer.RPAREN {
		stmt.Condition = &BooleanLiteral{Token: p.currentToken, Value: false}
		p.nextToken() // skip )
	} else {
		p.ctx.push(CTX_FOR_COND)
		stmt.Condition = p.parseExpression(LOWEST)
		p.ctx.pop()
		if p.currentToken.Type != lexer.RPAREN {
			p.saveErrorf("l48rpvr9", "line %d, column %d: expected ')' to close loop condition, got %s",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return stmt
		}
		p.nextToken() // skip )
	}
	if p.currentToken.Type != lexer.LBRACE {
		p.saveErrorf("irnz2m56", "line %d, column %d: expected '{' to open loop body, got %s",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return stmt
	}
	stmt.Body = p.parseBlockStatement()
	p.nextToken() // skip body's }
	return stmt
}

// isCountLoopPrefix 報告當前位置是否為前置計數循環 `N * { ... }`
// （N 為整數字面量，可帶負號；`-3 * { }` 亦屬此式）。
// 前提：p.currentToken.Type 為 lexer.INT 或 lexer.SUB。
// 與乘法區分：`*` 之後必須緊接 `{`（乘法不可能以區塊為右運算元）。
func (p *Parser) isCountLoopPrefix() bool {
	// token at index k: k==1 → peekToken; k>=2 → look(k-2)
	tokAt := func(k int) lexer.Token {
		if k == 1 {
			return p.peekToken
		}
		return p.look(k - 2)
	}
	k := 1
	if p.currentToken.Type == lexer.SUB {
		// 負號後必須是整數字面量
		if tokAt(k).Type != lexer.INT {
			return false
		}
		k++
	}
	if tokAt(k).Type != lexer.MUL {
		return false
	}
	return tokAt(k+1).Type == lexer.LBRACE
}

// parseCountLoopPrefix 解析 `N * { body }` 前置計數循環。
// 前提：p.currentToken.Type 為 INT/SUB，且 isCountLoopPrefix() 為 true。
// 語義與後綴式 `{ body } * N` 相同（N ≤ 0 時不執行）。
func (p *Parser) parseCountLoopPrefix() Statement {
	tok := p.currentToken
	stmt := &ForStatement{Token: tok}
	negative := false
	if p.currentToken.Type == lexer.SUB {
		negative = true
		p.nextToken() // skip -
	}
	intToken := p.currentToken
	if intToken.Type != lexer.INT {
		p.saveErrorf("wnskovpc", "line %d, column %d: expected integer count before '*' in counted loop, got %s",
			intToken.Line, intToken.Column, intToken.Type.String())
		return stmt
	}
	value, err := strconv.ParseInt(intToken.Literal, 10, 64)
	if err != nil {
		p.saveErrorf("cfw15ncb", "line %d, column %d: could not parse %q as integer",
			intToken.Line, intToken.Column, intToken.Literal)
		return stmt
	}
	if negative {
		value = -value
		intToken.Literal = "-" + intToken.Literal
	}
	stmt.CountExpr = &IntegerLiteral{Token: intToken, Value: value}
	p.nextToken() // skip INT
	if p.currentToken.Type != lexer.MUL {
		p.saveErrorf("tosnl9r7", "line %d, column %d: expected '*' between count and loop body, got %s",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return stmt
	}
	p.nextToken() // skip *
	if p.currentToken.Type != lexer.LBRACE {
		p.saveErrorf("sckw2o8b", "line %d, column %d: expected '{' to open counted loop body, got %s",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return stmt
	}
	stmt.Body = p.parseBlockStatement()
	p.nextToken() // skip body's }
	return stmt
}

// parseStarContinueOrExpr handles a `*` at the start of a statement.
// It is treated as a `continue` shorthand (`*` or `* #1`) when the next
// token indicates statement termination (NEWLINE/EOF/SEMICOLON/RBRACE)
// or a label (LABEL/IDENT). Otherwise it falls back to normal expression
// parsing (pointer dereference, multiplication, etc.).
func (p *Parser) parseStarContinueOrExpr() Statement {
	// Look ahead one token: if it is NEWLINE/EOF/SEMICOLON/RBRACE/LABEL/IDENT,
	// treat `*` as continue.
	switch p.peekToken.Type {
	case lexer.NEWLINE, lexer.EOF, lexer.SEMICOLON, lexer.RBRACE, lexer.LABEL, lexer.IDENT:
		stmt := &ContinueStatement{Token: p.currentToken}
		p.nextToken() // skip MUL
		if p.currentToken.Type == lexer.LABEL || p.currentToken.Type == lexer.IDENT {
			stmt.Label = p.currentToken.Literal
			if p.currentToken.Type == lexer.LABEL {
				stmt.LabelKind = LabelNumeric
			} else {
				stmt.LabelKind = LabelText
			}
			p.nextToken()
		}
		return stmt
	}
	return p.parseExpressionStatement()
}

// parseStarStarBreak handles a `**` at the start of a statement as
// a `break` shorthand, optionally followed by a label.
func (p *Parser) parseStarStarBreak() Statement {
	stmt := &BreakStatement{Token: p.currentToken}
	p.nextToken() // skip STAR_STAR
	if p.currentToken.Type == lexer.LABEL || p.currentToken.Type == lexer.IDENT {
		stmt.Label = p.currentToken.Literal
		if p.currentToken.Type == lexer.LABEL {
			stmt.LabelKind = LabelNumeric
		} else {
			stmt.LabelKind = LabelText
		}
		p.nextToken()
	}
	return stmt
}

// parseLabeledStatement 解析帶 #N 標籤的循環語句：
//
//	#1 i <- [0..256): { ... }   bare range-for
//	#1 { ... } (true)           infinite loop (new style)
//	#1!! { ... }                infinite loop (deprecated)
//	#1 { ... } * N              counted loop (N 為常數計數)
//	#1 x == 1: { ... }          conditional
//
// 標籤名存到 ForStatement.Label，可被 break/continue 引用。
func (p *Parser) parseLabeledStatement() Statement {
	label := p.currentToken.Literal
	p.nextToken() // skip LABEL token

	var stmt Statement
	switch p.currentToken.Type {
	case lexer.BANG_BANG:
		stmt = p.parseBangLoop(true)
	case lexer.NOT:
		// #1 ! { } → 不執行
		stmt = p.parseBangLoop(false)
	case lexer.LPAREN:
		// #1 (cond) { } 前置條件循環
		if p.isCondLoopPrefix() {
			stmt = p.parseCondLoopPrefix()
		} else {
			p.saveErrorf("9ljl8qke", "line %d, column %d: expected loop body after label #%s, got '(' without '(cond) { }'",
				p.currentToken.Line, p.currentToken.Column, label)
			return nil
		}
	case lexer.TRUE, lexer.FALSE:
		// #1 true { } / #1 false { }
		if p.isBoolLiteralLoopFirst() {
			stmt = p.parseBoolLiteralLoop()
		} else {
			p.saveErrorf("8xy43fpc", "line %d, column %d: expected loop body after label #%s, got %s without '{ }'",
				p.currentToken.Line, p.currentToken.Column, label, p.currentToken.Literal)
			return nil
		}
	case lexer.INT, lexer.SUB:
		// #1 N * { } 前置計數循環
		if p.isCountLoopPrefix() {
			stmt = p.parseCountLoopPrefix()
		} else {
			p.saveErrorf("6a6jynsl", "line %d, column %d: expected loop body after label #%s, got %s without '* N' or '* { }'",
				p.currentToken.Line, p.currentToken.Column, label, p.currentToken.Literal)
			return nil
		}
	case lexer.LBRACE:
		// Counted loop: #1 { ... } * N
		if p.isCountedLoopBlockFirst() {
			stmt = p.parseCountedLoopBlockFirst()
		} else if p.isCondLoopBlockFirst() {
			// Conditional/infinite loop: #1 { ... } (cond) / #1 { ... } (true)
			stmt = p.parseCondLoopBlockFirst()
		} else {
			p.saveErrorf("obm5gtx3", "line %d, column %d: expected loop body after label #%s, got { without '* N' or '(cond)' or '(true)'",
				p.currentToken.Line, p.currentToken.Column, label)
			return nil
		}
	case lexer.IDENT, lexer.UNDERSCORE:
		// Two possibilities:
		//   bare range-for:  #1 i <- [0..256): { ... }
		//   conditional:     #1 x == 1: { ... }
		// Disambiguate by checking whether the second token is ARROW.
		if p.peekToken.Type == lexer.ARROW {
			stmt = p.parseForStatement()
		} else {
			// Conditional: parse an expression, then expect : and a block.
			exprTok := p.currentToken
			expr := p.parseExpression(LOWEST)
			if p.currentToken.Type == lexer.COLON {
				p.nextToken() // skip :
			}
			for p.currentToken.Type == lexer.NEWLINE {
				p.nextToken()
			}
			bs := &BlockStatement{Token: p.currentToken}
			if p.currentToken.Type == lexer.LBRACE {
				bs = p.parseBlockStatement()
				p.nextToken() // skip body's }
			}
			stmt = &ExpressionStatement{
				Token: exprTok,
				Expression: &IfExpression{
					Token:       exprTok,
					Condition:   expr,
					Consequence: bs,
				},
			}
		}
	default:
		p.saveErrorf("r28q9t6z", "line %d, column %d: expected loop body after label #%s, got %s",
			p.currentToken.Line, p.currentToken.Column, label, p.currentToken.Type.String())
		return nil
	}

	if stmt == nil {
		return nil
	}
	// Attach the label to the ForStatement (or wrap the conditional
	// expression statement in a ForStatement with Label set, so that
	// break/continue to this label works uniformly).
	if fs, ok := stmt.(*ForStatement); ok {
		fs.Label = label
		return fs
	}
	// Conditional: turn the ExpressionStatement into a labeled ForStatement
	// whose body is the IfExpression.
	es, ok := stmt.(*ExpressionStatement)
	if !ok {
		return stmt
	}
	ifExpr, ok := es.Expression.(*IfExpression)
	if !ok {
		return stmt
	}
	fs := &ForStatement{
		Token: es.Token,
		Label: label,
		Body:  ifExpr.Consequence,
	}
	// Store the IfExpression in Condition so the AST still carries the
	// original conditional semantics; transpiler can recognise this pattern.
	fs.Condition = ifExpr
	// 顯式標記此 ForStatement 為條件包裝合成，避免下游依賴指標相等啟發式。
	fs.IsCondWrapper = true
	return fs
}

// isCountedLoopBlockFirst 報告當前位置是否為 `{ ... } * N` 計數循環。
// 前提：p.currentToken.Type == LBRACE。
// 掃描匹配的大括號後，檢查是否跟著 MUL INT（INT 後須為 NEWLINE/EOF/SEMICOLON，
// 確保是語句級計數而非乘法延續）。
func (p *Parser) isCountedLoopBlockFirst() bool {
	depth := 1
	// token 索引：1 = peekToken，k >= 2 => look(k-2)
	i := 1
	for {
		var tok lexer.Token
		if i == 1 {
			tok = p.peekToken
		} else {
			tok = p.look(i - 2)
		}
		if tok.Type == lexer.EOF {
			return false
		}
		if tok.Type == lexer.LBRACE {
			depth++
		} else if tok.Type == lexer.RBRACE {
			depth--
			if depth == 0 {
				// 找到匹配的 }，檢查後續 * [(-)? INT] <stmt-end>
				mulTok := p.look(i - 1)
				if mulTok.Type != lexer.MUL {
					return false
				}
				// 可選負號
				signTok := p.look(i)
				intIdx := i
				if signTok.Type == lexer.SUB {
					intIdx = i + 1
				}
				intTok := p.look(intIdx)
				if intTok.Type != lexer.INT {
					return false
				}
				// INT 後必須是語句結束，避免與 `} * n`（n 為變數的乘法）等歧義
				afterInt := p.look(intIdx + 1)
				switch afterInt.Type {
				case lexer.NEWLINE, lexer.EOF, lexer.SEMICOLON, lexer.RBRACE:
					return true
				}
				return false
			}
		}
		i++
	}
}

// parseCountedLoopBlockFirst 解析 `{ body } * N` 計數循環。
// 前提：p.currentToken.Type == LBRACE，且 isCountedLoopBlockFirst() 為 true。
func (p *Parser) parseCountedLoopBlockFirst() Statement {
	stmt := &ForStatement{Token: p.currentToken} // LBRACE
	stmt.Body = p.parseBlockStatement()
	p.nextToken() // skip body's }
	// 期望 * INT
	if p.currentToken.Type != lexer.MUL {
		p.saveErrorf("h6du6sag", "line %d, column %d: expected '*' after block in counted loop, got %s",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return stmt
	}
	p.nextToken() // skip *
	// 可選負號
	negative := false
	if p.currentToken.Type == lexer.SUB {
		negative = true
		p.nextToken() // skip -
	}
	if p.currentToken.Type != lexer.INT {
		p.saveErrorf("yk8jbowb", "line %d, column %d: expected integer count after '*' in counted loop, got %s",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return stmt
	}
	intToken := p.currentToken
	value, err := strconv.ParseInt(intToken.Literal, 10, 64)
	if err != nil {
		p.saveErrorf("743idjpl", "line %d, column %d: could not parse %q as integer",
			intToken.Line, intToken.Column, intToken.Literal)
		return nil
	}
	if negative {
		value = -value
		intToken.Literal = "-" + intToken.Literal
	}
	stmt.CountExpr = &IntegerLiteral{
		Token: intToken,
		Value: value,
	}
	p.nextToken() // skip INT
	return stmt
}

// isCondLoopBlockFirst 報告當前位置是否為 `{ ... } (cond)` 條件循環或 `{ ... } (true)` 無限循環。
// 前提：p.currentToken.Type == LBRACE。
// 掃描匹配的大括號後，檢查是否跟著匹配的括號，且括號後為語句結束。
// `(true)` → 無限循環；`(cond)` → 條件循環。
func (p *Parser) isCondLoopBlockFirst() bool {
	// token at index k: k==1 → peekToken; k>=2 → look(k-2)
	tokAt := func(k int) lexer.Token {
		if k == 1 {
			return p.peekToken
		}
		return p.look(k - 2)
	}
	// 掃描匹配的大括號（當前 token 是開頭的 {）
	depth := 1
	k := 1
	for {
		t := tokAt(k)
		if t.Type == lexer.EOF {
			return false
		}
		if t.Type == lexer.HASH_LBRACE {
			// 註解指令 #{ ... } 的結尾 } 並非程式碼區塊的結束，跳過整個
			// 註解，避免其 } 讓大括號配對提前結束，導致：
			//   (a) 錯誤地把內含註解的 `{ } (cond)` 條件迴圈誤判為普通區塊；
			//   (b) 前向掃描把註解 } 當成某個區塊的結尾，使 isCondLoopBlockFirst
			//       誤報 cond-loop，進而讓 parseCondLoopBlockFirst 錯誤消費後續
			//       程式碼（表現為下游莫名其妙的 parse 錯誤，例如 (x << n) 被當成
			//       函數呼叫引數列而報 "expected comma or right parenthesis"）。
			k++
			for {
				tt := tokAt(k)
				if tt.Type == lexer.EOF {
					return false
				}
				k++
				if tt.Type == lexer.RBRACE {
					break
				}
			}
			continue
		}
		if t.Type == lexer.LBRACE {
			depth++
		} else if t.Type == lexer.RBRACE {
			depth--
			if depth == 0 {
				break
			}
		}
		k++
	}
	// k 在匹配的 } 處；下一個 token (k+1) 應為 LPAREN
	if tokAt(k+1).Type != lexer.LPAREN {
		return false
	}
	// Disambiguate a genuine `{ body } (cond)` conditional loop from a function
	// body's `}` that happens to be followed by the `()` of the NEXT definition
	// (e.g. `func-a = () { ... }` then `func-b = () { ... }`). In a real loop the
	// `(` (loop condition) is attached to the same line as the closing `}`; a
	// following definition puts its `()` on the next line. Without this, the
	// lookahead wrongly treats the subsequent definition's `()` as a loop
	// condition and emits a spurious "expected '(' after block in loop" error.
	if tokAt(k).Line != tokAt(k+1).Line {
		return false
	}
	// 掃描匹配的括號，從 k+2 開始
	pdepth := 1
	m := k + 2
	for {
		t := tokAt(m)
		if t.Type == lexer.EOF {
			return false
		}
		if t.Type == lexer.LPAREN {
			pdepth++
		} else if t.Type == lexer.RPAREN {
			pdepth--
			if pdepth == 0 {
				break
			}
		}
		m++
	}
	// m 在匹配的 ) 處；下一個 token (m+1) 必須是語句結束
	switch tokAt(m + 1).Type {
	case lexer.NEWLINE, lexer.EOF, lexer.SEMICOLON, lexer.RBRACE:
		return true
	}
	return false
}

// parseCondLoopBlockFirst 解析 `{ body } (cond)` 條件循環或 `{ body } (true)` 無限循環。
// 前提：p.currentToken.Type == LBRACE，且 isCondLoopBlockFirst() 為 true。
// `(true)` → 無限循環（Condition 為 BooleanLiteral{Value: true}）；`(cond)` → 條件循環。
func (p *Parser) parseCondLoopBlockFirst() Statement {
	stmt := &ForStatement{Token: p.currentToken} // LBRACE
	stmt.Body = p.parseBlockStatement()
	p.nextToken() // skip body's }
	// 期望 (
	if p.currentToken.Type != lexer.LPAREN {
		p.saveErrorf("t0f6p9jl", "line %d, column %d: expected '(' after block in loop, got %s",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return stmt
	}
	p.nextToken() // skip (
	// 空括號 () → 視為 false（不執行），等價於 (false)
	if p.currentToken.Type == lexer.RPAREN {
		p.nextToken() // skip )
		stmt.Condition = &BooleanLiteral{Token: p.currentToken, Value: false}
		return stmt
	}
	// 解析條件表達式
	p.ctx.push(CTX_FOR_COND)
	stmt.Condition = p.parseExpression(LOWEST)
	p.ctx.pop()
	if p.currentToken.Type != lexer.RPAREN {
		p.saveErrorf("n5ksyzmi", "line %d, column %d: expected ')' to close loop condition, got %s",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return stmt
	}
	p.nextToken() // skip )
	return stmt
}

// indexElementType 從陣列/切片/字串型別字串推導索引元素型別。
// "[]str" → "str"；"[]byte" → "byte"；"[]i64" → "i64"；"str" → "str"（字串索引返回單字元字串）。
// 無法推導時返回空字串。
func indexElementType(recvType string) string {
	recvType = strings.TrimSpace(recvType)
	if recvType == "" {
		return ""
	}
	// str 索引返回 str（Nolang 語義：str[i] 返回單字元字串）
	if recvType == "str" {
		return "str"
	}
	// []T 索引返回 T
	if strings.HasPrefix(recvType, "[]") {
		return strings.TrimPrefix(recvType, "[]")
	}
	// [N]T 索引返回 T
	if ty.IsContainerRaw(recvType) {
		if idx := strings.Index(recvType, "]"); idx > 0 {
			return recvType[idx+1:]
		}
	}
	return ""
}
