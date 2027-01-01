// expr.go — 表达式解析：优先级表、Pratt 前缀/中缀、字面量、if、call、slice、map 等。
package parser

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/lizongying/nolang/lexer"
)

// 优先级常量
const (
	LOWEST      = iota
	COMMA       // ,
	CONDITIONAL // ?:
	LOGICAL_OR  // ||
	LOGICAL_AND // &&
	EQUALS      // ==
	LESSGREATER // >, <, <=, >=
	SUM         // +, -
	PRODUCT     // *, /, %
	PREFIX      // !, -
	CALL        // function call
)

var precedences = map[lexer.TokenType]int{
	lexer.COMMA:             COMMA,
	lexer.QUESTION:          CONDITIONAL,
	lexer.AS:                CONDITIONAL, // `as` cast: lower than arithmetic, higher than assignment
	lexer.LOR:               LOGICAL_OR,
	lexer.LAND:              LOGICAL_AND,
	lexer.EQUALS:            EQUALS,
	lexer.NOT_EQUALS:        EQUALS,
	lexer.LESS:              LESSGREATER,
	lexer.LESS_EQUALS:       LESSGREATER,
	lexer.GREATER:           LESSGREATER,
	lexer.GREATER_EQUALS:    LESSGREATER,
	lexer.SHL:               PRODUCT,
	lexer.SHR:               PRODUCT,
	lexer.AND:               PRODUCT,
	lexer.OR:                SUM,
	lexer.XOR:               SUM,
	lexer.ADD:               SUM,
	lexer.SUB:               SUM,
	lexer.MUL:               PRODUCT,
	lexer.QUO:               PRODUCT,
	lexer.MOD:               PRODUCT,
	lexer.LPAREN:            CALL,
	lexer.QUESTION_QUESTION: CONDITIONAL, // ?? 兜底（nil + err），優先級同三元
}

// infixOperators 是 precedences map 中真正的中綴二元運算符集合。
// precedences map 還包含非中綴 token（COMMA/QUESTION/AS/LPAREN），
// 此集合用於區分，消除 parseExpression 中手工 if 鏈與 precedences map 的雙源問題。
var infixOperators = map[lexer.TokenType]bool{
	lexer.LOR: true, lexer.LAND: true,
	lexer.EQUALS: true, lexer.NOT_EQUALS: true,
	lexer.LESS: true, lexer.LESS_EQUALS: true,
	lexer.GREATER: true, lexer.GREATER_EQUALS: true,
	lexer.SHL: true, lexer.SHR: true, lexer.AND: true,
	lexer.OR: true, lexer.XOR: true,
	lexer.ADD: true, lexer.SUB: true,
	lexer.MUL: true, lexer.QUO: true, lexer.MOD: true,
}

func (p *Parser) peekPrecedence() int {
	if p.ctx.contains(CTX_MATCH_ARM) && p.peekToken.Type == lexer.RARROW {
		return LOWEST
	}
	if p, ok := precedences[p.peekToken.Type]; ok {
		return p
	}
	return LOWEST
}

func (p *Parser) currentPrecedence() int {
	if p.ctx.contains(CTX_MATCH_ARM) && p.currentToken.Type == lexer.RARROW {
		return LOWEST
	}
	if p, ok := precedences[p.currentToken.Type]; ok {
		return p
	}
	return LOWEST
}

// atStatementStart reports whether the token BEFORE the current one can end a
// statement. Used by `co`, which produces no value: a spawn can only stand
// alone, so its left neighbour has to be a statement boundary (newline,
// semicolon, an opening/closing brace of a block, a match arm's `->`) rather
// than `=` or `(`. ILLEGAL is the zero TokenType, i.e. the start of the file.
func (p *Parser) atStatementStart() bool {
	switch p.prevToken.Type {
	case lexer.NEWLINE, lexer.SEMICOLON, lexer.LBRACE, lexer.RBRACE,
		lexer.EOF, lexer.RARROW, lexer.COLON, lexer.ILLEGAL:
		return true
	}
	return false
}

func (p *Parser) parseExpression(precedence int) Expression {
	// Skip newlines within expressions (multi-line array/slice literals, etc.)
	for p.currentToken.Type == lexer.NEWLINE {
		p.nextToken()
	}

	var leftExp Expression

	switch p.currentToken.Type {
	case lexer.IDENT, lexer.IN, lexer.MATCH:
		leftExp = p.parseIdentifier()
		// 處理後綴 ++ / --
		isIncDec := false
		if p.currentToken.Type == lexer.INC {
			leftExp = &InfixExpression{
				Token:    p.currentToken,
				Left:     leftExp,
				Operator: "++",
				Right:    nil,
			}
			p.nextToken()
			isIncDec = true
		} else if p.currentToken.Type == lexer.DEC {
			leftExp = &InfixExpression{
				Token:    p.currentToken,
				Left:     leftExp,
				Operator: "--",
				Right:    nil,
			}
			p.nextToken()
			isIncDec = true
		}
		// expr: { ... } or expr { ... } → match or struct literal
		hasColonBeforeBrace := p.currentToken.Type == lexer.COLON && p.peekToken.Type == lexer.LBRACE
		// Only consume `:` from `: {` at the top expression level (precedence == LOWEST)
		// to avoid stealing `:` from bare condition for-loops like `i < n: { body }`
		// where the `: {` follows the right operand of an infix expression.
		// Save state before consuming `:` so we can restore it if the block
		// turns out to be a bare condition for-loop (e.g. `n: { body }`).
		var preColonState parserState
		colonConsumed := false
		if hasColonBeforeBrace && precedence == LOWEST && !p.ctx.contains(CTX_FOR_COND) && !p.ctx.contains(CTX_MATCH_COND) && !isIncDec {
			preColonState = p.saveState()
			p.nextToken() // skip :
			colonConsumed = true
		}
		if p.currentToken.Type == lexer.LBRACE && !p.ctx.contains(CTX_FOR_COND) && !p.ctx.contains(CTX_MATCH_COND) && !isIncDec {
			if p.classifyBlockAtCurrent() == blockMatch && !hasColonBeforeBrace {
				p.warnf(p.currentToken, "b9cf2s8p", "W_DEPRECATED_BRACE",
					"'x { ... }' is deprecated, use 'x: { ... }' instead")
			}
			blockHandled := false
			if p.classifyBlockAtCurrent() == blockStruct {
				result := p.parseStructLiteral(leftExp)
				if result != nil {
					leftExp = result
					blockHandled = true
				} else {
					state := p.saveState()
					me := p.parseMatchExprFrom(leftExp)
					if me != nil {
						leftExp = me
						blockHandled = true
					} else {
						p.restoreState(state)
					}
				}
			} else {
				state := p.saveState()
				me := p.parseMatchExprFrom(leftExp)
				if me != nil {
					leftExp = me
					blockHandled = true
				} else {
					p.restoreState(state)
				}
			}
			// If the block was not a struct or match, restore `:` so that
			// parseExpressionStatement can handle `cond: { body }` as a for-loop.
			if !blockHandled && colonConsumed {
				p.restoreState(preColonState)
			}
		}

	case lexer.INT:
		leftExp = p.parseIntegerLiteral()

	case lexer.FLOAT:
		leftExp = p.parseFloatLiteral()

	case lexer.STRING:
		leftExp = p.parseStringLiteral()

	case lexer.CHAR:
		leftExp = &CharLiteral{
			Token: p.currentToken,
			Value: p.currentToken.Literal,
		}
		p.nextToken()

	case lexer.REGEX:
		leftExp = &RegexLiteral{
			Token:   p.currentToken,
			Pattern: p.currentToken.Literal,
			Flags:   p.currentToken.Raw,
		}
		p.nextToken()

	case lexer.TRUE:
		expr := &BooleanLiteral{
			Token: p.currentToken,
			Value: true,
		}
		p.nextToken()
		leftExp = expr

	case lexer.FALSE:
		expr := &BooleanLiteral{
			Token: p.currentToken,
			Value: false,
		}
		p.nextToken()
		leftExp = expr

	case lexer.NIL:
		leftExp = p.parseNilLiteral()

	case lexer.ELLIPSIS3:
		// `...` 是佔位**陳述**，不是表達式：它不產生任何值，所以 `x = ...`、
		// `f(...)`、match 臂 `fail -> ...` 都不合法。要在臂體裡寫佔位，用區塊
		// `-> { ... }`（`...` 自成一行）。
		p.errorf(p.currentToken, "elps0exp", "E_GENERAL",
			"`...` is a no-op placeholder statement and has no value, so it cannot be used in expression position (line %d); write it on a line of its own inside a block, e.g. `-> {` newline `    ...` newline `}`",
			p.currentToken.Line)
		p.nextToken()
		return nil

	case lexer.ELLIPSIS:
		// ..identifier represents super.identifier
		if p.peekToken.Type == lexer.IDENT {
			superTok := p.currentToken
			p.nextToken() // skip .. → now at IDENT
			leftExp = &DotExpression{
				Token:    p.currentToken,
				Receiver: &Identifier{Token: superTok, Value: "super"},
				Property: p.currentToken.Literal,
			}
			p.nextToken()
		} else {
			p.nextToken()
			return nil
		}

	case lexer.DOT:
		// . alone = self, .property = self.property
		tok := p.currentToken
		p.nextToken() // consume DOT → now at token after .
		if p.currentToken.Type == lexer.IDENT {
			// .property → DotExpression(self.property)
			leftExp = &DotExpression{
				Token:    p.currentToken,
				Receiver: &Identifier{Token: tok, Value: "self"},
				Property: p.currentToken.Literal,
			}
			p.nextToken()
		} else {
			// . alone → self
			leftExp = &Identifier{Token: tok, Value: "self"}
		}

	case lexer.AS:
		// `as` is now handled as a postfix cast operator after the prefix
		// expression is parsed (see AS handling after the infix loop below).
		// If we reach here, `as` appeared where an expression was expected,
		// which is a parse error. Skip it and return nil.
		p.saveErrorfFix("axj3m1pb", []DiagnosticFix{{
			Description: "remove the leading 'as'; it is only valid after a value as a cast, e.g. `expr as *byte`",
		}}, "line %d, column %d: unexpected 'as' at start of expression",
			p.currentToken.Line, p.currentToken.Column)
		p.nextToken()
		return nil

	case lexer.PTR:
		leftExp = p.parsePointerType()

	case lexer.QUESTION:
		// ? = nil
		leftExp = &NilLiteral{Token: p.currentToken}
		p.nextToken()

	case lexer.AND:
		// `&x` = address-of (native modules only, `#{native}`). Binary `&`
		// remains bitwise AND and is handled by the infix loop below.
		leftExp = p.parsePrefixExpression()
	case lexer.SUB:
		leftExp = p.parsePrefixExpression()

	case lexer.TILDE:
		// ~expr = bitwise NOT (prefix operator)
		// Note: at statement level, ~match is handled separately in parseStatement.
		// Here we are in expression context, so ~ is always bitwise NOT.
		leftExp = p.parsePrefixExpression()

	case lexer.NOT:
		// ! = false (standalone), !expr = prefix NOT
		// RARROW is included so a bare `!` acting as `false` terminates before a
		// match/if-then `->` (e.g. `f == ! -> body` parses as `f == false -> body`,
		// letting the formatter simplify it to `! f -> body`). `->` never starts an
		// expression, so a real prefix-NOT (`!x -> body`, peek is IDENT) is unaffected.
		switch p.peekToken.Type {
		case lexer.NEWLINE, lexer.SEMICOLON, lexer.EOF, lexer.RPAREN, lexer.RBRACE, lexer.RBRACKET, lexer.RARROW:
			leftExp = &BooleanLiteral{Token: p.currentToken, Value: false}
			p.nextToken()
		default:
			leftExp = p.parsePrefixExpression()
		}

	case lexer.BANG_BANG:
		// !! → true (standalone boolean)
		leftExp = &BooleanLiteral{Token: p.currentToken, Value: true}
		p.nextToken()

	case lexer.LPAREN:
		// Detect anonymous function: (a i64, b i64) { ... }
		// CTX_FOR_COND 下不可能是函式字面量；若不禁掉，複合循環條件
		// `(a) || (b) { ... }` 的右運算元 `(b) { ... }` 會被吃成函式字面量。
		if !p.ctx.contains(CTX_FOR_COND) && p.isFunctionLiteral() {
			leftExp = p.parseFunctionLiteral()
		} else {
			leftExp = p.parseGroupedExpression()
		}

	case lexer.IF:
		leftExp = p.parseIfExpression()

	case lexer.CO:
		// When `co` is followed by `.`, it is a module-qualified name
		// (e.g. a module literally named `co`), not the spawn keyword.
		if p.peekToken.Type == lexer.DOT {
			leftExp = &Identifier{
				Token: p.currentToken,
				Value: p.currentToken.Literal,
			}
			p.nextToken()
		} else {
			leftExp = p.parseCoOrThreadSpawn(false)
		}

	// case lexer.FUNC:
	// 	// 打印调试信息
	// 	leftExp = p.parseFunctionLiteral()
	// 	// 打印调试信息
	// 	// 函数字面量解析完成后，currentToken 已经指向了函数体后面的令牌
	// 	// 不需要再调用 p.nextToken()
	case lexer.LBRACKET:
		// 切片语法：[1, 2, 3]
		leftExp = p.parseSliceLiteral()

	case lexer.LBRACE:
		if p.classifyBlockAtCurrent() == blockStruct {
			// 匿名結構體字面量：{ field: value, ... }
			result := p.parseStructLiteral(nil)
			if result != nil {
				leftExp = result
			} else {
				p.nextToken()
				return nil
			}
		} else if p.classifyBlockAtCurrent() == blockMatch {
			leftExp = p.parseBareMatchExpr()
		} else {
			p.nextToken()
			return nil
		}

	case lexer.ILLEGAL:
		// ILLEGAL token（如多字符雙引號字串）— 報告詞法錯誤並跳過
		p.reportIllegalToken(p.currentToken)
		p.nextToken()
		return nil

	default:
		// 中綴運算符不可能出現在運算式開頭。舊版在這裡靜默跳過，等於把
		// `%0` 這種輸入解析成「一條 nil 表達式語句 + 一條 0 語句」且零診斷；
		// fmt 會把那條幽靈語句印成空行、下一遍再吞掉，形成不冪等。
		// 在運算子位置直接報錯，讓呼叫端在格式化／編譯前就拒絕這份 AST。
		// 終止符（`;`、`}`、EOF、`->` …）仍走原本靜默路徑：缺 operand 的診斷
		// 由外層建構負責，不能在此一律報錯。
		if isBinaryOp(p.currentToken.Type) {
			p.errorf(p.currentToken, "m0db1nfx", "E_GENERAL",
				"unexpected '%s' at start of expression", p.currentToken.Literal)
		}
		p.nextToken()
		return nil
	}

	// 处理点操作符、函数调用、切片和结构体字面量
	for p.currentToken.Type == lexer.DOT || p.currentToken.Type == lexer.LPAREN || p.currentToken.Type == lexer.LBRACKET || p.currentToken.Type == lexer.LBRACE {
		if p.currentToken.Type == lexer.DOT {
			p.nextToken()
			if p.currentToken.Type != lexer.IDENT {
				if p.currentToken.Type == lexer.ILLEGAL && p.currentToken.ErrMsg != "" {
					// A leading double underscore ('__') now lexes as ILLEGAL
					// with an explanatory ErrMsg (see lexer.go) instead of the
					// confusing bare "got UNDERSCORE" the wildcard token used to
					// produce. Surface that message so the rejection is clean.
					p.saveErrorf("11069k6b", "line %d, column %d: %s",
						p.currentToken.Line, p.currentToken.Column, p.currentToken.ErrMsg)
				} else {
					p.saveErrorf("09qseik5", "line %d, column %d: expected identifier after dot, got %s instead",
						p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				}
				return nil
			}
			dotExpr := &DotExpression{
				Token:    p.currentToken,
				Receiver: leftExp,
				Property: p.currentToken.Literal,
			}
			p.nextToken()
			leftExp = dotExpr
		} else if p.currentToken.Type == lexer.LESS {
			// 泛型引數：arr_to_vec<N>(...)
			callExpr := &CallExpression{
				Token:       p.currentToken,
				Function:    leftExp,
				GenericArgs: []Expression{},
				Arguments:   []Expression{},
			}
			p.nextToken()
			for {
				arg := p.parseArgument()
				if arg != nil {
					callExpr.GenericArgs = append(callExpr.GenericArgs, arg)
				}
				if p.currentToken.Type == lexer.GREATER {
					p.nextToken()
					break
				}
				if p.currentToken.Type != lexer.COMMA {
					p.saveErrorf("9c615d3t", "line %d, column %d: expected ',' or '>' in generic args, got %s instead",
						p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
					return nil
				}
				p.nextToken()
			}
			if p.currentToken.Type != lexer.LPAREN {
				p.saveErrorf("dumlt7oj", "line %d, column %d: expected '(' after generic args, got %s instead",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return nil
			}
			p.nextToken()
			// 解析實參
			if p.currentToken.Type != lexer.RPAREN {
				for {
					arg := p.parseArgument()
					if arg != nil {
						callExpr.Arguments = append(callExpr.Arguments, arg)
					}
					if p.currentToken.Type == lexer.COMMA {
						p.nextToken()
					} else if p.currentToken.Type == lexer.RPAREN {
						p.nextToken()
						break
					} else {
						p.saveErrorf("gaewcwmo", "line %d, column %d: expected comma or right parenthesis, got %s instead",
							p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
						return nil
					}
				}
			}
			leftExp = callExpr
		} else if p.currentToken.Type == lexer.LPAREN {
			// 检查是否为切片范围语法 nums(1..3)
			state := p.saveState()
			p.nextToken() // skip (
			isRange := p.currentToken.Type == lexer.ELLIPSIS ||
				(p.currentToken.Type == lexer.INT && p.peekToken.Type == lexer.ELLIPSIS) ||
				(p.currentToken.Type == lexer.IDENT && p.peekToken.Type == lexer.ELLIPSIS)
			p.restoreState(state)
			if isRange {
				leftExp = p.parseSliceExpression(leftExp)
			} else {
				leftExp = p.parseCallExpression(leftExp)
			}
		} else if p.currentToken.Type == lexer.LBRACKET {
			// 在 match arm inline body 上下文中，`[` 可能是下一個 arm 的 range pattern（如 [0..60)），
			// 而非當前 body 的切片操作。檢測 `[` 後是否為 range pattern，若是則停止解析。
			if p.ctx.contains(CTX_MATCH_ARM) && p.isRangePatternStart() {
				break
			}
			// Detect array literal: 5[1, 2, 3, 4, 5] vs index/slice: nums[1..3]
			if _, isInt := leftExp.(*IntegerLiteral); isInt {
				state := p.saveState()
				p.nextToken() // skip [
				hasComma := false
				depth := 1
				for depth > 0 && p.currentToken.Type != lexer.EOF {
					if p.currentToken.Type == lexer.COMMA {
						hasComma = true
						break
					}
					if p.currentToken.Type == lexer.RBRACKET {
						depth--
					}
					if p.currentToken.Type == lexer.LBRACKET {
						depth++
					}
					p.nextToken()
				}
				p.restoreState(state)
				if hasComma {
					leftExp = p.parseArrayLiteral(leftExp)
					continue
				}
			}
			leftExp = p.parseSliceExpression(leftExp)
		} else if p.currentToken.Type == lexer.LBRACE {
			// Struct literal: user { name: 'abc' age: 20 }
			// 在 for 條件上下文中，{ 是循環體，不應解析為結構體字面量
			if !p.ctx.contains(CTX_FOR_COND) && !p.ctx.contains(CTX_MATCH_COND) && p.classifyBlockAtCurrent() == blockStruct {
				result := p.parseStructLiteral(leftExp)
				if result != nil {
					leftExp = result
				} else {
					break
				}
			} else {
				break
			}
		}
	}

	// `c[i]: { … }` 值位置（賦值右值 / 實參 / 回傳值）的 match 主題。
	//
	// 上面 IDENT 分支裡的 `: {` 附加只覆蓋「裸識別字主體」；索引主體在值位置此前
	// **不會**被附加，AST 裂成兩條陳述：`x = c[i]`（普通越界讀）＋ 主體為空
	// 的 match。後果是 `-> DEF` 臂靜默失效——`x = a[i]: { ok -> it -> -1 }` 在
	// 越界時得到 0 而不是 -1（2026-11-06 以 `[]i64` 實測）。語句位置的同形寫法
	// 一直正常（stmt.go parseExpressionStatement → parseMatchExprFrom），兩處必須
	// 同口徑，否則同一段邏輯寫成值形態就悄悄丟掉越界保護。
	//
	// 呼叫主體同理（2026-11-08 補）：`v = mb.to-i64(): { ok -> it.to-f64()  -> 0.0 }`
	// 此前同樣裂成 `v = mb.to-i64()` ＋ 主體為空的 match，`it` 因而落在 body 為空的
	// 那層，臂內對 `it` 的方法派發拿不到載荷型別。表現是
	// `EmitLLVM: unknown callee byte.to-f64`（裸 match 的 `it` 取了接收者殘型別）。
	//
	// 只認索引／呼叫主體、只在 LOWEST 與非 for/match 條件上下文中處理：其他 : { 都有
	// 各自的既有歸屬（for 條件體、map/struct 字面量的鍵、臂內 range pattern）。
	// 誤判風險由 parseMatchExprFrom 自行吸收——它不是 match 形態就回傳 nil，
	// 呼叫端 restoreState 後 `: {` 仍留給 for-loop 分支。
	if p.currentToken.Type == lexer.COLON && p.peekToken.Type == lexer.LBRACE &&
		precedence == LOWEST &&
		!p.ctx.contains(CTX_FOR_COND) && !p.ctx.contains(CTX_MATCH_COND) {
		isValueMatchSubject := false
		switch leftExp.(type) {
		case *IndexExpression, *CallExpression:
			isValueMatchSubject = true
		}
		if isValueMatchSubject {
			state := p.saveState()
			p.nextToken() // skip :
			if me := p.parseMatchExprFrom(leftExp); me != nil {
				leftExp = me
			} else {
				p.restoreState(state)
			}
		}
	}

	// 处理中缀运算符与 `as` 类型转换（不包括三元表达式）
	// `as` 的优先级低于算术（PRODUCT/SUM/...），高于赋值；
	// 循环允许 (expr as Type) op expr 形式，例如 (r[4]*5) as *byte 后跟 +
	// （`as` 僅允許用於 FFI 指標型別轉換，非指標型別會報錯）
	for p.currentToken.Type != lexer.EOF &&
		!(p.ctx.contains(CTX_MATCH_ARM) && p.currentToken.Type == lexer.RARROW) &&
		p.currentPrecedence() > precedence {

		// `as` 类型转换：expr as Type
		// 限制：`as` 僅允許用於 FFI 指標型別轉換（如 *byte、**byte、*i64），
		// 不允許整數型別轉換（如 u32、i64）— 整數內部皆為 i64，無需顯式轉換。
		if p.currentToken.Type == lexer.AS {
			asTok := p.currentToken
			p.nextToken() // skip as
			// 解析目標型別 — 使用 parseExternType 以支援 *T / **T 等 FFI 指標型別語法
			typ, ok := p.parseExternType()
			if !ok || typ == nil {
				p.saveErrorf("309fjp3b", "line %d, column %d: expected type after 'as', got %s instead",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return nil
			}
			// 檢查目標型別是否為指標型別（PointerType）
			if _, isPtr := typ.(*PointerType); !isPtr {
				p.saveErrorfFix("ua5h1rpc", []DiagnosticFix{{
					Description: "use an FFI pointer type for the cast target (e.g. *byte, **byte), or remove the `as` cast",
				}}, "line %d, column %d: 'as' cast is only allowed for FFI pointer types (e.g., *byte, **byte), got %s",
					asTok.Line, asTok.Column, typ.String())
				// 仍建立 CastExpression 以維持後續解析流程，但已記錄錯誤
			}
			leftExp = &CastExpression{
				Token: asTok,
				Expr:  leftExp,
				Type:  typ,
			}
			continue
		}

		// `?`（nil 兜底）與 `??`（nil+err 兜底）：`?` 與三元 `cond ? a : b` 同字形，
		// 用有界前瞻判別是否存在同層 `:`（有 ⇒ 三元；無 ⇒ nil 兜底）。
		if p.currentToken.Type == lexer.QUESTION_QUESTION ||
			(p.currentToken.Type == lexer.QUESTION && !p.isTernaryQuestion()) {
			leftExp = p.parseCoalesceExpression(leftExp)
			continue
		}

		// 一般中綴運算符 — 用 infixOperators set 判斷，消除與 precedences map 的雙源問題。
		// precedences map 中的非中綴 token（COMMA/QUESTION/AS/LPAREN）不在 set 中，自動跳過。
		if !infixOperators[p.currentToken.Type] {
			break
		}
		leftExp = p.parseInfixExpression(leftExp)
	}

	// `expr: { … }` 值位 match：主語是**任意表達式**（典型是中綴算術 `a % b`）
	// 時，`: { … }` 必須附著成 RHS 的一部分，優先級高於外層 `=`。
	//
	// 上面 IDENT 分支與索引／呼叫分支都在 Pratt 中綴迴圈**之前**附加 `: {`；
	// 中綴運算的結果卻要等迴圈跑完才成形。於是
	// `r = a % b: { ok -> it  -> 0 }` 會裂成兩條：`r = a % b`（把 ?i64 隱式
	// 塞進 plain 目標，checker 15w45dqk）＋ 一條主體為空的獨立 match，
	// `-> DEF` 臂靜默失效。中綴迴圈之後補一次附加即可讓整段 match 成為右值。
	//
	// 閘門（刻意收窄，避免動到語句層的既有語法）：
	//   - precedence == LOWEST 且 CTX_EXPR（賦值／?=／+= 的右值），精確對應
	//     「match 的優先級大於 =」；語句位置的 `cond: { … }` 仍留給
	//     parseExpressionStatement 的 colon tail（while-loop／struct 字面量）；
	//   - 區塊必須真的是 match 形狀，否則 restore 後把 `: {` 還給上層；
	//   - Identifier／Index／Call 已在前面的分支處理，不重複嘗試
	//     （避免同一個失敗的 match 被解析兩次、重複記診斷）。
	// 誤判風險由 parseMatchExprFrom 吸收：非 match 形狀回傳 nil，
	// restoreState 把 `: {` 原樣交回。
	if p.currentToken.Type == lexer.COLON && p.peekToken.Type == lexer.LBRACE &&
		precedence == LOWEST && p.ctx.contains(CTX_EXPR) &&
		!p.ctx.contains(CTX_FOR_COND) && !p.ctx.contains(CTX_MATCH_COND) {
		switch leftExp.(type) {
		case *Identifier, *IndexExpression, *CallExpression:
			// 已由前面的分支處理
		default:
			state := p.saveState()
			p.nextToken() // skip :
			if p.classifyBlockAtCurrent() == blockMatch {
				if me := p.parseMatchExprFrom(leftExp); me != nil {
					leftExp = me
				} else {
					p.restoreState(state)
				}
			} else {
				p.restoreState(state)
			}
		}
	}

	// 优先级与 CONDITIONAL 相等时 Pratt 循环不进入（如 `a ? b ? c` 的右操作数），
	// 但此处仍可能是 coalesce（无同层 `:`）；在此收尾才能报嵌套禁令 c0nlc001，
	// 而不是误落到三元解析报 `expected colon`。
	// 只对 precedence <= CONDITIONAL 收尾：`??` / `?` 的绑定力同 CONDITIONAL，
	// 低于算术/比较/逻辑，所以 `c + 32 ?? c` 必须留给外层循环组成
	// `(c + 32) ?? c`；在这里无条件吞掉会把它拆成 `c + (32 ?? c)`（左件是裸
	// 32，c0nlc003）。这与下面三元 `precedence <= CONDITIONAL` 的闸门同口径。
	if precedence <= CONDITIONAL &&
		(p.currentToken.Type == lexer.QUESTION_QUESTION ||
			(p.currentToken.Type == lexer.QUESTION && !p.isTernaryQuestion())) {
		leftExp = p.parseCoalesceExpression(leftExp)
	}

	// 处理三元表达式（最低优先级）
	// 只有当当前 precedence 允许且前瞻确实找到同层 `:` 时才处理 `?`，
	// 否则 `?` 属于 nil 兜底（见 isTernaryQuestion）。
	if p.currentToken.Type == lexer.QUESTION && precedence <= CONDITIONAL && p.isTernaryQuestion() {
		return p.parseConditionalExpression(leftExp)
	}

	// if p.currentToken.Type == lexer.INC {
	// 	fmt.Println("INC", p.currentToken)
	// 	leftExp = p.parseConditionalExpression(leftExp)
	// }

	// 處理賦值: u.name = value 或 a[i] = value
	if p.currentToken.Type == lexer.ASSIGN || p.currentToken.Type == lexer.QUESTION_ASSIGN {
		if _, ok := leftExp.(*DotExpression); ok {
			tok := p.currentToken
			p.nextToken()
			val := p.parseAssignValueExpr()
			if tok.Type == lexer.QUESTION_ASSIGN {
				// 欄位目標的 ?=：解箱並向上傳播（溢出/option 錯誤）。
				leftExp = &UnwrapAssignStatement{
					Token:  tok,
					Target: leftExp,
					Value:  val,
				}
			} else {
				leftExp = &AssignExpression{
					Token: tok,
					Left:  leftExp,
					Value: val,
				}
			}
		} else if _, ok := leftExp.(*IndexExpression); ok {
			tok := p.currentToken
			p.nextToken()
			val := p.parseAssignValueExpr()
			if tok.Type == lexer.QUESTION_ASSIGN {
				// 索引目標的 ?=：解箱並向上傳播（溢出/option 錯誤）。
				leftExp = &UnwrapAssignStatement{
					Token:  tok,
					Target: leftExp,
					Value:  val,
				}
			} else {
				leftExp = &AssignExpression{
					Token: tok,
					Left:  leftExp,
					Value: val,
				}
			}
		}
	}

	// D9：索引目標的複合賦算（`a[i] += 1`）不給降糖後門——會重複求值下標，且
	// 下標自己現在就是 option（越界為 nil）。此前 `+=` 在此被**靜默丟棄**：
	// AST 裂成 `a[1]` / nil / `1` 三條陳述，程式「看起來能編譯」但語義全錯。
	// 必須明確報錯，並把兩種正確寫法都印出來（文案風格同 flushCompoundAssigns）。
	if op, ok := compoundAssignOps[p.currentToken.Type]; ok {
		if idx, ok := leftExp.(*IndexExpression); ok {
			tok := p.currentToken
			p.nextToken() // skip compound op → current = start of RHS
			val := p.parseExpression(LOWEST)
			tgt := exprToString(idx)
			rhs := exprToString(val)
			p.saveErrorfFix("oraub2m9",
				[]DiagnosticFix{{
					Description: fmt.Sprintf("rewrite as:\n     %s: {\n         ok -> it = it %s %s\n         -> _\n     }\n   or `%s ?= %s %s %s` (propagates the failure; requires the enclosing function to have an option result parameter)", tgt, op, rhs, tgt, tgt, op, rhs),
				}},
				"line %d, column %d: `%s %s= %s` is not supported: an index read returns an option (nil when out of range), so a compound assignment would evaluate the index twice and discard the failure",
				tok.Line, tok.Column, tgt, op, rhs)
			return leftExp
		}
	}

	// Nolang 不允許顯式型別轉換（cast）：`expr T` 這種「後綴型別」寫法等同 C 式的按位
	// 重解釋，屬不安全操作，語言明確禁止。合法的同寬/寬化轉換只能走宣告形式
	// `let x T = expr`（編譯器做受檢轉換）。此處若發現一個完整值表達式後緊跟型別名，
	// 即為非法的後綴 cast：報錯並吞掉該型別 token，避免它被誤解析成一條獨立陳述。
	// 但「緊跟 = / ?=」的 `name T = expr` 是合法宣告（在 match-arm body 等語境會先經
	// parseExpression 見到型別名），必須排除，否則會誤傷 `h2 str = ...` 這類宣告。
	if leftExp != nil && isPostfixCastType(p.currentToken.Literal) &&
		p.peekToken.Type != lexer.ASSIGN && p.peekToken.Type != lexer.QUESTION_ASSIGN {
		p.saveErrorf("tlwmf1le",
			"line %d, column %d: explicit type cast `expr %s` is not allowed in Nolang; use the declaration form `name %s = expr` for a safe widening/same-width conversion instead",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Literal, p.currentToken.Literal)
		p.nextToken() // 吞掉型別 token，避免成為下一條陳述
	}

	// 詞法錯誤 token（`→`、全形逗號、`、`…）落在**中綴位置**時，parseExpression
	// 只會在此結束，該 token 由上層掃描跳過——不報告就等於靜默丟棄。
	// `no fmt` 會據此把非法字元從源碼／文檔代碼塊裡悄悄刪掉（`y = 1 → 2` 變成
	// 兩行 `y = 1` / `2`），所以這裡必須報告，讓 parse 失敗 → 代碼塊原樣保留。
	if leftExp != nil && p.currentToken.Type == lexer.ILLEGAL {
		p.reportIllegalToken(p.currentToken)
	}

	return leftExp
}

// parseCoOrThreadSpawn 解析 `co` / `th` 两种匿名 spawn，两者共用 CoExpression：
//
//	co f(args) / co { ... }   同进程协作式协程（-async 克隆 + 协作调度器）
//	th f(args) / th { ... }   同进程 OS 线程（pthread，共享内存、组尾 join）
//
// 两者都只启动过程、无结果值，且只在 `awy { ... }` 组内合法。被调方不得声明
// 返回值，结果走通道。具名形态 `<kw> <name> ...` 已禁用。
//
// 调用时 currentToken 停在关键字上，返回时停在 spawn 之后的 token 上。
func (p *Parser) parseCoOrThreadSpawn(isThread bool) Expression {
	tok := p.currentToken
	kind := spawnCo
	if isThread {
		kind = spawnTh
	}
	if !p.reportNestedSpawn(tok, kind) && p.awaitGroupDepth == 0 {
		if isThread {
			p.errorf(tok, "thgrp1aa", "E_CO_OUTSIDE_GROUP",
				"'th' starts an OS thread and is only allowed inside an 'awy { ... }' group")
		} else {
			p.errorf(tok, "c0grp1aa", "E_CO_OUTSIDE_GROUP",
				"co <call> is only allowed inside an 'awy { ... }' coroutine group")
		}
	}
	// spawn 不是值：左边只能是语句边界。`r = co f()`、`print(th f())` 在这里被拒。
	if !p.atStatementStart() {
		if isThread {
			p.errorf(tok, "thnostmt", "E_CO_NOT_STATEMENT",
				"'th' spawns a procedure and produces no value; it must stand alone as a statement")
		} else {
			p.errorf(tok, "c0nostmt", "E_CO_NOT_STATEMENT",
				"'co' spawns a procedure and produces no value; it must stand alone as a statement")
		}
	}
	p.nextToken() // consume 'co' / 'th'

	// 具名形态 `<kw> j work(ch)` / `<kw> k { ... }` 已禁用（也不允许 th 具名）。
	var coName *Identifier
	if p.currentToken.Type == lexer.IDENT &&
		(p.peekToken.Type == lexer.LBRACE || p.peekToken.Type == lexer.IDENT) {
		coName = &Identifier{Token: p.currentToken, Value: p.currentToken.Literal}
		if isThread {
			p.errorf(coName.Token, "thfrm1aa", "E_CO_NAMED_DISABLED",
				"'th <name> ...' is disabled; use 'th f(...)' or 'th { ... }' and pass results through a channel")
		} else {
			p.errorf(coName.Token, "c0nm1a1a", "E_CO_NAMED_DISABLED",
				"'co <name> ...' is disabled for now; use 'co f(...)' or 'co { ... }' and pass results through a channel")
		}
		p.nextToken() // currentToken = '{' 或调用目标
	}
	if p.currentToken.Type == lexer.LBRACE {
		// 闭包形式：块内是这个 spawn 自己的执行体，组深度归零并压入层级栈。
		body := p.withSpawnScope(kind, func() *BlockStatement { return p.parseBlockStatement() })
		if p.currentToken.Type == lexer.RBRACE {
			p.nextToken()
		}
		return &CoExpression{
			Token:    tok,
			IsThread: isThread,
			Name:     coName,
			Call: &FunctionLiteral{
				Token:         tok,
				FuncSignature: FuncSignature{Parameters: []*Parameter{}},
				Body:          body,
			},
		}
	}
	callExpr := p.parseExpression(LOWEST)
	if _, ok := callExpr.(*CallExpression); !ok {
		if isThread {
			p.errorf(tok, "thnotcal", "E_CO_NOT_CALL",
				"'th' must be followed by a call ('th f(...)') or a block ('th { ... }')")
		} else {
			p.errorf(tok, "c0notcal", "E_CO_NOT_CALL",
				"'co' must be followed by a call ('co f(...)') or a block ('co { ... }')")
		}
	}
	return &CoExpression{
		Token:    tok,
		IsThread: isThread,
		Name:     coName,
		Call:     callExpr,
	}
}

// parseAssignValueExpr 解析「欄位／索引目標賦值的右值」——`=` / `?=` 後面那一段。
//
// 右值是**值位置**，語義上等同 parseLetStatement 的 CTX_EXPR 區段（`x = <here>`）：
// 少了這個 context，`b.n = b.n + 1: { ok -> it  -> }` 裡的 `: {` 不會掛到右值上，
// 而是被 parseExpressionStatement 的 colon tail 撿走、套在**整個賦值**外面——
// 解析成 `match(主語 = (b.n = b.n + 1))`，條件變成 `(b.n = b.n + 1) == ok`。
//
// 為何只有算術主語歪：識別字（expr.go 開頭的 IDENT 分支）、索引、呼叫（中綴迴圈
// 後的第一個 `: {` 附加塊）各自有**不帶 CTX_EXPR 閘門**的附加分支，所以在欄位
// 賦值右值裡照樣能附上；而「任意表達式主語」（典型 `a % b`）依賴 CTX_EXPR 閘門
// 那個塊，於是只有它漏掉。表現就是 `b.n = k: {…}` 正常、`b.n = b.n + 1: {…}`
// 語義全錯（整條指派被當成 match 主語求值、欄位永遠拿不到臂值；舊 MIR 更把
// 這種「值位 match 作賦值右值」整條丟棄，見 mir/hir2mir.go lowerAssignNode）。
func (p *Parser) parseAssignValueExpr() Expression {
	p.ctx.push(CTX_EXPR)
	v := p.parseExpression(LOWEST)
	p.ctx.pop()
	return v
}

// reportIllegalToken 報告一個 ILLEGAL token（詞法錯誤）。同一位置只報告一次
// （回溯重放會重複看到同一個 token）。帶 ErrMsg 的 ILLEGAL 用詞法器給的說明，
// 否則印出 token 本身——多字節字元已由 lexer 整顆收入 Literal，所以 `%q` 顯示
// 的就是原字元（`→`），不會再是 `\u0086` 這種半顆位元組。
func (p *Parser) reportIllegalToken(tok lexer.Token) {
	key := fmt.Sprintf("%d:%d", tok.Line, tok.Column)
	if _, reported := p.reportedIllegal[key]; reported {
		return
	}
	p.reportedIllegal[key] = len(p.diags)
	if tok.ErrMsg != "" {
		p.saveErrorf("1gybkrrq", "line %d, column %d: %s", tok.Line, tok.Column, tok.ErrMsg)
		return
	}
	p.saveErrorf("ghvjbe8q", "line %d, column %d: illegal token %q", tok.Line, tok.Column, tok.Literal)
}

// isPostfixCastType 判斷某個識別字是否為內建型別名（可作為後綴 cast 的目標）。
// 與 isTypeName 不同：此處明確涵蓋 char/txt/usize 等其餘基本型別，確保任何形式的
// `expr <type>` 後綴都被攔截為非法 cast。
func isPostfixCastType(literal string) bool {
	switch literal {
	case "i8", "i16", "i32", "i64", "i128",
		"u8", "u16", "u32", "u64", "u128",
		"f32", "f64",
		"byte", "bool", "str", "txt", "char", "usize":
		return true
	}
	return false
}

func (p *Parser) parseIdentifier() Expression {
	expr := &Identifier{
		Token: p.currentToken,
		Value: p.currentToken.Literal,
	}
	p.nextToken() // 前进令牌
	return expr
}

// forward
func (p *Parser) parseIntegerLiteral() Expression {
	lit := &IntegerLiteral{Token: p.currentToken}

	// Auto-detect base: 0xNNNN = hex, otherwise base 10
	base := 10
	raw := p.currentToken.Literal
	if len(raw) > 2 && raw[0] == '0' && (raw[1] == 'x' || raw[1] == 'X') {
		base = 0 // auto-detect from 0x prefix
	}
	value, err := strconv.ParseInt(raw, base, 64)
	if err != nil {
		// 嘗試以 uint64 解析（用於 u64 字面量，如 18446744073709551615）
		if uval, uerr := strconv.ParseUint(raw, base, 64); uerr == nil {
			value = int64(uval)
		} else if isBareIntToken(raw) {
			// The token is a well-formed (unsigned) integer literal but exceeds
			// uint64 — the i128/u128 range (e.g. 10^21, 2^127-1). The lexer has
			// already validated it is digits/hex, so do NOT reject: keep Value at
			// its low-bits value and let the ORIGINAL token text (carried through
			// tohir to the HIR node's S2) supply full precision. Only a 128-bit
			// binding reads that text; assigning such a literal to a <=64-bit type
			// is caught separately by the checker's range validation.
			value = 0
		} else {
			p.saveErrorf("wskr1nvn", "line %d, column %d: could not parse %q as integer",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Literal)
			p.nextToken()
			return nil
		}
	}

	lit.Value = value
	lit.Raw = p.currentToken.Literal
	p.nextToken()
	return lit
}

// isBareIntToken reports whether raw is an unsigned integer literal body that
// the lexer produced but strconv cannot fit in 64 bits: a run of decimal digits
// (with optional '_' separators) or a 0x/0X hex run. Signed forms never reach
// here (the '-' is a separate prefix token), so no sign is expected.
func isBareIntToken(raw string) bool {
	if raw == "" {
		return false
	}
	if len(raw) > 2 && raw[0] == '0' && (raw[1] == 'x' || raw[1] == 'X') {
		raw = raw[2:]
		if raw == "" {
			return false
		}
		for i := 0; i < len(raw); i++ {
			c := raw[i]
			if c == '_' {
				continue
			}
			isDigit := c >= '0' && c <= '9'
			isHex := (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
			if !isDigit && !isHex {
				return false
			}
		}
		return true
	}
	sawDigit := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c == '_' {
			continue
		}
		if c < '0' || c > '9' {
			return false
		}
		sawDigit = true
	}
	return sawDigit
}

// NOTE: there is deliberately no parseByteLiteral here. The `xNN` byte-literal
// spelling was removed from the language (see the lexer's `default:` branch), so
// no token ever reaches the parser that would need it. Bytes are written as hex
// literals (`0x11`), which parse as ordinary integer literals.
func (p *Parser) parseFloatLiteral() Expression {
	lit := &FloatLiteral{Token: p.currentToken}
	lit.Raw = p.currentToken.Literal

	value, err := strconv.ParseFloat(p.currentToken.Literal, 64)
	if err != nil {
		p.saveErrorf("3wynwdcq", "line %d, column %d: could not parse %q as float",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Literal)
		p.nextToken()
		return nil
	}

	lit.Value = value
	p.nextToken()
	return lit
}

func (p *Parser) parseStringLiteral() Expression {
	expr := &StringLiteral{
		Token: p.currentToken,
		Value: p.currentToken.Literal,
	}
	p.nextToken() // 前进令牌
	return expr
}

func (p *Parser) parseNilLiteral() Expression {
	expr := &NilLiteral{Token: p.currentToken}
	p.nextToken()
	return expr
}

func (p *Parser) parsePrefixExpression() Expression {
	expr := &PrefixExpression{
		Token:    p.currentToken,
		Operator: p.currentToken.Literal,
	}

	p.nextToken()
	expr.Right = p.parseExpression(PREFIX)

	return expr
}

// 中缀表达式
func (p *Parser) parseInfixExpression(left Expression) Expression {
	expr := &InfixExpression{
		Token:    p.currentToken,
		Left:     left,
		Operator: p.currentToken.Literal,
	}
	precedence := p.currentPrecedence()
	p.nextToken()
	// Skip newlines before the right operand (multi-line expressions like 'str' +
	// 'continuation')
	for p.currentToken.Type == lexer.NEWLINE {
		p.nextToken()
	}
	expr.Right = p.parseExpression(precedence)
	// 右運算元缺失必須報錯。以前這裡靜默留下 Right == nil 的中綴節點，而
	// 語句/區塊解析已經把後續陳述收編到外層區塊——結果是**函式體被默默
	// 截斷**且編譯照樣成功（src/std/crypto/des.no 的 des-block 尾段就是這樣
	// 消失的，見 tests/golden 之外的 parser 回歸測試）。呼叫端只在
	// infixOperators 命中時才會進到這裡，該集合內全是需要右運算元的二元
	// 運算符，故 Right == nil 一定是錯誤。
	if expr.Right == nil {
		// 定位到運算符本身（expr.Token），而不是 p.currentToken：後者此時
		// 已經停在「吃掉運算符後看到的第一個非 NEWLINE token」，在註解/換行
		// 插入的情形下會指向一個與錯誤無關的列，反而誤導讀者。
		p.saveErrorf("venvcq6s", "line %d, column %d: expected expression after operator '%s'",
			expr.Token.Line, expr.Token.Column, expr.Operator)
		return left
	}

	// 处理三元表达式（最低优先级）
	if p.currentToken.Type == lexer.QUESTION {
		return p.parseConditionalExpression(expr)
	}

	return expr
}

// 三元运算符
func (p *Parser) parseConditionalExpression(condition Expression) Expression {
	expr := &ConditionalExpression{
		Token:     p.currentToken,
		Condition: condition,
	}

	p.nextToken() // 跳过 QUESTION

	expr.Consequence = p.parseExpression(CONDITIONAL)

	if p.currentToken.Type != lexer.COLON {
		p.saveErrorf("oswu0as1", "line %d, column %d: expected colon in conditional expression, got %s instead",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return nil
	}

	p.nextToken() // 跳过 COLON

	// 解析 alternative（假值表达式）
	expr.Alternative = p.parseExpression(CONDITIONAL)

	return expr
}

func (p *Parser) parseGroupedExpression() Expression {
	tok := p.currentToken // LPAREN
	p.nextToken()         // skip (

	// Skip leading newlines
	for p.currentToken.Type == lexer.NEWLINE {
		p.nextToken()
	}

	// 無下限區間: (..b], (..b), (..)
	// 左括號為 '(' 表示左開（雖然無 start，語法上仍保持一致）
	if p.currentToken.Type == lexer.ELLIPSIS {
		p.nextToken() // skip ..

		var endExpr Expression
		if p.currentToken.Type == lexer.RPAREN || p.currentToken.Type == lexer.RBRACKET {
			// (..) — 完全無界區間（無 start, 無 end）
			endExpr = nil
		} else {
			endExpr = p.parseExpression(LOWEST)
		}

		rightInc := false
		if p.currentToken.Type == lexer.RPAREN {
			rightInc = false
			p.nextToken() // skip )
		} else if p.currentToken.Type == lexer.RBRACKET {
			rightInc = true
			p.nextToken() // skip ]
		} else {
			p.saveErrorf("3sxhaibr", "line %d, column %d: expected ')' or ']' to close range, got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}

		return &RangeExpression{
			Token:    tok,
			Start:    nil, // 無下限
			End:      endExpr,
			LeftInc:  false, // (
			RightInc: rightInc,
		}
	}

	expr := p.parseExpression(LOWEST)

	// Range literal: (a..b), (a..b], (a..) — `..` after first element
	// indicates a RangeExpression with left-exclusive bound.
	if p.currentToken.Type == lexer.ELLIPSIS {
		p.nextToken() // skip ..

		var endExpr Expression
		if p.currentToken.Type == lexer.RPAREN || p.currentToken.Type == lexer.RBRACKET {
			// (a..) — open-ended range (no end)
			endExpr = nil
		} else {
			endExpr = p.parseExpression(LOWEST)
		}

		rightInc := false
		if p.currentToken.Type == lexer.RPAREN {
			rightInc = false
			p.nextToken() // skip )
		} else if p.currentToken.Type == lexer.RBRACKET {
			rightInc = true
			p.nextToken() // skip ]
		} else {
			p.saveErrorf("dtb82vgd", "line %d, column %d: expected ')' or ']' to close range, got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}

		return &RangeExpression{
			Token:    tok,
			Start:    expr,
			End:      endExpr,
			LeftInc:  false, // (
			RightInc: rightInc,
		}
	}

	if p.currentToken.Type != lexer.RPAREN {
		p.saveErrorf("5qjs01mp", "line %d, column %d: expected right parenthesis, got %s instead",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return nil
	}

	p.nextToken() // 跳过右括号
	return &GroupedExpression{
		Token:      tok,
		Expression: expr,
	}
}

// parseMatchExpression parses `match <expr> { arm* }` and desugars to if/elif/else chain.
// parseMatchExprFrom 從既有表達式開始解析 match（不用 match 關鍵字）
// 用於 expr { pattern: body } 形式
func (p *Parser) parseMatchExprFrom(matched Expression) Expression {
	if os.Getenv("NOLANG_DEBUG_IT") != "" {
		if ident, ok := matched.(*Identifier); ok {
			fmt.Fprintf(os.Stderr, "[debug-it] parseMatchExprFrom: matched=%q\n", ident.Value)
		}
	}
	tok := p.currentToken // LBRACE
	p.nextToken()         // skip {

	var arms []MatchArm

	for p.currentToken.Type != lexer.RBRACE && p.currentToken.Type != lexer.EOF {
		// Skip newlines and semicolons between arms
		for p.currentToken.Type == lexer.NEWLINE || p.currentToken.Type == lexer.SEMICOLON {
			p.nextToken()
		}
		if p.currentToken.Type == lexer.RBRACE || p.currentToken.Type == lexer.EOF {
			break
		}

		// 消费臂首的 #{...} 前置註解（例如臂條件前的 `#{overflow=wrap}`），
		// 與 parseMatchExpression（match.go）保持一致。若不在此消費，
		// HASH_LBRACE 會落到下面的通用分支被當成臂條件，parseExpression 解析失敗
		// 後本函式回傳 nil，呼叫端 fallback 成 while 迴圈——把
		// `cmd: { 'init' -> ... }` 變成 `while cmd { ... }`（nogit/main.no 的
		// 指令分派正是此形態；MIR 拿 str 當迴圈條件，產生
		// `icmp ne %str-long %v, 0`，opt 以 "integer constant must have integer
		// type" 拒絕）。條目暫存於 armAnnots，待臂 body 解析完成後附加到 body
		// 區塊與臂體內每條陳述（見下方 bodyBlock.Statements 之後）。
		var armAnnots []*AnnotationEntry
		for p.currentToken.Type == lexer.HASH_LBRACE {
			groupTok := p.currentToken
			p.nextToken() // skip #{
			armAnnots = append(armAnnots, p.parseAnnotationBody()...)
			if p.currentToken.Type != lexer.RBRACE {
				p.saveErrorf("giw7e5rb", "line %d, column %d: expected '}' to close annotation, got %s",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				break
			}
			p.nextToken() // skip }
			// 位置檢查：`}` 之後同一行仍有臂條件 → 「目標前方同一行」的前綴寫法。
			// 必須在跳過行尾換行之前判定，否則獨立成行的合法寫法會被誤判。
			if annotationPrefixIllegal(p.currentToken.Type) {
				p.errPrefixAnnotation(groupTok)
			}
			// 跳過註解後的行尾換行，避免影響後續臂首判定
			for p.currentToken.Type == lexer.NEWLINE {
				p.nextToken()
			}
		}
		if p.currentToken.Type == lexer.RBRACE || p.currentToken.Type == lexer.EOF {
			break
		}

		if os.Getenv("NOLANG_DEBUG_IT") != "" {
			fmt.Fprintf(os.Stderr, "[debug-it] parseMatchExprFrom: arm loop start cur=%s(%s) peek=%s\n", p.currentToken.Type.String(), p.currentToken.Literal, p.peekToken.Type.String())
		}

		var ma MatchArm
		ma.Pos = lexer.Position{Line: p.currentToken.Line, Column: p.currentToken.Column}
		// If the arm starts with `{` classified as blockMatch, treat it as a
		// wildcard arm whose body is a bare match expression. Without this,
		// the `{` is parsed as an arm condition (via parseExpression) and the
		// entire match fails (no `->` separator), causing fallback to while-loop.
		if p.currentToken.Type == lexer.LBRACE && p.classifyBlockAtCurrent() == blockMatch {
			ma.IsWildcard = true
		} else if p.currentToken.Type == lexer.COLON {
			ma.IsWildcard = true
		} else if p.currentToken.Type == lexer.UNDERSCORE {
			ma.IsWildcard = true
			p.nextToken()
		} else if p.currentToken.Type == lexer.RARROW {
			ma.IsWildcard = true
		} else if p.currentToken.Type == lexer.DOT && p.peekToken.Type == lexer.RARROW {
			// .-> → val branch (specific, not catch-all)
			ma.IsWildcard = true
			ma.IsDotVal = true
			p.nextToken() // consume DOT
		} else if p.currentToken.Type == lexer.IDENT && p.currentToken.Literal == "ok" && p.peekToken.Type == lexer.LPAREN {
			// ok(...) 有兩種含義，用「有界前瞻 1 個 token」在 parser 內部消歧，
			// 不需要使用者多寫任何東西：
			//
			//	ok(v)     → 析構綁定：把 ok 變體的載荷綁定到 v（等價於 `ok ->` 但 it 改名 v）
			//	ok(cond)  → 條件 val arm：desugar 成 matched == ok && cond
			//
			// 區分規則：括號內是「單個裸識別符」→ 析構綁定；其餘（比較、呼叫、字面量…）
			// → 條件。這與 docs/lang/syntax.md 的「析構寫法」一致，且現有程式碼裡的
			// ok(cond) 全都是比較式（如 `ok(it > 127)`），不受影響。
			p.nextToken() // skip ok
			p.nextToken() // skip (
			if p.currentToken.Type == lexer.IDENT && p.peekToken.Type == lexer.RPAREN {
				ma.BindingName = p.currentToken.Literal
				ma.BindingVariant = "ok"
				ma.IsWildcard = true
				ma.IsDotVal = true
				p.nextToken() // skip name
				p.nextToken() // skip )
			} else {
				p.ctx.push(CTX_MATCH_ARM)
				okCond := p.parseExpression(LOWEST)
				p.ctx.pop()
				if p.currentToken.Type != lexer.RPAREN {
					return nil
				}
				p.nextToken() // skip )
				ma.IsRawCond = true
				ma.Condition = okCond
			}
		} else if p.currentToken.Type == lexer.IDENT && p.currentToken.Literal == "err" && p.peekToken.Type == lexer.LPAREN &&
			p.look(0).Type == lexer.IDENT && p.look(1).Type == lexer.RPAREN {
			// err(e) → 析構綁定：把 err 變體的載荷綁定到 e（等價於 `err ->` 但 it 改名 e）。
			// 消歧規則與上方 ok(v) 一致：括號內是「單個裸識別符」→ 析構綁定；
			// 其餘形態（如 err(cond) 條件臂）落入通用 branch 保持原樣。
			// 巢狀 match 時用處最大 —— 外層的 `it` 不會被內層覆蓋。
			// 條件規範化為 Identifier{"err"}，使 option 完整性檢查把本臂計入 err 臂，
			// 並復用 `err ->` 的 desugar/codegen 路徑（綁定型別在 lowering 補全）。
			ma.Condition = &Identifier{Token: p.currentToken, Value: "err"}
			ma.BindingName = p.look(0).Literal
			ma.BindingVariant = "err"
			p.nextToken() // skip err
			p.nextToken() // skip (
			p.nextToken() // skip name
			p.nextToken() // skip )
		} else if p.currentToken.Type == lexer.IDENT && p.peekToken.Type == lexer.RARROW &&
			(p.currentToken.Literal == "err" || p.currentToken.Literal == "nil" || p.currentToken.Literal == "ok") {
			// err-> nil-> → option pattern
			// ok-> → val branch (specific, not catch-all)
			if p.currentToken.Literal == "ok" {
				ma.IsWildcard = true
				ma.IsDotVal = true
			} else {
				ma.Condition = &Identifier{Token: p.currentToken, Value: p.currentToken.Literal}
			}
			p.nextToken()
		} else if p.currentToken.Type == lexer.IDENT && p.currentToken.Literal == "ok" &&
			(p.peekToken.Type == lexer.NEWLINE || p.peekToken.Type == lexer.RBRACE) {
			// ok without -> (e.g. "nil -> err -> ok\n body...")
			// Treat as ok val branch with body on subsequent lines
			ma.IsWildcard = true
			ma.IsDotVal = true
			p.nextToken()
		} else if (p.currentToken.Type == lexer.NIL ||
			(p.currentToken.Type == lexer.IDENT &&
				(p.currentToken.Literal == "err" || p.currentToken.Literal == "nil" || p.currentToken.Literal == "ok"))) &&
			p.peekToken.Type == lexer.LOR {
			// nil || err -> body → combined option patterns
			// Collect all patterns joined by ||
			// Note: nil is a NIL token, err/ok are IDENT tokens
			firstPat := "nil"
			if p.currentToken.Type == lexer.IDENT {
				firstPat = p.currentToken.Literal
			}
			patterns := []string{firstPat}
			p.nextToken() // skip first pattern
			p.nextToken() // skip ||
			for p.currentToken.Type == lexer.NIL ||
				(p.currentToken.Type == lexer.IDENT &&
					(p.currentToken.Literal == "err" || p.currentToken.Literal == "nil" || p.currentToken.Literal == "ok")) {
				if p.currentToken.Type == lexer.NIL {
					patterns = append(patterns, "nil")
				} else {
					patterns = append(patterns, p.currentToken.Literal)
				}
				p.nextToken()
				if p.currentToken.Type == lexer.LOR {
					p.nextToken()
				} else {
					break
				}
			}
			ma.MultiOptionPatterns = patterns
		} else if p.currentToken.Type == lexer.NOT && p.peekToken.Type == lexer.RARROW {
			// !-> → err branch
			ma.Condition = &Identifier{Token: p.currentToken, Value: "err"}
			p.nextToken()
		} else if p.currentToken.Type == lexer.QUESTION && p.peekToken.Type == lexer.RARROW {
			// ?-> → nil branch
			ma.Condition = &Identifier{Token: p.currentToken, Value: "nil"}
			p.nextToken()
		} else if p.currentToken.Type == lexer.IDENT && p.peekToken.Type == lexer.IDENT &&
			p.look(0).Type == lexer.RARROW {
			// v T -> ：帶綁定型別臂（類型解構 match）。v 為綁定名（臂內可見為 T），
			// T 為 union 成員型別。純語法識別，成員校驗延後到 lowering/checker。
			ma.TypeBindingName = p.currentToken.Literal
			ma.TypePattern = p.peekToken.Literal
			ma.IsTypeArm = true
			p.nextToken() // skip v
			p.nextToken() // skip T
		} else if p.currentToken.Type == lexer.IDENT || p.currentToken.Type == lexer.INT ||
			p.currentToken.Type == lexer.FLOAT || p.currentToken.Type == lexer.STRING ||
			p.currentToken.Type == lexer.NIL || p.currentToken.Type == lexer.TRUE || p.currentToken.Type == lexer.FALSE {
			// 解析 match 條件（僅主要表達式，避免 | 被當作 OR）
			switch p.currentToken.Type {
			case lexer.INT:
				ma.Condition = p.parseIntegerLiteral()
			case lexer.FLOAT:
				ma.Condition = p.parseFloatLiteral()
			case lexer.STRING:
				ma.Condition = p.parseStringLiteral()
			case lexer.IDENT:
				// IDENT(...) 形式（如 val(v) 或自定義枚舉構造）需解析為 CallExpression，
				// 否則只消費標識符而留下 (v)，會導致整個 match 解析失敗並 fallback。
				// 注意：ok(...) 已由前面分支處理，這裡只處理其他 IDENT(...)。
				if p.peekToken.Type == lexer.LPAREN {
					p.ctx.push(CTX_MATCH_ARM)
					ma.Condition = p.parseExpression(LOWEST)
					p.ctx.pop()
				} else {
					ma.Condition = p.parseIdentifier()
				}
			case lexer.NIL:
				ma.Condition = p.parseNilLiteral()
			case lexer.TRUE, lexer.FALSE:
				ma.Condition = &BooleanLiteral{Token: p.currentToken, Value: p.currentToken.Type == lexer.TRUE}
				p.nextToken()
			}
			// 收集以 || 連接的多個數值 pattern：1 || 3 || 5 || 7
			// 僅當第一個 pattern 已解析且 currentToken 為 LOR 時觸發。
			// option pattern（nil/err/ok）的 || 已由前面專門分支處理，不會走到這裡。
			if p.currentToken.Type == lexer.LOR && ma.Condition != nil {
				patterns := []Expression{ma.Condition}
				for p.currentToken.Type == lexer.LOR {
					p.nextToken() // skip ||
					// 解析下一個 pattern（與上面相同的 token 類型集合）
					var next Expression
					switch p.currentToken.Type {
					case lexer.INT:
						next = p.parseIntegerLiteral()
					case lexer.FLOAT:
						next = p.parseFloatLiteral()
					case lexer.STRING:
						next = p.parseStringLiteral()
					case lexer.TRUE, lexer.FALSE:
						next = &BooleanLiteral{Token: p.currentToken, Value: p.currentToken.Type == lexer.TRUE}
						p.nextToken()
					case lexer.NIL:
						next = p.parseNilLiteral()
					case lexer.IDENT:
						if p.peekToken.Type == lexer.LPAREN {
							p.ctx.push(CTX_MATCH_ARM)
							next = p.parseExpression(LOWEST)
							p.ctx.pop()
						} else {
							next = p.parseIdentifier()
						}
					default:
						// 非預期 token：停止收集，保留已收集的 patterns
						goto doneCollect
					}
					if next != nil {
						patterns = append(patterns, next)
					}
				}
			doneCollect:
				ma.MultiValuePatterns = patterns
				// 清空 condition：buildMatchDesugar 會優先檢查 multiValuePatterns
				ma.Condition = nil
			}
		} else {
			p.ctx.push(CTX_MATCH_ARM)
			ma.Condition = p.parseExpression(LOWEST)
			p.ctx.pop()
		}

		// 使用 -> 作為分隔符，: 僅向後相容
		if p.currentToken.Type == lexer.RARROW {
			p.nextToken()
		} else if p.currentToken.Type == lexer.COLON {
			p.nextToken()
		} else if !ma.IsWildcard {
			if os.Getenv("NOLANG_DEBUG_IT") != "" {
				fmt.Fprintf(os.Stderr, "[debug-it] parseMatchExprFrom: not wildcard and no ->/: cur=%s peek=%s\n", p.currentToken.Type.String(), p.peekToken.Type.String())
			}
			return nil
		}

		// Statement or expression body
		var bodyStmts []Statement
		bodyBlock := &BlockStatement{Token: tok}
		var parsedBlock *BlockStatement // tracks block from parseBlockStatement for comment preservation
		if p.currentToken.Type == lexer.LBRACE && p.classifyBlockAtCurrent() != blockMatch {
			// Explicit block form: -> { ... }
			// 多行 arm body 必須使用大括號，以便 option-match desugar 能正確插入 `it` 綁定。
			// 不推送 CTX_MATCH_ARM：block body 內的 `cond -> body` 應視為 standalone if-then，
			// 而非 match arm 分隔符。CTX_MATCH_ARM 僅用於 arm condition 與 inline body。
			ma.IsBlockBody = true
			parsedBlock = p.parseBlockStatement()
			if parsedBlock != nil {
				bodyStmts = parsedBlock.Statements
			}
			if p.currentToken.Type == lexer.RBRACE {
				p.nextToken()
			}
		} else if p.currentToken.Type == lexer.NEWLINE {
			// Block form (newline-separated statements, no braces)
			ma.IsBlockBody = true
			bodyBlock.IsInline = true
			for p.currentToken.Type == lexer.NEWLINE {
				p.nextToken()
			}
			// Read statements until next arm or }
			// 注意：不在 CTX_MATCH_ARM 下解析 body 語句（與大括號臂體一致）。
			// 臂邊界由迴圈頭的 isArmStart()（純 token 前瞻）判定；若語句在
			// CTX_MATCH_ARM 下解析，body 內的 standalone if-then（如
			// `r.code != 200 -> { ... }`）會在 `->` 前截斷，殘留的 `->` 被誤判
			// 為新 wildcard 臂，最終整個 match 解析失敗並 fallback 成 while 迴圈
			//（丟失 it 綁定與 nil/err 分派，引發 codegen 類型污染崩潰）。
			//
			// 對 wildcard 臂（->），isArmStart() 的 scanForArrowAtDepth0 會將
			// body 內的 standalone if-then（如 `pos >= 0 -> { ... }`）誤判為新臂，
			// 導致 body 被截斷、match 解析失敗。wildcard 語義上是 catch-all，
			// 必為最後一個臂，因此跳過 isArmStart() 檢查，直接解析到 }。
			checkArmStart := !ma.IsWildcard
			for p.currentToken.Type != lexer.RBRACE && p.currentToken.Type != lexer.EOF &&
				(!checkArmStart || !p.isArmStart()) &&
				!isOptionPatternStart(p) {
				// Skip NEWLINE
				if p.currentToken.Type == lexer.NEWLINE {
					p.nextToken()
					continue
				}
				doc := p.collectDocComments()
				s := p.parseStatement()
				if s != nil {
					setDoc(s, doc)
					p.attachInlineComment(s)
					bodyStmts = append(bodyStmts, s)
				}
			}
		} else {
			// Inline statement form（單行 body）
			// 使用 parseStatement 以支援 let 賦值（如 `cond -> a = 1`）與表達式（如 `cond -> print(1)`）
			// But if the body is actually another option pattern (e.g. "nil -> err -> ok"),
			// treat the current arm as having an empty body (fallthrough).
			bodyBlock.IsInline = true
			if isOptionPatternStart(p) {
				// Empty body — next token is a new arm pattern
			} else if p.currentToken.Type == lexer.LBRACE {
				// Block classified as blockMatch but parseStatement failed (e.g. {1} has no ->).
				// Fall back to parseBlockStatement, mirroring parseBareMatchExpr logic.
				bodyOpenTok := p.currentToken // arm body's { token
				armState := p.saveState()
				p.ctx.push(CTX_MATCH_ARM)
				doc := p.collectDocComments()
				stmt := p.parseStatement()
				p.ctx.pop()
				if stmt != nil {
					setDoc(stmt, doc)
					p.attachInlineComment(stmt)
					// When parseStatement returns a BlockStatement, it means the
					// inner parseBareMatchExpr failed and fell back to
					// parseBlockStatement. Extract the block's statements
					// directly instead of nesting the entire block, which
					// would cause the formatter to wrap the arm body in an
					// extra layer of braces.
					if bs, ok := stmt.(*BlockStatement); ok {
						parsedBlock = bs
						bodyStmts = bs.Statements
					} else {
						bodyStmts = append(bodyStmts, stmt)
					}
					// Record the arm body's { and } positions so the formatter
					// can correctly determine whether TrailingComments are
					// inside or outside the block.
					if parsedBlock == nil {
						bodyBlock.Token = bodyOpenTok
						bodyBlock.RBrace = lexer.Position{Line: p.prevToken.Line, Column: p.prevToken.Column}
					}
				} else {
					p.restoreState(armState)
					ma.IsBlockBody = true
					parsedBlock = p.parseBlockStatement()
					if parsedBlock != nil {
						bodyStmts = parsedBlock.Statements
					}
				}
				if p.currentToken.Type == lexer.RBRACE {
					p.nextToken()
				}
			} else {
				p.ctx.push(CTX_MATCH_ARM)
				// peek 預計算可能已將 body 語句同行行尾註釋收集到 p.comments。
				// 若 collectDocComments 直接取走，行尾註釋會被誤當 doc comment。
				// 這裡先暫存同行註釋，待 parseStatement 解析完 body 後由
				// attachInlineComment 正確附加為 inline comment。
				bodyLine := p.currentToken.Line
				var inlineComments []lexer.Token
				for len(p.comments) > 0 && p.comments[len(p.comments)-1].Line == bodyLine {
					inlineComments = append([]lexer.Token{p.comments[len(p.comments)-1]}, inlineComments...)
					p.comments = p.comments[:len(p.comments)-1]
				}
				doc := p.collectDocComments()
				p.comments = append(p.comments, inlineComments...)
				stmt := p.parseStatement()
				p.ctx.pop()
				if stmt != nil {
					setDoc(stmt, doc)
					p.attachInlineComment(stmt)
					bodyStmts = append(bodyStmts, stmt)
				}
				// Set arm body end position for inline form (current token is just past the body)
				bodyBlock.RBrace = lexer.Position{Line: p.currentToken.Line, Column: p.currentToken.Column}
			}
		}

		bodyBlock.Statements = bodyStmts
		// 將臂首前置註解（如 #{overflow=wrap}）附加到臂體區塊與臂體內的每一條
		// 陳述：codegen 的 overflowModeFromNode 只從「陳述層級」節點讀取
		// #{overflow=...}，若只掛在 bodyBlock 上，inline 臂體
		// （如 `cond -> out[pos] = d + 48`）的整數運算會退回預設 option 模式，
		// 產生 %option 後被 trunc 到窄型別而讓 LLVM 報錯。
		// （與 parseMatchExpression 的 armAnnots 處理完全一致。）
		if len(armAnnots) > 0 {
			for _, s := range bodyStmts {
				if existing := p.sem.AnnotationsOf(s); len(existing) > 0 {
					merged := make([]*AnnotationEntry, 0, len(existing)+len(armAnnots))
					merged = append(merged, existing...)
					merged = append(merged, armAnnots...)
					p.sem.SetRawAnnotations(s, merged)
				} else {
					p.sem.SetRawAnnotations(s, armAnnots)
				}
			}
			p.sem.SetRawAnnotations(bodyBlock, armAnnots)
		}
		// Preserve comments (TrailingComments) from the parsed block so that
		// comment-only block bodies (e.g. `c == 46 -> { // 允許 }`) are not lost.
		if parsedBlock != nil {
			bodyBlock.TrailingComments = parsedBlock.TrailingComments
			bodyBlock.ClosingBraceComment = parsedBlock.ClosingBraceComment
			p.fmtTrivia.SetOpeningBraceComment(bodyBlock, p.fmtTrivia.OpeningBraceCommentOf(parsedBlock))
			bodyBlock.RBrace = parsedBlock.RBrace
		}
		ma.Body = bodyBlock
		if os.Getenv("NOLANG_DEBUG_IT") != "" {
			condStr := "nil"
			if ma.Condition != nil {
				if ident, ok := ma.Condition.(*Identifier); ok {
					condStr = ident.Value
				} else {
					condStr = "expr"
				}
			}
			if ma.IsWildcard {
				condStr += "(wildcard)"
			}
			fmt.Fprintf(os.Stderr, "[debug-it] parseMatchExprFrom: arm parsed cond=%s cur=%s\n", condStr, p.currentToken.Type.String())
		}
		arms = append(arms, ma)
	}

	if len(arms) == 0 {
		if os.Getenv("NOLANG_DEBUG_IT") != "" {
			fmt.Fprintf(os.Stderr, "[debug-it] parseMatchExprFrom: arms==0 returning nil\n")
		}
		return nil
	}

	// Check option match branch completeness
	hasErrArm, hasNilArm, hasValArm, hasElseArm := false, false, false, false
	for _, a := range arms {
		if len(a.MultiOptionPatterns) > 0 {
			// Combined option patterns: nil || err → mark all as covered
			for _, pat := range a.MultiOptionPatterns {
				if pat == "err" {
					hasErrArm = true
				} else if pat == "nil" {
					hasNilArm = true
				} else if pat == "ok" {
					hasValArm = true
				}
			}
			continue
		}
		if a.IsWildcard {
			if a.IsDotVal {
				hasValArm = true
			} else {
				hasElseArm = true
			}
		} else {
			switch c := a.Condition.(type) {
			case *Identifier:
				if c.Value == "err" {
					hasErrArm = true
				} else if c.Value == "nil" {
					hasNilArm = true
				}
			case *NilLiteral:
				hasNilArm = true
			}
		}
	}
	// Check option match branch completeness (3 occurrences, keep in sync)
	// err 對所有 option（含 ?i64 等內建 option）都強制：option 帶 err 變體
	//（std 的 read-stdin-str 返回 ?str 並 match err -> 即證），不可豁免。
	needsValArm := !p.matchedIsNoOption(matched)
	if !hasElseArm && (!hasErrArm || !hasNilArm || (needsValArm && !hasValArm)) {
		if p.matchedIsOption(matched) {
			var missing []string
			if !hasErrArm {
				missing = append(missing, "err")
			}
			if !hasNilArm {
				missing = append(missing, "nil")
			}
			if needsValArm && !hasValArm {
				missing = append(missing, "ok")
			}
			p.saveErrorfFix("u5qmp19f", []DiagnosticFix{{
				Description: "add the missing option branch(es): " + strings.Join(missing, ", "),
			}}, "line %d, column %d: option match must handle all branches: err, nil, ok (missing: %s)",
				tok.Line, tok.Column, strings.Join(missing, ", "))
			return nil
		}
	}

	// Record } position and skip it
	rbracePos := lexer.Position{}
	if p.currentToken.Type == lexer.RBRACE {
		rbracePos = lexer.Position{Line: p.currentToken.Line, Column: p.currentToken.Column}
		p.nextToken()
	}

	// Build if/elif/else chain
	if p.ctx.contains(CTX_EXPR) {
		if !p.validateMatchArmReturns(tok, arms) {
			return nil
		}
	}
	// 產出表層 AST（SurfaceMatch），desugar 延後到 lowering pass 執行。
	sm := p.newSurfaceMatch(tok, matched, arms)
	sm.RBracePos = rbracePos
	if os.Getenv("NOLANG_DEBUG_IT") != "" {
		if ident, ok := matched.(*Identifier); ok {
			fmt.Fprintf(os.Stderr, "[debug-it] parseMatchExprFrom RETURNING SurfaceMatch for matched=%q arms=%d\n", ident.Value, len(arms))
		}
	}
	return sm
}

func (p *Parser) parseIfExpression() Expression {
	expr := &IfExpression{Token: p.currentToken}
	p.saveWarningf("2534ei4x", "line %d, column %d: 'if/elif/else' is deprecated, use '{ <cond> -> <body> }' instead",
		expr.Token.Line, expr.Token.Column)

	// 跳过 if 关键字
	p.nextToken()

	// 解析条件表达式（不强制要求括号）
	expr.Condition = p.parseExpression(LOWEST)

	// 跳过条件表达式后面的所有令牌，直到找到左花括号
	// （`#{...}` 夹在条件与 `{` 之间时会被整段吞掉，由 skipToBlockOpeningBrace 报错）
	p.skipToBlockOpeningBrace()

	// 解析左花括号
	if p.currentToken.Type != lexer.LBRACE {
		p.saveErrorf("yj5ek705", "line %d, column %d: expected left brace, got %s instead",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return nil
	}

	expr.Consequence = p.parseBlockStatement()

	// 跳过换行符，查找 elif/else 关键字
	for p.peekToken.Type == lexer.NEWLINE {
		p.nextToken()
	}

	if p.peekToken.Type == lexer.ELSE {
		p.nextToken()
		p.nextToken() // 跳过 else 关键字

		// 跳过 else 关键字后面的所有令牌，直到找到左花括号
		// （同条件那一处：`#{...}` 被吞掉时由 skipToBlockOpeningBrace 报错）
		p.skipToBlockOpeningBrace()

		// 解析左花括号
		if p.currentToken.Type != lexer.LBRACE {
			p.saveErrorf("h6z5s5my", "line %d, column %d: expected left brace, got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}

		expr.Alternative = p.parseBlockStatement()

	} else if p.peekToken.Type == lexer.ELIF {
		// elif → desugar to else { if <cond> { <body> } [more elif/else] }
		expr.Alternative = p.parseElifBlock()
	}

	// Consume the } that closes the last body, so that the outer
	// parseBlockStatement/skipToStatementEnd doesn't see a premature RBRACE.
	if p.currentToken.Type == lexer.RBRACE {
		p.nextToken()
	}

	return expr
}

// parseElifBlock desugars `elif <cond> { <body> } [more elif/else]`
// into a BlockStatement containing a nested IfExpression.
// This lets all generators handle elif without any changes.
func (p *Parser) parseElifBlock() *BlockStatement {
	p.nextToken() // skip token before ELIF (e.g., } or NEWLINE)
	p.nextToken() // skip ELIF → current = first token of condition

	// Bare elif with no condition (e.g., `elif { body }`): treat as else block
	if p.currentToken.Type == lexer.LBRACE {
		body := p.parseBlockStatement()

		// Skip newlines, check for more elif/else (same as the normal path below)
		for p.peekToken.Type == lexer.NEWLINE {
			p.nextToken()
		}

		var alternative *BlockStatement
		if p.peekToken.Type == lexer.ELSE {
			p.nextToken()
			p.nextToken() // skip else
			for p.currentToken.Type != lexer.LBRACE && p.currentToken.Type != lexer.EOF {
				p.nextToken()
			}
			if p.currentToken.Type == lexer.LBRACE {
				alternative = p.parseBlockStatement()
			}
		} else if p.peekToken.Type == lexer.ELIF {
			alternative = p.parseElifBlock()
		}

		// Consume the } that closes the last body in the chain
		if p.currentToken.Type == lexer.RBRACE {
			p.nextToken()
		}

		// If there's an alternative after bare elif, wrap body in an IfExpression
		// so the else/more elif stays attached
		if alternative != nil {
			nestedIf := &IfExpression{
				Token:       body.Token,
				Condition:   &Identifier{Token: p.currentToken, Value: "true"},
				Consequence: body,
				Alternative: alternative,
			}
			p.fmtTrivia.SetRTFlag(nestedIf, RTElif)
			return &BlockStatement{
				Token: body.Token,
				Statements: []Statement{
					&ExpressionStatement{Token: body.Token, Expression: nestedIf},
				},
			}
		}

		// Simple bare elif (no more elif/else): return body directly as else block
		return body
	}

	// Parse condition
	condition := p.parseExpression(LOWEST)

	// Skip to LBRACE
	for p.currentToken.Type != lexer.LBRACE && p.currentToken.Type != lexer.EOF {
		p.nextToken()
	}

	if p.currentToken.Type != lexer.LBRACE {
		p.saveErrorf("7clod0r1", "line %d, column %d: expected left brace in elif, got %s instead",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return nil
	}

	consequence := p.parseBlockStatement()

	// Skip newlines, check for more elif/else
	for p.peekToken.Type == lexer.NEWLINE {
		p.nextToken()
	}

	var alternative *BlockStatement
	if p.peekToken.Type == lexer.ELSE {
		p.nextToken()
		p.nextToken() // skip else

		for p.currentToken.Type != lexer.LBRACE && p.currentToken.Type != lexer.EOF {
			p.nextToken()
		}

		if p.currentToken.Type != lexer.LBRACE {
			p.saveErrorf("qmmpavsj", "line %d, column %d: expected left brace in else, got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}

		alternative = p.parseBlockStatement()

	} else if p.peekToken.Type == lexer.ELIF {
		alternative = p.parseElifBlock()
	}

	// Consume the } that closes the last body in the elif/else chain
	if p.currentToken.Type == lexer.RBRACE {
		p.nextToken()
	}

	// Build nested if: if <cond> { ... } [else { ... }]
	nestedIf := &IfExpression{
		Token:       consequence.Token,
		Condition:   condition,
		Consequence: consequence,
		Alternative: alternative,
	}
	p.fmtTrivia.SetRTFlag(nestedIf, RTElif)

	// Wrap in a block statement so it plugs into IfExpression.Alternative
	return &BlockStatement{
		Token: consequence.Token,
		Statements: []Statement{
			&ExpressionStatement{
				Token:      consequence.Token,
				Expression: nestedIf,
			},
		},
	}
}

func (p *Parser) parseArrayLiteral(size Expression) Expression {
	arr := &ArrayLiteral{
		Token:    p.currentToken,
		Size:     size,
		Elements: []Expression{},
	}

	p.nextToken() // 跳过 LBRACKET

	for p.currentToken.Type != lexer.RBRACKET && p.currentToken.Type != lexer.EOF {
		elem := p.parseExpression(LOWEST)
		if elem != nil {
			arr.Elements = append(arr.Elements, elem)
		}

		if p.currentToken.Type == lexer.COMMA {
			p.nextToken() // 跳过 COMMA
		} else if p.currentToken.Type != lexer.RBRACKET {
			p.saveErrorf("tjwokiw9", "line %d, column %d: expected comma or right bracket in array literal, got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}
	}

	p.nextToken() // 跳过 RBRACKET
	return arr
}

// nums[..], nums[1..], nums[..3], nums[1..3], nums[1..3), nums(1..3)
func (p *Parser) parseSliceExpression(left Expression) Expression {
	tok := p.currentToken // LBRACKET or LPAREN
	leftInc := tok.Type == lexer.LBRACKET

	p.nextToken() // skip [ or (

	if p.currentToken.Type == lexer.ELLIPSIS {
		// [..], [..end], (..), (..end) — 範圍切片
		p.nextToken() // skip ..
		var endExpr Expression
		if p.currentToken.Type != lexer.RBRACKET && p.currentToken.Type != lexer.RPAREN {
			endExpr = p.parseExpression(LOWEST)
		}
		rightInc := p.currentToken.Type == lexer.RBRACKET
		if p.currentToken.Type == lexer.RBRACKET || p.currentToken.Type == lexer.RPAREN {
			p.nextToken()
		}
		return &SliceExpression{
			Token: tok, Left: left,
			Range: &RangeExpression{Token: tok, End: endExpr, LeftInc: leftInc, RightInc: rightInc},
		}
	}

	// [expr] — 索引: arr[i], vec[i], str[i], map[key]
	// 或 [start..end] — 範圍切片
	index := p.parseExpression(LOWEST)

	if p.currentToken.Type == lexer.ELLIPSIS {
		// [start..end] 範圍切片
		p.nextToken() // skip ..
		var end Expression
		if p.currentToken.Type != lexer.RBRACKET && p.currentToken.Type != lexer.RPAREN {
			end = p.parseExpression(LOWEST)
		}
		rightInc := p.currentToken.Type == lexer.RBRACKET
		if p.currentToken.Type == lexer.RBRACKET || p.currentToken.Type == lexer.RPAREN {
			p.nextToken()
		}
		return &SliceExpression{
			Token: tok, Left: left,
			Range: &RangeExpression{Token: tok, Start: index, End: end,
				LeftInc: leftInc, RightInc: rightInc},
		}
	}

	// [expr] — 索引
	if p.currentToken.Type == lexer.RBRACKET || p.currentToken.Type == lexer.RPAREN {
		p.nextToken() // skip ] or )
	}
	return &IndexExpression{Token: tok, Left: left, Index: index}
}

func (p *Parser) parseSliceLiteral() Expression {
	tok := p.currentToken // LBRACKET

	p.nextToken() // 跳过 LBRACKET

	// Skip leading newlines
	for p.currentToken.Type == lexer.NEWLINE {
		p.nextToken()
	}

	// Empty slice []
	if p.currentToken.Type == lexer.RBRACKET {
		p.nextToken()
		return &SliceLiteral{Token: tok, Elements: []Expression{}}
	}

	// 無下限區間: [..b], [..b), [..]
	// 左括號為 '[' 表示左閉（雖然無 start，語法上仍保持一致）
	if p.currentToken.Type == lexer.ELLIPSIS {
		p.nextToken() // skip ..

		var endExpr Expression
		if p.currentToken.Type == lexer.RBRACKET || p.currentToken.Type == lexer.RPAREN {
			// [..] — 完全無界區間（無 start, 無 end）
			endExpr = nil
		} else {
			endExpr = p.parseExpression(LOWEST)
		}

		rightInc := false
		if p.currentToken.Type == lexer.RBRACKET {
			rightInc = true
			p.nextToken() // skip ]
		} else if p.currentToken.Type == lexer.RPAREN {
			rightInc = false
			p.nextToken() // skip )
		} else {
			p.saveErrorf("2cmnxd6l", "line %d, column %d: expected ']' or ')' to close range, got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}

		return &RangeExpression{
			Token:    tok,
			Start:    nil, // 無下限
			End:      endExpr,
			LeftInc:  true, // [
			RightInc: rightInc,
		}
	}

	// Parse first element
	firstElem := p.parseExpression(LOWEST)

	// Range literal: [a..b], [a..b), [a..] — `..` after first element
	// indicates a RangeExpression rather than a slice literal.
	if p.currentToken.Type == lexer.ELLIPSIS {
		p.nextToken() // skip ..

		var endExpr Expression
		if p.currentToken.Type == lexer.RBRACKET || p.currentToken.Type == lexer.RPAREN {
			// [a..] — open-ended range (no end); used for slice prefixes
			endExpr = nil
		} else {
			endExpr = p.parseExpression(LOWEST)
		}

		rightInc := false
		if p.currentToken.Type == lexer.RBRACKET {
			rightInc = true
			p.nextToken() // skip ]
		} else if p.currentToken.Type == lexer.RPAREN {
			rightInc = false
			p.nextToken() // skip )
		} else {
			p.saveErrorf("tt23j5su", "line %d, column %d: expected ']' or ')' to close range, got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}

		return &RangeExpression{
			Token:    tok,
			Start:    firstElem,
			End:      endExpr,
			LeftInc:  true, // [
			RightInc: rightInc,
		}
	}

	// Not a range — build slice literal with the first element already parsed
	slice := &SliceLiteral{
		Token:    tok,
		Elements: []Expression{},
	}
	if firstElem != nil {
		slice.Elements = append(slice.Elements, firstElem)
	}

	// Continue parsing remaining slice elements (comma-separated)
	for p.currentToken.Type != lexer.RBRACKET && p.currentToken.Type != lexer.EOF {
		if p.currentToken.Type == lexer.COMMA {
			p.nextToken() // 跳过 COMMA
			// Skip newlines after comma before next element
			for p.currentToken.Type == lexer.NEWLINE {
				p.nextToken()
			}
		} else if p.currentToken.Type == lexer.NEWLINE {
			p.nextToken()
			continue
		} else {
			// Skip newlines before closing bracket
			for p.currentToken.Type == lexer.NEWLINE {
				p.nextToken()
			}
			if p.currentToken.Type != lexer.RBRACKET {
				p.saveErrorf("cuhyyetq", "line %d, column %d: expected comma or right bracket in slice literal, got %s instead",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return nil
			}
			break
		}

		if p.currentToken.Type == lexer.RBRACKET {
			break
		}

		elem := p.parseExpression(LOWEST)
		if elem != nil {
			slice.Elements = append(slice.Elements, elem)
		}
	}

	p.nextToken() // 跳过 RBRACKET
	return slice
}

// parseMapLiteral parses a map literal: { k1:v1, k2:v2, ... }
// Supports comma or newline as separator between pairs.
// Pre-condition: p.currentToken is LBRACE.
// Post-condition: p.currentToken is the token after the closing RBRACE.
func (p *Parser) parseMapLiteral(mapType *MapType) Expression {
	ml := &MapLiteral{
		Token:   p.currentToken,
		Pairs:   []MapPair{},
		MapType: mapType,
	}
	p.nextToken() // skip {

	for p.currentToken.Type != lexer.RBRACE && p.currentToken.Type != lexer.EOF {
		// skip leading newlines
		for p.currentToken.Type == lexer.NEWLINE {
			p.nextToken()
		}
		if p.currentToken.Type == lexer.RBRACE {
			break
		}

		// save key's first token for MapPair.Token
		keyTok := p.currentToken

		// parse key
		key := p.parseExpression(LOWEST)
		if key == nil {
			return nil
		}

		// expect ':'
		if p.currentToken.Type != lexer.COLON {
			p.saveErrorf("dh249i0x", "line %d, column %d: expected ':' in map literal, got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}
		p.nextToken() // skip :

		// parse value
		val := p.parseExpression(LOWEST)
		if val == nil {
			return nil
		}

		ml.Pairs = append(ml.Pairs, MapPair{
			Token: keyTok,
			Key:   key,
			Value: val,
		})

		// skip trailing newlines
		for p.currentToken.Type == lexer.NEWLINE {
			p.nextToken()
		}

		if p.currentToken.Type == lexer.COMMA {
			p.nextToken() // skip ,
		}
	}

	p.nextToken() // skip }
	return ml
}

// flattenDotTypeName 將 Identifier / DotExpression 鏈展平為點分型別名
// （如 net.conn → "net.conn"）。僅當鏈上全部節點為 Identifier/DotExpression
// 時有效；否則返回 ""（表示不是合法的型別名，如 fn().field{...}）。
func flattenDotTypeName(expr Expression) string {
	switch e := expr.(type) {
	case *Identifier:
		return e.Value
	case *DotExpression:
		base := flattenDotTypeName(e.Receiver)
		if base == "" {
			return ""
		}
		return base + "." + e.Property
	}
	return ""
}

func (p *Parser) parseStructLiteral(typeExpr Expression) Expression {
	// 處理匿名結構體：typeExpr 為 nil 時，用空字串作為 type（由 codegen 推斷）
	var typeName string
	if typeExpr != nil {
		switch te := typeExpr.(type) {
		case *Identifier:
			typeName = te.Value
		case *DotExpression:
			// 模組前綴型別的 struct literal：net.conn{} / tls.conn{} 等。
			// 將 DotExpression 鏈展平為 "module.type" 形式的型別名。
			if flat := flattenDotTypeName(te); flat != "" {
				typeName = flat
			} else {
				return nil
			}
		default:
			// Not a valid struct literal type expression; caller should handle as match
			return nil
		}
	}
	sl := &StructLiteral{
		Token:  p.currentToken,
		Type:   typeName,
		Fields: []*StructField{},
	}
	// 無值欄位先暫存：要等整個字面量看完才能判定它是幽靈欄位，還是
	// `Point = { x i64  s str }` 這種合法的匿名結構體定義形（全欄位皆無值）。
	var valueless []*StructField
	valued := 0

	// 欄位上方的獨立 `;` 註解是「該欄位的 Doc」，必須在解析欄位時就地取走。
	// 過去 parseStructLiteral 完全不碰註解緩衝，註解會一路留到區塊結束後的
	// 第一條陳述才被 collectDocComments 收走 ⇒ formatter 把欄位說明印到 `}`
	// 之後（compiler/src/h2m.no 的 s99j 釋放清單從 `rls: []` 漂到
	// `c.vty.push(...)` 上方）。結構體**定義**早在 decl.go 就這麼做了。
	// prevFieldEndLine 用來只取「上一個欄位之後、本欄位之前」的獨立註解行；
	// 與上一個欄位同一行的行尾註解留在緩衝，行為不變。
	prevFieldEndLine := sl.Token.Line

	p.nextToken() // 跳过 LBRACE

	for p.currentToken.Type != lexer.RBRACE && p.currentToken.Type != lexer.EOF {
		// 跳過換行
		for p.currentToken.Type == lexer.NEWLINE {
			p.nextToken()
		}
		if p.currentToken.Type == lexer.RBRACE {
			break
		}
		if p.currentToken.Type == lexer.IDENT && p.currentToken.Literal == "actor" &&
			p.peekToken.Type == lexer.LBRACKET {
			// `h actor[T]`：`h` 已作为字段名被吃掉，这里 token 落在**型别位**。
			// 不吞配对括号就会把 `[` 报成「expected field name in struct literal」
			// （f5ikdmuc），与真正的成因（句柄型别已退场）毫无关系。
			p.actorTypeGone(p.currentToken)
			continue
		}
		if p.currentToken.Type != lexer.IDENT {
			p.saveErrorf("f5ikdmuc", "line %d, column %d: expected field name in struct literal, got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}

		fieldComments := p.takeCommentsBetween(prevFieldEndLine, p.currentToken.Line)

		field := &StructField{
			Token: p.currentToken,
			Name:  p.currentToken.Literal,
		}
		field.Doc = commentGroupFromTokens(fieldComments)

		p.nextToken() // 跳过 field name

		if p.currentToken.Type == lexer.COLON {
			p.nextToken() // 跳过 COLON
			field.Value = p.parseExpression(LOWEST)
		}

		if field.Value == nil {
			valueless = append(valueless, field)
		} else {
			sl.Fields = append(sl.Fields, field)
			valued++
		}
		prevFieldEndLine = field.EndPos().Line

		// 跳过逗号分隔符
		if p.currentToken.Type == lexer.COMMA {
			p.nextToken()
		}
	}

	// 只有「同一個字面量裡確實有 `name: value`」時，無值欄位才是幽靈欄位：
	// 最常見的來源是想在空 vec 後另起一行標註元素型別（`ops: []` 換行 `i64`），
	// 但 parseSliceLiteral 見 `[]` 就已回傳，那個 `i64` 會被當成下一個欄位名、
	// 且沒有值。過去它被靜默收進 StructField{Value:nil}；現在報錯並剔除，讓
	// AST 的欄位數等於真實欄位數。空 vec 元素型別由 struct 欄位宣告推導。
	//
	// 反之，全部欄位都無值的 `{ x i64  s str }` 是合法的匿名結構體定義形
	// （`Point = { ... }`，checker 的 operator_overload / overflow_relevance
	// fixture 就靠它），必須維持原本不報錯、欄位全保留的行為。
	if valued > 0 {
		for _, f := range valueless {
			p.saveErrorfFix("nu59u6hp", []DiagnosticFix{{
				Description: "delete this line, or write 'name: value'",
			}}, "line %d, column %d: struct literal field '%s' has no value; write 'name: value' or delete this line (a bare type name after 'field: []' is not a type annotation - the empty vec element type comes from the struct field declaration)",
				f.Token.Line, f.Token.Column, f.Name)
		}
	} else {
		sl.Fields = append(sl.Fields, valueless...)
	}

	p.nextToken() // 跳过 RBRACE
	return sl
}

// isFunctionLiteral checks if the current LPAREN starts a function literal:
// (a i64, b i64) { ... } or (a, b) { ... }
func (p *Parser) isFunctionLiteral() bool {
	state := p.saveState()
	defer p.restoreState(state)

	// current = LPAREN
	p.nextToken() // skip (

	// Empty params: () { ... }
	if p.currentToken.Type == lexer.RPAREN {
		p.nextToken() // skip )
		return p.currentToken.Type == lexer.LBRACE
	}

	// Must start with IDENT
	if p.currentToken.Type != lexer.IDENT {
		return false
	}
	p.nextToken() // skip first param name

	// (a i64, ...) — typed param
	if p.currentToken.Type == lexer.IDENT {
		return true
	}

	// (a, b, ...) or (a) — scan to closing ) then check for {
	for p.currentToken.Type != lexer.RPAREN && p.currentToken.Type != lexer.EOF {
		// 參數列只能由識別符、逗號與型別前綴（* ? [ .）組成；
		// 出現二元運算符（< > + - 等）表示這不是函式字面量，
		// 而是像 `(a < b) { }` 這類條件循環前綴，應交給分組表達式解析。
		if infixOperators[p.currentToken.Type] ||
			p.currentToken.Type == lexer.RARROW ||
			p.currentToken.Type == lexer.ASSIGN {
			return false
		}
		p.nextToken()
	}
	if p.currentToken.Type != lexer.RPAREN {
		return false
	}
	p.nextToken() // skip )
	return p.currentToken.Type == lexer.LBRACE
}

func (p *Parser) parseFunctionLiteral() Expression {
	lit := &FunctionLiteral{Token: p.currentToken, FuncSignature: FuncSignature{Parameters: []*Parameter{}}}

	// currentToken is LPAREN (already positioned by caller)
	p.nextToken() // skip (

	if p.currentToken.Type != lexer.RPAREN {
		for {
			if p.currentToken.Type != lexer.IDENT {
				p.saveErrorf("obx5vjjv", "line %d, column %d: expected parameter name to be identifier",
					p.currentToken.Line, p.currentToken.Column)
				return nil
			}

			param := &Parameter{
				Token: p.currentToken,
				Name:  p.currentToken.Literal,
				Type:  nil,
			}

			p.nextToken()

			// 通道型別參數：`(c chan[i64]) { ... }`。方括號在 `chan` 之後，
			// 與 `[]T` / `[N]T`（方括號緊跟名字）形狀不同，故在此先行分流，
			// 再由 parseParamTypeAfterName 統一解析 `chan[` 前綴。
			if p.currentToken.Type == lexer.CHAN {
				t, ok := p.parseParamTypeAfterName()
				if !ok {
					return nil
				}
				param.Type = t
				lit.Parameters = append(lit.Parameters, param)
				if p.currentToken.Type == lexer.RPAREN {
					break
				}
				if p.currentToken.Type != lexer.COMMA {
					p.saveErrorf("i0q22lpt", "line %d, column %d: expected comma or right parenthesis, got %s instead",
						p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
					return nil
				}
				p.nextToken()
				continue
			}

			// Optional type annotation: (a i64, b str, c i8* / *i8)
			if p.currentToken.Type == lexer.IDENT || p.currentToken.Type == lexer.MUL || p.currentToken.Type == lexer.STAR_STAR {
				typeTok := p.currentToken
				typeLit := ""
				// 指標前綴：*i8 / **i8（fmt 的規範輸出形式）
				for p.currentToken.Type == lexer.MUL {
					typeLit += "*"
					p.nextToken()
				}
				if p.currentToken.Type == lexer.STAR_STAR {
					typeLit += "**"
					p.nextToken()
				}
				if p.currentToken.Type != lexer.IDENT {
					p.saveErrorf("1i1o45j6", "line %d, column %d: expected parameter type, got %s instead",
						p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
					return nil
				}
				typeLit += p.currentToken.Literal
				p.nextToken()
				// 指標後綴：i8*（MUL）或 i8**（STAR_STAR），正規化為 buildType
				// 的 * 前綴形式。參數列表中型別後不可能是乘法運算，無歧義。
				for p.currentToken.Type == lexer.MUL {
					typeLit = "*" + typeLit
					p.nextToken()
				}
				if p.currentToken.Type == lexer.STAR_STAR {
					typeLit = "**" + typeLit
					p.nextToken()
				}
				param.Type = buildType(typeLit, typeTok)
			}

			lit.Parameters = append(lit.Parameters, param)

			if p.currentToken.Type == lexer.RPAREN {
				break
			}

			if p.currentToken.Type != lexer.COMMA {
				p.saveErrorf("i0q22lpt", "line %d, column %d: expected comma or right parenthesis, got %s instead",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return nil
			}

			p.nextToken()
		}
	}

	p.nextToken()

	if p.currentToken.Type != lexer.LBRACE {
		p.saveErrorf("roqeis8q", "line %d, column %d: expected left brace, got %s instead",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return nil
	}

	// 函数体不是外层协程组的直接语句：`co worker()` 出现在函数字面量内部时
	// 不属于任何 awy 组，临时归零深度让 expr.go 的 CO 分支正确报错。
	restoreGroup := p.resetGroupContext()
	lit.Body = p.parseBlockStatement()
	restoreGroup()

	if p.currentToken.Type == lexer.RBRACE {
		p.nextToken()
	}

	return lit
}

func (p *Parser) parseCallExpression(function Expression) Expression {
	expr := &CallExpression{
		Token:     p.currentToken,
		Function:  function,
		Arguments: []Expression{},
	}

	p.nextToken()

	if p.currentToken.Type == lexer.RPAREN {
		p.nextToken()
		return expr
	}

	for {
		// 跳過換行，支持多行函數調用參數
		for p.currentToken.Type == lexer.NEWLINE {
			p.nextToken()
		}
		arg := p.parseArgument()
		if arg != nil {
			expr.Arguments = append(expr.Arguments, arg)
		}

		// 跳過結尾的換行
		for p.currentToken.Type == lexer.NEWLINE {
			p.nextToken()
		}

		if p.currentToken.Type == lexer.COMMA {
			p.nextToken()
		} else if p.currentToken.Type == lexer.RPAREN {
			p.nextToken()
			break
		} else {
			p.saveErrorf("j1onng8y", "line %d, column %d: expected comma or right parenthesis, got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}
	}

	return expr
}

// parseArgument 解析函数调用的参数
func (p *Parser) parseArgument() Expression {
	// 根据当前令牌类型解析不同的表达式
	switch p.currentToken.Type {
	case lexer.STRING:
		return p.parseExpression(LOWEST)
	case lexer.INT:
		return p.parseExpression(LOWEST)
	case lexer.FLOAT:
		return p.parseExpression(LOWEST)
	case lexer.TRUE:
		return p.parseExpression(LOWEST)
	case lexer.FALSE:
		return p.parseExpression(LOWEST)
	case lexer.NIL:
		return p.parseExpression(LOWEST)
	case lexer.IDENT:
		// 使用 parseExpression 处理标识符及后续可能的点操作、函数调用、切片和中缀运算符
		return p.parseExpression(LOWEST)
	case lexer.NEWLINE:
		// 跳过换行，支持多行函数调用参数
		p.nextToken()
		return p.parseArgument()
	case lexer.LPAREN:
		return p.parseExpression(LOWEST)
	default:
		// 如果是其他类型，尝试使用 LOWEST 优先级解析
		return p.parseExpression(LOWEST)
	}
}
