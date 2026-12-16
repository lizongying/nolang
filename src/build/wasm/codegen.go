package wasm

import (
	"bytes"
	"math"
	"strconv"
	"strings"

	"github.com/lizongying/nolang/parser"
)

// Void 標記某個表達式不產生值（如 void if、無結果的函式呼叫）。
// 0x00 不是合法的 WASM value type（合法值為 0x7F/0x7E/0x7D/0x7C），可作為哨兵。
const Void ValType = 0

// writeI32Const emits an i32.const instruction with a signed LEB128 immediate.
// OpI32Const (0x41) expects a signed LEB128 value per the WASM spec; using
// unsigned LEB128 for values whose last byte has bit 6 set (e.g. 8224 = [0x80, 0x40])
// would be misinterpreted as negative.
func writeI32Const(sb *bytes.Buffer, val int32) {
	sb.WriteByte(OpI32Const)
	writeSLEB(sb, int64(val))
}

// writeI32ConstU is a convenience wrapper for non-negative uint32 values.
func writeI32ConstU(sb *bytes.Buffer, val uint32) {
	sb.WriteByte(OpI32Const)
	writeSLEB(sb, int64(val))
}

// ---- 局部變數管理 ----

// addLocal 在當前函數中加入一個局部變數（若已存在則回傳既有 index）。
// 回傳該變數的 local index（參數為 0..n-1，宣告的 local 自 n 起）。
func (g *Generator) addLocal(name string, t ValType) int {
	lmap := g.locals[g.currentFunc]
	if idx, ok := lmap[name]; ok {
		return idx
	}
	paramCount := len(g.funcParamNames[g.currentFunc])
	idx := paramCount + len(g.localDecls[g.currentFunc])
	lmap[name] = idx
	g.localDecls[g.currentFunc] = append(g.localDecls[g.currentFunc], t)
	g.localTypeMap[g.currentFunc][name] = t
	return idx
}

// redeclareLocal 用於變數重宣告（shadow）：無論舊 local 是否存在，
// 一律配置新的 local index 並更新 name→index 映射。
// 用於 `result = v: { ... }`（str）之後 `result = safe-div(...)`（i64）這類
// 同名變數型別變更的場景。舊 local 成為孤兒（仍佔空間但不被引用），WASM 允許。
func (g *Generator) redeclareLocal(name string, t ValType) int {
	paramCount := len(g.funcParamNames[g.currentFunc])
	idx := paramCount + len(g.localDecls[g.currentFunc])
	g.locals[g.currentFunc][name] = idx
	g.localDecls[g.currentFunc] = append(g.localDecls[g.currentFunc], t)
	g.localTypeMap[g.currentFunc][name] = t
	return idx
}

// uniqueLocal 產生一個不與用戶變數（也不能與其他合成名）衝突的臨時 local 名。
// 序號取當前函式已宣告的 local 數量：同一函式內每次呼叫都不同，因此嵌套的
// 合成目標（欄位值位 match 套欄位值位 match）不會互相覆寫。`$` 前綴保證
// 不會與用戶識別字同名。
func (g *Generator) uniqueLocal(prefix string) string {
	return prefix + "." + strconv.Itoa(len(g.localDecls[g.currentFunc]))
}

// lookupLocal 回傳當前函數中某變數的 local index。
func (g *Generator) lookupLocal(name string) (int, bool) {
	lmap := g.locals[g.currentFunc]
	idx, ok := lmap[name]
	return idx, ok
}

// localType 回傳當前函數中某變數的 ValType（須存在）。
func (g *Generator) localType(name string) ValType {
	if t, ok := g.localTypeMap[g.currentFunc][name]; ok {
		return t
	}
	return I64
}

// lookupLocalType 回傳當前函數中某變數的 ValType 與是否存在。
func (g *Generator) lookupLocalType(name string) (ValType, bool) {
	t, ok := g.localTypeMap[g.currentFunc][name]
	return t, ok
}

// ---- 字串常數池 ----

// addStringLiteral 將字串加入常數池（重用已存在者），回傳其記憶體 offset。
// offset 從 StringPoolBase 起向上配置。
func (g *Generator) addStringLiteral(s string) uint32 {
	if off, ok := g.stringPool[s]; ok {
		return off
	}
	off := g.nextMemOffset
	g.stringPool[s] = off
	g.stringData = append(g.stringData, s)
	g.nextMemOffset += uint32(len(s))
	return off
}

// ---- 控制流結構輔助（追蹤 ctrlDepth 以正確計算 br 深度）----

func (g *Generator) emitBlock(sb *bytes.Buffer) {
	sb.WriteByte(OpBlock)
	sb.WriteByte(BlockTypeEmpty)
	g.ctrlDepth++
}

func (g *Generator) emitLoop(sb *bytes.Buffer) {
	sb.WriteByte(OpLoop)
	sb.WriteByte(BlockTypeEmpty)
	g.ctrlDepth++
}

func (g *Generator) emitIfVoid(sb *bytes.Buffer) {
	sb.WriteByte(OpIf)
	sb.WriteByte(BlockTypeEmpty)
	g.ctrlDepth++
}

func (g *Generator) emitElse(sb *bytes.Buffer) {
	sb.WriteByte(OpElse)
}

func (g *Generator) emitEnd(sb *bytes.Buffer) {
	sb.WriteByte(OpEnd)
	g.ctrlDepth--
}

// ---- 記憶體 store/load 輔助 ----

// emitI32Store 發射 i32.store align=2 offset=0。堆疊需求：[addr, val]。
func (g *Generator) emitI32Store(sb *bytes.Buffer) {
	sb.WriteByte(OpI32Store)
	sb.WriteByte(0x02) // align = log2(4)
	writeU32LEB(sb, 0)
}

// emitI32Store8 發射 i32.store8 align=0 offset=0。堆疊需求：[addr, val]。
func (g *Generator) emitI32Store8(sb *bytes.Buffer) {
	sb.WriteByte(OpI32Store8)
	sb.WriteByte(0x00) // align = log2(1)
	writeU32LEB(sb, 0)
}

// ---- 敘述分派 ----

// emitStmt 將一條 Nolang 敘述發射為 WASM 指令序列。
func (g *Generator) emitStmt(sb *bytes.Buffer, stmt parser.Statement) {
	if stmt == nil {
		return
	}
	switch s := stmt.(type) {
	case *parser.LetStatement:
		g.emitLetStmt(sb, s)
	case *parser.MultiAssignStatement:
		g.emitMultiAssignStmt(sb, s)
	case *parser.ExpressionStatement:
		g.emitExprStmt(sb, s)
	case *parser.ReturnStatement:
		g.emitReturnStmt(sb, s)
	case *parser.ForStatement:
		g.emitForStmt(sb, s)
	case *parser.BlockStatement:
		for _, inner := range s.Statements {
			g.emitStmt(sb, inner)
		}
	case *parser.BreakStatement:
		g.emitBreakStmt(sb, s)
	case *parser.ContinueStatement:
		g.emitContinueStmt(sb, s)
	case *parser.FunctionDefinition:
		// 巢狀函數定義：Task 7 僅支援頂層函數，忽略主體內的定義。
	default:
		// 其餘型別（Use/Export/Struct/Enum 等）不屬 Task 7 codegen 範圍。
	}
}

// emitLetStmt 處理變數宣告/賦值：x i64、x = 5、x i64 = 5、x = a + b。
// Task 8：對 str/vec/arr/struct 變數，於 addLocal 後設定 localKindMap 與相關型別資訊。
func (g *Generator) emitLetStmt(sb *bytes.Buffer, ls *parser.LetStatement) {
	if ls.Name == nil {
		return
	}
	name := ls.Name.Value

	// 決定目標型別：總是從右值或顯式型別推斷，不復用舊 local 型別。
	// 這正確處理同名變數重宣告（shadow）的型別變更場景。
	targetType := I64
	rawOptionValue := false
	if ls.Value != nil {
		if spec, ok := g.rawCallSpec(ls.Value); ok && spec.option {
			rawOptionValue = true
		}
	}
	if rawOptionValue {
		// Raw options are pointer records even when the source annotation is
		// ?fs.fd / ?i64 / ?bool. Legacy NullableType values remain scalar.
		targetType = I32
	} else if ls.Type != nil {
		targetType = ValTypeFromName(ls.Type)
	} else if ls.Value != nil {
		// Task 8：str/vec/struct 推斷為 I32（描述符指標）
		switch ls.Value.(type) {
		case *parser.StringLiteral, *parser.SliceLiteral, *parser.StructLiteral:
			targetType = I32
		case *parser.IfExpression:
			// match desugar 後 `grade = x: { ... }` → IfExpression。
			// kind 由 arm 末尾表達式決定；str/vec/struct → I32，否則按末尾型別推斷。
			switch g.inferKind(ls.Value) {
			case KindStr, KindVec, KindStruct:
				targetType = I32
			default:
				targetType = g.inferIfResultType(ls.Value.(*parser.IfExpression))
			}
		default:
			// 字串拼接結果（InfixExpression `-`）亦為 I32
			if infix, ok := ls.Value.(*parser.InfixExpression); ok && infix.Operator == "-" {
				if g.inferKind(infix.Left) == KindStr {
					targetType = I32
				} else {
					targetType = g.inferType(ls.Value)
				}
			} else if call, ok := ls.Value.(*parser.CallExpression); ok {
				if ident, ok := call.Function.(*parser.Identifier); ok {
					switch ident.Value {
					case "with-cap", "with-len", "with-len-cap":
						targetType = I32
					default:
						targetType = g.inferType(ls.Value)
					}
				} else {
					targetType = g.inferType(ls.Value)
				}
			} else {
				targetType = g.inferType(ls.Value)
			}
		}
	}

	// 若 name 已存在且型別相同，復用舊 local；否則重宣告（shadow）。
	var idx int
	if existingIdx, ok := g.lookupLocal(name); ok && g.localType(name) == targetType {
		idx = existingIdx
	} else {
		idx = g.redeclareLocal(name, targetType)
	}
	// Task 8：設定變數 kind 與型別資訊
	g.setLocalKind(name, ls)

	if ls.Value == nil {
		// 僅宣告（如 `x i64`），不發射賦值。
		return
	}

	if ls.IsArmBinding && ls.Value != nil && g.inferKind(ls.Value) == KindRawOption {
		// Option match lowering writes `it = matched`. For a raw option the
		// binding is the payload, not the record pointer; nil/err arms never
		// execute this load because their tag comparison is false.
		g.emitRawOptionPayload(sb, ls.Value, targetType)
		sb.WriteByte(OpLocalSet)
		writeU32LEB(sb, uint32(idx))
		return
	}

	// match desugar 後 IfExpression 作為右值：走 statement 形式，
	// 每個 arm body 末尾的 ExpressionStatement 值賦給目標變數。
	// 不能走 emitExpr → emitIfExpr 的 void 路徑（會 drop 掉末尾值）。
	if ife, ok := ls.Value.(*parser.IfExpression); ok {
		g.emitIfAssign(sb, ife, idx, targetType)
		return
	}

	// 發射值
	switch v := ls.Value.(type) {
	case *parser.IntegerLiteral:
		g.emitIntConst(sb, v.Value, targetType)
	case *parser.FloatLiteral:
		g.emitFloatConst(sb, v.Value, targetType)
	case *parser.BooleanLiteral:
		g.emitIntConst(sb, boolToInt64(v.Value), targetType)
	default:
		vt := g.emitExpr(sb, ls.Value)
		g.emitConvert(sb, vt, targetType)
	}

	sb.WriteByte(OpLocalSet)
	writeU32LEB(sb, uint32(idx))
}

// emitIfAssign 把 IfExpression 作為帶結果的 statement 發射：
// 每個 arm body 末尾的 ExpressionStatement 之值賦給 targetIdx，
// 而非走 emitIfExpr 的 void 路徑（會 drop 掉末尾值）。
// 用於 `grade = score: { ... }` desugar 後的 IfExpression。
func (g *Generator) emitIfAssign(sb *bytes.Buffer, ife *parser.IfExpression, targetIdx int, targetType ValType) {
	g.emitCondition(sb, ife.Condition)
	g.emitIfVoid(sb)
	g.emitArmBodyAssign(sb, ife.Consequence, targetIdx, targetType)
	if ife.Alternative != nil {
		g.emitElse(sb)
		g.emitArmBodyAssign(sb, ife.Alternative, targetIdx, targetType)
	}
	g.emitEnd(sb)
}

// emitArmBodyAssign 發射 arm body，末尾 ExpressionStatement 的值賦給 targetIdx。
// 若 body 是 elif 鏈包裝（單條 ExpressionStatement{IfExpression}），遞迴 emitIfAssign。
func (g *Generator) emitArmBodyAssign(sb *bytes.Buffer, body *parser.BlockStatement, targetIdx int, targetType ValType) {
	if body == nil || len(body.Statements) == 0 {
		return
	}
	// elif 鏈：body 僅含單條 ExpressionStatement{IfExpression}
	if len(body.Statements) == 1 {
		if es, ok := body.Statements[0].(*parser.ExpressionStatement); ok {
			if ife, ok := es.Expression.(*parser.IfExpression); ok {
				g.emitIfAssign(sb, ife, targetIdx, targetType)
				return
			}
		}
	}
	// 逐條發射；末尾 ExpressionStatement 改成 local.set targetIdx
	lastIdx := len(body.Statements) - 1
	for i, s := range body.Statements {
		if i == lastIdx {
			if es, ok := s.(*parser.ExpressionStatement); ok {
				// 末尾仍是嵌套 IfExpression（值位 match 的 `ok -> it` / `-> 0`
				// 在 arm body 裡自身又是一層 if 鏈）。走 emitExpr 會落到
				// emitIfExpr 的 void 路徑 ⇒ 堆疊上沒有值，隨後的 local.set
				// 從空堆疊取值，整份模組在 WebAssembly 驗證階段被拒絕
				// （"can't pop empty stack in set_local"）。必須遞迴 emitIfAssign。
				if ife, ok := es.Expression.(*parser.IfExpression); ok {
					g.emitIfAssign(sb, ife, targetIdx, targetType)
					return
				}
				vt := g.emitExpr(sb, es.Expression)
				if vt == Void {
					// 末尾表達式本身不產值（例如賦值表達式）：沒有值可寫回目標，
					// 發 local.set 只會製造同樣的空堆疊校驗錯誤。
					return
				}
				g.emitConvert(sb, vt, targetType)
				sb.WriteByte(OpLocalSet)
				writeU32LEB(sb, uint32(targetIdx))
				continue
			}
		}
		g.emitStmt(sb, s)
	}
}

// inferIfResultType 推斷 IfExpression（match desugar）的純量結果型別。
// 僅在 inferKind 回傳 KindScalar 時使用：檢查 arm 末尾表達式是否為 Float。
func (g *Generator) inferIfResultType(ife *parser.IfExpression) ValType {
	if t := g.armBodyResultType(ife.Consequence); t != I64 {
		return t
	}
	return g.armBodyResultType(ife.Alternative)
}

// armBodyResultType 回傳 arm body 末尾表達式的 ValType（純量推斷）。
func (g *Generator) armBodyResultType(body *parser.BlockStatement) ValType {
	if body == nil || len(body.Statements) == 0 {
		return I64
	}
	last := body.Statements[len(body.Statements)-1]
	if es, ok := last.(*parser.ExpressionStatement); ok {
		return g.inferType(es.Expression)
	}
	return I64
}

// emitExprStmt 處理 expression statement：若是 print 呼叫則直接輸出，
// 否則發射表達式並丟棄結果（非 void 時）。
func (g *Generator) emitExprStmt(sb *bytes.Buffer, es *parser.ExpressionStatement) {
	if es == nil || es.Expression == nil {
		return
	}
	// print 呼叫在 emitExpr 內透過 emitPrint 處理，不留下堆疊值以外的副作用。
	t := g.emitExpr(sb, es.Expression)
	if t != Void {
		sb.WriteByte(OpDrop)
	}
}

// emitReturnStmt 處理 return 敘述。
// 無值 return：推入所有結果變數後 return。
// 有值 return：發射值後 return（假設函數結果型別與值相符）。
func (g *Generator) emitReturnStmt(sb *bytes.Buffer, rs *parser.ReturnStatement) {
	if rs.ReturnValue != nil {
		g.emitExpr(sb, rs.ReturnValue)
	} else {
		// 推入所有結果變數（與 emitFunctionBody 結尾相同順序）。
		for _, r := range g.funcResultNames[g.currentFunc] {
			if idx, ok := g.lookupLocal(r); ok {
				sb.WriteByte(OpLocalGet)
				writeU32LEB(sb, uint32(idx))
			}
		}
	}
	sb.WriteByte(OpReturn)
}

// ---- 迴圈框架 ----
//
// WASM 沒有 continue 指令：continue 必須 br 到「主體之後、累加之前」。
// 因此每個迴圈發射三層標籤：
//
//	block            <- break 目標
//	  loop           <- 回邊目標
//	    block        <- continue 目標（跳到主體尾端）
//	      離開條件 br_if
//	      主體
//	    end
//	    累加（range loop）
//	    br 0         <- 回到 loop
//	  end
//	end
//
// 舊版讓 continue 直接 br 回 loop，i 永遠不會累加，條件永遠成立，
// 造成無限迴圈（break-continue demo 直接逾時）。

func (g *Generator) beginLoopFrame(sb *bytes.Buffer) loopFrame {
	g.emitBlock(sb)
	frame := loopFrame{blockIndex: g.ctrlDepth}
	g.emitLoop(sb)
	frame.loopIndex = g.ctrlDepth
	g.emitBlock(sb) // continue 目標：離開此 block 即抵達主體尾端
	frame.continueIndex = g.ctrlDepth
	g.loopStack = append(g.loopStack, frame)
	return frame
}

// emitLoopExit 消耗堆疊上的 i32「是否離開」條件，為真時跳到 break 目標。
func (g *Generator) emitLoopExit(sb *bytes.Buffer, frame loopFrame) {
	sb.WriteByte(OpBrIf)
	writeU32LEB(sb, uint32(g.ctrlDepth-frame.blockIndex))
}

// emitNeverExit 發射恆不離開的條件，用於無上界 range 與 while(true)；
// 這類迴圈必須由主體內的 break 結束。
func (g *Generator) emitNeverExit(sb *bytes.Buffer, frame loopFrame) {
	sb.WriteByte(OpI32Const)
	writeSLEB(sb, 0)
	g.emitLoopExit(sb, frame)
}

// closeLoopFrame 關閉三層標籤並移除框架。postBody 在 continue block 關閉後、
// 回到 loop 前發射（例如 i = i + 1）。
func (g *Generator) closeLoopFrame(sb *bytes.Buffer, frame loopFrame, postBody func(*bytes.Buffer)) {
	g.emitEnd(sb) // end continue block
	if postBody != nil {
		postBody(sb)
	}
	sb.WriteByte(OpBr)
	writeU32LEB(sb, uint32(g.ctrlDepth-frame.loopIndex))
	g.emitEnd(sb) // end loop
	g.emitEnd(sb) // end break block
	g.loopStack = g.loopStack[:len(g.loopStack)-1]
}

// emitForStmt 分派範圍迭代（i <- [a..b)）與條件式 while 迴圈（(cond) { ... }）。
func (g *Generator) emitForStmt(sb *bytes.Buffer, fs *parser.ForStatement) {
	if fs.IterRange != nil && fs.IterRange.Range != nil {
		g.emitRangeForStmt(sb, fs)
		return
	}
	// (cond) { ... } 在原生後端是 while 迴圈：重複執行主體直到 cond 為假。
	// 舊版 Direct-WASM 遇到 IterRange == nil 就直接 return，主體被靜默丟棄
	// （while-loop demo 只印出初始值 0）。
	// IsCondWrapper / CountExpr / C-style for / 守衛 IfExpression 不是 while，
	// 不在此處理，避免把標籤區塊合成節點誤降成無限迴圈。
	if fs.Condition == nil || fs.IsCondWrapper || fs.CountExpr != nil ||
		fs.Init != nil || fs.Update != nil || fs.IterRange != nil {
		return
	}
	if _, isGuard := fs.Condition.(*parser.IfExpression); isGuard {
		return
	}

	frame := g.beginLoopFrame(sb)
	alwaysTrue := false
	switch c := fs.Condition.(type) {
	case *parser.BooleanLiteral:
		alwaysTrue = c.Value
	case *parser.Identifier:
		alwaysTrue = c.Value == "true"
	}
	if alwaysTrue {
		g.emitNeverExit(sb, frame)
	} else {
		g.emitCondition(sb, fs.Condition)
		sb.WriteByte(OpI32Eqz) // !cond → 離開
		g.emitLoopExit(sb, frame)
	}
	if fs.Body != nil {
		for _, s := range fs.Body.Statements {
			g.emitStmt(sb, s)
		}
	}
	g.closeLoopFrame(sb, frame, nil)
}

// emitRangeForStmt 發射範圍迭代。Start/End 可省略（[a..) / [..b)）。
func (g *Generator) emitRangeForStmt(sb *bytes.Buffer, fs *parser.ForStatement) {
	iter := fs.IterRange
	rng := iter.Range
	idx := g.addLocal(iter.Variable, I64)

	// i = Start (省略時 0) + (LeftInc ? 0 : 1)
	// 必須在 block/loop 之前初始化，否則每次迭代都重置 i。
	if rng.Start != nil {
		g.emitExpr(sb, rng.Start)
	} else {
		sb.WriteByte(OpI64Const)
		writeSLEB(sb, 0)
	}
	if !rng.LeftInc {
		sb.WriteByte(OpI64Const)
		writeSLEB(sb, 1)
		sb.WriteByte(OpI64Add)
	}
	sb.WriteByte(OpLocalSet)
	writeU32LEB(sb, uint32(idx))

	frame := g.beginLoopFrame(sb)
	if rng.End == nil {
		// 無上界：舊版仍呼叫 emitExpr(nil)（不產生值）卻接著比較指令，
		// 產生 "can't pop empty stack in binary left" 的非法模組。
		g.emitNeverExit(sb, frame)
	} else {
		sb.WriteByte(OpLocalGet)
		writeU32LEB(sb, uint32(idx))
		g.emitExpr(sb, rng.End)
		if rng.RightInc {
			sb.WriteByte(OpI64GtS) // i > End → 離開
		} else {
			sb.WriteByte(OpI64GeS) // i >= End → 離開
		}
		g.emitLoopExit(sb, frame)
	}
	if fs.Body != nil {
		for _, s := range fs.Body.Statements {
			g.emitStmt(sb, s)
		}
	}
	g.closeLoopFrame(sb, frame, func(body *bytes.Buffer) {
		body.WriteByte(OpLocalGet)
		writeU32LEB(body, uint32(idx))
		body.WriteByte(OpI64Const)
		writeSLEB(body, 1)
		body.WriteByte(OpI64Add)
		body.WriteByte(OpLocalSet)
		writeU32LEB(body, uint32(idx))
	})
}

// emitBreakStmt 發射 break：br 到最內層迴圈的 block（break 目標）。
func (g *Generator) emitBreakStmt(sb *bytes.Buffer, bs *parser.BreakStatement) {
	if len(g.loopStack) == 0 {
		return
	}
	frame := g.loopStack[len(g.loopStack)-1]
	sb.WriteByte(OpBr)
	writeU32LEB(sb, uint32(g.ctrlDepth-frame.blockIndex))
}

// emitContinueStmt 發射 continue：br 到包住主體的 block 尾端，
// 讓累加指令照常執行後再回到迴圈開頭。
func (g *Generator) emitContinueStmt(sb *bytes.Buffer, cs *parser.ContinueStatement) {
	if len(g.loopStack) == 0 {
		return
	}
	frame := g.loopStack[len(g.loopStack)-1]
	sb.WriteByte(OpBr)
	writeU32LEB(sb, uint32(g.ctrlDepth-frame.continueIndex))
}

// ---- 表達式分派 ----

// emitExpr 將表達式發射為 WASM 指令序列，回傳其 ValType。
// 呼叫端保證表達式在堆疊上留下恰好一個值（Void 例外：不留值）。
func (g *Generator) emitExpr(sb *bytes.Buffer, expr parser.Expression) ValType {
	if expr == nil {
		return Void
	}
	switch e := expr.(type) {
	case *parser.IntegerLiteral:
		sb.WriteByte(OpI64Const)
		writeSLEB(sb, e.Value)
		return I64
	case *parser.CharLiteral:
		// char 視為 i64（其碼點）。
		var code int64
		if len(e.Value) > 0 {
			code = int64(e.Value[0])
		}
		sb.WriteByte(OpI64Const)
		writeSLEB(sb, code)
		return I64
	case *parser.FloatLiteral:
		g.emitF64Const(sb, e.Value)
		return F64
	case *parser.BooleanLiteral:
		sb.WriteByte(OpI32Const)
		writeSLEB(sb, boolToInt64(e.Value))
		return I32
	case *parser.NilLiteral:
		sb.WriteByte(OpI64Const)
		writeSLEB(sb, 0)
		return I64
	case *parser.StringLiteral:
		// Task 8：字串表達式產生描述符指標（i32），指向靜態配置的 str descriptor。
		// 描述符內容 [len, cap, data] 在 data section 中預先寫入。
		descOff := g.addStrDescriptor(e.Value)
		writeI32ConstU(sb, descOff)
		return I32
	case *parser.Identifier:
		if idx, ok := g.lookupLocal(e.Value); ok {
			sb.WriteByte(OpLocalGet)
			writeU32LEB(sb, uint32(idx))
			return g.localType(e.Value)
		}
		// 未知識別字：推入 0 以維持堆疊契約。
		sb.WriteByte(OpI64Const)
		writeSLEB(sb, 0)
		return I64
	case *parser.InfixExpression:
		return g.emitInfix(sb, e)
	case *parser.PrefixExpression:
		return g.emitPrefix(sb, e)
	case *parser.CallExpression:
		return g.emitCallExpr(sb, e)
	case *parser.IfExpression:
		return g.emitIfExpr(sb, e)
	case *parser.GroupedExpression:
		return g.emitExpr(sb, e.Expression)
	case *parser.DotExpression:
		// Task 8：struct 欄位存取（u.name）或 vec.len / vec.cap。
		return g.emitDotOrField(sb, e)
	case *parser.IndexExpression:
		// Task 8：vec/arr 索引（含 bounds check）。
		return g.emitIndexExpr(sb, e)
	case *parser.StructLiteral:
		// Task 8：struct literal 構造。
		return g.emitStructLit(sb, e)
	case *parser.SliceLiteral:
		// Task 8：vec 字面量 [e1, e2, ...]。
		return g.emitVecLiteral(sb, e)
	case *parser.ArrayLiteral:
		// Task 8：arr 字面量（顯式陣列型別 [n]t = [...]），與 vec 字面量共用發射邏輯。
		return g.emitVecLiteral(sb, &parser.SliceLiteral{Token: e.Token, Elements: e.Elements})
	case *parser.AssignExpression:
		// Task 8：u.name = value 或 v[i] = value（作為 expression statement 使用）。
		g.emitAssignExpr(sb, e)
		return Void
	default:
		// 未支援的表達式型別：推入 0 以維持堆疊契約。
		sb.WriteByte(OpI64Const)
		writeSLEB(sb, 0)
		return I64
	}
}

// optionTagLiteral 回報 expr 是否為未綁定的 option 變體關鍵字（ok / nil / err）。
//
// Direct-WASM 後端沒有 option 表示：`+` 直接發 i64.add，沒有 tag/payload 佈局，
// 也沒有錯誤通道。因此「永遠取成功路徑」是它唯一自洽的模型——match 的 tag
// 比較必須據此常量折疊（`x == ok` 恆真、`x == nil` / `x == err` 恆假）。
// 不折疊時 ok/nil/err 是未綁定的 Identifier，會壓 0，於是 `x == ok` 變成
// `x == 0`：任意非零結果都被判成失敗，`r = a + b: { ok -> it  -> 0 }` 走兜底臂
// 得 0，而編譯器與 wasm 驗證全程無聲。已綁定的同名 local（用戶自己的 `err`
// 變數）不算關鍵字。
func (g *Generator) optionTagLiteral(e parser.Expression) (string, bool) {
	if _, ok := e.(*parser.NilLiteral); ok {
		return "nil", true
	}
	id, ok := e.(*parser.Identifier)
	if !ok {
		return "", false
	}
	if _, isLocal := g.lookupLocal(id.Value); isLocal {
		return "", false
	}
	switch id.Value {
	case "ok", "nil", "err":
		return id.Value, true
	}
	return "", false
}

// emitInfix 處理中序運算子：算術、比較、邏輯、字串拼接。
// Nolang 整數預設為 i64；比較/邏輯結果為 i32。
// Task 8：`-` 在兩側為 str 時為字串拼接（產生新 str 描述符）。
func (g *Generator) emitInfix(sb *bytes.Buffer, ie *parser.InfixExpression) ValType {
	op := ie.Operator
	// Task 8：字串拼接判斷（`-` 兩側為 str）
	if op == "-" && g.inferKind(ie.Left) == KindStr && g.inferKind(ie.Right) == KindStr {
		g.emitExpr(sb, ie.Left)
		g.emitExpr(sb, ie.Right)
		g.emitStrConcat(sb)
		return I32
	}
	switch op {
	case "+", "-", "*", "/", "%":
		g.emitExpr(sb, ie.Left)
		g.emitExpr(sb, ie.Right)
		switch op {
		case "+":
			sb.WriteByte(OpI64Add)
		case "-":
			sb.WriteByte(OpI64Sub)
		case "*":
			sb.WriteByte(OpI64Mul)
		case "/":
			sb.WriteByte(OpI64DivS)
		case "%":
			sb.WriteByte(OpI64RemS)
		}
		return I64
	case "^", "&", "|", "<<", ">>":
		g.emitExpr(sb, ie.Left)
		g.emitExpr(sb, ie.Right)
		switch op {
		case "^":
			sb.WriteByte(OpI64Xor)
		case "&":
			sb.WriteByte(OpI64And)
		case "|":
			sb.WriteByte(OpI64Or)
		case "<<":
			sb.WriteByte(OpI64Shl)
		case ">>":
			sb.WriteByte(OpI64ShrU)
		}
		return I64
	case "<", ">", "<=", ">=", "==", "!=":
		if tag, ok := g.optionTagLiteral(ie.Right); ok && (op == "==" || op == "!=") {
			if g.inferKind(ie.Left) == KindRawOption {
				// Raw options carry a real tag. Keep the legacy constant-folding
				// path below for option arithmetic, but observe raw failures.
				g.emitRawOptionTagCompare(sb, ie.Left, tag, op == "!=")
				return I32
			}
			// A bare NilLiteral is not a statically-false variant tag here:
			// legacy scalar options have no tag at all, so `r = nil` simply
			// stores 0 and `r == nil` must fall through to the normal numeric
			// comparison. v0.4.38 started recognising NilLiteral in
			// optionTagLiteral for raw VFS tag compares; without this guard
			// that also folded legacy `x == nil` to false, making every
			// `nil ->` match arm dead (playground demo option-match).
			// Identifier-form ok/nil/err still use the fold below.
			if _, isNilLiteral := ie.Right.(*parser.NilLiteral); !isNilLiteral {
				// match 的 tag 探測（`__match_subj == ok` / `== nil` / `== err`）。
				// 見 optionTagLiteral 的註解：此後端沒有 option 表示，只有成功路徑，
				// 必須常量折疊，否則 `x == ok` 會退化成 `x == 0` 而永遠走兜底臂。
				if vt := g.emitExpr(sb, ie.Left); vt != Void {
					sb.WriteByte(OpDrop) // 只為可能的副作用求值
				}
				hit := tag == "ok"
				if op == "!=" {
					hit = !hit
				}
				sb.WriteByte(OpI32Const)
				if hit {
					writeSLEB(sb, 1)
				} else {
					writeSLEB(sb, 0)
				}
				return I32
			}
		}
		g.emitExpr(sb, ie.Left)
		g.emitExpr(sb, ie.Right)
		switch op {
		case "<":
			sb.WriteByte(OpI64LtS)
		case ">":
			sb.WriteByte(OpI64GtS)
		case "<=":
			sb.WriteByte(OpI64LeS)
		case ">=":
			sb.WriteByte(OpI64GeS)
		case "==":
			sb.WriteByte(OpI64Eq)
		case "!=":
			sb.WriteByte(OpI64Ne)
		}
		return I32
	case "&&", "||":
		// 邏輯運算子：將兩側轉為 i32 後以 i32.and/or 組合（非短路）。
		lt := g.emitExpr(sb, ie.Left)
		g.emitToBool(sb, lt)
		rt := g.emitExpr(sb, ie.Right)
		g.emitToBool(sb, rt)
		if op == "&&" {
			sb.WriteByte(OpI32And)
		} else {
			sb.WriteByte(OpI32Or)
		}
		return I32
	}
	// 未支援運算子：推入 0。
	sb.WriteByte(OpI64Const)
	writeSLEB(sb, 0)
	return I64
}

// emitPrefix 處理前序運算子：-（負號）、!（邏輯非）。
func (g *Generator) emitPrefix(sb *bytes.Buffer, pe *parser.PrefixExpression) ValType {
	switch pe.Operator {
	case "-":
		t := g.inferType(pe.Right)
		if t == I32 {
			sb.WriteByte(OpI32Const)
			writeSLEB(sb, 0)
			g.emitExpr(sb, pe.Right)
			sb.WriteByte(OpI32Sub)
			return I32
		}
		sb.WriteByte(OpI64Const)
		writeSLEB(sb, 0)
		g.emitExpr(sb, pe.Right)
		sb.WriteByte(OpI64Sub)
		return I64
	case "!":
		t := g.emitExpr(sb, pe.Right)
		if t == I64 {
			sb.WriteByte(OpI64Eqz)
		} else {
			sb.WriteByte(OpI32Eqz)
		}
		return I32
	}
	return g.emitExpr(sb, pe.Right)
}

// emitCallExpr 處理函式呼叫：print/println/printf 內建、Task 8 len/with-cap 等、用戶函數。
func (g *Generator) emitCallExpr(sb *bytes.Buffer, ce *parser.CallExpression) ValType {
	// 方法呼叫：receiver.method(args) — ce.Function 為 DotExpression。
	if de, ok := ce.Function.(*parser.DotExpression); ok {
		return g.emitMethodCall(sb, de, ce.Arguments)
	}
	ident, ok := ce.Function.(*parser.Identifier)
	if !ok {
		sb.WriteByte(OpUnreachable)
		return Void
	}
	switch ident.Value {
	case "print", "fmt.print", "println", "fmt.println":
		g.emitPrint(sb, ce.Arguments, true)
		sb.WriteByte(OpI32Const)
		writeSLEB(sb, 0)
		return I32
	case "printf", "fmt.printf", "eprintf", "fmt.eprintf":
		// printf/eprintf deprecated; kept for backward compat.
		g.emitPrint(sb, ce.Arguments, false)
		sb.WriteByte(OpI32Const)
		writeSLEB(sb, 0)
		return I32
	case "len":
		// Task 8：len(s) / len(v) → 載入描述符的 len 欄位。
		if len(ce.Arguments) != 1 {
			sb.WriteByte(OpI64Const)
			writeSLEB(sb, 0)
			return I64
		}
		return g.emitLenCall(sb, ce.Arguments[0])
	case "cap":
		// Task 8：cap(s) / cap(v) → 載入描述符的 cap 欄位。
		if len(ce.Arguments) != 1 {
			sb.WriteByte(OpI64Const)
			writeSLEB(sb, 0)
			return I64
		}
		return g.emitCapCall(sb, ce.Arguments[0])
	case "with-cap", "with-len":
		// Task 8：with-cap(n) / with-len(n) → 配置 cap=n 的空 vec（len=0 或 n）。
		if len(ce.Arguments) != 1 {
			sb.WriteByte(OpI32Const)
			writeSLEB(sb, 0)
			return I32
		}
		// 引數需為 i32（容量值），若為 i64 則 wrap
		t1 := g.emitExpr(sb, ce.Arguments[0])
		g.emitConvert(sb, t1, I32)
		return g.emitWithCap(sb, ident.Value, 1)
	case "with-len-cap":
		// Global builtin with-len-cap(len, cap). emitWithCap expects the stack
		// [cap, len], so emit the cap argument (index 1) first, then len (index 0).
		if len(ce.Arguments) != 2 {
			sb.WriteByte(OpI32Const)
			writeSLEB(sb, 0)
			return I32
		}
		tCap := g.emitExpr(sb, ce.Arguments[1])
		g.emitConvert(sb, tCap, I32)
		tLen := g.emitExpr(sb, ce.Arguments[0])
		g.emitConvert(sb, tLen, I32)
		return g.emitWithCap(sb, "with-cap-len", 2)
	case "ok", "err":
		// option 變體構造子（`r ?= a + b` 的 ok 臂降糖成 `r = ok(it)`；
		// 提前失敗的分支會寫 `err('msg')`）。Direct-WASM 後端沒有 option
		// 表示——它只建模成功路徑（見 optionTagLiteral 的註解）：`x == ok`
		// 恆真、`x == nil` / `x == err` 恆假。因此成功載荷就是值本身，
		// `ok(x)` 恆等於 x；`err(e)` 在此模型下不會成為任何值，只求值參數
		// 後丟棄並壓 0 維持堆疊契約。
		//
		// 缺這條分支時 `ok` 落進下面「用戶函數查找失敗」的 OpUnreachable，
		// 於是每個用 `r ?= …` 寫結果參數的函式在 wasm 裡一被呼叫就 trap
		// （playground 的 functions / fib 兩個示例實測
		// "Unreachable code should not be executed"）。
		if ident.Value == "ok" && len(ce.Arguments) == 1 {
			return g.emitExpr(sb, ce.Arguments[0])
		}
		for _, a := range ce.Arguments {
			if t := g.emitExpr(sb, a); t != Void {
				sb.WriteByte(OpDrop)
			}
		}
		sb.WriteByte(OpI64Const)
		writeSLEB(sb, 0)
		return I64
	}
	// 用戶函數呼叫
	funcIdx, ok := g.funcTable[ident.Value]
	if !ok {
		sb.WriteByte(OpUnreachable)
		return Void
	}
	for _, arg := range ce.Arguments {
		g.emitExpr(sb, arg)
	}
	sb.WriteByte(OpCall)
	writeU32LEB(sb, funcIdx)
	results := g.funcResults[ident.Value]
	if len(results) > 0 {
		return results[0]
	}
	return Void
}

// emitDotOrField 處理 DotExpression：struct 欄位存取 或 vec/str 的 .len / .cap。
func (g *Generator) emitDotOrField(sb *bytes.Buffer, de *parser.DotExpression) ValType {
	if value, ok := g.rawConstantExpr(de); ok {
		sb.WriteByte(OpI64Const)
		writeSLEB(sb, value)
		return I64
	}
	// 判斷是否為 vec/str 的 .len / .cap
	if ident, ok := de.Receiver.(*parser.Identifier); ok {
		kind := g.localKind(ident.Value)
		if kind == KindVec || kind == KindArr || kind == KindStr {
			switch de.Property {
			case "len":
				sb.WriteByte(OpLocalGet)
				if idx, ok := g.lookupLocal(ident.Value); ok {
					writeU32LEB(sb, uint32(idx))
				}
				g.emitI32ConstOffset(sb, DescriptorFieldLen)
				sb.WriteByte(OpI32Add)
				g.emitI32Load(sb)
				return I32
			case "cap":
				sb.WriteByte(OpLocalGet)
				if idx, ok := g.lookupLocal(ident.Value); ok {
					writeU32LEB(sb, uint32(idx))
				}
				g.emitI32ConstOffset(sb, DescriptorFieldCap)
				sb.WriteByte(OpI32Add)
				g.emitI32Load(sb)
				return I32
			}
		}
	}
	// 否則視為 struct 欄位存取
	return g.emitDotExpr(sb, de)
}

// emitAssignExpr 處理 AssignExpression：u.name = value、v[i] = value、x = value。
func (g *Generator) emitAssignExpr(sb *bytes.Buffer, ae *parser.AssignExpression) {
	if ae == nil {
		return
	}
	switch left := ae.Left.(type) {
	case *parser.Identifier:
		// 🔴 純變數賦值（`x = v`）作為**表達式**出現時，必須真的寫回 local。
		//
		// 這不是邊角情形：`?=` 的降糖把成功值寫成目標變數的賦值表達式，作為
		// match 成功臂的最後一條陳述（`s ?= s + 1` → ok 臂末尾 `s = it`）。
		// 此前該分支缺失，整條賦值被靜默丟棄，目標保持降糖插入的零初始化值：
		// playground 裡 `s ?= s + 1` 在循環體/普通區域恆得 0（原生後端正確），
		// 而編譯與 wasm 驗證都不報錯——最壞的一類靜默錯。
		idx, ok := g.lookupLocal(left.Value)
		vt := g.emitExpr(sb, ae.Value)
		if !ok {
			// 未宣告的目標：求值右側以保留副作用，值丟棄。
			if vt != Void {
				sb.WriteByte(OpDrop)
			}
			return
		}
		if vt == Void {
			return
		}
		g.emitConvert(sb, vt, g.localType(left.Value))
		sb.WriteByte(OpLocalSet)
		writeU32LEB(sb, uint32(idx))
	case *parser.DotExpression:
		g.emitDotAssign(sb, left, ae.Value)
	case *parser.IndexExpression:
		g.emitIndexAssign(sb, left, ae.Value)
	}
}

// emitIfExpr 處理 if/else（Task 7 僅支援 void 形式，作為敘述使用）。
func (g *Generator) emitIfExpr(sb *bytes.Buffer, ie *parser.IfExpression) ValType {
	g.emitCondition(sb, ie.Condition)
	g.emitIfVoid(sb)
	if ie.Consequence != nil {
		for _, s := range ie.Consequence.Statements {
			g.emitStmt(sb, s)
		}
	}
	if ie.Alternative != nil {
		g.emitElse(sb)
		for _, s := range ie.Alternative.Statements {
			g.emitStmt(sb, s)
		}
	}
	g.emitEnd(sb)
	return Void
}

// ---- print 內建 ----

// emitPrint 依序輸出每個引數，並在 addNewline 為真時附加換行。
// 字串引數：直接寫入 iovec 並 fd_write。
// 整數引數：透過 itoa 轉為字串後輸出。
func (g *Generator) emitPrint(sb *bytes.Buffer, args []parser.Expression, addNewline bool) {
	// 具名格式字串攔截：當只有一個 StringLiteral 引數且包含 '{' 時，
	// 走具名格式路徑（如 print('pi = {pi:.2f}')）。
	if len(args) == 1 {
		if strLit, ok := args[0].(*parser.StringLiteral); ok && strings.Contains(strLit.Value, "{") {
			g.emitNamedFormatPrint(sb, strLit.Value, addNewline)
			return
		}
	}
	for _, arg := range args {
		switch a := arg.(type) {
		case *parser.StringLiteral:
			g.emitPrintString(sb, a.Value)
		case *parser.IntegerLiteral:
			sb.WriteByte(OpI64Const)
			writeSLEB(sb, a.Value)
			g.emitPrintI64OnStack(sb)
		case *parser.BooleanLiteral:
			if a.Value {
				g.emitPrintString(sb, "true")
			} else {
				g.emitPrintString(sb, "false")
			}
		case *parser.Identifier:
			if idx, ok := g.lookupLocal(a.Value); ok {
				t := g.localType(a.Value)
				kind := g.localKind(a.Value)
				// Task 8：str 變數 → 從描述符載入 data/len 並 fd_write
				if kind == KindStr {
					g.emitPrintStrVar(sb, a.Value)
					continue
				}
				if g.isBoolLocal(a.Value) {
					g.emitPrintBoolVar(sb, a.Value)
					continue
				}
				if t == I64 {
					sb.WriteByte(OpLocalGet)
					writeU32LEB(sb, uint32(idx))
					g.emitPrintI64OnStack(sb)
				} else if t == I32 {
					sb.WriteByte(OpLocalGet)
					writeU32LEB(sb, uint32(idx))
					sb.WriteByte(OpI64ExtendI32S)
					g.emitPrintI64OnStack(sb)
				}
			}
		default:
			// 一般表達式：bool 運算結果（比較、&&、||、!）印 true/false。
			if g.isBoolExpr(arg) {
				bt := g.emitExpr(sb, arg)
				if bt == I64 {
					sb.WriteByte(OpI64Const)
					writeSLEB(sb, 0)
					sb.WriteByte(OpI64Ne)
				}
				g.emitPrintBoolOnStack(sb)
				continue
			}
			// 一般表達式：先檢查 kind，str 描述符需走 fd_write 路徑。
			if g.inferKind(arg) == KindStr {
				// 發射描述符指標後，從描述符載入 data/len 並 fd_write
				g.emitExpr(sb, arg)
				g.emitStrDescriptorLoad(sb)
				lenIdx := g.addLocal("$ps.len", I32)
				ptrIdx := g.addLocal("$ps.ptr", I32)
				sb.WriteByte(OpLocalSet)
				writeU32LEB(sb, uint32(lenIdx))
				sb.WriteByte(OpLocalSet)
				writeU32LEB(sb, uint32(ptrIdx))
				writeI32ConstU(sb, IovecBase)
				sb.WriteByte(OpLocalGet)
				writeU32LEB(sb, uint32(ptrIdx))
				g.emitI32Store(sb)
				writeI32ConstU(sb, IovecBase+4)
				sb.WriteByte(OpLocalGet)
				writeU32LEB(sb, uint32(lenIdx))
				g.emitI32Store(sb)
				g.emitFdWrite(sb, 1, IovecBase, 1, NwrittenPtr)
				sb.WriteByte(OpDrop)
				continue
			}
			// 一般表達式：發射後嘗試以 i64 印出。
			t := g.emitExpr(sb, arg)
			switch t {
			case I64:
				g.emitPrintI64OnStack(sb)
			case I32:
				sb.WriteByte(OpI64ExtendI32S)
				g.emitPrintI64OnStack(sb)
			case F64:
				// f64 印出非 Task 7 範範圍；丟棄。
				sb.WriteByte(OpDrop)
			}
		}
	}
	if addNewline {
		g.emitPrintString(sb, "\n")
	}
}

// emitPrintString 將字串寫入 iovec 並呼叫 fd_write(stdout)。
func (g *Generator) emitPrintString(sb *bytes.Buffer, s string) {
	off := g.addStringLiteral(s)
	length := uint32(len(s))
	// iovec[0] = off
	writeI32ConstU(sb, IovecBase)
	writeI32ConstU(sb, off)
	g.emitI32Store(sb)
	// iovec[1] = length
	writeI32ConstU(sb, IovecBase+4)
	writeI32ConstU(sb, length)
	g.emitI32Store(sb)
	// fd_write(1, IovecBase, 1, NwrittenPtr)
	g.emitFdWrite(sb, 1, IovecBase, 1, NwrittenPtr)
	sb.WriteByte(OpDrop)
}

// emitPrintI64OnStack 將堆疊上的 i64 轉為字串並輸出。
// 輸入：i64 在堆疊頂端。輸出：無（fd_write 結果已 drop）。
func (g *Generator) emitPrintI64OnStack(sb *bytes.Buffer) {
	// itoa：將 i64 轉為字串，留下 (ptr, len)。
	g.emitI64ToString(sb)
	// 將 ptr/len 存入臨時 local，再寫入 iovec。
	ptrIdx := g.addLocal("$print.ptr", I32)
	lenIdx := g.addLocal("$print.len", I32)
	// 堆疊：[ptr, len]（len 在頂端）
	sb.WriteByte(OpLocalSet)
	writeU32LEB(sb, uint32(lenIdx)) // pop len
	sb.WriteByte(OpLocalSet)
	writeU32LEB(sb, uint32(ptrIdx)) // pop ptr
	// iovec[0] = ptr
	writeI32ConstU(sb, IovecBase)
	sb.WriteByte(OpLocalGet)
	writeU32LEB(sb, uint32(ptrIdx))
	g.emitI32Store(sb)
	// iovec[1] = len
	writeI32ConstU(sb, IovecBase+4)
	sb.WriteByte(OpLocalGet)
	writeU32LEB(sb, uint32(lenIdx))
	g.emitI32Store(sb)
	g.emitFdWrite(sb, 1, IovecBase, 1, NwrittenPtr)
	sb.WriteByte(OpDrop)
}

// emitFdWrite 發射 fd_write 呼叫：fd_write(fd, iovs, iovsLen, nwritten)。
func (g *Generator) emitFdWrite(sb *bytes.Buffer, fd, iovs, iovsLen, nwritten uint32) {
	writeI32ConstU(sb, fd)
	writeI32ConstU(sb, iovs)
	writeI32ConstU(sb, iovsLen)
	writeI32ConstU(sb, nwritten)
	sb.WriteByte(OpCall)
	writeU32LEB(sb, fdWriteIdx)
}

// ---- itoa：i64 → 字串 ----

// emitI64ToString 將堆疊上的 i64 轉為十進位字串，寫入 itoa 緩衝區，
// 並留下 (ptr: i32, len: i32) 在堆疊上（len 在頂端）。
// 緩衝區位於 [ItoaBufferEnd - ItoaBufferSize, ItoaBufferEnd)，digits 由結尾往前寫。
// 注意：INT64_MIN 因 negation 溢位無法正確處理（Task 7 已知限制）。
func (g *Generator) emitI64ToString(sb *bytes.Buffer) {
	nIdx := g.addLocal("$itoa.n", I64)
	posIdx := g.addLocal("$itoa.pos", I32)
	negIdx := g.addLocal("$itoa.neg", I32)

	// $itoa.n = value
	sb.WriteByte(OpLocalSet)
	writeU32LEB(sb, uint32(nIdx))
	// $itoa.pos = ItoaBufferEnd
	writeI32ConstU(sb, ItoaBufferEnd)
	sb.WriteByte(OpLocalSet)
	writeU32LEB(sb, uint32(posIdx))
	// $itoa.neg = 0
	sb.WriteByte(OpI32Const)
	writeSLEB(sb, 0)
	sb.WriteByte(OpLocalSet)
	writeU32LEB(sb, uint32(negIdx))

	// if n < 0: neg = 1; n = -n (0 - n)
	sb.WriteByte(OpLocalGet)
	writeU32LEB(sb, uint32(nIdx))
	sb.WriteByte(OpI64Const)
	writeSLEB(sb, 0)
	sb.WriteByte(OpI64LtS)
	g.emitIfVoid(sb)
	sb.WriteByte(OpI32Const)
	writeSLEB(sb, 1)
	sb.WriteByte(OpLocalSet)
	writeU32LEB(sb, uint32(negIdx))
	sb.WriteByte(OpI64Const)
	writeSLEB(sb, 0)
	sb.WriteByte(OpLocalGet)
	writeU32LEB(sb, uint32(nIdx))
	sb.WriteByte(OpI64Sub)
	sb.WriteByte(OpLocalSet)
	writeU32LEB(sb, uint32(nIdx))
	g.emitEnd(sb)

	// if n == 0: 寫入 '0'；else: 迴圈提取 digits
	sb.WriteByte(OpLocalGet)
	writeU32LEB(sb, uint32(nIdx))
	sb.WriteByte(OpI64Eqz)
	g.emitIfVoid(sb)
	// pos -= 1
	sb.WriteByte(OpLocalGet)
	writeU32LEB(sb, uint32(posIdx))
	sb.WriteByte(OpI32Const)
	writeSLEB(sb, 1)
	sb.WriteByte(OpI32Sub)
	sb.WriteByte(OpLocalSet)
	writeU32LEB(sb, uint32(posIdx))
	// store '0' (48) at pos  [addr, val]
	sb.WriteByte(OpLocalGet)
	writeU32LEB(sb, uint32(posIdx))
	sb.WriteByte(OpI32Const)
	writeSLEB(sb, 48)
	g.emitI32Store8(sb)
	g.emitElse(sb)
	// block; loop
	g.emitBlock(sb)
	g.emitLoop(sb)
	// if n == 0, br 1 (跳出 block)
	sb.WriteByte(OpLocalGet)
	writeU32LEB(sb, uint32(nIdx))
	sb.WriteByte(OpI64Eqz)
	sb.WriteByte(OpBrIf)
	writeU32LEB(sb, 1)
	// pos -= 1
	sb.WriteByte(OpLocalGet)
	writeU32LEB(sb, uint32(posIdx))
	sb.WriteByte(OpI32Const)
	writeSLEB(sb, 1)
	sb.WriteByte(OpI32Sub)
	sb.WriteByte(OpLocalSet)
	writeU32LEB(sb, uint32(posIdx))
	// digit = (n % 10) + 48；store at pos  [addr, val]
	sb.WriteByte(OpLocalGet)
	writeU32LEB(sb, uint32(posIdx))
	sb.WriteByte(OpLocalGet)
	writeU32LEB(sb, uint32(nIdx))
	sb.WriteByte(OpI64Const)
	writeSLEB(sb, 10)
	sb.WriteByte(OpI64RemS)
	sb.WriteByte(OpI32WrapI64)
	sb.WriteByte(OpI32Const)
	writeSLEB(sb, 48)
	sb.WriteByte(OpI32Add)
	g.emitI32Store8(sb)
	// n = n / 10
	sb.WriteByte(OpLocalGet)
	writeU32LEB(sb, uint32(nIdx))
	sb.WriteByte(OpI64Const)
	writeSLEB(sb, 10)
	sb.WriteByte(OpI64DivS)
	sb.WriteByte(OpLocalSet)
	writeU32LEB(sb, uint32(nIdx))
	// br 0 (回到 loop)
	sb.WriteByte(OpBr)
	writeU32LEB(sb, 0)
	g.emitEnd(sb) // end loop
	g.emitEnd(sb) // end block
	g.emitEnd(sb) // end if

	// if neg: pos -= 1; store '-' (45) at pos
	sb.WriteByte(OpLocalGet)
	writeU32LEB(sb, uint32(negIdx))
	g.emitIfVoid(sb)
	sb.WriteByte(OpLocalGet)
	writeU32LEB(sb, uint32(posIdx))
	sb.WriteByte(OpI32Const)
	writeSLEB(sb, 1)
	sb.WriteByte(OpI32Sub)
	sb.WriteByte(OpLocalSet)
	writeU32LEB(sb, uint32(posIdx))
	sb.WriteByte(OpLocalGet)
	writeU32LEB(sb, uint32(posIdx))
	sb.WriteByte(OpI32Const)
	writeSLEB(sb, 45)
	g.emitI32Store8(sb)
	g.emitEnd(sb)

	// 推入 ptr = pos, len = ItoaBufferEnd - pos
	sb.WriteByte(OpLocalGet)
	writeU32LEB(sb, uint32(posIdx)) // ptr
	writeI32ConstU(sb, ItoaBufferEnd)
	sb.WriteByte(OpLocalGet)
	writeU32LEB(sb, uint32(posIdx))
	sb.WriteByte(OpI32Sub) // len
}

// ---- 型別轉換與常數輔助 ----

// emitCondition 發射條件表達式並轉為 i32（布林）。
func (g *Generator) emitCondition(sb *bytes.Buffer, expr parser.Expression) {
	t := g.emitExpr(sb, expr)
	if t == I64 {
		// i64 → i32 真值：n != 0
		sb.WriteByte(OpI64Const)
		writeSLEB(sb, 0)
		sb.WriteByte(OpI64Ne)
	}
	// I32：直接使用。F64 不屬 Task 7 條件範圍。
}

// emitToBool 將型別 t 的堆疊值轉為 i32 真值。
func (g *Generator) emitToBool(sb *bytes.Buffer, t ValType) {
	if t == I64 {
		sb.WriteByte(OpI64Const)
		writeSLEB(sb, 0)
		sb.WriteByte(OpI64Ne)
	}
}

// emitConvert 在 from 與 to 不符時插入轉換指令。
func (g *Generator) emitConvert(sb *bytes.Buffer, from, to ValType) {
	if from == to || from == Void || to == Void {
		return
	}
	switch {
	case from == I64 && to == I32:
		sb.WriteByte(OpI32WrapI64)
	case from == I32 && to == I64:
		sb.WriteByte(OpI64ExtendI32S)
	case from == F64 && to == F32:
		// f32.demote_f64 (0xB6)
		sb.WriteByte(0xB6)
	case from == F32 && to == F64:
		// f64.promote_f32 (0xBB)
		sb.WriteByte(0xBB)
	}
}

// emitIntConst 依型別發射整數常數。
func (g *Generator) emitIntConst(sb *bytes.Buffer, val int64, t ValType) {
	switch t {
	case I32:
		sb.WriteByte(OpI32Const)
		writeSLEB(sb, val)
	default:
		sb.WriteByte(OpI64Const)
		writeSLEB(sb, val)
	}
}

// emitFloatConst 依型別發射浮點常數。
func (g *Generator) emitFloatConst(sb *bytes.Buffer, val float64, t ValType) {
	switch t {
	case F32:
		sb.WriteByte(OpF32Const)
		f := math.Float32bits(float32(val))
		sb.Write([]byte{byte(f), byte(f >> 8), byte(f >> 16), byte(f >> 24)})
	default:
		g.emitF64Const(sb, val)
	}
}

// emitF64Const 發射 f64.const。
func (g *Generator) emitF64Const(sb *bytes.Buffer, val float64) {
	sb.WriteByte(OpF64Const)
	b := math.Float64bits(val)
	sb.Write([]byte{
		byte(b), byte(b >> 8), byte(b >> 16), byte(b >> 24),
		byte(b >> 32), byte(b >> 40), byte(b >> 48), byte(b >> 56),
	})
}

// inferType 推斷表達式的 ValType（用於無顯式型別的變數宣告）。
func (g *Generator) inferType(expr parser.Expression) ValType {
	switch e := expr.(type) {
	case *parser.IntegerLiteral, *parser.CharLiteral, *parser.NilLiteral:
		return I64
	case *parser.FloatLiteral:
		return F64
	case *parser.BooleanLiteral:
		return I32
	case *parser.StringLiteral:
		return I32 // 字串指標
	case *parser.Identifier:
		if t, ok := g.lookupLocalType(e.Value); ok {
			return t
		}
		return I64
	case *parser.InfixExpression:
		switch e.Operator {
		case "+", "-", "*", "/", "%":
			return I64
		case "<", ">", "<=", ">=", "==", "!=", "&&", "||":
			return I32
		}
		return I64
	case *parser.PrefixExpression:
		if e.Operator == "!" {
			return I32
		}
		return g.inferType(e.Right)
	case *parser.CallExpression:
		if spec, ok := g.rawCallSpec(e); ok {
			if spec.option {
				return I32
			}
			return spec.result
		}
		if ident, ok := e.Function.(*parser.Identifier); ok {
			if results, ok := g.funcResults[ident.Value]; ok && len(results) > 0 {
				return results[0]
			}
		}
		// 呼叫的結果型別必須與 emitMethodCall / emitModuleCall 完全一致，
		// 否則 emitLetStmt 會宣告一個 I64 local 卻收到 F64 值，整份模組
		// 在 WebAssembly 驗證階段就被拒絕（set_local to type F64 expected I64）。
		if de, ok := e.Function.(*parser.DotExpression); ok {
			// receiver.to-str() 回傳 str 描述符指標（I32），但 emitLetStmt
			// 會用 inferType 決定 local 型別。少了這條分支會宣告 I64 local
			// 卻寫入 I32 值，整份模組在驗證階段被拒絕
			// ("set_local to type I64 expected I32")。
			if de.Property == "to-str" || de.Property == "to_str" {
				return I32
			}
			// 模組限定呼叫：std/math.no 的 max/min/sqrt 回傳 f64；
			// number.max/min 是舊拼法，一併保留。
			if ident, ok := de.Receiver.(*parser.Identifier); ok {
				if _, isLocal := g.lookupLocal(ident.Value); !isLocal {
					if ident.Value == "math" || ident.Value == "number" {
						switch de.Property {
						case "max", "min", "sqrt":
							return F64
						}
					}
				}
			}
			// 方法形式 sqrt（std/number.no 的現行 API）：結果寬度跟著
			// receiver 走，f64.sqrt() → F64、i64.sqrt() → I64。
			if de.Property == "sqrt" && len(e.Arguments) == 0 {
				if g.inferType(de.Receiver) == F64 {
					return F64
				}
				return I64
			}
		}
		return I64
	case *parser.GroupedExpression:
		return g.inferType(e.Expression)
	case *parser.DotExpression:
		if _, ok := g.rawConstantExpr(e); ok {
			return I64
		}
		// 與 emitDotOrField 保持一致：先判斷 vec/str .len/.cap，再查 struct 欄位。
		// 若缺少此分支，struct 的 str/vec/struct 欄位會被誤推為 I64，
		// 導致 `n = u.name` 後 `print(n)` 時 local.tee 期望 I32 卻收到 I64
		// 而觸發 CompileError。
		if ident, ok := e.Receiver.(*parser.Identifier); ok {
			kind := g.localKind(ident.Value)
			if kind == KindVec || kind == KindArr || kind == KindStr {
				switch e.Property {
				case "len", "cap":
					return I32
				}
			}
		}
		// struct 欄位：查欄位佈局
		var structName string
		if ident, ok := e.Receiver.(*parser.Identifier); ok {
			if smap, ok := g.localStructTypeMap[g.currentFunc]; ok {
				structName = smap[ident.Value]
			}
		}
		if layout, ok := g.structDefs[structName]; ok {
			for i := range layout.Fields {
				if layout.Fields[i].Name == e.Property {
					return layout.Fields[i].Type
				}
			}
		}
		return I64
	}
	return I64
}

// boolToInt64 將 bool 轉為 int64（true=1, false=0）。
func boolToInt64(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// _ 確保 bytes 套件被使用（writeU32LEB/writeSLEB 接收 *bytes.Buffer）。
var _ = bytes.NewBuffer
