// decl.go — 定义解析：函数/方法/struct/enum/interface/extern/泛型检测。
package parser

import (
	"strings"

	"github.com/lizongying/nolang/lexer"
)

// parseMethodDefinition 解析方法定義：user.foo: (a int) { ... }
// 脫糖為 FunctionDefinition，名稱為 "user.foo"，並插入 self 為首個參數
func (p *Parser) parseMethodDefinition(structToken lexer.Token) Statement {
	// 前進到方法名
	p.nextToken() // skip struct name → DOT
	p.nextToken() // skip DOT → method name (IDENT)

	// 此時 currentToken = IDENT("foo"), peekToken = LPAREN
	methodName := p.currentToken.Literal
	fullName := structToken.Literal + "." + methodName

	// 推入方法上下文，供 let 型別推斷解析 self.field 型別
	p.methodStructStack = append(p.methodStructStack, structToken.Literal)

	// 調用 parseFunctionDefinition 解析主體
	fd := p.parseFunctionDefinition()

	// 彈出方法上下文
	if len(p.methodStructStack) > 0 {
		p.methodStructStack = p.methodStructStack[:len(p.methodStructStack)-1]
	}

	if fd == nil {
		return nil
	}

	funcDef, ok := fd.(*FunctionDefinition)
	if !ok {
		return fd
	}

	// 對泛型結構體模板的方法（如 hashmap-str-tmpl.put），
	// 清除 detectImplicitGeneric 誤加的函數級 GenericParams。
	// 這些方法使用的單字母型別（如 v）是結構體級泛型參數，
	// 由 monomorphizeGenericStructs 處理，不應被 monomorphizeGenerics 的過濾器移除。
	if strings.HasSuffix(structToken.Literal, "-tmpl") && len(funcDef.GenericParams) > 0 {
		funcDef.GenericParams = []*Identifier{}
	}

	// 修改名稱
	funcDef.Name = fullName
	funcDef.IsMethodDef = true

	// 修復 funcSignatures 鍵：parseFunctionBody 以原始方法名存儲，需更新為完整名
	if p.funcSignatures != nil {
		if rets, ok := p.funcSignatures[methodName]; ok {
			delete(p.funcSignatures, methodName)
			p.funcSignatures[fullName] = rets
		}
	}
	// 同樣修復 methodSignatures 鍵
	if p.methodSignatures != nil {
		if rets, ok := p.methodSignatures[methodName]; ok {
			delete(p.methodSignatures, methodName)
			p.methodSignatures[fullName] = rets
		}
	}
	// 同樣修復 FuncVarTypes 鍵：parseFunctionDefinition 全程以裸方法名
	// （def.Name 此時仍為 "report"）作為 curFuncName 註冊參數與區域變數型別，
	// 改名後若不同时遷移，所有 parse 之後依函數名查作用域型的消費者
	// （lowering、checker 的 FuncVarType 查詢，如 match-nonex 的
	// subjectIsDeclaredEnum）對 `=`-形式方法都會 fallback 到全域而 miss。
	// 冒號形式（parseColonMethodDefinition）無此問題，因 def.Name 在建構時
	// 就是完整名。
	if p.sem.FuncVarTypes != nil {
		if vars, ok := p.sem.FuncVarTypes[methodName]; ok {
			delete(p.sem.FuncVarTypes, methodName)
			if p.sem.FuncVarTypes[fullName] == nil {
				p.sem.FuncVarTypes[fullName] = vars
			} else {
				// 完整名鍵可能已由 lowerer 預先寫入，遷移項優先（來源才是本方法的作用域）。
				for vn, vt := range vars {
					p.sem.FuncVarTypes[fullName][vn] = vt
				}
			}
		}
	}

	// 插入 self 作為首個輸出參數（out-param），而非輸入參數。
	// 方法語義：type.method = (inputs) (self type, rest-outputs...) {}
	// self 放在 Results 使 codegen 將其 alias 到調用方的 receiver 指針。
	// 若源碼在輸出位置顯式寫了 `self`（SelfMutable），接收者槽已在 Results[0]
	// （解析期為無型別標記），只需補上接收者型別；否則仍插入隱含的唯讀接收者。
	finalizeMethodSelf(funcDef, structToken.Literal, structToken)
	p.refreshMethodSignatureAfterSelf(funcDef)

	return funcDef
}

// finalizeMethodSelf 完成方法接收者槽的建置，統一三個方法定義入口。
//
// 新語法下 self 不再無條件隱式添加：輸出位置寫了 bare `self` 的方法
// （fd.SelfMutable=true）取得**可寫**接收者；沒寫的方法仍保留一個**唯讀**
// 接收者槽，供方法體讀取 self/.field 及 codegen 的 receiver 別名使用。
// 兩種情況 Results[0] 都是名為 "self"、帶接收者型別的參數，ABI 不變。
func finalizeMethodSelf(fd *FunctionDefinition, recvType string, tok lexer.Token) {
	if fd.SelfMutable {
		for i, r := range fd.Results {
			if r != nil && r.Name == "self" && r.Type == nil {
				r.Type = buildType(recvType, tok)
				r.Token = tok
				if i != 0 {
					// 顯式 self 規範位置是輸出列表首項；移到前面保持 ABI 不變。
					copy(fd.Results[1:i+1], fd.Results[0:i])
					fd.Results[0] = r
				}
				return
			}
		}
	}
	// 沒有顯式 self：插入唯讀接收者槽（供讀取與 receiver 別名使用）。
	selfParam := &Parameter{
		Token: tok,
		Name:  "self",
		Type:  buildType(recvType, tok),
	}
	fd.Results = append([]*Parameter{selfParam}, fd.Results...)
}

// refreshMethodSignatureAfterSelf 在接收者槽補齊後重算方法簽名（推斷用側表，不碰 AST）。
//
// `=` 形式方法的 parseFunctionBody 執行時 IsMethodDef 仍是 false，
// DeclaredResults 因此把顯式 self（當時 Type 為 nil）算進結果列表，
// 註冊成 funcSignatures[fullName] = ["", "?T"]；而 returnTypeFromCallExpr
// 只認長度為 1 的回傳列表。結果是 fresh parse 下同檔方法呼叫（`.bytes()`）
// 推不出回傳型別 → `raw ?= .bytes()` 拿不到元素型別 → 後續 `raw[0]` 的
// `?byte` 推斷丟失 → MIR 把 option 的 ok 標記折成常量（越界檢查消失），
// 冷 AST cache 下 openssh-keys 私鑰解析失敗。cache 命中路徑由
// rebuildLocalSignatures 在 self 補齊後重算，所以一直是對的；這裡讓兩條
// 路徑對齊。 operator 方法維持原樣（解析期無登記點）。
func (p *Parser) refreshMethodSignatureAfterSelf(def *FunctionDefinition) {
	if p == nil || def == nil || def.Name == "" || def.Name[0] == '[' {
		return
	}
	results := DeclaredResults(def)
	if len(results) == 0 {
		return
	}
	rets := make([]string, 0, len(results))
	for _, r := range results {
		rets = append(rets, typeString(r.Type))
	}
	if def.ColonSyntax {
		if p.methodSignatures == nil {
			p.methodSignatures = make(map[string][]string)
		}
		p.methodSignatures[def.Name] = rets
		return
	}
	if p.funcSignatures == nil {
		p.funcSignatures = make(map[string][]string)
	}
	p.funcSignatures[def.Name] = rets
}

// isArrayTypeMethodDefinition 檢測是否為陣列/切片型別方法定義：[n]t.method(…)、[]t.method(…)、[?]t.method(…) {
func (p *Parser) isArrayTypeMethodDefinition() bool {
	state := p.saveState()
	defer p.restoreState(state)

	p.nextToken() // skip [
	if p.currentToken.Type == lexer.RBRACKET {
		// []t.method — 切片型別
		p.nextToken() // skip ]
		if p.currentToken.Type != lexer.IDENT {
			return false
		}
	} else if p.currentToken.Type == lexer.QUESTION {
		// [?]t.method — 可空切片型別
		p.nextToken() // skip ?
		if p.currentToken.Type != lexer.RBRACKET {
			return false
		}
		p.nextToken() // skip ]
		if p.currentToken.Type != lexer.IDENT {
			return false
		}
	} else if p.currentToken.Type == lexer.IDENT || p.currentToken.Type == lexer.INT {
		// [n]t.method — 陣列型別
		p.nextToken() // skip size
		if p.currentToken.Type != lexer.RBRACKET {
			return false
		}
		p.nextToken() // skip ]
		if p.currentToken.Type != lexer.IDENT {
			return false
		}
	} else {
		return false
	}
	p.nextToken() // skip element type
	if p.currentToken.Type != lexer.DOT {
		return false
	}
	p.nextToken() // skip .
	if p.currentToken.Type != lexer.IDENT {
		return false
	}
	p.nextToken() // skip method name

	// 可選 =
	if p.currentToken.Type == lexer.ASSIGN {
		p.nextToken() // skip =
	}

	// (params)
	if p.currentToken.Type != lexer.LPAREN {
		return false
	}
	p.nextToken() // skip (
	for p.currentToken.Type != lexer.RPAREN && p.currentToken.Type != lexer.EOF {
		p.nextToken()
	}
	if p.currentToken.Type != lexer.RPAREN {
		return false
	}
	p.nextToken() // skip )

	// 可選 NEWLINE
	for p.currentToken.Type == lexer.NEWLINE {
		p.nextToken()
	}
	// 可選回傳型別：…) i64 {
	if p.currentToken.Type == lexer.IDENT {
		p.nextToken()
		for p.currentToken.Type == lexer.NEWLINE {
			p.nextToken()
		}
	}
	// 可選結果參數：…)(r i64) {
	if p.currentToken.Type == lexer.LPAREN {
		p.nextToken()
		for p.currentToken.Type != lexer.RPAREN && p.currentToken.Type != lexer.EOF {
			p.nextToken()
		}
		if p.currentToken.Type == lexer.RPAREN {
			p.nextToken()
		}
	}

	return p.currentToken.Type == lexer.LBRACE
}

// parseArrayTypeMethodDefinition 解析陣列/切片型別方法定義：[n]t.method(…)、[]t.method(…)、[?]t.method(…) {
func (p *Parser) parseArrayTypeMethodDefinition() Statement {
	def := &FunctionDefinition{
		Token: p.currentToken,
		FuncSignature: FuncSignature{
			GenericParams: []*Identifier{},
			Parameters:    []*Parameter{},
			Results:       []*Parameter{},
		},
	}

	// 建立型別字串 [n]t、[]t 或 [?]t
	p.nextToken() // skip [
	var arrayType string
	var elemToken lexer.Token
	if p.currentToken.Type == lexer.RBRACKET {
		// []t — 切片型別
		arrayType = "[]"
		p.nextToken() // skip ]
		elemToken = p.currentToken
		arrayType += elemToken.Literal
		p.nextToken() // skip element type
	} else if p.currentToken.Type == lexer.QUESTION {
		// [?]t — 可空切片型別
		arrayType = "[?]"
		p.nextToken() // skip ?
		if p.currentToken.Type != lexer.RBRACKET {
			p.saveErrorf("9buy5tfz", "line %d, column %d: expected ']' in nullable slice type, got %s",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}
		p.nextToken() // skip ]
		elemToken = p.currentToken
		arrayType += elemToken.Literal
		p.nextToken() // skip element type
	} else {
		// [n]t — 陣列型別
		sizeToken := p.currentToken
		arrayType = "[" + sizeToken.Literal + "]"
		p.nextToken() // skip size
		if p.currentToken.Type != lexer.RBRACKET {
			p.saveErrorf("mw127e39", "line %d, column %d: expected ']' in array type, got %s",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}
		p.nextToken() // skip ]
		elemToken = p.currentToken
		arrayType += elemToken.Literal
		p.nextToken() // skip element type
		// Infer implicit generic params from the receiver type (e.g. n and t in [n]t)
		addImplicitGeneric(sizeToken.Literal, def)
		addImplicitGeneric(elemToken.Literal, def)
	}

	if p.currentToken.Type != lexer.DOT {
		p.saveErrorf("1k6cdcgx", "line %d, column %d: expected '.' after type, got %s",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return nil
	}
	p.nextToken() // skip .

	// 方法名
	if p.currentToken.Type != lexer.IDENT {
		p.saveErrorf("rusw4b0k", "line %d, column %d: expected method name, got %s",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return nil
	}
	methodName := p.currentToken.Literal
	def.Name = arrayType + "." + methodName
	def.IsMethodDef = true
	p.nextToken() // skip method name

	// 新語法需要 = 作為函數定義標記
	if p.currentToken.Type == lexer.ASSIGN {
		p.nextToken() // skip =
	}

	// 解析參數列表
	if p.currentToken.Type != lexer.LPAREN {
		p.saveErrorf("l9eytl0v", "line %d, column %d: expected '('",
			p.currentToken.Line, p.currentToken.Column)
		return nil
	}
	p.nextToken() // skip (

	if p.currentToken.Type != lexer.RPAREN {
		for {
			if p.currentToken.Type == lexer.NEWLINE {
				p.nextToken()
				continue
			}
			if p.currentToken.Type != lexer.IDENT && p.currentToken.Type != lexer.IN {
				p.warnReservedWordAsIdentifier(p.currentToken)
				p.saveErrorf("b360mu4g", "line %d, column %d: expected parameter name, got %s instead",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return nil
			}

			paramName := p.currentToken.Literal
			paramToken := p.currentToken
			p.nextToken()

			paramType := ""
			isOption := false
			if p.currentToken.Type == lexer.QUESTION {
				isOption = true
				p.nextToken()
			}
			// 指標前綴：*T / **T（與 fmt 規範輸出一致，見 parseParamTypeAfterName）
			ptrPrefix := ""
			for p.currentToken.Type == lexer.MUL {
				ptrPrefix += "*"
				p.nextToken()
			}
			if p.currentToken.Type == lexer.STAR_STAR {
				ptrPrefix += "**"
				p.nextToken()
			}
			if p.currentToken.Type == lexer.LBRACKET {
				p.nextToken()
				if p.currentToken.Type == lexer.INT || p.currentToken.Type == lexer.IDENT {
					paramType = "[" + p.currentToken.Literal + "]"
					p.nextToken()
				} else if p.currentToken.Type == lexer.QUESTION {
					// [?] — infer array size from literal
					paramType = "[?]"
					p.nextToken()
				} else {
					paramType = "[]"
				}
				if p.currentToken.Type == lexer.RBRACKET {
					p.nextToken()
				}
				if p.currentToken.Type == lexer.IDENT {
					paramType = paramType + p.currentToken.Literal
					p.nextToken()
				}
			} else if p.currentToken.Type == lexer.IDENT {
				paramType = p.currentToken.Literal
				p.nextToken()
				// Support dotted/qualified type names: sql.result, etc.
				for p.currentToken.Type == lexer.DOT {
					paramType += "."
					p.nextToken()
					if p.currentToken.Type == lexer.IDENT {
						paramType += p.currentToken.Literal
						p.nextToken()
					}
				}
			} else if !isOption && ptrPrefix == "" {
				p.saveErrorf("a3duuqtg", "line %d, column %d: expected parameter type, got %s instead",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return nil
			}

			paramType = ptrPrefix + paramType
			if isOption {
				paramType = "?" + paramType
			}

			param := &Parameter{
				Token: paramToken,
				Name:  paramName,
				Type:  buildType(paramType, paramToken),
			}

			// 參數默認值語法已移除：`name type = expr` 是硬錯，只報一次並恢復。
			if p.currentToken.Type == lexer.ASSIGN {
				p.skipRemovedDefaultParam()
			}

			def.Parameters = append(def.Parameters, param)

			if p.currentToken.Type == lexer.RPAREN {
				break
			}
			if p.currentToken.Type != lexer.COMMA {
				p.saveErrorf("z87sn8u5", "line %d, column %d: expected comma or right parenthesis, got %s instead",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return nil
			}
			p.nextToken()
		}
	}

	if p.currentToken.Type != lexer.RPAREN {
		p.saveErrorf("5blqb26x", "line %d, column %d: expected ')'",
			p.currentToken.Line, p.currentToken.Column)
		return nil
	}
	p.nextToken() // skip )

	// 跳過 NEWLINE
	for p.currentToken.Type == lexer.NEWLINE {
		p.nextToken()
	}

	// 裸回傳型別：…) i64 { —— 拒絕（見 rejectUnnamedResultGroup）。
	if p.currentToken.Type == lexer.IDENT {
		p.rejectUnnamedResultGroup(p.currentToken)
		return nil
	}

	// 可選結果參數：…)(r i64) {
	if p.currentToken.Type == lexer.LPAREN {
		p.nextToken()
		if p.currentToken.Type != lexer.RPAREN {
			for {
				if p.currentToken.Type == lexer.NEWLINE {
					p.nextToken()
					continue
				}
				if p.currentToken.Type != lexer.IDENT && p.currentToken.Type != lexer.IN {
					p.warnReservedWordAsIdentifier(p.currentToken)
					p.saveErrorf("h0rvt6eu", "line %d, column %d: expected parameter name, got %s instead",
						p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
					return nil
				}

				paramName := p.currentToken.Literal
				paramToken := p.currentToken
				p.nextToken()

				// 顯式 self 標記（見 parseFunctionBody 同名分支）
				if paramName == "self" &&
					(p.currentToken.Type == lexer.RPAREN || p.currentToken.Type == lexer.COMMA) {
					def.SelfMutable = true
					def.Results = append(def.Results, &Parameter{Token: paramToken, Name: "self"})
					if p.currentToken.Type == lexer.RPAREN {
						break
					}
					p.nextToken()
					continue
				}

				paramType := ""
				isOption := false
				if p.currentToken.Type == lexer.QUESTION {
					isOption = true
					p.nextToken()
				}
				// 指標前綴：*T / **T（與 fmt 規範輸出一致，見 parseParamTypeAfterName）
				ptrPrefix := ""
				for p.currentToken.Type == lexer.MUL {
					ptrPrefix += "*"
					p.nextToken()
				}
				if p.currentToken.Type == lexer.STAR_STAR {
					ptrPrefix += "**"
					p.nextToken()
				}
				if p.currentToken.Type == lexer.LBRACKET {
					p.nextToken()
					if p.currentToken.Type == lexer.INT || p.currentToken.Type == lexer.IDENT {
						paramType = "[" + p.currentToken.Literal + "]"
						p.nextToken()
					} else if p.currentToken.Type == lexer.QUESTION {
						// [?] — infer array size from literal
						paramType = "[?]"
						p.nextToken()
					} else {
						paramType = "[]"
					}
					if p.currentToken.Type == lexer.RBRACKET {
						p.nextToken()
					}
					if p.currentToken.Type == lexer.IDENT {
						paramType = paramType + p.currentToken.Literal
						p.nextToken()
					}
				} else if p.currentToken.Type == lexer.IDENT {
					paramType = p.currentToken.Literal
					p.nextToken()
					// Support dotted/qualified type names: sql.result, etc.
					for p.currentToken.Type == lexer.DOT {
						paramType += "."
						p.nextToken()
						if p.currentToken.Type == lexer.IDENT {
							paramType += p.currentToken.Literal
							p.nextToken()
						}
					}
				} else if !isOption && ptrPrefix == "" {
					p.saveErrorf("qh0mj3sf", "line %d, column %d: expected parameter type, got %s instead",
						p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
					return nil
				}
				paramType = ptrPrefix + paramType
				if isOption {
					paramType = "?" + paramType
				}

				def.Results = append(def.Results, &Parameter{
					Token: paramToken,
					Name:  paramName,
					Type:  buildType(paramType, paramToken),
				})

				if p.currentToken.Type == lexer.RPAREN {
					break
				}
				if p.currentToken.Type != lexer.COMMA {
					p.saveErrorf("i59zddv3", "line %d, column %d: expected comma or ')'",
						p.currentToken.Line, p.currentToken.Column)
					return nil
				}
				p.nextToken()
			}
		}

		if p.currentToken.Type != lexer.RPAREN {
			p.saveErrorf("3r03yk09", "line %d, column %d: expected ')'",
				p.currentToken.Line, p.currentToken.Column)
			return nil
		}
		p.nextToken()
	}

	// 推斷隱式泛型參數
	for _, param := range def.Parameters {
		detectImplicitGeneric(param.Type, def)
	}
	for _, param := range def.Results {
		detectImplicitGeneric(param.Type, def)
	}

	// 解析主體
	if p.currentToken.Type != lexer.LBRACE {
		p.saveErrorf("pxxxqtg6", "line %d, column %d: expected '{'",
			p.currentToken.Line, p.currentToken.Column)
		return nil
	}
	p.ctx.push(CTX_FUNC_BODY)
	// Set curFuncName for function-scoped variable type tracking.
	// This ensures same-named locals in different functions get separate
	// type entries in FuncVarTypes, preventing cross-function pollution.
	prevFuncName := p.curFuncName
	p.curFuncName = def.Name
	// 複合賦算語句的歸屬：存起外層（若有）的 pending，本函式主體單獨收集，
	// 解析完再連同本函式的結果型別一起定案（flushCompoundAssigns）。
	prevCompound := p.pendingCompoundAssigns
	p.pendingCompoundAssigns = nil
	// 函数定义体不是外层协程组的直接语句；co 在函数体内须报错。
	restoreGroup := p.resetGroupContext()
	def.Body = p.parseBlockStatement()
	restoreGroup()
	p.curFuncName = prevFuncName
	p.flushCompoundAssigns(def)
	p.pendingCompoundAssigns = prevCompound
	p.ctx.pop()

	// Move inline comment on the same line as { from OpeningBraceComment to
	// the function definition's Comment field, so the formatter outputs it
	// after the { on the same line.
	if obc := p.fmtTrivia.OpeningBraceCommentOf(def.Body); obc != nil && len(obc.List) > 0 {
		setComment(def, obc)
		p.fmtTrivia.SetOpeningBraceComment(def.Body, nil)
	}
	// Also check TrailingComments (fallback for empty blocks where the comment
	// was collected as a trailing comment before the OpeningBraceComment fix)
	if def.Body.TrailingComments != nil && len(def.Body.TrailingComments.List) > 0 &&
		def.Body.TrailingComments.List[0].Pos.Line == def.Body.Token.Line {
		setComment(def, def.Body.TrailingComments)
		def.Body.TrailingComments = nil
	}

	if p.currentToken.Type == lexer.RBRACE {
		p.nextToken()
	}

	// 插入 self 接收者槽（顯式 self 時帶型別，否則隱含唯讀接收者）
	finalizeMethodSelf(def, arrayType, elemToken)
	p.refreshMethodSignatureAfterSelf(def)

	return def
}

func (p *Parser) isFunctionDefinition() bool {
	if p.currentToken.Type != lexer.IDENT &&
		p.currentToken.Type != lexer.TRUE &&
		p.currentToken.Type != lexer.FALSE &&
		p.currentToken.Type != lexer.NIL {
		return false
	}
	if p.peekToken.Type != lexer.ASSIGN && p.peekToken.Type != lexer.LESS {
		return false
	}

	state := p.saveLexState()

	// 跳过 IDENT 令牌
	p.nextToken()

	// 跳過選擇性泛型參數：foo<N>: (...)
	if p.currentToken.Type == lexer.LESS {
		for p.currentToken.Type != lexer.GREATER && p.currentToken.Type != lexer.EOF {
			p.nextToken()
		}
		if p.currentToken.Type != lexer.GREATER {
			p.restoreLexState(state)
			return false
		}
		p.nextToken()
	}

	// 跳過 ASSIGN 令牌
	if p.currentToken.Type != lexer.ASSIGN {
		p.restoreLexState(state)
		return false
	}
	p.nextToken()

	// 跳過 LPAREN 令牌
	if p.currentToken.Type != lexer.LPAREN {
		p.restoreLexState(state)
		return false
	}
	p.nextToken()

	isFunctionDef := false

	// 无参数: foo() { ... } 或 foo()(r) { ... }
	if p.currentToken.Type == lexer.RPAREN {
		p.nextToken()
		// 跳過回傳型別或結果參數
		if p.currentToken.Type == lexer.IDENT {
			p.nextToken()
		}
		if p.currentToken.Type == lexer.LPAREN {
			p.nextToken()
			for p.currentToken.Type != lexer.RPAREN && p.currentToken.Type != lexer.EOF {
				p.nextToken()
			}
			if p.currentToken.Type == lexer.RPAREN {
				p.nextToken()
			}
		}
		if p.currentToken.Type == lexer.LBRACE {
			isFunctionDef = true
		}
		p.restoreLexState(state)
		return isFunctionDef
	}

	// 有参数: 跳过 (id, id, ...) 直到 RPAREN
	// 當參數型別為函式型別（如 `cb ()()` 或 `cb (n i64)(r i64)`）時，
	// 允許 LPAREN/RPAREN 巢狀結構通過。函式型別以 `(` 開頭（無 fn 關鍵字），
	// 故在參數名 IDENT 之後遇到 LPAREN 即視為函式型別起點。函式型別可帶
	// 選用的結果列表 `(...)`，因此在關閉參數列表後需允許緊接的一個 `(...)`
	// 作為結果列表。
	parenDepth := 0
	prevIdent := false              // 上一個 token 是 IDENT（可能是參數名，後接函式型別 `(`）
	allowFnResultsParen := false    // 允許函式型別關閉參數列表後的結果列表 LPAREN
	skippingRemovedDefault := false // 正在跳過已移除的參數默認值表達式（僅為錯誤恢復）
	for (p.currentToken.Type != lexer.RPAREN || parenDepth > 0) && p.currentToken.Type != lexer.EOF {
		// 跳過已移除的參數默認值表達式：遇到 ASSIGN 後，跳到下一個 COMMA 或 RPAREN（depth 0）。
		// 保留此前瞻的唯一目的是「錯誤恢復與函式定義分類」：含 `= expr` 的陳述仍要
		// 被識別為函式定義，才能進入 parseFunctionBody 報 E_DEFAULT_PARAM；默認值
		// 本身已被語言移除，絕不解析、絕不存儲。
		if skippingRemovedDefault {
			if p.currentToken.Type == lexer.COMMA && parenDepth == 0 {
				skippingRemovedDefault = false
			} else if p.currentToken.Type == lexer.RPAREN && parenDepth == 0 {
				skippingRemovedDefault = false
				continue // 不消耗 RPAREN，讓迴圈條件判斷
			} else if p.currentToken.Type == lexer.LPAREN {
				parenDepth++
			} else if p.currentToken.Type == lexer.RPAREN && parenDepth > 0 {
				parenDepth--
			}
			p.nextToken()
			continue
		}
		if p.currentToken.Type == lexer.ASSIGN {
			skippingRemovedDefault = true
			prevIdent = false
			allowFnResultsParen = false
			p.nextToken()
			continue
		}
		if p.currentToken.Type != lexer.IDENT && p.currentToken.Type != lexer.IN &&
			p.currentToken.Type != lexer.INT &&
			p.currentToken.Type != lexer.QUESTION &&
			p.currentToken.Type != lexer.COMMA &&
			p.currentToken.Type != lexer.DOT &&
			p.currentToken.Type != lexer.LBRACKET && p.currentToken.Type != lexer.RBRACKET &&
			p.currentToken.Type != lexer.ELLIPSIS &&
			// 指標型別後綴：i8*（MUL）、i8**（STAR_STAR）
			p.currentToken.Type != lexer.MUL && p.currentToken.Type != lexer.STAR_STAR &&
			// 通道型別參數：`(c chan[i64]) { ... }`。`chan` 是型別位置上的
			// 前置關鍵字（方括號在其後），少了這一項會讓整條定義被判成
			// 函式字面量運算式，參數型別因此不進語義表，body 裡的
			// `c <- v` 也就認不出左側是通道（退化成 for-range，報 ttlxcrgt）。
			p.currentToken.Type != lexer.CHAN &&
			p.currentToken.Type != lexer.NEWLINE &&
			!(p.currentToken.Type == lexer.LPAREN && prevIdent) &&
			!(p.currentToken.Type == lexer.LPAREN && allowFnResultsParen) &&
			!(p.currentToken.Type == lexer.RPAREN && parenDepth > 0) {
			p.restoreLexState(state)
			return false
		}
		switch p.currentToken.Type {
		case lexer.IDENT:
			prevIdent = true
			allowFnResultsParen = false
		case lexer.LPAREN:
			if prevIdent {
				parenDepth++
				prevIdent = false
			} else if allowFnResultsParen {
				parenDepth++
				allowFnResultsParen = false
			}
		case lexer.RPAREN:
			if parenDepth > 0 {
				parenDepth--
				// 關閉函式型別的某一組括號後，允許緊接的結果列表 (...)
				if parenDepth == 0 {
					allowFnResultsParen = true
				}
			}
		default:
			prevIdent = false
			allowFnResultsParen = false
		}
		p.nextToken()
	}

	// 检查后面是否是 LBRACE（允許中間有回傳型別或結果參數）
	if p.currentToken.Type == lexer.RPAREN {
		p.nextToken()
		// 跳過 NEWLINE（多行定義）
		for p.currentToken.Type == lexer.NEWLINE {
			p.nextToken()
		}
		// 跳過選擇性回傳型別：fib(n i64) i64 {
		if p.currentToken.Type == lexer.IDENT {
			p.nextToken()
		}
		// 跳過 NEWLINE（多行定義）
		for p.currentToken.Type == lexer.NEWLINE {
			p.nextToken()
		}
		// 跳過結果參數：fib(n i64)(r i64) {
		if p.currentToken.Type == lexer.LPAREN {
			p.nextToken()
			for p.currentToken.Type != lexer.RPAREN && p.currentToken.Type != lexer.EOF {
				p.nextToken()
			}
			if p.currentToken.Type == lexer.RPAREN {
				p.nextToken()
			}
		}
		if p.currentToken.Type == lexer.LBRACE {
			isFunctionDef = true
		}
	}

	p.restoreLexState(state)
	return isFunctionDef
}

// parseInterfaceDefinition 解析介面宣告：name { method(), method(), ... }
func (p *Parser) parseEnumDefinition() Statement {
	if p.sem.EnumVariants == nil {
		p.sem.EnumVariants = make(map[string][]string)
	}

	ed := &EnumDefinition{
		Token:  p.currentToken,
		Name:   p.currentToken.Literal,
		Values: []*EnumValue{},
	}

	p.nextToken() // skip name
	p.nextToken() // skip LBRACE

	nextVal := int64(0)
	// valAnns 跨迭代保留：變體上方的獨立成行 `#{...}` 在 `continue` 後、下一輪
	// 解析變體時才綁定，故不能聲明在迴圈體內（否則會在 continue 後被清空）。
	var valAnns []*AnnotationEntry
	for p.currentToken.Type != lexer.RBRACE && p.currentToken.Type != lexer.EOF {
		for p.currentToken.Type == lexer.NEWLINE || p.currentToken.Type == lexer.COMMA {
			p.nextToken()
		}
		if p.currentToken.Type == lexer.RBRACE {
			break
		}
		// 變體上方的獨立成行 `#{...}` 註解。位置規則：必須獨立成行置於變體上方，
		// 前綴寫法 `#{k} name` 視為非法（annotationPrefixIllegal 報錯）。
		if p.currentToken.Type == lexer.HASH_LBRACE {
			annotTok := p.currentToken
			p.nextToken() // skip #{
			valAnns = p.parseAnnotationBody()
			if p.currentToken.Type != lexer.RBRACE {
				p.saveErrorf("rolk5ods", "line %d, column %d: expected '}' to close enum value annotation, got %s instead",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return nil
			}
			p.nextToken() // skip }
			if annotationPrefixIllegal(p.currentToken.Type) {
				p.errPrefixAnnotation(annotTok)
			}
			// 跳過註解尾隨的換行，下一輪解析緊接其後的變體。
			continue
		}
		if p.currentToken.Type != lexer.IDENT {
			p.saveErrorf("30pb3dos", "line %d, column %d: expected enum value name, got %s",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}

		nameTok := p.currentToken
		variantName := p.currentToken.Literal
		p.nextToken() // skip variant name

		// 支援顯式賦值：VARIANT = <int>
		var variantValue int64 = nextVal
		explicit := false
		if p.currentToken.Type == lexer.ASSIGN {
			explicit = true
			p.nextToken() // skip =
			intExpr := p.parseIntegerLiteral()
			if intLit, ok := intExpr.(*IntegerLiteral); ok {
				variantValue = intLit.Value
			} else {
				p.saveErrorf("fvk7yu8c", "line %d, column %d: expected integer value after '=', got %s",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return nil
			}
		} else {
			nextVal++
		}

		ev := &EnumValue{
			Token:    nameTok,
			Name:     variantName,
			Value:    variantValue,
			Explicit: explicit,
		}

		// 變體同行的尾隨 `#{...}` 註解（如 `red #{a},`）。尾隨合法，
		// 故不呼叫 annotationPrefixIllegal；僅當註解與變體同名行時才視為尾隨，
		// 否則交由迴圈頂部以「變體上方獨立成行」形式處理。
		if p.currentToken.Type == lexer.HASH_LBRACE && p.currentToken.Line == nameTok.Line {
			p.nextToken() // skip #{
			trailAnns := p.parseAnnotationBody()
			if p.currentToken.Type != lexer.RBRACE {
				p.saveErrorf("hzkv5tvl", "line %d, column %d: expected '}' to close enum value annotation, got %s instead",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return nil
			}
			p.nextToken() // skip }
			valAnns = append(valAnns, trailAnns...)
		}

		if len(valAnns) > 0 {
			p.sem.SetRawAnnotations(ev, valAnns)
			valAnns = nil
		}

		ed.Values = append(ed.Values, ev)
		p.sem.EnumVariants[ed.Name] = append(p.sem.EnumVariants[ed.Name], variantName)
	}

	if p.currentToken.Type == lexer.RBRACE {
		p.nextToken() // skip }
	}
	return ed
}

// isInterfaceMergeItem 判斷 currentToken（IDENT）是否為接口體內的「合併項」：
// 「獨佔一行的父接口名」，可帶模組前綴。回傳 true 時 currentToken 仍停在該名首段。
//
//	serialize {
//	    json          ; 裸名 + NEWLINE ⇒ 合併項
//	    sql.db        ; 點號名 + NEWLINE ⇒ 合併項
//	    to-json()     ; 裸名 + LPAREN ⇒ 方法
//	    t.gt(b t)     ; 點號名 + LPAREN ⇒ 泛型接收者方法
//	}
//
// 因此消歧的唯一依據是「名之後的第一個 token」：LPAREN 走方法分支，其餘
// （NEWLINE / COMMA / RBRACE / EOF）走合併項。
func (p *Parser) isInterfaceMergeItem() bool {
	if p.currentToken.Type != lexer.IDENT {
		return false
	}
	switch p.peekToken.Type {
	case lexer.NEWLINE, lexer.COMMA, lexer.RBRACE, lexer.EOF:
		return true
	case lexer.DOT:
		if p.look(0).Type != lexer.IDENT {
			return false
		}
		switch p.look(1).Type {
		case lexer.NEWLINE, lexer.COMMA, lexer.RBRACE, lexer.EOF:
			return true
		}
	}
	return false
}

func (p *Parser) parseInterfaceDefinition() Statement {
	id := &InterfaceDefinition{
		Token:   p.currentToken,
		Name:    p.currentToken.Literal,
		Methods: []*InterfaceMethod{},
	}

	p.nextToken() // 跳过 name

	// 檢查介面繼承：db enter, leave { ... }
	for p.currentToken.Type == lexer.IDENT {
		id.Implements = append(id.Implements, p.currentToken.Literal)
		p.nextToken() // 跳过 interface name
		if p.currentToken.Type == lexer.COMMA {
			p.nextToken() // 跳过逗號
		}
	}

	p.nextToken() // 跳过 LBRACE

	for p.currentToken.Type != lexer.RBRACE && p.currentToken.Type != lexer.EOF {
		for p.currentToken.Type == lexer.NEWLINE || p.currentToken.Type == lexer.COMMA {
			p.nextToken()
		}
		if p.currentToken.Type == lexer.RBRACE {
			break
		}
		if p.currentToken.Type != lexer.IDENT {
			p.saveErrorf("njsutn36", "line %d, column %d: expected method name in interface, got %s",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}

		// 接口合併項（體內形式）：每行一個父接口名，可帶模組前綴。追加到
		// Implements，維持「前置列表在前、體內項在後」的出現順序。
		if p.isInterfaceMergeItem() {
			mergeName := p.currentToken.Literal
			p.nextToken() // 跳过父接口名首段
			if p.currentToken.Type == lexer.DOT {
				p.nextToken() // 跳过 .
				if p.currentToken.Type == lexer.IDENT {
					mergeName += "." + p.currentToken.Literal
					p.nextToken() // 跳过末段
				}
			}
			id.Implements = append(id.Implements, mergeName)
			continue
		}

		method := &InterfaceMethod{
			Token: p.currentToken,
			Name:  p.currentToken.Literal,
		}
		p.nextToken() // skip first identifier (receiver or method name)

		// Generic-receiver form: t.method(...)
		// The first IDENT is the receiver type (e.g. "t"), and the second
		// IDENT is the method name. Marked as IsGenericReceiver for codegen.
		if p.currentToken.Type == lexer.DOT && p.peekToken.Type == lexer.IDENT {
			method.Receiver = method.Name
			method.IsGenericReceiver = true
			p.nextToken() // skip DOT
			method.Name = p.currentToken.Literal
			method.Token = p.currentToken
			p.nextToken() // skip method name
		}

		if p.currentToken.Type != lexer.LPAREN {
			p.saveErrorf("rlfpckc0", "line %d, column %d: expected '(' after interface method name, got %s",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}
		p.nextToken() // skip (

		// Parse method parameters: (n ..t), (n i64), (n), etc.
		for p.currentToken.Type != lexer.RPAREN && p.currentToken.Type != lexer.EOF {
			for p.currentToken.Type == lexer.NEWLINE || p.currentToken.Type == lexer.COMMA {
				p.nextToken()
			}
			if p.currentToken.Type == lexer.RPAREN {
				break
			}

			if p.currentToken.Type != lexer.IDENT {
				p.warnReservedWordAsIdentifier(p.currentToken)
				p.saveErrorf("x6tqaeqp", "line %d, column %d: expected parameter name in interface method, got %s",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return nil
			}

			paramName := p.currentToken.Literal
			paramToken := p.currentToken
			p.nextToken()

			// Variadic parameter: n ..t
			if p.currentToken.Type == lexer.ELLIPSIS {
				p.nextToken()
				if p.currentToken.Type == lexer.IDENT {
					typeStr := "[]" + p.currentToken.Literal
					method.Parameters = append(method.Parameters, &Parameter{
						Token: paramToken,
						Name:  paramName,
						Type:  buildType(typeStr, paramToken),
					})
					method.IsVariadic = true
					p.nextToken()
					// Variadic must be the last parameter
					for p.currentToken.Type != lexer.RPAREN && p.currentToken.Type != lexer.EOF {
						p.nextToken()
					}
					break
				}
			}

			// Regular type annotation: n i64, n ?t, n []t, n [N]t
			if p.currentToken.Type == lexer.IDENT {
				method.Parameters = append(method.Parameters, &Parameter{
					Token: paramToken,
					Name:  paramName,
					Type:  buildType(p.currentToken.Literal, p.currentToken),
				})
				p.nextToken()
			} else if p.currentToken.Type == lexer.QUESTION {
				p.nextToken()
				if p.currentToken.Type == lexer.IDENT {
					typeStr := "?" + p.currentToken.Literal
					method.Parameters = append(method.Parameters, &Parameter{
						Token: paramToken,
						Name:  paramName,
						Type:  buildType(typeStr, paramToken),
					})
					p.nextToken()
				}
			} else if p.currentToken.Type == lexer.LBRACKET {
				p.nextToken() // skip [
				if p.currentToken.Type == lexer.RBRACKET {
					// []t
					p.nextToken()
					if p.currentToken.Type == lexer.IDENT {
						typeStr := "[]" + p.currentToken.Literal
						method.Parameters = append(method.Parameters, &Parameter{
							Token: paramToken,
							Name:  paramName,
							Type:  buildType(typeStr, paramToken),
						})
						p.nextToken()
					}
				} else {
					// [N]t
					sizeLit := p.currentToken.Literal
					p.nextToken()
					if p.currentToken.Type == lexer.RBRACKET {
						p.nextToken()
						if p.currentToken.Type == lexer.IDENT {
							typeStr := "[" + sizeLit + "]" + p.currentToken.Literal
							method.Parameters = append(method.Parameters, &Parameter{
								Token: paramToken,
								Name:  paramName,
								Type:  buildType(typeStr, paramToken),
							})
							p.nextToken()
						}
					}
				}
			} else {
				// No type annotation, just parameter name
				method.Parameters = append(method.Parameters, &Parameter{
					Token: paramToken,
					Name:  paramName,
					Type:  nil,
				})
			}
		}

		if p.currentToken.Type == lexer.RPAREN {
			p.nextToken() // skip )
		}

		// Optional result declaration: (res type)
		// e.g.  gt(x t) (res bool)
		if p.currentToken.Type == lexer.LPAREN && p.peekToken.Type == lexer.IDENT {
			p.nextToken() // skip (
			for p.currentToken.Type != lexer.RPAREN && p.currentToken.Type != lexer.EOF {
				if p.currentToken.Type != lexer.IDENT {
					p.warnReservedWordAsIdentifier(p.currentToken)
					p.saveErrorf("sciigwn4", "line %d, column %d: expected result name in interface method, got %s",
						p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
					return nil
				}
				resName := p.currentToken.Literal
				resTok := p.currentToken
				p.nextToken()
				if p.currentToken.Type == lexer.IDENT {
					method.Results = append(method.Results, &Parameter{
						Token: resTok,
						Name:  resName,
						Type:  buildType(p.currentToken.Literal, p.currentToken),
					})
					p.nextToken()
				} else {
					method.Results = append(method.Results, &Parameter{
						Token: resTok,
						Name:  resName,
						Type:  nil,
					})
				}
				if p.currentToken.Type == lexer.COMMA {
					p.nextToken()
				}
			}
			if p.currentToken.Type == lexer.RPAREN {
				p.nextToken() // skip )
			}
		}

		id.Methods = append(id.Methods, method)
	}

	if p.currentToken.Type == lexer.RBRACE {
		p.nextToken() // skip }
	}
	return id
}

// parseTaggedEnumDefinition 解析標籤列舉：
//
//	option { ok(v t), nil, err(e str) }   // 括號載荷欄位（新式）
//	option { val i64, nil bool, err str } // 空格分隔型別（舊式）
//
// 變體名稱登記進 sem.EnumVariants[<enumName>]，供匹配與窮盡性檢查資料驅動。
func (p *Parser) parseTaggedEnumDefinition() Statement {
	if p.sem.EnumVariants == nil {
		p.sem.EnumVariants = make(map[string][]string)
	}

	ted := &TaggedEnumDefinition{
		Token:    p.currentToken,
		Name:     p.currentToken.Literal,
		Variants: []*TaggedEnumVariant{},
	}

	p.nextToken() // skip name
	p.nextToken() // skip LBRACE

	idx := int64(0)
	// varAnns 跨迭代保留：變體上方的獨立成行 `#{...}` 在 `continue` 後、下一輪
	// 解析變體時才綁定，故不能聲明在迴圈體內（否則會在 continue 後被清空）。
	var varAnns []*AnnotationEntry
	for p.currentToken.Type != lexer.RBRACE && p.currentToken.Type != lexer.EOF {
		// 跳過換行和逗號
		for p.currentToken.Type == lexer.NEWLINE || p.currentToken.Type == lexer.COMMA {
			p.nextToken()
		}
		if p.currentToken.Type == lexer.RBRACE {
			break
		}
		// 變體上方的獨立成行 `#{...}` 註解。位置規則：必須獨立成行置於變體上方，
		// 前綴寫法 `#{k} name` 視為非法（annotationPrefixIllegal 報錯）。
		if p.currentToken.Type == lexer.HASH_LBRACE {
			annotTok := p.currentToken
			p.nextToken() // skip #{
			varAnns = p.parseAnnotationBody()
			if p.currentToken.Type != lexer.RBRACE {
				p.saveErrorf("0ewki0e0", "line %d, column %d: expected '}' to close variant annotation, got %s instead",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return nil
			}
			p.nextToken() // skip }
			if annotationPrefixIllegal(p.currentToken.Type) {
				p.errPrefixAnnotation(annotTok)
			}
			// 跳過註解尾隨的換行，下一輪解析緊接其後的變體。
			continue
		}
		if p.currentToken.Type != lexer.IDENT && p.currentToken.Type != lexer.NIL {
			p.saveErrorf("r6gf3a7m", "line %d, column %d: expected variant name in tagged enum, got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}

		variant := &TaggedEnumVariant{
			Token: p.currentToken,
			Name:  p.currentToken.Literal,
			Index: idx,
		}
		p.nextToken() // skip variant name

		if p.currentToken.Type == lexer.LPAREN {
			// 括號載荷欄位：ok(v t) / err(e str) / rect(w f64, h f64)
			p.nextToken() // skip (
			for p.currentToken.Type != lexer.RPAREN && p.currentToken.Type != lexer.EOF {
				for p.currentToken.Type == lexer.NEWLINE || p.currentToken.Type == lexer.COMMA {
					p.nextToken()
				}
				if p.currentToken.Type == lexer.RPAREN {
					break
				}
				// 無進度保護：若本輪迭代後 token 位置完全沒動（型別解析器認不得
				// 該 token 且未消耗它），立即報錯跳出。否則迴圈會原地空轉、每圈
				// 配置一個 TaggedEnumField，把整支 genstdsig 撐到 OOM 被砍。
				prevLine, prevCol := p.currentToken.Line, p.currentToken.Column
				field := &TaggedEnumField{Token: p.currentToken}
				if p.currentToken.Type == lexer.IDENT {
					field.Name = p.currentToken.Literal
					p.nextToken() // skip field name
				}
				if ts := p.parseTaggedEnumVariantType(); ts != "" {
					field.Type = buildType(ts, field.Token)
				}
				variant.Fields = append(variant.Fields, field)
				if p.currentToken.Line == prevLine && p.currentToken.Column == prevCol {
					p.saveErrorf("yfm52ulo", "line %d, column %d: unexpected token %s in tagged enum variant payload (parser made no progress)",
						p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
					break
				}
				if p.currentToken.Type == lexer.COMMA {
					p.nextToken()
				}
			}
			if p.currentToken.Type == lexer.RPAREN {
				p.nextToken() // skip )
			}
			if len(variant.Fields) > 0 {
				variant.Type = variant.Fields[0].Type
			}
		} else if ts := p.parseTaggedEnumVariantType(); ts != "" {
			variant.Type = buildType(ts, variant.Token)
		}

		// 變體同行的尾隨 `#{...}` 註解（如 `ok(v i64) #{inline},`）。尾隨合法，
		// 故不呼叫 annotationPrefixIllegal；僅當註解與變體同名行時才視為尾隨，
		// 否則交由迴圈頂部以「變體上方獨立成行」形式處理。
		if p.currentToken.Type == lexer.HASH_LBRACE && p.currentToken.Line == variant.Token.Line {
			p.nextToken() // skip #{
			trailAnns := p.parseAnnotationBody()
			if p.currentToken.Type != lexer.RBRACE {
				p.saveErrorf("wcbo6a01", "line %d, column %d: expected '}' to close variant annotation, got %s instead",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return nil
			}
			p.nextToken() // skip }
			varAnns = append(varAnns, trailAnns...)
		}

		if len(varAnns) > 0 {
			p.sem.SetRawAnnotations(variant, varAnns)
			varAnns = nil
		}

		ted.Variants = append(ted.Variants, variant)
		p.sem.EnumVariants[ted.Name] = append(p.sem.EnumVariants[ted.Name], variant.Name)
		// 登記載荷型別（單元變體為 ""）。多欄位變體以「合成結構體」表示，型別名
		// 為 `<枚舉名>.<變體名>`（codegen 據此登記具名 LLVM struct）。
		fieldTypes := []string{}
		fieldNames := []string{}
		for _, f := range variant.Fields {
			ft := ""
			if f.Type != nil {
				ft = f.Type.String()
			}
			fieldTypes = append(fieldTypes, ft)
			fieldNames = append(fieldNames, f.Name)
		}
		payloadType := ""
		if len(fieldTypes) == 1 {
			payloadType = fieldTypes[0]
		} else if len(fieldTypes) > 1 {
			payloadType = ted.Name + "." + variant.Name
		} else if variant.Type != nil {
			// 舊式 `name type`（空格分隔）單載荷
			payloadType = variant.Type.String()
			fieldTypes = []string{payloadType}
			fieldNames = []string{variant.Name}
		}
		variant.FieldNames = fieldNames
		p.sem.SetEnumVariantPayload(ted.Name, variant.Name, payloadType)
		p.sem.SetEnumVariantFields(ted.Name, variant.Name, fieldTypes)
		idx++
	}

	return ted
}

// parseTaggedEnumVariantType 解析標籤列舉變體/欄位的型別，回傳型別字串（無法辨識時
// 回傳空字串且不消耗 token）。支援 IDENT/NIL、[]T、[N]T。
func (p *Parser) parseTaggedEnumVariantType() string {
	switch p.currentToken.Type {
	case lexer.IDENT, lexer.NIL:
		s := p.currentToken.Literal
		p.nextToken()
		// 支援 dotted/qualified 載荷型別：err(e error.err) / err(e err.err)。
		// 少了這段，`error` 之後的 DOT 無人消耗且此函式回傳 "" 不前進，
		// parseTaggedEnumDefinition 的欄位迴圈會原地空轉、每圈配置一個
		// TaggedEnumField，直到整支 genstdsig 被 OOM/訊號砍掉。
		for p.currentToken.Type == lexer.DOT {
			p.nextToken() // skip DOT
			if p.currentToken.Type == lexer.IDENT || p.currentToken.Type == lexer.NIL {
				s += "." + p.currentToken.Literal
				p.nextToken()
				continue
			}
			break
		}
		return s
	case lexer.LBRACKET:
		// []type 或 [N]type
		p.nextToken()
		var s string
		if p.currentToken.Type == lexer.INT {
			s = "[" + p.currentToken.Literal + "]"
			p.nextToken()
		} else if p.currentToken.Type == lexer.IDENT {
			s = "[" + p.currentToken.Literal + "]"
			p.nextToken()
		} else {
			s = "[]"
		}
		if p.currentToken.Type == lexer.RBRACKET {
			p.nextToken()
		}
		if p.currentToken.Type == lexer.IDENT {
			s = s + p.currentToken.Literal
			p.nextToken()
		}
		return s
	}
	return ""
}

// attachFieldComment consumes the first buffered comment token if it sits on the
// same source line as the field-name token and attaches it as the field's inline
// (trailing) Comment. Struct fields are not Statements, so the general
// attachInlineComment (which switches on Statement type) cannot be reused here.
func (p *Parser) attachFieldComment(field *StructField) {
	if field == nil || len(p.comments) == 0 {
		return
	}
	if p.comments[0].Line != field.Token.Line {
		return
	}
	field.Comment = commentGroupFromTokens(p.comments[:1])
	p.comments = p.comments[1:]
}

func (p *Parser) parseStructDefinition() Statement {
	sd := &StructDefinition{
		Token:  p.currentToken,
		Name:   p.currentToken.Literal,
		Fields: []*StructField{},
	}

	p.nextToken() // 跳过 struct name

	// 檢查介面實作：user json, fmt { ... } 或 stmt-mysql sql.stmt { ... }
	for p.currentToken.Type == lexer.IDENT {
		implName := p.currentToken.Literal
		p.nextToken() // 跳过 interface name
		// 支援 dotted/qualified 介面名：sql.stmt, sql.db 等
		for p.currentToken.Type == lexer.DOT {
			p.nextToken() // skip DOT
			if p.currentToken.Type == lexer.IDENT {
				implName += "." + p.currentToken.Literal
				p.nextToken() // skip IDENT after DOT
			}
		}
		sd.Implements = append(sd.Implements, implName)
		if p.currentToken.Type == lexer.COMMA {
			p.nextToken() // 跳过逗號
		}
	}

	if p.currentToken.Type != lexer.LBRACE {
		p.saveErrorf("jppwnc4n", "line %d, column %d: expected '{' after struct name, got %s",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return nil
	}
	p.nextToken() // 跳过 LBRACE

	for p.currentToken.Type != lexer.RBRACE && p.currentToken.Type != lexer.EOF {
		// 跳過換行
		for p.currentToken.Type == lexer.NEWLINE {
			p.nextToken()
		}
		if p.currentToken.Type == lexer.RBRACE {
			break
		}

		// 欄位註解：與陳述註解同一套位置規則——只允許「獨立成行置於欄位上方」或
		// 「寫在欄位同一行後方（尾隨，`a pt #{inline}`）」。同一行前綴
		// （`#{inline} a pt`）是非法位置，於解析當下報錯。
		var fieldAnnotations []*AnnotationEntry
		if p.currentToken.Type == lexer.HASH_LBRACE {
			annotToken := p.currentToken
			p.nextToken() // skip #{
			fieldAnnotations = p.parseAnnotationBody()
			if p.currentToken.Type != lexer.RBRACE {
				p.saveErrorf("2t4wkn7s", "line %d, column %d: expected '}' to close field annotation, got %s instead",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return nil
			}
			p.nextToken() // skip }
			// `}` 之後同一行仍有欄位名 → 前綴寫法（非法）。必須在跳過換行「之前」
			// 判定，否則獨立成行（換行分隔）的合法寫法也會被誤判。
			if annotationPrefixIllegal(p.currentToken.Type) {
				p.errPrefixAnnotation(annotToken)
			}
			// 跳過換行
			for p.currentToken.Type == lexer.NEWLINE {
				p.nextToken()
			}
			if p.currentToken.Type == lexer.RBRACE {
				break
			}
		}

		if p.currentToken.Type != lexer.IDENT {
			p.warnReservedWordAsIdentifier(p.currentToken)
			p.saveErrorf("9yjr7gj6", "line %d, column %d: expected field name in struct definition, got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil
		}

		// Take any Doc comments that appeared on standalone lines above this field.
		// advanceCollect has already buffered them into p.comments; at this point only
		// Doc comments for the upcoming field remain (trailing comments for prior fields
		// are consumed by attachFieldComment before the loop restarts).
		fieldDoc := p.collectDocComments()

		field := &StructField{
			Token: p.currentToken,
			Name:  p.currentToken.Literal,
		}
		field.Doc = fieldDoc
		// 欄位級註解記錄到語義副表（side-table），不掛載到節點。
		if len(fieldAnnotations) > 0 {
			p.sem.SetRawAnnotations(field, fieldAnnotations)
		}

		p.nextToken() // 跳过 field name

		// [N]type 或 []type（陣列/切片）
		if p.currentToken.Type == lexer.LBRACKET {
			// Use parseTypeExpression to handle nested types like [][]str, [][N]byte, etc.
			typ, ok := p.parseTypeExpression()
			if ok {
				field.Type = typ
				if at, isArr := typ.(*ArrayType); isArr {
					if lit, isLit := at.Size.(*IntegerLiteral); isLit {
						field.ArraySize = lit.Value
					}
				} else if _, isSlice := typ.(*SliceType); isSlice {
					field.IsSlice = true
				}
			}
		} else if p.currentToken.Type == lexer.MUL {
			// Pointer type syntax: *byte, *i64, etc.
			p.nextToken() // skip *
			if p.currentToken.Type == lexer.IDENT {
				field.Type = buildType("*"+p.currentToken.Literal, p.currentToken)
				p.nextToken() // skip type name
			}
		} else if p.currentToken.Type == lexer.QUESTION || p.currentToken.Type == lexer.AND {
			// Option / VIEW field type: `field ?T`, `field &T`, `field ?&T`.
			// `&` in a field's type position can only mean a view (non-owning
			// borrow); in expression position it is still bitwise AND, and the
			// two never share a parse site.
			typeTok := p.currentToken
			prefix := ""
			for p.currentToken.Type == lexer.QUESTION || p.currentToken.Type == lexer.AND {
				if p.currentToken.Type == lexer.QUESTION {
					prefix = "?" + prefix
				} else {
					prefix += "&"
				}
				p.nextToken()
			}
			if p.currentToken.Type == lexer.IDENT || p.currentToken.Type == lexer.PTR {
				// `?actor[T]` / `&actor[T]` 随 Actor 模型删除（见 actorTypeGone）。
				if p.actorTypeGone(typeTok) {
					return nil
				}
				typeStr := p.currentToken.Literal
				p.nextToken()
				for p.currentToken.Type == lexer.DOT {
					typeStr += "."
					p.nextToken()
					if p.currentToken.Type == lexer.IDENT {
						typeStr += p.currentToken.Literal
						p.nextToken()
					}
				}
				field.Type = buildType(prefix+typeStr, typeTok)
			} else {
				p.saveErrorf("bbv2nbtt", "line %d, column %d: expected field type after %q, got %s instead",
					p.currentToken.Line, p.currentToken.Column, prefix, p.currentToken.Type.String())
				return nil
			}
		} else if p.currentToken.Type == lexer.IDENT || p.currentToken.Type == lexer.PTR {
			// 普通类型定义 (including ptr keyword)
			if p.actorTypeGone(p.currentToken) {
				return nil
			}
			typeStr := p.currentToken.Literal
			typeTok := p.currentToken
			p.nextToken() // 跳过 type
			// Support dotted/qualified type names: sql.result, etc.
			for p.currentToken.Type == lexer.DOT {
				typeStr += "."
				p.nextToken()
				if p.currentToken.Type == lexer.IDENT {
					typeStr += p.currentToken.Literal
					p.nextToken()
				}
			}
			field.Type = buildType(typeStr, typeTok)
		} else if p.currentToken.Type == lexer.COLON {
			// colon syntax: "field : type" or "field : value" (struct literal)
			p.nextToken() // 跳过 COLON
			if p.currentToken.Type == lexer.MUL {
				// Pointer type: field : *byte
				p.nextToken() // skip *
				if p.currentToken.Type == lexer.IDENT {
					field.Type = buildType("*"+p.currentToken.Literal, p.currentToken)
					p.nextToken()
				}
			} else if (p.currentToken.Type == lexer.IDENT || p.currentToken.Type == lexer.PTR) &&
				(p.peekToken.Type == lexer.NEWLINE || p.peekToken.Type == lexer.RBRACE || p.peekToken.Type == lexer.COMMA || p.peekToken.Type == lexer.EOF) {
				// Simple type name after colon → treat as type annotation
				field.Type = buildType(p.currentToken.Literal, p.currentToken)
				p.nextToken()
			} else {
				// Complex expression after colon → treat as value assignment
				field.Value = p.parseExpression(LOWEST)
			}
		}

		// Parse field modifiers: read-only, sealed
		for p.currentToken.Type == lexer.IDENT {
			mod := p.currentToken.Literal
			if mod == "read-only" {
				field.ReadOnly = true
				p.nextToken()
			} else if mod == "sealed" {
				field.Sealed = true
				p.nextToken()
			} else {
				break
			}
		}

		// 尾隨欄位註解：`a pt #{inline}` —— 與欄位同一行、位於型別（及修飾詞）之後。
		// 與「獨立成行置於上方」的形式共用同一份欄位註解（fieldAnnotations），
		// 合併後寫入語義副表。
		if p.currentToken.Type == lexer.HASH_LBRACE && p.currentToken.Line == field.Token.Line {
			for p.currentToken.Type == lexer.HASH_LBRACE {
				p.nextToken() // skip #{
				more := p.parseAnnotationBody()
				for _, e := range more {
					if e != nil {
						e.Trailing = true
					}
				}
				fieldAnnotations = append(fieldAnnotations, more...)
				if p.currentToken.Type != lexer.RBRACE {
					p.saveErrorf("q9m9no8c", "line %d, column %d: expected '}' to close field annotation, got %s instead",
						p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
					return nil
				}
				p.nextToken() // skip }
			}
			p.sem.SetRawAnnotations(field, fieldAnnotations)
		}

		// Attach any trailing `;` comment on the same line as this field.
		// advanceCollect buffered it into p.comments when the parser advanced
		// past the field's last type token. Must be consumed here (before the
		// loop restarts) so it does not leak to the next field's Doc.
		p.attachFieldComment(field)

		sd.Fields = append(sd.Fields, field)

		// 跳过逗号分隔符
		if p.currentToken.Type == lexer.COMMA {
			p.nextToken()
		}
	}

	p.nextToken() // 跳过 RBRACE

	// 收集 struct 欄位型別，供方法調用型別推斷使用
	if p.structFields == nil {
		p.structFields = make(map[string]map[string]string)
	}
	fields := make(map[string]string)
	for _, f := range sd.Fields {
		// 型別字串一律走 structFieldTypeString：它已處理「ArrayType/SliceType 的
		// String() 自帶 [N]/[] 前綴，只有 legacy 的 ArraySize/IsSlice 修飾詞才要補」
		// 的分支。此處曾自行 `if f.ArraySize > 0 { "[N]" + f.Type.String() }`，
		// 對 `keys [4]i64` 這種正常寫法會**重複加前綴**成 `[4][4]i64`——過去只被
		// 方法接收者型別推斷消費，多出來的一層從未被當成容器元素型別解讀，故一直
		// 潛伏；D11 的索引基底統一（isSafeIndexBase / inferIndexElemType）把它
		// 暴露成 `?[4]i64` 的元素型別，place-write 因而把整個陣列寫進元素槽。
		if s := structFieldTypeString(f); s != "" {
			fields[f.Name] = s
		}
	}
	p.structFields[sd.Name] = fields

	return sd
}

func (p *Parser) parseFunctionDefinition() Statement {
	p.warnReservedWordAsIdentifier(p.currentToken)
	def := &FunctionDefinition{
		Token: p.currentToken,
		Name:  p.currentToken.Literal,
		FuncSignature: FuncSignature{
			GenericParams: []*Identifier{},
			Parameters:    []*Parameter{},
			Results:       []*Parameter{},
		},
	}

	p.nextToken()

	// 泛型參數：arr_to_vec<N>: (...) 或 arr_to_vec<N, M>: (...)
	if p.currentToken.Type == lexer.LESS {
		p.nextToken()
		for {
			if p.currentToken.Type != lexer.IDENT {
				p.saveErrorf("1lssiwyr", "line %d, column %d: expected generic parameter name, got %s instead",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return nil
			}
			def.GenericParams = append(def.GenericParams, &Identifier{Token: p.currentToken, Value: p.currentToken.Literal})
			p.nextToken()
			if p.currentToken.Type == lexer.GREATER {
				p.nextToken()
				break
			}
			if p.currentToken.Type != lexer.COMMA {
				p.saveErrorf("w3k1bwpp", "line %d, column %d: expected ',' or '>' in generic parameters, got %s instead",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return nil
			}
			p.nextToken()
		}
	}

	// 新語法要求 = 作爲函數定義標記
	if p.currentToken.Type != lexer.ASSIGN {
		p.saveErrorf("t4jhbz5z", "line %d, column %d: expected '=' after function name, got %s instead",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return nil
	}
	p.nextToken()

	p.parseFunctionBody(def)

	return def
}

// skipRemovedDefaultParam reports and discards a removed `= expr` parameter
// default. It assumes currentToken is the '='.
//
// The expression is NEVER parsed or stored: parameter default values are gone
// from the language (they made a function's arity ambiguous and forced the MIR
// lowerer to re-lower a default expression at every call site). We only
// re-synchronise at the next parameter boundary so the rest of the parameter
// list still parses and the user gets ONE precise E_DEFAULT_PARAM instead of a
// cascade of "expected expression" errors.
//
// Depth tracking is load-bearing: `b i64 = foo(1, 2)` must not stop at the
// comma inside the call, and `c []i64 = [1, 2]` must not stop inside the
// array literal. Brackets and braces are counted for the same reason.
func (p *Parser) skipRemovedDefaultParam() {
	p.rejectDefaultParam(p.currentToken) // currentToken is '='
	p.nextToken()                        // consume '='
	depth := 0
	for p.currentToken.Type != lexer.EOF {
		switch p.currentToken.Type {
		case lexer.LPAREN, lexer.LBRACKET, lexer.LBRACE:
			depth++
		case lexer.RPAREN, lexer.RBRACKET, lexer.RBRACE:
			if depth == 0 {
				return // leave the delimiter for the parameter loop
			}
			depth--
		case lexer.COMMA:
			if depth == 0 {
				return // leave the comma for the parameter loop
			}
		}
		p.nextToken()
	}
}

// rejectUnnamedResultGroup reports a signature that declares a result with a
// bare type and no name (`f = () i64 {`, `fib(n i64) i64 {`).
//
// Such a signature builds a result parameter with an EMPTY name, which leaves
// the body with no writable output slot: Nolang publishes results by assigning
// a NAMED out-param, `return` takes no value, and `->` is a branch arrow rather
// than a return. The body therefore cannot produce a value, and every call
// reads the result slot's zero initialiser — silently 0. Measured with
// NOLANG_COMPTIME=0 on `f = () i64 { -> 5 }`, `f = () i64 { x = 6; -> x }` and
// `f = () i64 { -> GN }`: all 0. With comptime on, the whole call folds away,
// which is why the shape can look correct until it stops being foldable.
//
// Nothing in this repository uses the shape (0 occurrences over src/std,
// test-std/, tests/, example/, compiler/, glossary/), so rejecting it removes a
// silent wrong-code trap without changing any working code. If the sugar is
// ever given real publish semantics, delete this check instead of special
// casing it.
func (p *Parser) rejectUnnamedResultGroup(tok lexer.Token) {
	p.saveErrorfFix("rgrslt01", []DiagnosticFix{{
		Description: "name the result parameter and assign it in the body: `) (r i64) {` ... `r = ...`",
	}}, "line %d, column %d: a result group needs a name; the bare result type `%s` gives the body no writable output parameter, so calls would silently read 0; write `) (r %s) {` and assign `r = ...` inside the body",
		tok.Line, tok.Column, tok.Literal, tok.Literal)
}

// parseFunctionBody parses the parameter list, result parameters, and body block.
// It assumes currentToken is the token after the '=' or ':' that introduces the body.
func (p *Parser) parseFunctionBody(def *FunctionDefinition) {
	if p.currentToken.Type == lexer.LPAREN {
		p.nextToken()
	} else {
		p.saveErrorf("8o5wqxi2", "line %d, column %d: expected left parenthesis, got %s instead",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return
	}

	if p.currentToken.Type != lexer.RPAREN {
		for {
			if p.currentToken.Type == lexer.NEWLINE {
				p.nextToken()
				continue
			}
			if p.currentToken.Type != lexer.IDENT && p.currentToken.Type != lexer.IN {
				p.warnReservedWordAsIdentifier(p.currentToken)
				p.saveErrorf("v0thbcmv", "line %d, column %d: expected parameter name, got %s instead",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return
			}

			paramName := p.currentToken.Literal
			paramToken := p.currentToken
			p.nextToken()

			paramType := ""

			// 可變參數：a ..int（.. 後跟型別）
			if p.currentToken.Type == lexer.ELLIPSIS {
				p.nextToken()
				if p.currentToken.Type == lexer.IDENT {
					typeName := p.currentToken.Literal
					paramType = "[]" + typeName // ..int → []int 切片
					param := &Parameter{
						Token: paramToken,
						Name:  paramName,
						Type:  buildType(paramType, paramToken),
					}
					def.Parameters = append(def.Parameters, param)
					def.IsVariadic = true
					p.nextToken()
					// 跳過剩餘參數直到 RPAREN
					for p.currentToken.Type != lexer.RPAREN && p.currentToken.Type != lexer.EOF {
						p.nextToken()
					}
					break
				}
			}

			// 支援 ?type option 型別、[]type 切片、[N]type 陣列、fn (...) 函式型別
			paramTypeParsed, ok := p.parseParamTypeAfterName()
			if !ok {
				return
			}

			param := &Parameter{
				Token: paramToken,
				Name:  paramName,
				Type:  paramTypeParsed,
			}

			// 參數默認值語法已移除：`name type = expr` 是硬錯，只報一次並恢復。
			if p.currentToken.Type == lexer.ASSIGN {
				p.skipRemovedDefaultParam()
			}

			def.Parameters = append(def.Parameters, param)

			if p.currentToken.Type == lexer.RPAREN {
				break
			}

			if p.currentToken.Type != lexer.COMMA {
				p.saveErrorf("3pry7fmd", "line %d, column %d: expected comma or right parenthesis, got %s instead",
					p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
				return
			}

			p.nextToken()
		}
	}

	if p.currentToken.Type != lexer.RPAREN {
		p.saveErrorf("mi13i3vc", "line %d, column %d: expected right parenthesis, got %s instead",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return
	}

	p.nextToken()

	// 跳過 NEWLINE（多行定義：回傳型別在下一行）
	for p.currentToken.Type == lexer.NEWLINE {
		p.nextToken()
	}

	if p.currentToken.Type == lexer.LPAREN {
		p.nextToken()
		if p.currentToken.Type != lexer.RPAREN {
			for {
				if p.currentToken.Type == lexer.NEWLINE {
					p.nextToken()
					continue
				}
				if p.currentToken.Type != lexer.IDENT && p.currentToken.Type != lexer.IN {
					p.warnReservedWordAsIdentifier(p.currentToken)
					p.saveErrorf("8gnvlvf4", "line %d, column %d: expected parameter name, got %s instead",
						p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
					return
				}

				paramName := p.currentToken.Literal
				paramToken := p.currentToken
				p.nextToken()

				// 顯式 self 標記：輸出位置裸寫 `self`（不帶型別）表示此方法被授權
				// 修改接收者。`self` 的實際型別由方法定義的包裝層從接收者型別補上。
				// 它必須是結果列表的第一項；型別省略是刻意設計（接收者型別只有
				// 包装層知道），所以此處不能走 parseParamTypeAfterName。
				if paramName == "self" &&
					(p.currentToken.Type == lexer.RPAREN || p.currentToken.Type == lexer.COMMA) {
					def.SelfMutable = true
					def.Results = append(def.Results, &Parameter{Token: paramToken, Name: "self"})
					if p.currentToken.Type == lexer.RPAREN {
						break
					}
					// p.currentToken == COMMA：交給下方逗號處理
				} else {
					// 支援 ?type、[]type 切片、[N]type 陣列、[?]type、fn (...) 函式型別作為結果類型
					paramTypeParsed, ok := p.parseParamTypeAfterName()
					if !ok {
						return
					}

					def.Results = append(def.Results, &Parameter{
						Token: paramToken,
						Name:  paramName,
						Type:  paramTypeParsed,
					})
				}

				if p.currentToken.Type == lexer.RPAREN {
					break
				}

				if p.currentToken.Type != lexer.COMMA {
					p.saveErrorf("v1a6rxna", "line %d, column %d: expected comma or right parenthesis, got %s instead",
						p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
					return
				}

				p.nextToken()
			}
		}

		if p.currentToken.Type != lexer.RPAREN {
			p.saveErrorf("3uu88ox1", "line %d, column %d: expected right parenthesis, got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return
		}

		p.nextToken()

	}

	// 解析回傳型別：fib(n i64) i64 {  → 在 { 前的 IDENT 為回傳型別
	if p.currentToken.Type == lexer.IDENT {
		// 裸回傳型別：fib(n i64) i64 { —— 拒絕（見 rejectUnnamedResultGroup）。
		p.rejectUnnamedResultGroup(p.currentToken)
		return
	}

	// 從參數型別中推斷隱式泛型參數（單字母 a-z 做為陣列大小）
	for _, param := range def.Parameters {
		detectImplicitGeneric(param.Type, def)
	}
	for _, param := range def.Results {
		detectImplicitGeneric(param.Type, def)
	}

	// 在註冊參數/結果型別「之前」設定 curFuncName，使 setVarType 將其寫入
	// 正確的函數作用域 FuncVarTypes[def.Name]，而非上一個函數的作用域或全域
	// VarTypes 快照。否則同名參數（如各函數的 `arr`）會互相污染全域 VarTypes，
	// 導致安全索引降級時 inferIndexElemType 取到錯誤的元素型別（見 lowering.go
	// 的 maybeIndexOutAssign）。body 解析沿用此 curFuncName，結束時還原。
	prevFuncName := p.curFuncName
	p.curFuncName = def.Name

	// 註冊參數與結果型別到 varDeclTypes，使 match desugar 能為 option 型別參數
	// 生成正確的 `it` 綁定（如 `x ?i64` 在 `x: { ok -> result = it }` 中需要 it: i64）。
	for _, param := range def.Parameters {
		if param.Type != nil {
			p.setVarType(param.Name, typeString(param.Type))
		}
	}
	for _, param := range def.Results {
		if param.Type != nil && param.Name != "" {
			ts := typeString(param.Type)
			// 運算符重載方法（_add / _sub / _mul / _div / _mod）的結果參數與
			// 其他方法一樣保留書寫的 `?T`：方法體內對結果名的賦值走正常 option
			// 包裝路徑，callee 的 ABI 即 %option* 結果槽（呼叫端能對
			// `a % b` 做 option match）。過去此處剝 `?` 以換取純 payload 結果槽，
			// 代價是 tag 遺失——已在 n1 中移除該特判。
			p.setVarType(param.Name, ts)
		}
	}

	if p.currentToken.Type != lexer.LBRACE {
		p.saveErrorf("xczzji7g", "line %d, column %d: expected left brace, got %s instead",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return
	}

	p.ctx.push(CTX_FUNC_BODY)
	// curFuncName 已於參數註冊前設定為 def.Name（見上方），body 解析沿用。
	// 複合賦算語句同理單獨收集，解析完連同結果型別定案（同上方 decl.go:531 一處）。
	prevCompound := p.pendingCompoundAssigns
	p.pendingCompoundAssigns = nil
	// 函数定义体不是外层协程组的直接语句；co 在函数体内须报错。
	restoreGroup := p.resetGroupContext()
	def.Body = p.parseBlockStatement()
	restoreGroup()
	p.curFuncName = prevFuncName
	p.flushCompoundAssigns(def)
	p.pendingCompoundAssigns = prevCompound
	p.ctx.pop()

	// Move inline comment on the same line as { from OpeningBraceComment to
	// the function definition's Comment field, so the formatter outputs it
	// after the { on the same line.
	if obc := p.fmtTrivia.OpeningBraceCommentOf(def.Body); obc != nil && len(obc.List) > 0 {
		setComment(def, obc)
		p.fmtTrivia.SetOpeningBraceComment(def.Body, nil)
	}
	// Also check TrailingComments (fallback for empty blocks where the comment
	// was collected as a trailing comment before the OpeningBraceComment fix)
	if def.Body.TrailingComments != nil && len(def.Body.TrailingComments.List) > 0 &&
		def.Body.TrailingComments.List[0].Pos.Line == def.Body.Token.Line {
		setComment(def, def.Body.TrailingComments)
		def.Body.TrailingComments = nil
	}

	if p.currentToken.Type == lexer.RBRACE {
		p.nextToken()
	}

	// 收集函數簽名（結果型別），供後續 let 型別推斷使用。
	// 走 DeclaredResults 以剔除方法定義的隱式 `self` 接收者（它被 parser
	// 插在 Results[0]，但不是回傳值）：type.go 的推斷把「長度 1 的結果列表」
	// 讀成「呼叫回傳這個型別」，留著 self 會讓無回傳值的方法（如
	// `path.dir = ()`）被推成回傳接收者型別，有回傳值的方法則變成
	// 長度 2 而被 `len(rets) == 1` 守衛整條略過。
	results := DeclaredResults(def)
	if len(results) > 0 {
		// 運算符重載方法的回傳型別保留書寫的 `?T`（不剝）：呼叫端需要 option
		// tag 才能 match `a % b` 這類運算符結果。`?` 只在消費位置剝，見
		// type.go resolveReceiverType 與 stmt.go parseLetStatement。
		rets := make([]string, 0, len(results))
		for _, r := range results {
			rets = append(rets, typeString(r.Type))
		}
		if def.IsMethodDef && len(def.Name) > 0 && def.Name[0] != '[' {
			// 結構體方法存入 methodSignatures
			if p.methodSignatures == nil {
				p.methodSignatures = make(map[string][]string)
			}
			p.methodSignatures[def.Name] = rets
		} else {
			if p.funcSignatures == nil {
				p.funcSignatures = make(map[string][]string)
			}
			p.funcSignatures[def.Name] = rets
		}
	}
}

// parseExternParamList 解析 extern 宣告中的單一 (name type, ...) 參數列表。
// 前置條件: currentToken 為 '('；後置條件: currentToken 為 ')' 後的下一個 token。
func (p *Parser) parseExternParamList() ([]*Parameter, bool) {
	var params []*Parameter
	if p.currentToken.Type != lexer.LPAREN {
		p.saveErrorf("81b2ea3o", "line %d, column %d: expected '(' in extern declaration, got %s instead",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return nil, false
	}
	p.nextToken() // skip (

	for p.currentToken.Type == lexer.NEWLINE {
		p.nextToken()
	}

	if p.currentToken.Type == lexer.RPAREN {
		p.nextToken()
		return params, true
	}

	for {
		for p.currentToken.Type == lexer.NEWLINE {
			p.nextToken()
		}
		if p.currentToken.Type == lexer.RPAREN {
			break
		}

		// 參數名稱
		if p.currentToken.Type != lexer.IDENT {
			p.warnReservedWordAsIdentifier(p.currentToken)
			p.saveErrorf("soq2h6t2", "line %d, column %d: expected parameter name in extern declaration, got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil, false
		}
		nameTok := p.currentToken
		name := p.currentToken.Literal
		p.nextToken() // skip name

		// 參數型別
		paramType, ok := p.parseExternType()
		if !ok {
			return nil, false
		}

		params = append(params, &Parameter{Token: nameTok, Name: name, Type: paramType})

		if p.currentToken.Type == lexer.RPAREN {
			break
		}
		if p.currentToken.Type != lexer.COMMA {
			p.saveErrorf("8j6njczi", "line %d, column %d: expected comma or right parenthesis in extern declaration, got %s instead",
				p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
			return nil, false
		}
		p.nextToken() // skip COMMA
	}

	if p.currentToken.Type != lexer.RPAREN {
		p.saveErrorf("755ldw47", "line %d, column %d: expected right parenthesis in extern declaration, got %s instead",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return nil, false
	}
	p.nextToken() // skip )

	return params, true
}

// parseExternType 解析 extern 宣告中的單一型別。支援：
//   - *T、**T、***T 等 C 風格指針型別（必須有具體型別 T）
//   - fn(p...) (r...) / fn!(p...) (r...)：C ABI 回調指針，fn! 為 signal-safe
//   - 具名型別、?type、[]type、[N]type 等（重用 parseParamTypeAfterName）
//
// 不再支援 ptr 關鍵字；FFI 中一律使用 *T 語法。
func (p *Parser) parseExternType() (Type, bool) {
	// 計算指針間接層數：* = 1 層，** = 2 層，*** = 3 層，……
	// 語法器將 * 詞法為 MUL，** 詞法為 STAR_STAR。
	pointerCount := 0
	var starTok lexer.Token
	for {
		if p.currentToken.Type == lexer.MUL {
			if pointerCount == 0 {
				starTok = p.currentToken
			}
			pointerCount++
			p.nextToken()
		} else if p.currentToken.Type == lexer.STAR_STAR {
			if pointerCount == 0 {
				starTok = p.currentToken
			}
			pointerCount += 2
			p.nextToken()
		} else {
			break
		}
	}

	// C ABI callback type: `fn(params) (results)` or `fn!(params) (results)`.
	// `fn` is an IDENT (not a keyword), so the `(` / `!(` lookahead keeps normal
	// named FFI types starting with `fn` unambiguous.
	if pointerCount == 0 && p.currentToken.Type == lexer.IDENT && p.currentToken.Literal == "fn" {
		fnTok := p.currentToken
		p.nextToken()
		signalSafe := false
		if p.currentToken.Type == lexer.NOT {
			signalSafe = true
			p.nextToken()
		}
		if p.currentToken.Type == lexer.LPAREN {
			ft := p.parseFunctionType()
			return &CFuncType{
				Token: fnTok, Params: ft.Params, Results: ft.Results,
				SignalSafe: signalSafe,
			}, true
		}
		p.saveErrorf("cbfn8k2p", "line %d, column %d: expected '(' after 'fn' in FFI callback type",
			fnTok.Line, fnTok.Column)
		return nil, false
	}

	if pointerCount > 0 {
		// 解析基礎型別（必須有具體型別）
		baseType, ok := p.parseParamTypeAfterName()
		if !ok {
			return nil, false
		}
		// 由內向外包裹 PointerType
		result := baseType
		for i := 0; i < pointerCount; i++ {
			result = &PointerType{Token: starTok, Type: result}
		}
		return result, true
	}

	// 其餘型別重用既有參數型別解析邏輯
	t, ok := p.parseParamTypeAfterName()
	if !ok {
		return nil, false
	}
	return t, true
}

// parseColonFunctionDefinition parses a colon-syntax function definition:
// foo: (a int) { ... }
func (p *Parser) parseColonFunctionDefinition() Statement {
	def := &FunctionDefinition{
		Token: p.currentToken,
		Name:  p.currentToken.Literal,
		FuncSignature: FuncSignature{
			GenericParams: []*Identifier{},
			Parameters:    []*Parameter{},
			Results:       []*Parameter{},
		},
		ColonSyntax: true,
	}

	p.nextToken() // skip IDENT → COLON
	if p.currentToken.Type != lexer.COLON {
		p.saveErrorf("xrmnmwf4", "line %d, column %d: expected ':', got %s instead",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return nil
	}
	p.nextToken() // skip COLON

	// Skip newlines
	for p.currentToken.Type == lexer.NEWLINE {
		p.nextToken()
	}

	p.parseFunctionBody(def)

	return def
}

// parseColonMethodDefinition parses a method definition with colon syntax:
// user.foo: (a int) { ... }
func (p *Parser) parseColonMethodDefinition(structToken lexer.Token) Statement {
	p.nextToken() // skip struct name → DOT
	p.nextToken() // skip DOT → method name (IDENT)
	methodName := p.currentToken.Literal
	fullName := structToken.Literal + "." + methodName

	p.nextToken() // skip method name → COLON
	if p.currentToken.Type != lexer.COLON {
		p.saveErrorf("yzp82ylp", "line %d, column %d: expected ':', got %s instead",
			p.currentToken.Line, p.currentToken.Column, p.currentToken.Type.String())
		return nil
	}
	p.nextToken() // skip COLON

	// 推入方法上下文，供 resolveReceiverType 解析 self
	p.methodStructStack = append(p.methodStructStack, structToken.Literal)

	def := &FunctionDefinition{
		Token: structToken,
		Name:  fullName,
		FuncSignature: FuncSignature{
			GenericParams: []*Identifier{},
			Parameters:    []*Parameter{},
			Results:       []*Parameter{},
		},
		ColonSyntax: true,
		IsMethodDef: true,
	}

	p.parseFunctionBody(def)

	// 彈出方法上下文
	if len(p.methodStructStack) > 0 {
		p.methodStructStack = p.methodStructStack[:len(p.methodStructStack)-1]
	}

	// 接收者槽：顯式 self 帶型別，否則隱含唯讀接收者
	finalizeMethodSelf(def, structToken.Literal, structToken)
	p.refreshMethodSignatureAfterSelf(def)

	return def
}

// addImplicitGeneric 將單字母 a-z 加入泛型參數列表（防重複）
// 注入的 Identifier 設置 IsImplicitGeneric=true，讓 formatter 直接讀取此欄位
// 過濾隱式泛型，避免依賴命名規則啟發式。
func addImplicitGeneric(name string, def *FunctionDefinition) {
	if len(name) != 1 || name[0] < 'a' || name[0] > 'z' {
		return
	}
	for _, gp := range def.GenericParams {
		if gp.Value == name {
			return
		}
	}
	def.GenericParams = append(def.GenericParams, &Identifier{Value: name, IsImplicitGeneric: true})
}

// detectImplicitGeneric 從型別節點中推斷隱式泛型參數（單字母 a-z）
func detectImplicitGeneric(t Type, def *FunctionDefinition) {
	if t == nil {
		return
	}
	switch typ := t.(type) {
	case *NamedType:
		// 單字母 a-z 視為泛型型別參數
		if len(typ.Value) == 1 && typ.Value[0] >= 'a' && typ.Value[0] <= 'z' {
			addImplicitGeneric(typ.Value, def)
		}
	case *NullableType:
		detectImplicitGeneric(typ.Type, def)
	case *ViewType:
		detectImplicitGeneric(typ.Type, def)
	case *ArrayType:
		// 陣列大小中的單字母 a-z 視為泛型大小參數
		if ident, ok := typ.Size.(*Identifier); ok {
			if len(ident.Value) == 1 && ident.Value[0] >= 'a' && ident.Value[0] <= 'z' {
				addImplicitGeneric(ident.Value, def)
			}
		}
		// 檢查元素型別
		detectImplicitGeneric(typ.Elem, def)
	case *SliceType:
		detectImplicitGeneric(typ.Elem, def)
	case *PointerType:
		detectImplicitGeneric(typ.Type, def)
	}
}
