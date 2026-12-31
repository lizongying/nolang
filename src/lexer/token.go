package lexer

import "fmt"

type TokenType int

const (
	ILLEGAL TokenType = iota
	EOF
	NEWLINE
	COMMENT
	IDENT
	INT
	FLOAT
	STRING
	CHAR  // "x" — double-quoted single Unicode character (rune)
	REGEX // /pattern/flags — regex literal (JS-style, context-sensitive)
	TRUE
	FALSE
	NIL

	// 关键字
	IF
	ELIF
	ELSE
	RETURN
	FOR
	IN
	BREAK
	CONTINUE
	SUPER
	SELF
	IT
	USE
	LABEL       // #1, #2 ... only when followed by digits, used as a loop/conditional label
	HASH_LBRACE // #{ ... annotation directive

	AS
	CHAN
	PTR
	SWITCH
	CASE
	DEFAULT
	MATCH
	MAP
	RUN // 保留占位（数值锚点，勿删）：`run` 关键字已移除，此常量不再由 lexer 产出
	AWY // 协程组块关键字：`awy { r1 = co worker(1) }`
	CO  // `co` — 协程组内 colorless async spawn: `r1 = co worker(1)`

	// 运算符
	ASSIGN         // =
	ADD            // +
	SUB            // -
	MUL            // *
	QUO            // /
	MOD            // %
	EQUALS         // ==
	NOT_EQUALS     // !=
	LESS           // <
	LESS_EQUALS    // <=
	GREATER        // >
	GREATER_EQUALS // >=
	LAND           // &&
	LOR            // ||
	INC            // ++
	DEC            // --

	NOT     // !
	XOR     // ^
	SHL     // <<
	SHR     // >>
	ARROW   // <-
	RARROW  // ->
	AND     // &
	OR      // |
	AND_NOT // &^

	STAR_STAR // ** — used as `break` shorthand (only at statement start)
	BANG_BANG // !! — used as `true` (expression)

	ELLIPSIS  // ..
	ELLIPSIS3 // ... — 佔位陳述（no-op），只允許獨佔一行

	ADD_ASSIGN // +=
	SUB_ASSIGN // -=
	MUL_ASSIGN // *=
	QUO_ASSIGN // /=
	MOD_ASSIGN // %=

	AND_ASSIGN      // &=
	OR_ASSIGN       // |=
	XOR_ASSIGN      // ^=
	SHL_ASSIGN      // <<=
	SHR_ASSIGN      // >>=
	AND_NOT_ASSIGN  // &^=
	QUESTION_ASSIGN // ?=

	LPAREN     // (
	RPAREN     // )
	LBRACE     // {
	RBRACE     // }
	LBRACKET   // [
	RBRACKET   // ]
	COMMA      // ,
	SEMICOLON  // ;
	COLON      // :
	DOT        // .
	UNDERSCORE // _
	AT         // @
	QUESTION   // ?
	TILDE      // ~

	// PR —— 占位常量，lexer **不产出**（`pr` 是语句位置的上下文关键字，
	// 见 keyword() 里 "co" 之后那段说明）。
	//
	// 为什么保留而不删：与 RUN 同一个理由（iota 数值锚点）。真要删，就得
	// 同步改自举 tok.no 的硬编码编号并重跑 L1 差分，成本远大于收益。
	//
	// 2026-12-10：常量名随语言关键字由 `ac` 改 `pr`（`ac` 时代它叫 AC）。
	// 名字只是锚点的标签，编号不变；自举侧 `tok.no` 的 `PR = 93` 同此意。
	PR

	// QUESTION_QUESTION (`??`) 追加在锚点之后，避免挪动 iota 编号影响自举 tok.no。
	QUESTION_QUESTION // ??

	// SELECT —— 占位常量，lexer **不产出**（`select` 关键字已移除，现在是
	// 普通标识符；多通道 select 直接写 `i <- c1 | c2: { ... }` 或
	// `<- c1 | c2: { ... }`）。
	//
	// 为什么保留而不删：与 RUN / PR 同一个理由（iota 数值锚点）。真要删，就得
	// 同步改自举 tok.no 的硬编码编号并重跑 L1 差分，成本远大于收益。
	SELECT // 已移除的关键字，仅作锚点
)

func (t TokenType) String() string {
	if name, ok := tokenNames[t]; ok {
		return name
	}
	return fmt.Sprintf("UNKNOWN(%d)", t)
}

var tokenNames = map[TokenType]string{
	ILLEGAL:        "ILLEGAL",
	EOF:            "EOF",
	NEWLINE:        "NEWLINE",
	COMMENT:        "COMMENT",
	IDENT:          "IDENT",
	INT:            "INT",
	FLOAT:          "FLOAT",
	STRING:         "STRING",
	CHAR:           "CHAR",
	REGEX:          "REGEX",
	TRUE:           "TRUE",
	FALSE:          "FALSE",
	NIL:            "NIL",
	IF:             "IF",
	ELSE:           "ELSE",
	ELIF:           "ELIF",
	RETURN:         "RETURN",
	FOR:            "FOR",
	BREAK:          "BREAK",
	CONTINUE:       "CONTINUE",
	UNDERSCORE:     "UNDERSCORE",
	SUPER:          "SUPER",
	SELF:           "SELF",
	IT:             "IT",
	USE:            "USE(#)",
	LABEL:          "LABEL(#N)",
	HASH_LBRACE:    "HASH_LBRACE(#{)",
	IN:             "IN",
	AS:             "AS",
	CHAN:           "CHAN",
	PTR:            "PTR",
	SWITCH:         "SWITCH",
	CASE:           "CASE",
	DEFAULT:        "DEFAULT",
	MATCH:          "MATCH",
	MAP:            "MAP",
	ASSIGN:         "ASSIGN(=)",
	ADD:            "ADD(+)",
	SUB:            "SUB(-)",
	MUL:            "MUL(*)",
	QUO:            "QUO(/)",
	MOD:            "MOD(%)",
	EQUALS:         "EQUALS(==)",
	NOT_EQUALS:     "NOT_EQUALS(!=)",
	LESS:           "LESS(<)",
	LESS_EQUALS:    "LESS_EQUALS(<=)",
	GREATER:        "GREATER(>)",
	GREATER_EQUALS: "GREATER_EQUALS(>=)",
	LAND:           "LAND(&&)",
	LOR:            "LOR(||)",
	AND:            "AND(&)",
	OR:             "OR(|)",
	NOT:            "NOT(!)",
	INC:            "INC(++)",
	DEC:            "DEC(--)",
	LPAREN:         "LPAREN(()",
	RPAREN:         "RPAREN())",
	LBRACE:         "LBRACE({)",
	RBRACE:         "RBRACE(})",
	LBRACKET:       "LBRACKET([)",
	RBRACKET:       "RBRACKET(])",
	COMMA:          "COMMA(,)",
	SEMICOLON:      "SEMICOLON(;)",
	COLON:          "COLON(:)",
	DOT:            "DOT(.)",
	AT:             "AT(@)",
	QUESTION:       "QUESTION(?)",
	XOR:            "XOR(^)",
	SHL:            "SHL(<<)",
	SHR:            "SHR(>>)",
	ARROW:          "ARROW(<-)",
	RARROW:         "RARROW(->)",
	AND_NOT:        "AND_NOT(&^)",
	STAR_STAR:      "STAR_STAR(**)",
	BANG_BANG:      "BANG_BANG(!!)",
	ELLIPSIS:       "ELLIPSIS(..)",
	ELLIPSIS3:      "ELLIPSIS3(...)",

	ADD_ASSIGN:        "ADD_ASSIGN(+=)",
	SUB_ASSIGN:        "SUB_ASSIGN(-=)",
	MUL_ASSIGN:        "MUL_ASSIGN(*=)",
	QUO_ASSIGN:        "QUO_ASSIGN(/=)",
	MOD_ASSIGN:        "MOD_ASSIGN(%=)",
	AND_ASSIGN:        "AND_ASSIGN(&=)",
	OR_ASSIGN:         "OR_ASSIGN(|=)",
	XOR_ASSIGN:        "XOR_ASSIGN(^=)",
	SHL_ASSIGN:        "SHL_ASSIGN(<<=)",
	SHR_ASSIGN:        "SHR_ASSIGN(>>=)",
	AND_NOT_ASSIGN:    "AND_NOT_ASSIGN(&^=)",
	QUESTION_ASSIGN:   "QUESTION_ASSIGN(?=)",
	TILDE:             "TILDE(~)",
	RUN:               "RUN", // 保留占位（数值锚点）；run 关键字已移除，永不产出
	AWY:               "AWY",
	CO:                "CO",
	PR:                "PR",
	QUESTION_QUESTION: "QUESTION_QUESTION(??)",
	SELECT:            "SELECT(select)",
}

// lookupKeyword 以 switch 實現關鍵字查找，替代原 map[string]TokenType。
// Go 編譯器會將 string switch 優化為比較鏈/跳表，避免 map 哈希開銷。
// 對每個識別字末尾查詢而言，switch 比 map 快約 2-3x（無哈希計算與 bucket 查找）。
// 返回 0 (ILLEGAL) 表示不是關鍵字，調用端應當作 IDENT 處理。
func lookupKeyword(s string) TokenType {
	switch s {
	case "if":
		return IF
	case "elif":
		return ELIF
	case "else":
		return ELSE
	case "switch":
		return SWITCH
	case "case":
		return CASE
	case "default":
		return DEFAULT
	case "match":
		return MATCH
	case "for":
		return FOR
	case "while":
		return FOR
	case "in":
		return IN
	case "return":
		return RETURN
	case "rtn":
		return RETURN // rtn — return 別名關鍵字（拼寫保留於 Literal）
	case "break":
		return BREAK
	case "brk":
		return BREAK // brk — break 別名關鍵字
	case "continue":
		return CONTINUE
	case "ctn":
		return CONTINUE // ctn — continue 別名關鍵字
	case "true":
		return TRUE
	case "false":
		return FALSE
	case "nil":
		return NIL
	case "as":
		return AS
	case "ptr":
		return PTR
	case "chan":
		return CHAN
	case "use":
		return USE
	// `run` 关键字已移除（2026-11-17）：run 现在是普通标识符。
	// 注意：RUN token 常量保留作数值锚点（不删）——删它会让 iota 后续
	// 90+ token 数值连锁平移，破坏自举 tok.no 的硬编码编号与 L1 差分。
	case "awy":
		return AWY
	case "co":
		return CO
	// `select` 关键字已移除（2026-12-31）：select 现在是普通标识符。
	// 注意：SELECT token 常量保留作数值锚点（不删）。
		// 🔴 `pr` 刻意**不**在这里当关键字：std 与 tests 里已有大量名为 `pr`
		// 的局部变量（`pr = ...`、`pr.to-str()`），把 `pr` 变成词法关键字会让
		// 它们全部编译失败（实测 `no fmt` 的 roundtrip 语料 5 个文件直接坏掉）。
		// 它是**语句位置的上下文关键字**：parser 只在「语句开头、`pr` 后紧跟
		// 调用/块形状」时按进程 spawn 解析（见 stmt.go 的 isProcessSpawnStart），
		// 其余位置仍是普通 IDENT。这与 `match` 作为变量名的先例是同一条规则。
	}
	return 0
}

// Position represents a source position (line:col, 1-based).
type Position struct {
	Line   int
	Column int
}

type Token struct {
	Type    TokenType
	Literal string
	Raw     string // 原始源碼文字（含轉義序列），僅 STRING/CHAR 使用
	Marker  string // 註釋起始符：'//' 或 ';'（僅 COMMENT token 使用）
	ErrMsg  string // 詞法錯誤訊息（僅 ILLEGAL token 使用，由 parser 報告）
	Line    int
	Column  int
}

func (t Token) String() string {
	return fmt.Sprintf("Token{Type: %s, Literal: %q, Line: %d, Column: %d}", tokenNames[t.Type], t.Literal, t.Line, t.Column)
}
