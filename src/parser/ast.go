package parser

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/lizongying/nolang/lexer"
)

// ---- Node interface ----

type Node interface {
	Pos() lexer.Position
	EndPos() lexer.Position
}

type Statement interface {
	Node
	statementNode()
}

type Expression interface {
	Node
	expressionNode()
}

// ---- Type interface ----

type Type interface {
	Node
	String() string
	typeNode()
}

type NamedType struct {
	Token lexer.Token
	Value string
	// IsInferred 標記此型別由 parser 推斷（非源碼顯式標注）。
	// formatter 直接讀取此欄位，避免依賴 token 位置相等啟發式。
	IsInferred bool
}

func (nt *NamedType) typeNode()              {}
func (nt *NamedType) Pos() lexer.Position    { return posFromToken(nt.Token) }
func (nt *NamedType) EndPos() lexer.Position { return posFromToken(nt.Token) }
func (nt *NamedType) String() string         { return nt.Value }

type ArrayType struct {
	Token lexer.Token // [
	Size  Expression
	Elem  Type
	// IsInferred 標記此型別由 parser 推斷（非源碼顯式標注）。
	IsInferred bool
}

func (at *ArrayType) typeNode()              {}
func (at *ArrayType) Pos() lexer.Position    { return posFromToken(at.Token) }
func (at *ArrayType) EndPos() lexer.Position { return at.Elem.EndPos() }
func (at *ArrayType) String() string {
	if at.Size != nil {
		switch s := at.Size.(type) {
		case *IntegerLiteral:
			return fmt.Sprintf("[%d]%s", s.Value, at.Elem.String())
		case *Identifier:
			return "[" + s.Value + "]" + at.Elem.String()
		default:
			return "[" + exprToString(s) + "]" + at.Elem.String()
		}
	}
	return "[?]" + at.Elem.String()
}

// exprToString renders an expression back to (roughly) its source form.
//
// It exists for diagnostics that must echo the user's own code — e.g. the
// `a += 1` deprecation error suggests the concrete rewrite
// `a + 1: { ok -> a = it, -> }`, so the RHS has to survive the round trip.
// Unknown nodes render through their String() method and, failing even that,
// as a readable type placeholder — never Go's `%v` struct dump, which would
// leak `&{Token{...} 0x14000…}` into user-facing text.
// ExprToString 是 exprToString 的導出包裝：checker / build 的診斷文案需要還原
// 使用者寫的原始碼片段（例如 idxwrite 要印出 `a[1] = 2`），但它們在 parser 包外。
func ExprToString(e Expression) string { return exprToString(e) }

func exprToString(e Expression) string {
	if e == nil {
		return "?"
	}
	switch ex := e.(type) {
	case *IntegerLiteral:
		return strconv.FormatInt(ex.Value, 10)
	case *FloatLiteral:
		if ex.Raw != "" {
			return ex.Raw
		}
		return strconv.FormatFloat(ex.Value, 'g', -1, 64)
	case *Identifier:
		return ex.Value
	case *StringLiteral:
		if ex.Raw != "" {
			return ex.Raw
		}
		return "'" + ex.Value + "'"
	case *CharLiteral:
		if ex.Raw != "" {
			return ex.Raw
		}
		return `"` + ex.Value + `"`
	case *BooleanLiteral:
		if ex.Value {
			return "true"
		}
		return "false"
	case *NilLiteral:
		return "nil"
	case *InfixExpression:
		// Constant fold integer expressions for display: 160+16 → 176
		if isInt, val := evalConstIntExpr(ex); isInt {
			return strconv.FormatInt(val, 10)
		}
		return exprToString(ex.Left) + " " + ex.Operator + " " + exprToString(ex.Right)
	case *PrefixExpression:
		return ex.Operator + exprToString(ex.Right)
	case *GroupedExpression:
		return "(" + exprToString(ex.Expression) + ")"
	case *CallExpression:
		return exprToString(ex.Function) +
			exprListToString(ex.GenericArgs, "<", ">", false) +
			exprListToString(ex.Arguments, "(", ")", true)
	case *DotExpression:
		return exprToString(ex.Receiver) + "." + ex.Property
	case *IndexExpression:
		return exprToString(ex.Left) + "[" + exprToString(ex.Index) + "]"
	case *SliceExpression:
		if se := ex.Range; se != nil {
			l, r := "[", "]"
			if !se.LeftInc {
				l = "("
			}
			if !se.RightInc {
				r = ")"
			}
			return exprToString(ex.Left) + l + exprToString(se.Start) + ".." + exprToString(se.End) + r
		}
		return exprToString(ex.Left) + "[..]"
	case *RangeExpression:
		l, r := "[", "]"
		if !ex.LeftInc {
			l = "("
		}
		if !ex.RightInc {
			r = ")"
		}
		return l + exprToString(ex.Start) + ".." + exprToString(ex.End) + r
	case *ConditionalExpression:
		return exprToString(ex.Condition) + " ? " +
			exprToString(ex.Consequence) + " : " + exprToString(ex.Alternative)
	case *CoalesceExpression:
		return exprToString(ex.Left) + " " + ex.Operator + " " + exprToString(ex.Right)
	case *RegexLiteral:
		return "/" + ex.Pattern + "/" + ex.Flags
	case *CoExpression:
		return "co " + exprToString(ex.Call)
	case *ArrayLiteral:
		return exprListToString(ex.Elements, "[", "]", true)
	case *SliceLiteral:
		return exprListToString(ex.Elements, "[", "]", true)
	case *UnwrapAssignStatement:
		return ex.String()
	case *SurfaceMatch:
		// 值位 match（`expr: { … }`）沒有單行等價寫法。沒有這支會落到 default
		// 印出 Go 型別名（`<*parser.SurfaceMatch>`），被 checker 的 idxwrite 等
		// 診斷原樣吐給用戶。印主語 + 省略號至少指出「這裡是一段 match」。
		return exprToString(ex.Matched) + ": { … }"
	default:
		if s, ok := e.(interface{ String() string }); ok {
			return s.String()
		}
		return fmt.Sprintf("<%T>", e)
	}
}

// exprListToString renders a comma-separated list wrapped in the given
// delimiters. An empty list prints nothing unless always is set — call
// arguments do need their parens (`f()`), generic arguments do not (`f` not
// `f<>`).
func exprListToString(list []Expression, open, close string, always bool) string {
	if len(list) == 0 && !always {
		return ""
	}
	var sb strings.Builder
	sb.WriteString(open)
	for i, a := range list {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString(exprToString(a))
	}
	sb.WriteString(close)
	return sb.String()
}

// evalConstIntExpr evaluates a constant integer InfixExpression (e.g., 160+16).
// Returns (true, result) if both sides are integer literals with a supported operator.
func evalConstIntExpr(e *InfixExpression) (bool, int64) {
	leftVal, okLeft := e.Left.(*IntegerLiteral)
	rightVal, okRight := e.Right.(*IntegerLiteral)
	if !okLeft || !okRight {
		return false, 0
	}
	switch e.Operator {
	case "+":
		return true, leftVal.Value + rightVal.Value
	case "-":
		return true, leftVal.Value - rightVal.Value
	case "*":
		return true, leftVal.Value * rightVal.Value
	case "/":
		if rightVal.Value != 0 {
			return true, leftVal.Value / rightVal.Value
		}
	}
	return false, 0
}

type SliceType struct {
	Token lexer.Token // [
	Elem  Type
	// IsInferred 標記此型別由 parser 推斷（非源碼顯式標注）。
	IsInferred bool
}

func (st *SliceType) typeNode()              {}
func (st *SliceType) Pos() lexer.Position    { return posFromToken(st.Token) }
func (st *SliceType) EndPos() lexer.Position { return st.Elem.EndPos() }
func (st *SliceType) String() string         { return "[]" + st.Elem.String() }

// ChanType represents `chan[T]` — a channel carrying T.
//
// The handle is an opaque 8-byte pointer to a heap control block (RC'd, so
// copies share the channel); T only determines the element stride and the
// payload type of the three-state value a receive produces (`?T`).
type ChanType struct {
	Token lexer.Token // the `chan` token
	Elem  Type        // payload type
	// IsInferred 標記此型別由 parser 推斷（非源碼顯式標注），與其它容器的
	// 同名欄位對稱：formatter 據此不渲染，冗餘標註檢查據此跳過。
	IsInferred bool
}

func (ct *ChanType) typeNode()              {}
func (ct *ChanType) Pos() lexer.Position    { return posFromToken(ct.Token) }
func (ct *ChanType) EndPos() lexer.Position { return ct.Elem.EndPos() }
func (ct *ChanType) String() string         { return "chan[" + ct.Elem.String() + "]" }

// MapType represents a map type: [K]V where K is the key type and V is the value type.
// Syntax: m [str]i64 declares a map with str keys and i64 values.
// Distinct from ArrayType [N]T where N is a size; here the bracket content is a type.
type MapType struct {
	Token lexer.Token // [
	Key   Type
	Value Type
	// IsInferred 標記此 map 型別由 parser 從右值推斷而來（如 `m = make-map()`
	// 由呼叫回傳型別合成），而非源碼顯式標注。與 NamedType/SliceType/ArrayType
	// 的 IsInferred 對稱：formatter 據此不渲染，冗餘標註檢查據此跳過。
	IsInferred bool
}

func (mt *MapType) typeNode()              {}
func (mt *MapType) Pos() lexer.Position    { return posFromToken(mt.Token) }
func (mt *MapType) EndPos() lexer.Position { return mt.Value.EndPos() }
func (mt *MapType) String() string {
	return "[" + mt.Key.String() + "]" + mt.Value.String()
}

// LLVMName returns the LLVM struct name for this map type, e.g. "hashmap-str-i64".
// Used by codegen to derive %hashmap-K-V struct names; distinct from String()
// which returns the spec-mandated [K]V form (ambiguous with [N]T arrays).
func (mt *MapType) LLVMName() string {
	return "hashmap-" + mt.Key.String() + "-" + SanitizeLLVMTypeName(mt.Value.String())
}

// SanitizeLLVMTypeName replaces characters that are invalid in LLVM type names.
// e.g. "[]str" → "slice_str", "[3]i64" → "arr3_i64"
func SanitizeLLVMTypeName(s string) string {
	s = strings.ReplaceAll(s, "[]", "slice_")
	// Handle remaining [N] patterns
	if idx := strings.Index(s, "["); idx >= 0 {
		end := strings.Index(s[idx:], "]")
		if end > 0 {
			inner := s[idx+1 : idx+end]
			s = s[:idx] + "arr" + inner + "_" + s[idx+end+1:]
		}
	}
	return s
}

// MapPair represents a single key:value pair in a map literal.
type MapPair struct {
	Token lexer.Token // the key's first token (or colon token)
	Key   Expression
	Value Expression
}

func (mp *MapPair) Pos() lexer.Position    { return mp.Key.Pos() }
func (mp *MapPair) EndPos() lexer.Position { return mp.Value.EndPos() }
func (mp *MapPair) String() string {
	return exprToString(mp.Key) + ":" + exprToString(mp.Value)
}

// FunctionType represents a function type: (params) (results)?
// Syntax: cb ()() or cb ()(i64) or cb (n i64)(r i64)
// Both Params and Results use the same Parameter struct as function definitions.
// Name-less entries (e.g. (i64) for a single i64 param without a name) are
// represented with an empty Name field.
// String() keeps the internal "fn(...)" marker prefix so codegen / transpiler
// can identify function-type variables via HasPrefix(t, "fn(").
type FunctionType struct {
	Token   lexer.Token // the opening '(' token
	Params  []*Parameter
	Results []*Parameter
}

func (ft *FunctionType) typeNode()           {}
func (ft *FunctionType) Pos() lexer.Position { return posFromToken(ft.Token) }
func (ft *FunctionType) EndPos() lexer.Position {
	if len(ft.Results) > 0 {
		return ft.Results[len(ft.Results)-1].EndPos()
	}
	if len(ft.Params) > 0 {
		return ft.Params[len(ft.Params)-1].EndPos()
	}
	return posFromToken(ft.Token)
}

// CFuncType represents a C ABI function-pointer parameter in a `#{c}` extern
// declaration: `fn(*byte, **byte, i32) ()`, or `fn!(i32) ()` for a
// signal-safe callback. Its String() carries an internal `c-fn:` marker so
// HIR/MIR/codegen can distinguish it from Nolang's by-reference `KindFunc`
// function values without changing HIR's versioned node shape.
type CFuncType struct {
	Token      lexer.Token
	Params     []*Parameter
	Results    []*Parameter
	SignalSafe bool
}

func (ct *CFuncType) typeNode()           {}
func (ct *CFuncType) Pos() lexer.Position { return posFromToken(ct.Token) }
func (ct *CFuncType) EndPos() lexer.Position {
	ft := &FunctionType{Token: ct.Token, Params: ct.Params, Results: ct.Results}
	return ft.EndPos()
}
func (ct *CFuncType) String() string {
	ft := &FunctionType{Token: ct.Token, Params: ct.Params, Results: ct.Results}
	prefix := "c-fn:"
	if ct.SignalSafe {
		prefix = "c-fn!:"
	}
	return prefix + ft.String()
}

func (ft *FunctionType) String() string {
	var sb strings.Builder
	sb.WriteString("fn(")
	for i, p := range ft.Params {
		if i > 0 {
			sb.WriteString(",")
		}
		sb.WriteString(p.Type.String())
	}
	sb.WriteString(")")
	if len(ft.Results) > 0 {
		sb.WriteString("(")
		for i, r := range ft.Results {
			if i > 0 {
				sb.WriteString(",")
			}
			sb.WriteString(r.Type.String())
		}
		sb.WriteString(")")
	}
	return sb.String()
}

// ---- Helper ----

func posFromToken(t lexer.Token) lexer.Position {
	return lexer.Position{Line: t.Line, Column: t.Column}
}

// Convenience Type variables for use in builtin definitions.
var (
	TypeByte = &NamedType{Value: "byte"}
	TypeBool = &NamedType{Value: "bool"}
	// TypeNo is the uninhabited type. It is only legal as an option payload
	// (`?no`), never as a value/param/result type; builtin registrations use it
	// to declare error-channel results (nil = success, err(...) = failure).
	TypeNo   = &NamedType{Value: "no"}
	TypeChar = &NamedType{Value: "char"}
	TypeStr  = &NamedType{Value: "str"}
	TypeTxt  = &NamedType{Value: "txt"}
	TypeI8   = &NamedType{Value: "i8"}
	TypeI16  = &NamedType{Value: "i16"}
	TypeI32  = &NamedType{Value: "i32"}
	TypeI64  = &NamedType{Value: "i64"}
	TypeI128 = &NamedType{Value: "i128"}
	TypeU8   = &NamedType{Value: "u8"}
	TypeU16  = &NamedType{Value: "u16"}
	TypeU32  = &NamedType{Value: "u32"}
	TypeU64  = &NamedType{Value: "u64"}
	TypeU128 = &NamedType{Value: "u128"}
	TypeF32  = &NamedType{Value: "f32"}
	TypeF64  = &NamedType{Value: "f64"}
	TypeInt  = TypeI64
	// TypeFd is the file descriptor newtype (underlying i64), defined in std/fs.no.
	// Used by fd-related builtins (open-read/open-write/open-file/read/write/close/net-*/unix-*)
	// to enforce newtype semantics: fd ≠ i64 in the type system.
	TypeFd = &NamedType{Value: "fd"}
)

func typeString(n Node) string {
	switch n := n.(type) {
	case *Identifier:
		return n.Value
	case *NamedType:
		return n.Value
	case *ArrayType:
		return n.String()
	case *SliceType:
		return n.String()
	case *MapType:
		return n.String()
	case *NullableType:
		return "?" + typeString(n.Type)
	case *ChanType:
		return n.String()
	case *PointerType:
		return "*" + typeString(n.Type)
	case *ViewType:
		return "&" + typeString(n.Type)
	case *FunctionType:
		return n.String()
	case *CFuncType:
		return n.String()
	default:
		return fmt.Sprintf("%T", n)
	}
}

// ---- Comment model ----

type CommentKind int

const (
	NormalComment CommentKind = iota
	DocComment
)

// Comment represents a single comment line.
type Comment struct {
	Pos  lexer.Position
	End  lexer.Position
	Kind CommentKind
	Text string // content without marker prefix (e.g. without '//' or ';')
	// Marker is the comment start symbol: "//" or ";". Empty means "//" (default).
	Marker string
}

// CommentGroup represents a sequence of consecutive comment lines.
type CommentGroup struct {
	List  []*Comment
	Start lexer.Position // position of first comment
	End   lexer.Position // position of last comment
}

// AnnotatedNode 是「可攜帶 `#{...}` 註解條目」的節點共享的存儲與訪問器。
//
// 🔴 語法即真相：註解是源碼的一部分，條目住在**節點**上，不再有並行的
// side-table 作為第二份存儲。舊的 `SemanticContext.anns`（`AnnTable`）已整條
// 刪除 —— 它曾導致三類問題：
//   - 尾隨註解（`x = v[5] #{index-out=zero}`）只進表、不落節點，於是
//     「從 AST 重建註解」根本不可能；
//   - 表的鍵是節點指針，`CloneProgram` / 模組合併必須手工 `Clone(remap)` /
//     `Merge`，漏一處就靜默丟註解（`OverflowMode` 當年就是為此被迫另存節點欄位）；
//   - 跨進程必須靠 occurrence 編號編碼，多出一整條序列化通道。
//
// 嵌入本型別的節點：`CommentedNode`（覆蓋全部 statement）、`StructField`、
// `EnumValue`、`TaggedEnumVariant`、`AssignExpression`、`SurfaceMatch`。
//
// `MatchArm` **刻意不嵌**：match 臂上的 `#{...}` 在解析期就被複製到臂體陳述上
// （臂體是 `*BlockStatement`，已由 `CommentedNode` 攜帶），故臂節點自身不需要
// 第二份存儲。全語料門禁 `TestAnnotationsLiveOnAST` 釘住這一點——若哪天真有條目
// 落在臂上，該門禁會紅。
type AnnotatedNode struct {
	// Annotations 是掛在本節點上的 `#{...}` 條目（覆蓋語義，整批替換）。
	// 空/ nil 表示本節點沒有註解。
	Annotations []*AnnotationEntry
}

// GetAnnotations 返回本節點的註解條目（nil receiver 安全）。
func (a *AnnotatedNode) GetAnnotations() []*AnnotationEntry {
	if a == nil {
		return nil
	}
	return a.Annotations
}

// SetAnnotations 整批替換本節點的註解條目（nil receiver 安全）。
//
// ⚠️ 覆蓋語義是被依賴的：lowering 的 `moveOverflowAnnotations` 類改寫會把
// 外層陳述的註解搬去內層，若變成追加就會重複觸發溢位處理。
func (a *AnnotatedNode) SetAnnotations(ents []*AnnotationEntry) {
	if a == nil {
		return
	}
	a.Annotations = ents
}

// CommentedNode is embedded in all statement types that can have comments.
//
// 曾經還有兩個欄位在這裡：SourceFile / ModuleOwner。它們在合併後由整程式
// 裝配 pass 就地寫入（違反 §1.4「ParseProgram 返回後不寫任何 AST 節點欄位」），
// S5 已搬進 Program.Sem side-table：SemanticContext.SourceFileOf /
// SetSourceFileOf / ModuleOwnerOf / SetModuleOwnerOf /
// SetSourceFileDeep（parser/resolver.go）。
type CommentedNode struct {
	Doc     *CommentGroup // standalone line(s) above the node
	Comment *CommentGroup // inline comment on the same line
	// 註解條目隨節點走（見 AnnotatedNode）。全部 statement 都嵌本型別，
	// 故 `#{...}` 對 statement 而言天然是語法的一部分。
	AnnotatedNode
}

func (cn *CommentedNode) GetDoc() *CommentGroup     { return cn.Doc }
func (cn *CommentedNode) GetComment() *CommentGroup { return cn.Comment }
func (cn *CommentedNode) SetDoc(d *CommentGroup)    { cn.Doc = d }

// ---- Program ----
//
// Program.Errors is the post-ParseProgram error channel, the counterpart of
// Warnings. Parser.diags cannot serve here: the *Parser is discarded when
// ParseProgram returns, so a diagnostic produced by any LATER stage has nowhere
// to go. Today the only writer is ASTToHIRWithMap, which folds in the ERRORS
// emitted by H0-side desugaring (desugarSurfaceMatch → buildMatchDesugar).
// Without this they were silently dropped.
//
// Measured, not hypothetical: `s = 'abc'` plus `k str = s: { ok -> err -> 'e'
// nil -> 'f' }` makes buildMatchDesugar emit "empty match arm cannot determine
// a value". On the shipped path (lowering inside ParseProgram) that error
// reaches p.Errors() and the build fails. On the target path
// (ParseProgram(SkipLowering) → ASTToHIR) it landed in an unread
// hirConv.h0Diags slice: p.Errors() empty, prog.Warnings empty, HIR produced
// anyway. Same code, same input, one path reports and the other does not —
// which is precisely the failure class this migration exists to remove
// (src/parser/dump/h0_diag_test.go).
//
// Severity is preserved rather than laundered into Warnings: an error must fail
// the build, a warning must not, and folding errors into Warnings would have
// made a broken program compile.
//
// Nothing else writes this field, so it is safe to read after any ASTToHIR*
// call. A caller that lowers the same *Program twice would see duplicates,
// exactly as it already does for Warnings; no shipped path does that (build
// lowers the main program once, at build/transpiler.go's ASTToHIRWithMap call).

type Program struct {
	Statements []Statement

	// SourcePath / ModulePath 是掛在模組上的兩個**隱式註解**（身份中繼資料）：
	// 打包端注入，不是使用者寫在 .no 裡的 #{...} 註解，也不是編譯器對原始碼
	// 的推導結論——因此不違反 CachedProgram「只含語法」的約束（它仍只有 Prog
	// 一個欄位，這兩個欄位屬於 Program 自己）。
	//
	//   - SourcePath：這棵 AST 的實際來源路徑。std 是 embed 路徑 "std/math.no"；
	//     -ast.zip 是包內相對檔名 "remote.no" / "deep/util.no"。
	//   - ModulePath：這棵 AST 的模組路徑。std 為 "std/math.no"；-ast.zip 為
	//     包內模組路徑 ""（入口）、"remote"、"deep/util"。
	//
	// 兩者隨 CachedProgram 的 gob 一起序列化，讓分發容器（std-ast.bin 的
	// Mods [][]byte、-ast.zip 的 mods.gob）不必再各自帶一層 path → payload 的
	// key：路徑跟著 AST 走，容器只裝 []byte。
	//
	// 不進 Sem（Sem 不入 gob）；不影響 walkProgramNodes（它只從 Statements 起走）。
	SourcePath string
	ModulePath string

	// ModuleNative 記錄檔案頭 `#{native}` 模組級註解：它是模組使用原生能力
	// （`#{c}` 等 FFI 宣告、`*T` 原生指標、`&T` 視圖、`&x` 取址）的必備開關。
	// 與 Doc 一樣屬於 Program 自身，不進 Sem；隨 CachedProgram 的 gob 序列化，
	// 讓跨模組合併(checker/build)都能看到每個模組各自的原生開關。
	ModuleNative     bool
	ModuleNativeLine int

	// Doc 是**模組層**文檔註解：檔案開頭那段以「無點 doc 錨點」收尾的 `;` 註解
	// （如 `; [arr](#arr)`），整段（含錨點那一行）掛在這裡，**不**併進首個宣告的
	// Doc。錨點是「模組名」而非「模組名.成員」——後者屬於成員（函式/方法）的 Doc，
	// 兩者靠有無 `.` 區分，故同一份原始碼裡兩種註解可以同時存在且互不干擾。
	//
	// 為什麼要獨立成欄位：parser 的註解緩衝不分空行，檔案頭的說明段原本會被
	// collectDocComments 整段併進第一個宣告的 Doc——於是「這個模組是什麼」與
	// 「這個函式做什麼」混成一團，取模組說明沒有任何可靠入口（fmt 只知道它屬於
	// 某個函式）。掛到 Program 之後，模組說明有唯一歸屬，檢索端（i18n 的
	// docscan、LSP、文檔生成）可以只按錨點 `#<模組名>` 取用。
	//
	// 判定規則（見 Parser.takeModuleDoc）：只在**檔案開頭**取、只在遇到**第一條
	// 無點錨點行**為止取；錨點之後的註解仍留給下面的宣告。
	Doc              *CommentGroup
	FreeComments     []*CommentGroup // standalone comments at file start, between stmts, EOF
	TrailingComments *CommentGroup
	Warnings         []string         // parser warnings (e.g., dead code, deprecation)
	Errors           []string         // post-ParseProgram errors (see the block comment above)
	Sem              *SemanticContext // 語義副表：註解/平台鍵/embed/泛型參數/類型推斷結果（解析/语义分离）
	// BuiltinFuncNames 記錄被 #{buildin=...} 標記的函式名稱集合。
	// 由 stripBuiltinStubs（編譯/ vet 管線）在移除內建樁函式時填寫，使後續
	// 校驗（RunAllLints）即便在樁函式被剝離、同名多載延續定義仍保留的情況下，
	// 仍能依名稱辨識並跳過其返回值校驗，避免對內建多載誤報
	// "result parameter 'X' is never assigned" (i3k422u3)。
	BuiltinFuncNames map[string]bool
	// FmtTrivia 是 formatter 專用的表層 trivia 表（RTFlags / `{` 同行註釋），
	// 與語義無關，故刻意不放在 Sem 裡。
	//
	// 寫入者：parser 解析期（stmt.go / expr.go / match.go / decl.go）與
	// lowering（lowering.go）；讀取者：只有 src/fmt（LSP 經 fmt 間接消費）。
	// 編譯管線（build / checker / codegen）對它零读取。
	//
	// 由 ParseProgram 在掛 Sem 的同一處掛上（`p.fmtTrivia`），位於 SkipLowering
	// 分叉之前，故「含糖給 fmt/LSP」與「降糖給編譯」兩條路徑都拿得到。
	//
	// 不參與磁碟 blob 序列化：本表刻意不入 detProgram 影子，gob 往返後為 nil。
	// 這是安全的——fmt / LSP 一律 fresh parse 而從不讀快取。詳見 fmttrivia.go
	// 檔案頭與 docs/design/nolang-parser-lowering-invariants.md §3.5。
	FmtTrivia *FmtTrivia
}

func (p *Program) Pos() lexer.Position {
	if len(p.Statements) > 0 {
		return p.Statements[0].Pos()
	}
	return lexer.Position{}
}

// GetDoc 讓 *Program 滿足 CommentedNode 形狀的介面（fmt 以 GetDoc 取 Doc），
// 與各 Statement 的同名方法一致。nil receiver 安全。
func (p *Program) GetDoc() *CommentGroup {
	if p == nil {
		return nil
	}
	return p.Doc
}

// TypeFacts 回傳 Program 級型別事實表（Stage 4，見 typefacts.go）。
// nil receiver / nil Sem 安全，返回 nil。
func (p *Program) TypeFacts() *TypeFacts {
	if p == nil || p.Sem == nil {
		return nil
	}
	return p.Sem.typeFacts
}

// NodeFacts 回傳 Program 級節點事實表（Stage 5，見 nodefacts.go）。
// 與 `TypeFacts()` 同為**讀取視圖**：事實實際放在 `p.Sem.nodeFacts`。
// nil receiver / nil Sem 安全，返回 nil。
func (p *Program) NodeFacts() *NodeFacts {
	if p == nil || p.Sem == nil {
		return nil
	}
	return p.Sem.nodeFacts
}

func (p *Program) EndPos() lexer.Position {
	if len(p.Statements) > 0 {
		return p.Statements[len(p.Statements)-1].EndPos()
	}
	return lexer.Position{}
}

// ---- Statements ----

// use path.fn 或 use path.fn alias
type UseStatement struct {
	Token     lexer.Token
	Path      string // 模組路徑（無副檔名）
	Function  string // 函數名
	Alias     string // 可選別名（空 = 不使用別名）
	AsKeyword bool   // true if alias used 'as' keyword (e.g., "# path.fn as alias")
	// CurrentPackage 表示源碼寫成 `#/mod`（`#` 後**緊貼** `/`）：_path_
	// 是當前 package（含本檔的 package.noml 目錄）內的模組，不含包名前綴。
	// 與 `# /mod`（有空格、舊 workspace 本地路徑，CLI 嚴格模式拒絕）不同，
	// 因此不能只用 Path 前綴 '/' 區分。Raw 形式的 Path 保持不帶前導 '/'。
	CurrentPackage bool
	CommentedNode
}

func (us *UseStatement) statementNode()         {}
func (us *UseStatement) Pos() lexer.Position    { return posFromToken(us.Token) }
func (us *UseStatement) EndPos() lexer.Position { return posFromToken(us.Token) }

// ModuleAlias returns the effective alias for a module import (`# path alias`).
// `_` is not a real binding: it marks the import as deliberately unused (the
// side-effect / bug #85 entry-file-direct-import idiom) and must keep the
// module's default short name as its symbol prefix. Function imports
// (`# path.fn _`) are deliberately excluded — there `_` really does discard
// the function binding.
func (us *UseStatement) ModuleAlias() string {
	if us == nil || us.Function != "" || us.Alias == "_" {
		return ""
	}
	return us.Alias
}

// HasDiscardAlias reports whether the import was written with the explicit `_`
// "intentionally unused" marker. Only module imports count; a function import's
// `_` alias discards the function binding and is a different feature.
func (us *UseStatement) HasDiscardAlias() bool {
	return us != nil && us.Function == "" && us.Alias == "_"
}

// @ path.fn 或 @ path.fn alias
type ExportStatement struct {
	Token     lexer.Token
	Path      string // 模組路徑（無副檔名）
	Function  string // 函數/常量/枚舉名
	Alias     string // 可選別名（空 = 不使用別名）
	AsKeyword bool   // true if alias used 'as' keyword (e.g., "@ path.fn as alias")
	// CurrentPackage 表示源碼寫成 `@/mod`（`@` 後**緊貼** `/`）：導出的是
	// 當前 package 內的模組。與 `@ /mod`（舊 workspace 本地路徑，CLI 拒絕）
	// 及 `@ pkg/mod`（包名路徑）三者互斥。Path 不帶前導 '/'。
	CurrentPackage bool
	CommentedNode
}

func (es *ExportStatement) statementNode()         {}
func (es *ExportStatement) Pos() lexer.Position    { return posFromToken(es.Token) }
func (es *ExportStatement) EndPos() lexer.Position { return posFromToken(es.Token) }

// MultiAssignStatement represents multi-variable assignment:
//
//	v1, v2 = expr
//	fields[n], pos = expr
//
// The left-side targets are treated as new definitions if not already defined.
// Targets can be Identifiers (variable definition/assignment) or IndexExpressions
// (array element assignment).
type MultiAssignStatement struct {
	Token   lexer.Token  // the ASSIGN token
	Targets []Expression // left-side targets: Identifier or IndexExpression
	Value   Expression
	// OverflowMode 攜帶 #{overflow=wrap|clamp0|...} 行注解指定的溢出處理模式（見 LetStatement）。
	OverflowMode string
	CommentedNode
}

func (mas *MultiAssignStatement) statementNode()      {}
func (mas *MultiAssignStatement) Pos() lexer.Position { return posFromToken(mas.Token) }
func (mas *MultiAssignStatement) EndPos() lexer.Position {
	// Value 可能為 nil：解析失敗（例如左側或右側出現 ILLEGAL token，如使用者
	// 寫了 `__foo`——`__` 開頭在 lexer 就是 ILLEGAL）時，parser 仍會把這條
	// 半成品語句放進語句列表以便報錯。此時不能解引用，否則 attachInlineComment
	// 取語句結束行時直接 SIGSEGV——使用者看到的是 panic 而不是那條真正的語法錯。
	if mas.Value == nil {
		return mas.Pos()
	}
	return mas.Value.EndPos()
}

// UnwrapAssignStatement represents an unwrap-and-propagate assignment:
//
//	v ?= expr
//	?= expr        // bare form: no target; ok payload is discarded
//
// If expr evaluates to ok(value), v is assigned the unwrapped inner value
// (in the bare form the payload is discarded). If expr evaluates to nil or
// err, the current function's option result param is set to the option value
// and an early return is executed (error propagation). This is only valid
// inside a function that has an option-typed result param, or inside the body
// of a statement-level block match.
type UnwrapAssignStatement struct {
	Token lexer.Token // the ?= token
	Name  *Identifier // 簡單變數目標（IDENT ?= expr）；欄位/索引目標或裸形態時為 nil
	// Target 為廣義指派目標表達式（欄位 `d.year`、索引 `a[i]`），與 Name 互斥：
	// 簡單變數走 Name，欄位/索引走 Target；裸形態（`?= expr`）兩者皆 nil。
	// lowering 的 ok 臂依此產生 `v = it` 或 `target = it`（AssignExpression）。
	Target Expression
	Value  Expression
	// DeprecatedOp 非空表示這條 `?=` 是由「複合賦值運算符」降糖而來 —— 用戶原本
	// 寫的是 `a += 1` / `a -= 1` / `a *= 1` / `a /= 1` / `a %= 1`。這五個運算符已
	// 廢棄：統一 option 規則下右式是 `?T`，語義等價於 `a ?= a + 1`，所以 parser 直接
	// 降糖成 UnwrapAssignStatement（no fmt 因此會輸出重寫後的寫法）。原運算符字面量
	// 只保留給 checker 發廢棄提示用；lowering / codegen 一律不讀。
	DeprecatedOp string
	// OverflowMode 攜帶 #{overflow=wrap|clamp0|...} 行注解指定的溢出處理模式
	// （見 LetStatement）。它管轄的是右式裡那幾個整數運算，而右式在降糖時被搬進
	// 「`__unwrap_N = <rhs>`」這條合成 let（見 lowerUnwrapAssign），故 lowerUnwrapAssign
	// 必須把本欄位複製到那條 let 上，否則 HIR 的 KLet 旗標為空 → MIR 不設
	// Inst.OvfAnnotated → 溢出仍走預設 err（`a ?= a + 1` 明明標了 wrap 卻回 err）。
	OverflowMode string
	CommentedNode
}

// TargetName 傳回指派目標的字串表示：簡單變數取 Name.Value，欄位/索引則取
// 表達式字串。用於 lowering 中對局部變數的型別標註與 formatter 渲染。
func (uas *UnwrapAssignStatement) TargetName() string {
	if uas.Name != nil {
		return uas.Name.Value
	}
	if uas.Target != nil {
		return exprToString(uas.Target)
	}
	return ""
}

// IsBare reports the bare form `?= expr` (no target): evaluate expr, propagate
// on nil/err, discard the ok payload.
func (uas *UnwrapAssignStatement) IsBare() bool {
	return uas.Name == nil && uas.Target == nil
}

// CompoundParts 拆出「複合賦算降糖」的三個部件：目標、二元運算符、使用者原本
// 寫在運算符右側的算式。只對 DeprecatedOp != "" 的節點有意义（一般 `?=`
// 的右式形態不定，無法這麼拆）。
//
// 用途：診斷文案要把 `a += 1` 的建議改寫形式印得具體（`a ?= a + 1` 或
// `a + 1: { ok -> a = it, -> }`），而不是只說「請改用 match」。
func (uas *UnwrapAssignStatement) CompoundParts() (target, op, rhs string, ok bool) {
	if uas.DeprecatedOp == "" {
		return "", "", "", false
	}
	target = uas.TargetName()
	inf, isInfix := uas.Value.(*InfixExpression)
	if !isInfix || inf.Right == nil {
		return target, "", "", false
	}
	return target, inf.Operator, exprToString(inf.Right), true
}

func (uas *UnwrapAssignStatement) statementNode()         {}
func (uas *UnwrapAssignStatement) expressionNode()        {}
func (uas *UnwrapAssignStatement) Pos() lexer.Position    { return posFromToken(uas.Token) }
func (uas *UnwrapAssignStatement) EndPos() lexer.Position { return uas.Value.EndPos() }
func (uas *UnwrapAssignStatement) String() string {
	if uas.Target != nil {
		return exprToString(uas.Target) + " ?= " + exprToString(uas.Value)
	}
	if uas.Name != nil {
		return uas.Name.Value + " ?= " + exprToString(uas.Value)
	}
	return "?= " + exprToString(uas.Value)
}

// a u8 = 8
type LetStatement struct {
	Token       lexer.Token
	Name        *Identifier
	Type        Type
	Value       Expression
	IsSynthetic bool // compiler-injected (e.g. `it = matched`), not from source
	// IsArmBinding marks the synthetic binding the parser prepends to a match
	// arm body to destructure the arm's payload (`ok(v) -> ...` binds `v`).
	// Unlike other synthetic lets, this one is SCOPED TO ITS ARM: it must not
	// rebind an enclosing variable of the same name, or a nested match
	// (`a: { ok(x) -> b: { ok(x) -> ... } print(x) }`) makes the outer `x` read
	// the inner payload. MIR gives it a fresh slot and restores the outer entry
	// when the arm ends.
	IsArmBinding bool
	SyntheticEnd lexer.Position // override EndPos for synthetic bindings
	// ItArmType 標記 match 派生 it 綁定的 arm 類型（ok/err/nil/else 等），
	// 供校驗器在 matched 變數型別於解析期未知（跨模組回傳型別）時收窄 it。
	ItArmType string
	// IsModuleConst 已於 S5 移至 Program.Sem 的 node-keyed side-table
	// （SemanticContext.ModuleConstOf）。原欄位由整程式合併 pass 就地寫入，
	// 違反 §1.4「ParseProgram 返回後不得寫任何 AST 節點欄位」。
	// IsPropagation marks a compiler-generated `result = __unwrap_N` assignment
	// emitted by lowering's `?=` (and safe-index capture) error paths:
	// the whole option value is copied into an option-typed result parameter so
	// that a nil/err outcome propagates out of the function.
	//
	// The source's inner type may differ from the target's (e.g.
	// `size ?= fstat-size(.fd)` inside a function returning `?[]byte`, or
	// `out ?= p.nodes[0].kind` where the chain root is `?node`), so the type
	// checker must not flag it as a type mismatch. Only nil and err can cross
	// such a boundary — an ok payload is always rewritten by the arm the seed
	// belongs to — and codegen implements exactly that: emitClone/
	// optPropagateState copies the tag plus a cloned (always boxed) err variant
	// and zeroes the rest. It USED to be a plain bit copy because every option
	// was `{i64 tag, i64 data}`; since options are sized per payload
	// (docs/docs/lang/syntax.md §可空類型) that shortcut is gone, and a
	// mismatch is a real ABI boundary, not two spellings of one layout.
	// This is still a checker-only hint: codegen ignores the flag itself and
	// decides from the two options' payload types.
	IsPropagation bool
	// OverflowMode 攜帶 #{overflow=wrap|clamp0|...} 行注解指定的溢出處理模式；
	// "" 表示未標註（預設回傳 option<int>）。由 applyLineOverflowAnnotations 在
	// 解析期填入，使本檢查（checker.stmtOverflowAnnotated）與 HIR 重建都能還原模式，
	// 不依賴語意 side-table（HIR 模式下 g.sem 為 nil）。
	OverflowMode string
	CommentedNode
}

func (ls *LetStatement) statementNode()      {}
func (ls *LetStatement) Pos() lexer.Position { return posFromToken(ls.Token) }
func (ls *LetStatement) EndPos() lexer.Position {
	if ls.IsSynthetic && (ls.SyntheticEnd.Line != 0 || ls.SyntheticEnd.Column != 0) {
		return ls.SyntheticEnd
	}
	if ls.Value != nil {
		return ls.Value.EndPos()
	}
	if ls.Type != nil {
		return ls.Type.EndPos()
	}
	return ls.Name.EndPos()
}

type Identifier struct {
	Token lexer.Token
	Value string
	// IsImplicitGeneric 標記此 Identifier 為 parser 推斷的隱式泛型參數
	// （由 detectImplicitGeneric / addImplicitGeneric 注入，單字母 a-z）。
	// formatter 直接讀取此欄位過濾隱式泛型，避免依賴命名規則啟發式。
	IsImplicitGeneric bool
}

func (i *Identifier) expressionNode()        {}
func (i *Identifier) Pos() lexer.Position    { return posFromToken(i.Token) }
func (i *Identifier) EndPos() lexer.Position { return posFromToken(i.Token) }

type ReturnStatement struct {
	Token       lexer.Token
	ReturnValue Expression
	// OverflowMode 攜帶 #{overflow=wrap|clamp0|...} 行注解指定的溢出處理模式（見 LetStatement）。
	OverflowMode string
	CommentedNode
}

func (rs *ReturnStatement) statementNode()      {}
func (rs *ReturnStatement) Pos() lexer.Position { return posFromToken(rs.Token) }
func (rs *ReturnStatement) EndPos() lexer.Position {
	if rs.ReturnValue != nil {
		return rs.ReturnValue.EndPos()
	}
	return posFromToken(rs.Token)
}

type ExpressionStatement struct {
	Token      lexer.Token
	Expression Expression
	// OverflowMode 攜帶區塊級/語句級 #{overflow=...} 模式（if/match 臂體與臂條件）。
	// 貫穿 HIR 重建；HIR 模式下 g.sem 為 nil，若無此欄位臂體整數運算會退回預設 option 模式。
	OverflowMode string
	// TimeoutMs 攜帶語句級 #{timeout = <int>}（毫秒，0 = 不限），只對 co 語句有意義。
	// `pr` 的 timeout 存在 ProcessSpawnStatement.TimeoutMs（它不是 ExpressionStatement）。
	// 與 OverflowMode 同一理由落在節點欄位而非 side-table：HIR 重建時 g.sem 為 nil。
	TimeoutMs int64
	CommentedNode
}

func (es *ExpressionStatement) statementNode()      {}
func (es *ExpressionStatement) Pos() lexer.Position { return posFromToken(es.Token) }
func (es *ExpressionStatement) EndPos() lexer.Position {
	if es.Expression != nil {
		return es.Expression.EndPos()
	}
	return posFromToken(es.Token)
}

// EmptyStatement 是 `...` 的語法樹節點：一條**什麼都不做**的佔位陳述。
//
// 用途僅限「程式碼示範 / TODO 佔位」——例如文檔裡寫 `hashmap.get = (key str) (r ?v) {`
// 之後用 `...` 表示「這裡還有內容」，或先把函式骨架寫出來再逐步替換。它不是
// return 的別名（歷史上 `...` 曾被當成「提前終止」，該語義已廢除），也**不產生任何
// 程式碼**：ASTToHIR 直接丟棄（見 parser/tohir.go），所以 build 出來的二進位與
// 整條 `...` 從未寫過完全一致。
//
// 語法約束：`...` 必須**獨佔一行**（行首縮排任意，行尾可接 `;` 註釋）。它不能出現在
// 表達式位置（`x = ...`、`f(...)`、match 臂 `fail -> ...`），也不能與範圍運算子連寫
// （`[0..self.count)` 才是合法寫法，`[0...count)` 自 `...` 收成單一 token 後是語法錯誤）。
//
// 為什麼要留節點而不是解析時直接丟掉：`no fmt` 由 AST 重印原始碼，節點在、`...` 就在；
// 丟掉的話每次格式化都會把使用者的佔位符靜默刪除——那是資料遺失。
type EmptyStatement struct {
	Token lexer.Token
	CommentedNode
}

func (es *EmptyStatement) statementNode()      {}
func (es *EmptyStatement) Pos() lexer.Position { return posFromToken(es.Token) }
func (es *EmptyStatement) EndPos() lexer.Position {
	return posFromToken(es.Token)
}

type BlockStatement struct {
	Token      lexer.Token    // the {
	RBrace     lexer.Position // position of }
	Statements []Statement
	IsInline   bool // true = body was a single inline statement (no braces); false = block form { ... }
	// IsWrapper：parser 为双层 `cond -> { { bare_match } }` 创建的内层包装 BlockStatement。
	// parseBlockStatement 循环里 preserveInnerBlock=true + blockMatch 时，
	// 手动 parseBareMatchExpr 折叠 arms 后用 BlockStatement{IsWrapper:true} 包装，
	// 区分双层和单层的 AST。fmt 遇到 IsWrapper 时跳过大括号直接输出内部内容。
	IsWrapper bool
	// IsAwaitGroup：true = 该块是 `awy { ... }` 协程组（新语法，取代旧的语句位置裸块）。
	// tohir 将其映射为 HIR FlagAwaitGroup，DesugarAsyncGroups 据此识别协程组。
	IsAwaitGroup bool
	CommentedNode
	TrailingComments    *CommentGroup   // standalone statements before }
	ClosingBraceComment *CommentGroup   // comment on the } line itself
	BetweenComments     []*CommentGroup // free-standing comment lines between statements
	// `{` 同行註釋已遷至排版 trivia 表：FmtTrivia.OpeningBraceCommentOf(block)
	// （Program.FmtTrivia；原在 SemanticContext，Stage 2 遷出）。
}

func (bs *BlockStatement) statementNode()      {}
func (bs *BlockStatement) Pos() lexer.Position { return posFromToken(bs.Token) }
func (bs *BlockStatement) EndPos() lexer.Position {
	if bs.RBrace.Line > 0 {
		return bs.RBrace
	}
	// For inline blocks (no RBrace), fall back to the last statement's EndPos
	if n := len(bs.Statements); n > 0 {
		return bs.Statements[n-1].EndPos()
	}
	return bs.RBrace
}

// BlockMatchStatement — statement-level block match `{ body }: { arms }`.
//
// It catches `?=` propagation inside Body so a function without an option-typed
// result parameter can still handle errors locally. It is a pure statement: it
// is not an Expression, cannot be assigned, and yields no value.
//
// Match is the bare SurfaceMatch produced by parseBareMatchExpr: Matched is nil
// (so `no fmt` prints a bare `{ ... }` rather than `subject: { ... }`) and
// RBracePos is a real source position (so the checker's sugar exhaustiveness
// pass does not skip it). At lowering the expander builds a subject-bearing
// copy of Match — the sugar node itself is never mutated.
//
// Subject is assigned at parse time from a per-Parser counter and stored in the
// AST. Keeping it here (rather than deriving it in lowering) makes it stable and
// identical across the H0, js/wasm, checker and formatter paths, which the HIR
// equivalence seam tests rely on.
type BlockMatchStatement struct {
	Token   lexer.Token // the body's opening `{`
	Body    *BlockStatement
	Match   *SurfaceMatch  // bare match: Matched == nil, real RBracePos
	Subject string         // unique synthetic subject, e.g. `__bm_7`
	RBrace  lexer.Position // position of the arms' closing `}`
	CommentedNode
}

func (bm *BlockMatchStatement) statementNode()      {}
func (bm *BlockMatchStatement) expressionNode()     {}
func (bm *BlockMatchStatement) Pos() lexer.Position { return posFromToken(bm.Token) }
func (bm *BlockMatchStatement) EndPos() lexer.Position {
	if bm.RBrace.Line > 0 {
		return bm.RBrace
	}
	if bm.Match != nil {
		return bm.Match.EndPos()
	}
	return posFromToken(bm.Token)
}
func (bm *BlockMatchStatement) String() string {
	return "{ ... }: { ... }"
}

type Parameter struct {
	Token lexer.Token
	Name  string
	Type  Type
}

func (p *Parameter) expressionNode()        {}
func (p *Parameter) Pos() lexer.Position    { return posFromToken(p.Token) }
func (p *Parameter) EndPos() lexer.Position { return posFromToken(p.Token) }

// FuncSignature captures the shared signature of FunctionDefinition and FunctionLiteral.
//
// 曾經這裡還有 VariadicUnion / GenericUnion 兩個欄位（checker 的
// ValidateUnionTypes 就地寫入的 union 單態化標記）。S5 stage 4 已搬進
// Program.Sem side-table：SemanticContext.VariadicUnionOf / GenericUnionOf
// （parser/resolver.go）。
type FuncSignature struct {
	Parameters    []*Parameter
	Results       []*Parameter
	GenericParams []*Identifier // 泛型參數：<N, M, ...>
	IsVariadic    bool          // 是否有 ...any 可變參數
}

// DeclaredResults returns fn's declared result parameters with the implicit
// `self` receiver removed for method definitions.
//
// Method definitions carry a synthetic receiver as their *first output
// parameter* (see parseMethodDefinition / parseArrayTypeMethodDefinition /
// parseColonMethodDefinition, which all prepend it, and tohir's funcLike,
// which re-emits it as the first KResult). It is an out-param the caller
// aliases to its receiver, not a return value, so every reader of `Results`
// that means "the values this call produces" must go through this helper.
// The two ways of getting it wrong are both silent:
//
//   - type inference reads a single-element result list as "the call returns
//     this type", so a void method looks like it returns its receiver
//     (`dir = p.dir()` -> dir became a path);
//   - a method with real results exports a list one entry too long, which
//     any `len(rets) == 1` guard then drops entirely.
func DeclaredResults(fd *FunctionDefinition) []*Parameter {
	if fd == nil {
		return nil
	}
	if fd.IsMethodDef && len(fd.Results) > 0 && fd.Results[0] != nil && fd.Results[0].Name == "self" {
		return fd.Results[1:]
	}
	return fd.Results
}

type FunctionDefinition struct {
	Token lexer.Token
	Name  string
	FuncSignature
	Body        *BlockStatement
	ColonSyntax bool // 是否為冒號語法 foo: (a int) { }
	// IsMethodDef 標記此 FunctionDefinition 為方法定義（如 `t.method = ...`）。
	// parser 在方法定義位置顯式設定此欄位，formatter 直接讀取以跳過隱式 self 參數，
	// 避免依賴 `strings.Contains(Name, ".")` 的字串子串啟發式。
	IsMethodDef bool
	// SelfMutable 標記此方法在源碼的輸出位置顯式宣告了 `self`（如
	// `t.m = () (self) { ... }` 或 `t.m = () (self, out i64) { ... }`），
	// 因而被授權修改接收者。未宣告時方法體仍可**讀取** self（內部 receiver
	// 槽照常插入 Results[0] 供 ABI 別名使用），但任何寫入 self 都必須報錯。
	// 由 parser 在解析結果列表時設定；formatter 據此決定是否輸出這個 self，
	// checker/vet 據此校驗方法體內的 self 寫入。
	SelfMutable bool
	// IsSkipNamingCheck 為 true 時跳過 checkNaming 命名規範檢查。
	// 用於標記編譯器自動生成的函式（如單態化、重載 mangling），
	// 這些函式名包含下劃線等特殊字元，不受命名規範約束。
	// 目前先不設定（預設 false），為未來標準庫統一過濾預留。
	IsSkipNamingCheck bool
	// OverflowMode 攜帶 #{overflow=wrap|clamp0} 註解指定的「有符號整數相減溢位」
	// 處理模式；"" 表示未標註（預設回傳 option<int>）。此欄位由 parser 在解析
	// 註解時填寫，並由單態化複本（cloneAndSubstitute / cloneUnionVariant）繼承，
	// 使 generic/union 複本的方法體內相減不遺失模式（HIR 模式下註解只存於
	// hirPkg.Anns，side-table 拷貝無效，故必須以 AST 節點欄位攜帶）。
	OverflowMode string
	// TrackCaller 攜帶 #{track-caller} 註解：函式的最後一個參數是呼叫點位置槽
	// （`loc str`，無默認值），呼叫方可省略它，由編譯器注入 "file:line:col"。
	// 此欄位由 attachAnnotations 填寫，與 OverflowMode 同機制，使單態化複本
	// 與 HIR 路徑的 FlagTrackCaller 保持同源。
	TrackCaller bool
	// BuiltinStub 標記此函式被 #{buildin=NAME} 註解修飾：它只是標準庫內建函式的
	// 簽名聲明（真實實作位於 Go runtime 的 BuiltinMethod 表，透過 ForwardFunc /
	// CLibCall / LLVMIntrinsic 等接線），nolang 源碼中的函式體（通常為空 {}）不會
	// 被校驗或 codegen，遇到此標記編譯器直接跳過「不處理」。此欄位由 parser 在解析
	// 註解時填寫（見 attachAnnotations），與 OverflowMode 同機制。
	BuiltinStub bool
	// BuiltinName 攜帶 #{buildin=NAME} 中的 NAME（即 Go 側 BuiltinMethod 的鍵）。
	BuiltinName string
	// BuiltinGroup 標記此函式是某個 #{buildin=...} 內建樁的「同名
	// 多載延續定義」。nolang 以連續同名 `name = ...` 表達 arity 多載，註解只掛在
	// 首個定義上，其餘多載體同為空樁、命名返回參數同樣「未賦值」。此欄位由 parser
	// 在解析時為緊隨其後的同名多載補上，使校驗器能跳過其返回值校驗。它刻意「不」
	// 等同於 BuiltinStub：BuiltinStub 會觸發 stripBuiltinStubs 跳過 codegen，而
	// BuiltinGroup 僅供校驗跳過，對應的多載延續定義仍照常編譯為一般函式（不會因
	// 缺失符號定義而回歸）。
	BuiltinGroup bool
	CommentedNode
}

func (fd *FunctionDefinition) statementNode()         {}
func (fd *FunctionDefinition) Pos() lexer.Position    { return posFromToken(fd.Token) }
func (fd *FunctionDefinition) EndPos() lexer.Position { return fd.Body.EndPos() }

// ExternStatement — FFI 宣告：#{c} \n name = (params) (results)
// 僅為宣告，無函式主體；對應外部 C 函式。
// 支援 #{c}（新語法）和 #c（舊語法，向後相容）。
type ExternStatement struct {
	Token      lexer.Token
	Lang       string // FFI language: "c", "cpp", etc.
	Name       *Identifier
	Parameters []*Parameter
	Results    []*Parameter
	// Retains lists the parameter names that C keeps after the call returns
	// (e.g. `#{c, retains='userdata'}`). The caller must pass a module-level
	// persistent buffer, not a frame-local value — unlike the default
	// "borrowed for the duration of the call" contract enforced by P0/P1.
	Retains []string
	CommentedNode
}

// RetainsParam reports whether the extern retains the named parameter.
func (es *ExternStatement) RetainsParam(name string) bool {
	if es == nil {
		return false
	}
	for _, r := range es.Retains {
		if r == name {
			return true
		}
	}
	return false
}

func (es *ExternStatement) statementNode()       {}
func (es *ExternStatement) TokenLiteral() string { return es.Token.Literal }
func (es *ExternStatement) Pos() lexer.Position  { return posFromToken(es.Token) }
func (es *ExternStatement) EndPos() lexer.Position {
	if len(es.Results) > 0 {
		return es.Results[len(es.Results)-1].EndPos()
	}
	if len(es.Parameters) > 0 {
		return es.Parameters[len(es.Parameters)-1].EndPos()
	}
	return es.Name.EndPos()
}
func (es *ExternStatement) String() string {
	var out strings.Builder
	if es.Lang != "" {
		out.WriteString("#{")
		out.WriteString(es.Lang)
		out.WriteString("}\n")
	}
	out.WriteString(es.Name.Value)
	out.WriteString(" = (")
	for i, p := range es.Parameters {
		if i > 0 {
			out.WriteString(", ")
		}
		out.WriteString(p.Name)
		if p.Type != nil {
			out.WriteString(" ")
			out.WriteString(p.Type.String())
		}
	}
	out.WriteString(") (")
	for i, r := range es.Results {
		if i > 0 {
			out.WriteString(", ")
		}
		out.WriteString(r.Name)
		if r.Type != nil {
			out.WriteString(" ")
			out.WriteString(r.Type.String())
		}
	}
	out.WriteString(")")
	return out.String()
}

// ---- Annotation System ----

// AnnotationValue 是註解值的介面，支援布爾、整數、字串、識別字、陣列、範圍等值類型。
type AnnotationValue interface {
	Node
	annotationValueNode()
	String() string
}

// AnnotationBoolValue — 布爾值。
//
// 兩種來源：
//   - **獨立布爾鍵**（`#{debug}`）：`AnnotationEntry.Value` 為 nil，鍵存在即語義 true；
//   - **顯式布爾值**（`#{inline=true}` / `#{inline=false}`）：Value 保存真正的布爾。
//
// 顯式值必須被保留：`#{inline=false}` 與 `#{inline=true}` 語義相反，若在此丟掉
// 真假（早期版本兩者都建成無值物件、String() 一律回 "true"），formatter 會把
// `#{inline=false}` 印成 `#{inline=true}`——靜默反轉語義。
type AnnotationBoolValue struct {
	Token lexer.Token
	Value bool
}

func (v *AnnotationBoolValue) annotationValueNode()   {}
func (v *AnnotationBoolValue) Pos() lexer.Position    { return posFromToken(v.Token) }
func (v *AnnotationBoolValue) EndPos() lexer.Position { return posFromToken(v.Token) }
func (v *AnnotationBoolValue) String() string {
	if v.Value {
		return "true"
	}
	return "false"
}

// AnnotationIntValue — 整數值（例如 max=100）
type AnnotationIntValue struct {
	Token lexer.Token
	Value int64
}

func (v *AnnotationIntValue) annotationValueNode()   {}
func (v *AnnotationIntValue) Pos() lexer.Position    { return posFromToken(v.Token) }
func (v *AnnotationIntValue) EndPos() lexer.Position { return posFromToken(v.Token) }
func (v *AnnotationIntValue) String() string         { return strconv.FormatInt(v.Value, 10) }

// AnnotationStringValue — 字串值（例如 name='hello'）
type AnnotationStringValue struct {
	Token lexer.Token
	Value string
}

func (v *AnnotationStringValue) annotationValueNode()   {}
func (v *AnnotationStringValue) Pos() lexer.Position    { return posFromToken(v.Token) }
func (v *AnnotationStringValue) EndPos() lexer.Position { return posFromToken(v.Token) }
func (v *AnnotationStringValue) String() string         { return "'" + v.Value + "'" }

// AnnotationIdentValue — 識別字值（例如 mode=fast）
type AnnotationIdentValue struct {
	Token lexer.Token
	Value string
}

func (v *AnnotationIdentValue) annotationValueNode()   {}
func (v *AnnotationIdentValue) Pos() lexer.Position    { return posFromToken(v.Token) }
func (v *AnnotationIdentValue) EndPos() lexer.Position { return posFromToken(v.Token) }
func (v *AnnotationIdentValue) String() string         { return v.Value }

// AnnotationArrayValue — 陣列值（例如 derive=[Serialize, Deserialize]）
type AnnotationArrayValue struct {
	Token    lexer.Token
	Elements []AnnotationValue
}

func (v *AnnotationArrayValue) annotationValueNode()   {}
func (v *AnnotationArrayValue) Pos() lexer.Position    { return posFromToken(v.Token) }
func (v *AnnotationArrayValue) EndPos() lexer.Position { return posFromToken(v.Token) }
func (v *AnnotationArrayValue) String() string {
	var out strings.Builder
	out.WriteString("[")
	for i, el := range v.Elements {
		if i > 0 {
			out.WriteString(", ")
		}
		out.WriteString(el.String())
	}
	out.WriteString("]")
	return out.String()
}

// AnnotationStructValue — 複合型別（結構體）字面量值，例如
// `#{index-out = person{name:'anon', age:0}}`。
//
// 用途：非标量元素（結構體）的 `#{index-out}` 越界預設值需要能寫出「複合型別」的
// 字面量，annotation.AnnotationValue 原本只支援標量/陣列/範圍，無法表達 `T{...}`；
// 沒有它，`#{index-out = person{}}` 會被解析器判為 `expected ',' or '}'` 錯誤。
type AnnotationStructValue struct {
	Token  lexer.Token
	Type   string
	Fields []AnnotationStructField
}

// AnnotationStructField 是結構體字面量裡的一個具名欄位。
type AnnotationStructField struct {
	Name  string
	Value AnnotationValue
}

func (v *AnnotationStructValue) annotationValueNode()   {}
func (v *AnnotationStructValue) Pos() lexer.Position    { return posFromToken(v.Token) }
func (v *AnnotationStructValue) EndPos() lexer.Position { return posFromToken(v.Token) }
func (v *AnnotationStructValue) String() string {
	var out strings.Builder
	out.WriteString(v.Type)
	out.WriteString("{")
	for i, f := range v.Fields {
		if i > 0 {
			out.WriteString(", ")
		}
		out.WriteString(f.Name)
		out.WriteString(":")
		out.WriteString(f.Value.String())
	}
	out.WriteString("}")
	return out.String()
}

// AnnotationRangeValue — 範圍值（例如 range=[0..256)）
type AnnotationRangeValue struct {
	Token    lexer.Token
	Start    AnnotationValue
	End      AnnotationValue
	LeftInc  bool // [ = true, ( = false
	RightInc bool // ] = true, ) = false
}

func (v *AnnotationRangeValue) annotationValueNode()   {}
func (v *AnnotationRangeValue) Pos() lexer.Position    { return posFromToken(v.Token) }
func (v *AnnotationRangeValue) EndPos() lexer.Position { return posFromToken(v.Token) }
func (v *AnnotationRangeValue) String() string {
	var out strings.Builder
	if v.LeftInc {
		out.WriteString("[")
	} else {
		out.WriteString("(")
	}
	if v.Start != nil {
		out.WriteString(v.Start.String())
	}
	out.WriteString("..")
	if v.End != nil {
		out.WriteString(v.End.String())
	}
	if v.RightInc {
		out.WriteString("]")
	} else {
		out.WriteString(")")
	}
	return out.String()
}

// AnnotationEntry — 註解中的單個鍵值對或獨立布爾鍵。
type AnnotationEntry struct {
	Key   string          // 鍵名，如 "derive"、"range"、"max"、"debug"、"c"
	Value AnnotationValue // 值；nil 表示布爾獨立鍵
	Token lexer.Token     // 鍵名的 token
	// Trailing 為 true 表示此條目以「同一行尾隨」寫法出現在目標之後
	// （`stmt #{...}`、`field type #{inline}`）。註解只允許兩種位置——獨立成行
	// 置於目標上方，或寫在目標同一行後方——formatter 靠這個旗標把尾隨註解
	// 輸出回原位，而不是搬到上方或（對 index-out 而言）直接丟掉。
	Trailing bool
	// Propagated 為 true 表示此條目不是使用者直接寫在該陳述上方的「原始」註解，
	// 而是 parser 為了讓 desugar 找到目標，把上一行獨立 `#{index-out=DEF}` 的條目
	// 複製（合併）進本陳述 side-table 的副本（見 applyLineIndexOutAnnotations /
	// mergeAnnotations）。原始寫法所在位置已由獨立 AnnotationStatement 節點、或由
	// 緊跟其下的那條陳述的「非 Propagated」條目負責輸出；formatter 據此旗標跳過這些
	// 副本，避免同一行 `#{index-out}` 被重複印到每個受影響的陳述上方（雙印、非冪等）。
	// 對 codegen 透明：desugar 只看 Key/Value，不看此旗標。
	Propagated bool
}

func (e *AnnotationEntry) Pos() lexer.Position { return posFromToken(e.Token) }
func (e *AnnotationEntry) EndPos() lexer.Position {
	if e.Value != nil {
		return e.Value.EndPos()
	}
	return posFromToken(e.Token)
}
func (e *AnnotationEntry) String() string {
	if e.Value != nil {
		return e.Key + "=" + e.Value.String()
	}
	return e.Key
}

// IsBool 報告此 entry 是否為獨立布爾鍵（無值）。
func (e *AnnotationEntry) IsBool() bool { return e.Value == nil }

// ValidPlatformKeys 是合法的平台註解 key 集合。
// 與 build/llvm.platformKeys 同步。
var ValidPlatformKeys = map[string]bool{
	"linux-amd64": true,
	"linux-arm64": true,
	"win-amd64":   true,
	"win-arm64":   true,
	"mac-amd64":   true,
	"mac-arm64":   true,
	"wasi-wasm32": true,
	"js":          true,
	"js-browser":  true,
}

// ExtractPlatformKeys 從註解條目中抽取平台 key。
// 僅收集 Value == nil（布爾獨立鍵）且 Key 屬於 ValidPlatformKeys 的條目。
func ExtractPlatformKeys(entries []*AnnotationEntry) []string {
	var keys []string
	for _, e := range entries {
		if e.Value != nil {
			continue
		}
		if ValidPlatformKeys[e.Key] {
			keys = append(keys, e.Key)
		}
	}
	return keys
}

// RegisteredName 回傳宣告在指定平台下的內部註冊名。
// 例如 name="O-EXCL", platformKey="win-arm64" → "O-EXCL-win-arm64"。
// 若 platformKey 為空，回傳原始 name（平台通用宣告）。
func RegisteredName(name string, platformKey string) string {
	if platformKey == "" {
		return name
	}
	return name + "-" + platformKey
}

// AnnotationStatement — #{...} 註解語句。
// 當註解包含 FFI 語言鍵（如 c、cpp、rust）且後續為函式宣告時，
// 解析器會將其轉換為 ExternStatement，此時 AnnotationStatement 不會出現在 AST 中。
// 其他註解（如 #{derive=[Serialize, Deserialize], debug}）作為獨立語句保留。
type AnnotationStatement struct {
	Token   lexer.Token
	Entries []*AnnotationEntry
	CommentedNode
}

func (as *AnnotationStatement) statementNode()         {}
func (as *AnnotationStatement) TokenLiteral() string   { return as.Token.Literal }
func (as *AnnotationStatement) Pos() lexer.Position    { return posFromToken(as.Token) }
func (as *AnnotationStatement) EndPos() lexer.Position { return posFromToken(as.Token) }
func (as *AnnotationStatement) String() string {
	var out strings.Builder
	out.WriteString("#{")
	for i, e := range as.Entries {
		if i > 0 {
			out.WriteString(", ")
		}
		out.WriteString(e.String())
	}
	out.WriteString("}")
	return out.String()
}

// GetFFILang 檢查註解是否包含 FFI 語言鍵。
// 若存在，返回語言名稱（如 "c"、"cpp"）；否則返回空字串。
func (as *AnnotationStatement) GetFFILang() string {
	for _, e := range as.Entries {
		if e.IsBool() && isFFILang(e.Key) {
			return e.Key
		}
	}
	return ""
}

// IsFFILang 報告給定字串是否為已知的 FFI 語言名稱。供 codegen 後端識別
// #{c} 等 FFI 註解建立的 ExternStatement。
func IsFFILang(lang string) bool {
	switch lang {
	case "c", "cpp", "rust", "go", "zig", "objc", "asm":
		return true
	}
	return false
}

// isFFILang 為 IsFFILang 的套件內別名，保留既有呼叫點。
var isFFILang = IsFFILang

type FunctionLiteral struct {
	Token lexer.Token
	FuncSignature
	Body *BlockStatement
}

func (fl *FunctionLiteral) expressionNode()        {}
func (fl *FunctionLiteral) Pos() lexer.Position    { return posFromToken(fl.Token) }
func (fl *FunctionLiteral) EndPos() lexer.Position { return fl.Body.EndPos() }

type CallExpression struct {
	Token       lexer.Token
	Function    Expression
	GenericArgs []Expression // 泛型引數：<type, ...>
	Arguments   []Expression
	// Synthetic marks a call injected by the compiler rather than written in
	// source (today: the `ch.try-recv()` receive desugared for a select
	// channel arm's second-level ok/nil/err match). Lint/diagnostic passes
	// skip it so an internal desugar cannot trigger user-facing hints.
	Synthetic bool
}

func (ce *CallExpression) expressionNode()     {}
func (ce *CallExpression) Pos() lexer.Position { return posFromToken(ce.Token) }
func (ce *CallExpression) EndPos() lexer.Position {
	if len(ce.Arguments) > 0 {
		return ce.Arguments[len(ce.Arguments)-1].EndPos()
	}
	if len(ce.GenericArgs) > 0 {
		return ce.GenericArgs[len(ce.GenericArgs)-1].EndPos()
	}
	if ce.Function != nil {
		return ce.Function.EndPos()
	}
	return posFromToken(ce.Token)
}

type DotExpression struct {
	Token    lexer.Token
	Receiver Expression
	Property string
}

func (de *DotExpression) expressionNode() {}
func (de *DotExpression) Pos() lexer.Position {
	// Prefer the receiver's start so the range covers the whole expression.
	// Synthesized receivers (lowering/module rewrites) may carry zero-value
	// tokens — fall back to the property token in that case.
	if de.Receiver != nil {
		if p := de.Receiver.Pos(); p.Line > 0 {
			return p
		}
	}
	return posFromToken(de.Token)
}
func (de *DotExpression) EndPos() lexer.Position {
	// de.Token is the property IDENT token; the expression ends after the
	// property name.
	p := posFromToken(de.Token)
	p.Column += len(de.Property)
	return p
}

type NullableType struct {
	Token lexer.Token
	Type  Type // implements both Expression and Type
	// IsInferred 標記此型別由 parser 推斷（非源碼顯式標注）。
	IsInferred bool
}

func (nt *NullableType) expressionNode()        {}
func (nt *NullableType) typeNode()              {}
func (nt *NullableType) Pos() lexer.Position    { return posFromToken(nt.Token) }
func (nt *NullableType) EndPos() lexer.Position { return nt.Type.EndPos() }
func (nt *NullableType) String() string         { return "?" + typeString(nt.Type) }

type PointerType struct {
	Token lexer.Token
	Type  Type // implements both Expression and Type
}

func (pt *PointerType) expressionNode()     {}
func (pt *PointerType) typeNode()           {}
func (pt *PointerType) Pos() lexer.Position { return posFromToken(pt.Token) }
func (pt *PointerType) EndPos() lexer.Position {
	if pt.Type != nil {
		return pt.Type.EndPos()
	}
	return posFromToken(pt.Token)
}
func (pt *PointerType) String() string { return "*" + typeString(pt.Type) }

// ViewType represents a VIEW (non-owning borrow) of another type: `&T`.
//
// A view is a borrowed reference that never owns heap memory:
//   - it is NOT freed (MIR ClassifyOwnership reports Owned=false for `&T`),
//   - it may only be produced where a lifetime can be attached to it — in a
//     method result, where the lifetime is implicitly bound to `self`
//     (`json.get = (key str) (child ?&json)`), or by a slice expression.
//
// At the LLVM level a view is `T*`; because aggregates are already passed as
// `T*` in the MIR call ABI, a view can be handed straight to a method as its
// `self` receiver with no conversion.
type ViewType struct {
	Token lexer.Token
	Type  Type // implements both Expression and Type
	// IsInferred is true when the view type was synthesized by the parser's
	// type inference (e.g. the `&T` result of a view-returning call
	// `q = p.self-view()`), not written by the user. It mirrors the same flag
	// on the other type nodes so markInferred / isInferredType / typeIsInferred
	// can recognize it and the redundant-type lint / --fix=redundant won't try
	// to "remove" an annotation that never existed in source.
	IsInferred bool
}

func (vt *ViewType) expressionNode()     {}
func (vt *ViewType) typeNode()           {}
func (vt *ViewType) Pos() lexer.Position { return posFromToken(vt.Token) }
func (vt *ViewType) EndPos() lexer.Position {
	if vt.Type != nil {
		return vt.Type.EndPos()
	}
	return posFromToken(vt.Token)
}
func (vt *ViewType) String() string { return "&" + typeString(vt.Type) }

// GroupedExpression represents a parenthesized expression: (expr)
type GroupedExpression struct {
	Token      lexer.Token
	Expression Expression
}

func (ge *GroupedExpression) expressionNode()     {}
func (ge *GroupedExpression) Pos() lexer.Position { return posFromToken(ge.Token) }
func (ge *GroupedExpression) EndPos() lexer.Position {
	if ge.Expression != nil {
		return ge.Expression.EndPos()
	}
	return posFromToken(ge.Token)
}

type IntegerLiteral struct {
	Token lexer.Token
	Value int64
	Raw   string
}

func (il *IntegerLiteral) expressionNode()        {}
func (il *IntegerLiteral) Pos() lexer.Position    { return posFromToken(il.Token) }
func (il *IntegerLiteral) EndPos() lexer.Position { return posFromToken(il.Token) }

// NOTE: there is deliberately no ByteLiteral node. It existed only to represent
// the removed `xNN` byte-literal spelling; bytes are now written as hex integer
// literals (`0x11`) and flow through IntegerLiteral.
type FloatLiteral struct {
	Token lexer.Token
	Value float64
	Raw   string
}

func (fl *FloatLiteral) expressionNode()        {}
func (fl *FloatLiteral) Pos() lexer.Position    { return posFromToken(fl.Token) }
func (fl *FloatLiteral) EndPos() lexer.Position { return posFromToken(fl.Token) }

type StringLiteral struct {
	Token lexer.Token
	Value string
	Raw   string
}

func (sl *StringLiteral) expressionNode()        {}
func (sl *StringLiteral) Pos() lexer.Position    { return posFromToken(sl.Token) }
func (sl *StringLiteral) EndPos() lexer.Position { return posFromToken(sl.Token) }

type CharLiteral struct {
	Token lexer.Token
	Value string // single Unicode character
	Raw   string
}

func (cl *CharLiteral) expressionNode()        {}
func (cl *CharLiteral) Pos() lexer.Position    { return posFromToken(cl.Token) }
func (cl *CharLiteral) EndPos() lexer.Position { return posFromToken(cl.Token) }

// RegexLiteral represents a JS-style regex literal: /pattern/flags
// The opening delimiter is a single '/', disambiguated from division by
// context (see lexer.isRegexStart). The pattern ends at the next unescaped /,
// followed by optional ASCII flag letters (g, i, m, s, ...).
//
// Examples:
//
//	/abc/        → Pattern="abc", Flags=""
//	/\d+/        → Pattern="\\d+", Flags=""
//	/hello/gi    → Pattern="hello", Flags="gi"
type RegexLiteral struct {
	Token   lexer.Token
	Pattern string // regex pattern content (without delimiters)
	Flags   string // optional flags (e.g. "g", "i", "gi", "m", "s")
}

func (rl *RegexLiteral) expressionNode()        {}
func (rl *RegexLiteral) Pos() lexer.Position    { return posFromToken(rl.Token) }
func (rl *RegexLiteral) EndPos() lexer.Position { return posFromToken(rl.Token) }

type BooleanLiteral struct {
	Token lexer.Token
	Value bool
}

func (bl *BooleanLiteral) expressionNode()        {}
func (bl *BooleanLiteral) Pos() lexer.Position    { return posFromToken(bl.Token) }
func (bl *BooleanLiteral) EndPos() lexer.Position { return posFromToken(bl.Token) }

type NilLiteral struct {
	Token lexer.Token
}

func (nl *NilLiteral) expressionNode()        {}
func (nl *NilLiteral) Pos() lexer.Position    { return posFromToken(nl.Token) }
func (nl *NilLiteral) EndPos() lexer.Position { return posFromToken(nl.Token) }

type PrefixExpression struct {
	Token    lexer.Token
	Operator string
	Right    Expression
}

func (pe *PrefixExpression) expressionNode()     {}
func (pe *PrefixExpression) Pos() lexer.Position { return posFromToken(pe.Token) }
func (pe *PrefixExpression) EndPos() lexer.Position {
	if pe.Right == nil {
		return posFromToken(pe.Token)
	}
	return pe.Right.EndPos()
}

type InfixExpression struct {
	Token    lexer.Token
	Left     Expression
	Operator string
	Right    Expression
}

func (ie *InfixExpression) expressionNode()     {}
func (ie *InfixExpression) Pos() lexer.Position { return posFromToken(ie.Token) }
func (ie *InfixExpression) EndPos() lexer.Position {
	if ie.Right == nil {
		return posFromToken(ie.Token)
	}
	return ie.Right.EndPos()
}

// CoExpression: co <call-expression> | co { ... }
// Colorless async spawn. Two forms, both spawning a PROCEDURE and producing no
// value:
//
//	co worker(1)     spawn `worker-async` (the compiler-monomorphized async
//	                 variant of `worker`). `worker` may not declare a result
//	                 (a method's implicit `self` does not count).
//	co { ... }       spawn the block as an anonymous zero-parameter procedure;
//	                 the block's free variables are captured BY VALUE, i.e. a
//	                 snapshot taken at the spawn.
//
// `co` is not a value, so it may only stand alone as a statement — the parser
// rejects it on the right-hand side of a binding, in an argument position, and
// in a return position. Results travel through a channel instead.
// The user writes the uncolored name `worker`; the `-async` suffix is purely a
// compiler-internal detail over stackless coroutines. The monomorphization
// pass (src/hir) generates `worker-async` from `worker` when it does not
// already exist, and propagates the async coloring transitively upward.
// 🔴 2026-12-10：具名 co 已禁用（c0nm1a1a），coroutine 配置 struct 整体删除。
// Name 仅在内部测试中构造，语义上无用户可见形状；timeout 现在走
// ExpressionStatement.TimeoutMs（来自 #{timeout = <ms>} 行注解）。
// 它仍然不进 spawn 的句柄绑定：句柄由降糖另起合成名（`__agN`）。
type CoExpression struct {
	Token lexer.Token
	// IsThread 标记 `th` 多线程 spawn（`th f(...)` / `th { ... }`）。
	// 与 `co` 共用本节点与两形语法，仅执行边界不同：`co` 是同进程协作式
	// 无栈协程（`-async` 克隆 + 协作调度器），`th` 是同进程 OS 线程
	// （pthread，共享内存、组尾 join）。两者都只在 `awy { ... }` 组内合法。
	IsThread bool
	// Name 是已禁用的具名 `co <name> ...` 名字位；parser 报错时不清掉它，
	// 便于内部测试继续钉死路径，不进 spawn 句柄绑定。
	Name *Identifier
	Call Expression // *CallExpression, or *FunctionLiteral for `co { ... }`
	// TimeoutMs 是内部测试用的旧折叠值；用户侧 timeout 走
	// ExpressionStatement.TimeoutMs（#{timeout = <ms>} 行注解）。
	//
	//   TimeoutMs  毫秒；0 = 不限 ⇒ spawn 点写 deadline，`cancelled()` 到期返回 true
	//
	// 为什么必须由编译器插而不是让用户写：deadline 要在 spawn 那一刻起算，而
	// 用户能写语句的地方（组内）都是 barrier，等写到那里任务可能已经跑完。
	TimeoutMs int64
}

func (ge *CoExpression) expressionNode()     {}
func (ge *CoExpression) Pos() lexer.Position { return posFromToken(ge.Token) }
func (ge *CoExpression) EndPos() lexer.Position {
	if ge.Call == nil {
		return posFromToken(ge.Token)
	}
	return ge.Call.EndPos()
}

// ProcessSpawnStatement — `pr f(args...)` / `pr { ... }`，只在 `awy { ... }` 组内合法。
//
// 2026-12-10 收窄（docs/design/nolang-ipc-task.md §2）：`pr` 起一个**独立进程**
// （`fork`，不 `exec`），与外界的共享状态只有两样 —— 启动那一刻的快照、以及
// `ipc` 端点。语法因此只剩两个形状，没有名字、没有模板、没有配置块：
//
//	pr worker(EP)        ; 新进程跑这一次调用
//	pr { ... }           ; 新进程跑这个块
//
// 旧形态（`pr h { it.meta = ctr{} }` / `pr h pool { ... }` / `pr h = ctr{}`）
// 随 Actor 模型一并退场，parser 直接报 `acform01` —— 不是静默降级。
//
// 与 `co` 的唯一区别是执行边界：`co` 是同进程协程，`pr` 是独立进程。两者共用
// 同一条块提升路径（`parser/lowering.go` 的 `expandProcessSpawns`），区别只在
// 展开出来的调用落在 fork 的哪一侧。
//
// 降糖（见 lowering.go）：
//
//	__ackeepK []ipc.ep = with-cap(n)      ; 被捕获/传入的端点
//	__ackeepK.push(EP)
//	__acpidK = process.process-fork()
//	__acpidK == 0 -> { ipc.child-reset(__ackeepK); <call>; exit(0) }
//	ipc.parent-drop(__ackeepK)
//	__acpids0.push(__acpidK)              ; 组尾 task-group.wait-all
type ProcessSpawnStatement struct {
	Token lexer.Token
	// Form 是 dump 的形态标签（"call" / "body"），**派生字段**：由 parser 在
	// 建节点时按 Call / Body 哪个非空填一次，此后只被 `no ast` 读。
	//
	// 为什么它必须是一个真字段，而不是 dump 里现算的局部变量：`no ast` 的输出
	// 是自举 parser 的逐字节规范，而这份规范的机读形态（`compiler/src/asp.no`）
	// 由 `scripts/gen_ast_spec.py` 从 dump.go **机械抽取** —— 抽取器只认
	// `kv("label", n.Field)` 这种「字段路径」，`kv("label", <局部变量>)` 会被
	// 记成 unclassified 并**静默丢弃**（实测：kind 56 的指令表里只有
	// name/braces/comments/2×CHILD，没有 form 那一条，于是自举 dump 出
	// `ProcessSpawnStatement{}`，与 oracle 的 `{form: call}` 差一个字段）。
	// 让 form 变成字段，两侧就都能表达 —— 这是把「一个局部变量」换成
	// 「一个可反射的派生字段」，不是新增语义：它恒等于 `Call != nil`。
	Form string
	// Call: `pr f(args...)`。与 Body 二选一。
	Call Expression
	// Body: `pr { ... }`。与 Call 二选一。
	Body *BlockStatement
	// TimeoutMs 来自语句级 `#{timeout = <ms>}`（0 = 不限）。`pr` 不是
	// ExpressionStatement，字段必须独立挂在节点上，理由同 ExpressionStatement.TimeoutMs：
	// HIR 重建时 g.sem 为 nil，side-table 不可靠。
	//
	// 语义上 deadline 写在**子进程**的进程级槽（不是父侧 pid）：fork 之后内存已分叉，
	// 只有子进程自己写下的 deadline 才会被它自己的 it.cancelled() 看到。
	TimeoutMs int64
	// 所有 statement 都嵌 CommentedNode：setDoc 的白名单 switch 靠它把
	// 语句上方的注释挂回去，`no fmt` 才不会把说明整段删掉。
	CommentedNode
}

func (s *ProcessSpawnStatement) statementNode()      {}
func (s *ProcessSpawnStatement) Pos() lexer.Position { return posFromToken(s.Token) }
func (s *ProcessSpawnStatement) EndPos() lexer.Position {
	if s.Body != nil {
		return s.Body.EndPos()
	}
	if s.Call != nil {
		return s.Call.EndPos()
	}
	return posFromToken(s.Token)
}

// if
//
// 表層語法標誌（裸 match / wildcard / standalone / wrapper / elif）與 `{` 同行
// 註釋已遷至排版 trivia 表：見 Program.FmtTrivia 的 RTFlag（HasRTFlag/SetRTFlag）
// 與 OpeningBraceCommentOf/SetOpeningBraceComment（原在 SemanticContext，
// Stage 2 遷出）。
type IfExpression struct {
	Token       lexer.Token
	Condition   Expression
	Consequence *BlockStatement
	Alternative *BlockStatement
}

func (ie *IfExpression) expressionNode()     {}
func (ie *IfExpression) Pos() lexer.Position { return posFromToken(ie.Token) }
func (ie *IfExpression) EndPos() lexer.Position {
	if ie.Alternative != nil {
		return ie.Alternative.EndPos()
	}
	return ie.Consequence.EndPos()
}

// for i in [a..b], (a..b], [a..b), (a..b)
type RangeExpression struct {
	Token    lexer.Token // [ or (
	Start    Expression  // a
	End      Expression  // b
	LeftInc  bool        // [ = true, ( = false
	RightInc bool        // ] = true, ) = false
}

func (re *RangeExpression) expressionNode()     {}
func (re *RangeExpression) Pos() lexer.Position { return posFromToken(re.Token) }
func (re *RangeExpression) EndPos() lexer.Position {
	if re.End != nil {
		return re.End.EndPos()
	}
	if re.Start != nil {
		return re.Start.EndPos()
	}
	return posFromToken(re.Token)
}

// nums[..], nums[1..], nums[..3], nums[1..3], nums[1..3), nums(1..3)
type SliceExpression struct {
	Token lexer.Token      // [ or (
	Left  Expression       // 被切割的数组/切片
	Range *RangeExpression // 範圍（nil = [..] 全切片）
}

func (se *SliceExpression) expressionNode()     {}
func (se *SliceExpression) Pos() lexer.Position { return posFromToken(se.Token) }
func (se *SliceExpression) EndPos() lexer.Position {
	if se.Range != nil {
		return se.Range.EndPos()
	}
	return posFromToken(se.Token)
}

// arr[i], vec[i], str[i], map[key]
type IndexExpression struct {
	Token lexer.Token // [
	Left  Expression  // 被索引的對象
	Index Expression  // 索引值
}

func (ie *IndexExpression) expressionNode()     {}
func (ie *IndexExpression) Pos() lexer.Position { return posFromToken(ie.Token) }
func (ie *IndexExpression) EndPos() lexer.Position {
	if ie.Index != nil {
		return ie.Index.EndPos()
	}
	return posFromToken(ie.Token)
}

// u.name = value 欄位賦值
type AssignExpression struct {
	Token lexer.Token
	Left  Expression // DotExpression
	Value Expression
	// IsSynthetic marks a compiler-generated assignment — today the write-back
	// store inside the D9 place-match desugar (a[i]: { ok -> it = v / -> _ }, arms on separate lines; match arms separated by newline)
	// lowers to `a[__idx] = __place`). Like LetStatement.IsSynthetic it keeps
	// validators (e.g. the idxwrite check) from rejecting constructs the
	// compiler itself emits.
	IsSynthetic bool
	// 赋值目标级 `#{...}`：lowering 的 `moveOverflowAnnotations` 会把外层
	// 陈述的 overflow 条目搬到内层赋值表达式上（`x = a + b` 降糖后的写入点），
	// 故本型别必须能携带注解。
	AnnotatedNode
}

func (ae *AssignExpression) expressionNode()     {}
func (ae *AssignExpression) Pos() lexer.Position { return posFromToken(ae.Token) }
func (ae *AssignExpression) EndPos() lexer.Position {
	// 解析錯誤可能留下 nil Value（如 `n = .len` 缺右運算元）。
	// 與 IndexExpression / ExpressionStatement 一致：nil 時回退到 Token 位置，
	// 避免 attachInlineComment 走 EndPos() 時對畸形輸入 panic。
	if ae.Value != nil {
		return ae.Value.EndPos()
	}
	return posFromToken(ae.Token)
}

// 三元運算子
type ConditionalExpression struct {
	Token       lexer.Token
	Condition   Expression
	Consequence Expression
	Alternative Expression
}

func (ce *ConditionalExpression) expressionNode()     {}
func (ce *ConditionalExpression) Pos() lexer.Position { return posFromToken(ce.Token) }
func (ce *ConditionalExpression) EndPos() lexer.Position {
	if ce.Alternative != nil {
		return ce.Alternative.EndPos()
	}
	if ce.Consequence != nil {
		return ce.Consequence.EndPos()
	}
	return posFromToken(ce.Token)
}

// CoalesceExpression 是 option 兜底糖：
//
//	value ? default   只補 nil、保留 err，結果仍是 ?T（可再 ?= 上拋 err）
//	value ?? default  同時補 nil 與 err，結果是裸 T（不可再 ?=）
//
// 禁止 ?/?? 互相嵌套：解析期直接報錯（c0nlc001）。
type CoalesceExpression struct {
	Token    lexer.Token // QUESTION 或 QUESTION_QUESTION
	Operator string      // "?" 或 "??"
	Left     Expression
	Right    Expression
	CommentedNode
}

func (ce *CoalesceExpression) expressionNode()     {}
func (ce *CoalesceExpression) Pos() lexer.Position { return ce.Left.Pos() }
func (ce *CoalesceExpression) EndPos() lexer.Position {
	if ce.Right != nil {
		return ce.Right.EndPos()
	}
	return posFromToken(ce.Token)
}
func (ce *CoalesceExpression) String() string {
	return exprToString(ce.Left) + " " + ce.Operator + " " + exprToString(ce.Right)
}

// CastExpression represents a type cast: expr as Type
// All Nolang integers are stored as i64 in LLVM, so integer-to-integer
// casts are effectively no-ops at the IR level (see codegen in expr.go).
type CastExpression struct {
	Token lexer.Token // the `as` token
	Expr  Expression
	Type  Type
}

func (ce *CastExpression) expressionNode()     {}
func (ce *CastExpression) Pos() lexer.Position { return ce.Expr.Pos() }
func (ce *CastExpression) EndPos() lexer.Position {
	if ce.Type != nil {
		return ce.Type.EndPos()
	}
	return ce.Expr.EndPos()
}
func (ce *CastExpression) String() string {
	if ce.Type != nil {
		return exprToString(ce.Expr) + " as " + ce.Type.String()
	}
	return exprToString(ce.Expr) + " as ?"
}

// IterationExpr unifies the different kinds of for-range iteration.
type IterationExpr struct {
	Token     lexer.Token // the IN or ARROW token
	Variable  string
	Range     *RangeExpression // [a..b] etc.
	RangeStr  string           // string literal iteration
	RangeExpr Expression       // identifier or slice literal
	// IsChan marks a channel receive loop (`v <- ch: { ... }`). The loop
	// variable is bound to a three-state `?T` each round (ok / nil = closed /
	// err = open but empty) and the loop ends after the round that produced
	// nil or err. Distinguishing this at the AST level keeps the lowering from
	// guessing: the same surface shape iterates arrays and channels.
	IsChan bool
	// ChanValue 是通道接收迴圈的第二種形態：迴圈變數綁的是**元素本身**（T），
	// 不是三態 `?T`，且只有收到值的那一輪才跑 body（nil / err 直接結束迴圈）。
	//
	//	<- ch: { ok -> ... nil -> ... }      三態（ChanValue = false）
	//	i <- ch: { co bar(i) }               取元素（ChanValue = true）
	//
	// 判據是**語法**的：body 的第一條陳述若是對迴圈變數的 match（`v: { ... }`），
	// 使用者顯然要自己分辨三態；否則取值即可。見 parseChanLoopBody。
	ChanValue bool
	// ChanSources 保存多通道 select（`i <- c1 | c2 | c3: { ... }`）的全部接收源。
	// 空切片表示普通迭代；單元素且 IsSelect=false 時沿用 RangeExpr 的既有路徑。
	ChanSources []Expression
	// IsSelect 標記多通道 select 循環（單通道不允許通道臂兩層寫法）。
	// 每輪從就緒的通道中取一個值綁給 Variable，全部關閉才結束。
	IsSelect bool
	// SelectBareArms 標記 `i <- c1 | c2: { U -> ... }` 簡寫：body 的裸臂
	// 是對迴圈變數的 match，fmt 據此保留簡寫而不補 `i: { ... }`。
	SelectBareArms bool
}

func (ie *IterationExpr) expressionNode()     {}
func (ie *IterationExpr) Pos() lexer.Position { return posFromToken(ie.Token) }
func (ie *IterationExpr) EndPos() lexer.Position {
	if ie.Range != nil {
		return ie.Range.EndPos()
	}
	if ie.RangeExpr != nil {
		return ie.RangeExpr.EndPos()
	}
	return posFromToken(ie.Token)
}

type ForStatement struct {
	Token     lexer.Token
	Label     string // 循環名稱（空 = 未命名）
	Init      Statement
	Condition Expression
	Update    Statement
	Body      *BlockStatement
	IterRange *IterationExpr // unified iteration (range/str/ident/slice)
	CountExpr Expression     // { } (true) 或 { } * N 語法（舊式 !! { } 已改為 Condition=true）
	// IsCondWrapper 標記此 ForStatement 由 parseLabeledStatement 合成，
	// 將 `#N val: { body }` 包裝為 ForStatement{Condition: *IfExpression, Body: Consequence}。
	// formatter/transpiler 直接讀取此欄位識別合成包裝，
	// 避免依賴 `s.Body == ifExpr.Consequence` 指標相等啟發式。
	IsCondWrapper bool
	// OverflowMode 攜帶區塊級/語句級 #{overflow=wrap|clamp0|min|max|saturate}
	// 註解指定的「整數算術溢位」處理模式。parser 於 propagateBlockScopedOverflow
	// 寫入；貫穿 HIR 重建（parser -> hir -> AST），使 HIR codegen 路徑在 g.sem 為 nil
	// 時仍能解析模式，不依賴語意 side-table。空 = 未標註（預設回傳 option<int>）。
	OverflowMode string
	CommentedNode
}

func (fs *ForStatement) statementNode()         {}
func (fs *ForStatement) Pos() lexer.Position    { return posFromToken(fs.Token) }
func (fs *ForStatement) EndPos() lexer.Position { return fs.Body.EndPos() }

// LabelKind 表示 break/continue 標籤的種類。
// 使用枚舉而非 bool，因為標籤有三種互斥狀態（無/數字/文本），
// bool 只能區分兩種，無法清晰表達「無標籤」這一狀態。
type LabelKind int

const (
	LabelNone    LabelKind = iota // 無標籤（Label 為空字串）
	LabelNumeric                  // 數字標籤 #N（由 LABEL token 產生）
	LabelText                     // 文本標籤（由 IDENT token 產生）
)

type BreakStatement struct {
	Token lexer.Token
	Label string // 跳轉目標循環名稱（空 = 跳出當前循環）
	// LabelKind 標記標籤種類，formatter 直接讀取決定輸出 `#` 前綴還是空格分隔，
	// 避免依賴 isNumericLabel 字串內容啟發式。
	LabelKind LabelKind
	CommentedNode
}

func (bs *BreakStatement) statementNode()         {}
func (bs *BreakStatement) Pos() lexer.Position    { return posFromToken(bs.Token) }
func (bs *BreakStatement) EndPos() lexer.Position { return posFromToken(bs.Token) }

type ContinueStatement struct {
	Token lexer.Token
	Label string // 跳轉目標循環名稱（空 = 繼續當前循環）
	// LabelKind 標記標籤種類，formatter 直接讀取決定輸出 `#` 前綴還是空格分隔，
	// 避免依賴 isNumericLabel 字串內容啟發式。
	LabelKind LabelKind
	CommentedNode
}

func (cs *ContinueStatement) statementNode()         {}
func (cs *ContinueStatement) Pos() lexer.Position    { return posFromToken(cs.Token) }
func (cs *ContinueStatement) EndPos() lexer.Position { return posFromToken(cs.Token) }

// ChanSendStatement is `ch <- value` — a channel send. It is a STATEMENT (not
// an expression) because a send has no value: the channel never blocks and
// never fails in this backend (capacity is an initial size, the queue grows).
//
// Disambiguation from `v <- ch:` (receive loop) is by the LEFT side's declared
// type: a channel-typed LHS makes `<-` a send, anything else keeps the
// for-range meaning. See parseStatement.
type ChanSendStatement struct {
	Token lexer.Token // the `<-` token
	Chan  Expression  // channel-typed left operand
	Value Expression  // payload
	CommentedNode
}

func (cs *ChanSendStatement) statementNode()         {}
func (cs *ChanSendStatement) Pos() lexer.Position    { return posFromToken(cs.Token) }
func (cs *ChanSendStatement) EndPos() lexer.Position { return cs.Value.EndPos() }
func (cs *ChanSendStatement) String() string {
	return exprToString(cs.Chan) + " <- " + exprToString(cs.Value)
}

type ArrayLiteral struct {
	Token    lexer.Token
	Size     Expression
	Elements []Expression
	// WasSliceLiteral 標記此 ArrayLiteral 由 parser 從 SliceLiteral 轉換而來
	// （如 `arr [3]u16 = [1, 2, 3]` 中的右值）。
	// formatter 直接讀取此欄位輸出 slice 風格 `[1, 2, 3]`，
	// 避免依賴 Size.Token.Literal == "[" 的隱式 token 約定。
	WasSliceLiteral bool
}

func (al *ArrayLiteral) expressionNode()     {}
func (al *ArrayLiteral) Pos() lexer.Position { return posFromToken(al.Token) }
func (al *ArrayLiteral) EndPos() lexer.Position {
	if len(al.Elements) > 0 {
		return al.Elements[len(al.Elements)-1].EndPos()
	}
	return posFromToken(al.Token)
}

// MapLiteral represents a map literal: { k1:v1, k2:v2, ... }
// Used in declarations like: m [str]i64 = { 'a':0, 'b':1 }
type MapLiteral struct {
	Token   lexer.Token // {
	Pairs   []MapPair
	MapType *MapType // optional: associated MapType for type inference
}

func (ml *MapLiteral) expressionNode()     {}
func (ml *MapLiteral) Pos() lexer.Position { return posFromToken(ml.Token) }
func (ml *MapLiteral) EndPos() lexer.Position {
	if len(ml.Pairs) > 0 {
		return ml.Pairs[len(ml.Pairs)-1].EndPos()
	}
	return posFromToken(ml.Token)
}
func (ml *MapLiteral) String() string {
	var sb strings.Builder
	sb.WriteString("{ ")
	for i, p := range ml.Pairs {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString(p.String())
	}
	sb.WriteString(" }")
	return sb.String()
}
func (ml *MapLiteral) TokenLiteral() string { return "{" }

type SliceLiteral struct {
	Token    lexer.Token
	Elements []Expression
}

func (sl *SliceLiteral) expressionNode()     {}
func (sl *SliceLiteral) Pos() lexer.Position { return posFromToken(sl.Token) }
func (sl *SliceLiteral) EndPos() lexer.Position {
	if len(sl.Elements) > 0 {
		return sl.Elements[len(sl.Elements)-1].EndPos()
	}
	return posFromToken(sl.Token)
}

type StructField struct {
	Token     lexer.Token
	Name      string
	Type      Type
	ArraySize int64 // >0 = 定長陣列 [N]type
	IsSlice   bool  // true = 切片 []type
	ReadOnly  bool  // true = read-only field modifier
	Sealed    bool  // true = sealed field modifier
	Value     Expression
	// 欄位級 `#{...}`、Doc 註釋（欄位上方獨立成行的 `;`）和行內 `;` 尾隨註釋。
	// CommentedNode embeds AnnotatedNode, so field.Annotations is still valid.
	CommentedNode
}

func (sf *StructField) Pos() lexer.Position { return posFromToken(sf.Token) }
func (sf *StructField) EndPos() lexer.Position {
	if sf.Value != nil {
		return sf.Value.EndPos()
	}
	if sf.Type != nil {
		return sf.Type.EndPos()
	}
	return posFromToken(sf.Token)
}

type EnumValue struct {
	Token lexer.Token
	Name  string
	Value int64
	// Explicit marks whether the value was written with `= <int>` in source.
	// When false (auto-assigned sequential value), the formatter must NOT emit
	// `= <int>` so the bare `red, green, blue` form is preserved. Codegen still
	// uses Value (the sequential index) regardless of Explicit.
	Explicit bool
	// 枚舉值級 `#{...}`（含尾隨寫法）。
	AnnotatedNode
}

// Pos / EndPos 讓 EnumValue 實作 parser.Node，使其能作為語義副表
// （SemanticContext.SetRawAnnotations）的鍵，承載列舉值級 `#{...}` 註解。
func (ev *EnumValue) Pos() lexer.Position { return posFromToken(ev.Token) }
func (ev *EnumValue) EndPos() lexer.Position {
	return posFromToken(ev.Token)
}

type EnumDefinition struct {
	Token  lexer.Token
	Name   string
	Values []*EnumValue
	CommentedNode
}

func (ed *EnumDefinition) statementNode()      {}
func (ed *EnumDefinition) Pos() lexer.Position { return posFromToken(ed.Token) }
func (ed *EnumDefinition) EndPos() lexer.Position {
	if n := len(ed.Values); n > 0 {
		return posFromToken(ed.Values[n-1].Token)
	}
	return posFromToken(ed.Token)
}

// UnionType is a union of multiple Types, e.g. i8 | i16 | ... | u64
type UnionType struct {
	Token lexer.Token
	Types []Type
}

func (ut *UnionType) typeNode()           {}
func (ut *UnionType) Pos() lexer.Position { return posFromToken(ut.Token) }
func (ut *UnionType) EndPos() lexer.Position {
	if len(ut.Types) == 0 {
		return posFromToken(ut.Token)
	}
	return ut.Types[len(ut.Types)-1].EndPos()
}
func (ut *UnionType) String() string {
	parts := make([]string, len(ut.Types))
	for i, t := range ut.Types {
		parts[i] = t.String()
	}
	return strings.Join(parts, " | ")
}

// TypeAlias binds a name to a Type or UnionType.
// Syntax:  name type-expr        (alias, single concrete type)
//
//	name type1 | type2 | ...  (union of two or more types)
type TypeAlias struct {
	Token lexer.Token
	Name  string
	Type  Type       // set when RHS is a single type
	Union *UnionType // set when RHS is a union (mutually exclusive with Type)
	CommentedNode
}

func (ta *TypeAlias) statementNode()      {}
func (ta *TypeAlias) Pos() lexer.Position { return posFromToken(ta.Token) }
func (ta *TypeAlias) EndPos() lexer.Position {
	if ta.Union != nil {
		return ta.Union.EndPos()
	}
	if ta.Type != nil {
		return ta.Type.EndPos()
	}
	return posFromToken(ta.Token)
}

// IsUnion reports whether the alias binds to a union.
func (ta *TypeAlias) IsUnion() bool { return ta.Union != nil }

// TaggedEnumField — 標籤列舉變體的具名載荷欄位（`ok(v t)` 的 `v t`）。
type TaggedEnumField struct {
	Token lexer.Token
	Name  string
	Type  Type
}

// TaggedEnumVariant — 標籤列舉變體（名稱 + 型別）
//
// 兩種寫法：
//
//	name          // 無載荷（unit variant，如 nil）
//	name t        // 單一載荷型別（舊式，空格分隔）
//	name(v t)     // 具名載荷欄位（新式，括號）
//	name(w f64, h f64) // 多載荷欄位
//
// Type 為首個載荷欄位的型別（無載荷則為 nil）；Fields 保留全部具名欄位。
type TaggedEnumVariant struct {
	Token  lexer.Token
	Name   string
	Type   Type
	Fields []*TaggedEnumField
	// FieldNames 保留載荷欄位名（與 Fields 同序；舊式 `name t` 以變體名為欄位名）。
	// 供析構綁定 `rect(w, h) -> ...` 生成 `it.<欄位名>` 提取。
	FieldNames []string
	Index      int64
	// 變體級 `#{...}`（含尾隨寫法）。
	AnnotatedNode
}

// Pos / EndPos 讓 TaggedEnumVariant 實作 parser.Node，使其能作為語義副表
// （SemanticContext.SetRawAnnotations）的鍵，承載變體級 `#{...}` 註解
// （與 StructField 同機制；變體註解不降級到 HIR，由 checker / fmt 直接讀副表）。
func (v *TaggedEnumVariant) Pos() lexer.Position { return posFromToken(v.Token) }
func (v *TaggedEnumVariant) EndPos() lexer.Position {
	if len(v.Fields) > 0 && v.Fields[len(v.Fields)-1].Type != nil {
		return v.Fields[len(v.Fields)-1].Type.EndPos()
	}
	if v.Type != nil {
		return v.Type.EndPos()
	}
	return posFromToken(v.Token)
}

// TaggedEnumDefinition — 標籤列舉：option { ok(v t), nil, err(e str) }
type TaggedEnumDefinition struct {
	Token    lexer.Token
	Name     string
	Variants []*TaggedEnumVariant
	// Builtin 表示此列舉為內建（`#{buildin}` 標註）：變體用於匹配/窮盡性檢查，
	// 但底層表示與構造由 runtime/builtin 提供，不產生使用者可見的 struct/union。
	Builtin bool
	CommentedNode
}

func (ted *TaggedEnumDefinition) statementNode()      {}
func (ted *TaggedEnumDefinition) Pos() lexer.Position { return posFromToken(ted.Token) }
func (ted *TaggedEnumDefinition) EndPos() lexer.Position {
	if n := len(ted.Variants); n > 0 {
		last := ted.Variants[n-1]
		if last.Type != nil {
			return last.Type.EndPos()
		}
		return posFromToken(last.Token)
	}
	return posFromToken(ted.Token)
}

type InterfaceMethod struct {
	Token             lexer.Token
	Name              string       // method name (e.g. "gt") — dotted prefix lives in Receiver
	Parameters        []*Parameter // method parameter names and types
	IsVariadic        bool         // method has variadic parameter (..t)
	Results           []*Parameter // method result declarations: (res type)
	Receiver          string       // "" for normal methods, "t" for generic-receiver methods (e.g. t.gt)
	IsGenericReceiver bool         // true when Receiver is a type variable (e.g. the single letter "t")
}

type InterfaceDefinition struct {
	Token      lexer.Token
	Name       string
	Implements []string // 繼承的介面列表（空 = 無）
	Methods    []*InterfaceMethod
	CommentedNode
}

func (id *InterfaceDefinition) statementNode()      {}
func (id *InterfaceDefinition) Pos() lexer.Position { return posFromToken(id.Token) }
func (id *InterfaceDefinition) EndPos() lexer.Position {
	if n := len(id.Methods); n > 0 {
		return posFromToken(id.Methods[n-1].Token)
	}
	return posFromToken(id.Token)
}

type StructDefinition struct {
	Token      lexer.Token
	Name       string
	Implements []string // 實現的介面列表（空 = 無）
	Fields     []*StructField
	// Builtin 標記 `#{buildin}`：這份 struct 聲明只是「編譯器內建佈局」的欄位
	// 型別來源 / 佈局說明。真實佈局由 MIR 手寫描述符（str / vec / txt）或編譯期
	// 常量（arr 的 .len）提供；LSP 的 hover / 跳轉 / 補全走 parser.BuiltinTypes()。
	//
	// 它不得參與模組前綴（否則聲明被改名成 txt.txt ⇒ %txt_txt、方法被改名成
	// txt.txt.to-str ⇒ unknown callee txt.to-str），也不得覆蓋 MIR 佈局表。
	// 換言之：帶此標記的 struct 在語義上不存在，只在 AST 裡存在。
	Builtin bool
	CommentedNode
}

func (sd *StructDefinition) statementNode()      {}
func (sd *StructDefinition) Pos() lexer.Position { return posFromToken(sd.Token) }
func (sd *StructDefinition) EndPos() lexer.Position {
	if len(sd.Fields) > 0 {
		return sd.Fields[len(sd.Fields)-1].EndPos()
	}
	return posFromToken(sd.Token)
}

type StructLiteral struct {
	Token  lexer.Token
	Type   string
	Fields []*StructField
}

func (sl *StructLiteral) expressionNode()     {}
func (sl *StructLiteral) Pos() lexer.Position { return posFromToken(sl.Token) }
func (sl *StructLiteral) EndPos() lexer.Position {
	if len(sl.Fields) > 0 {
		return sl.Fields[len(sl.Fields)-1].EndPos()
	}
	return posFromToken(sl.Token)
}
