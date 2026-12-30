package checker

import (
	"fmt"
	fs "io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/lizongying/nolang/i18n"

	nolang "github.com/lizongying/nolang"
	"github.com/lizongying/nolang/builtin"
	"github.com/lizongying/nolang/cache"
	"github.com/lizongying/nolang/hir"
	"github.com/lizongying/nolang/lexer"
	pkg "github.com/lizongying/nolang/package"
	"github.com/lizongying/nolang/parser"
	"github.com/lizongying/nolang/ty"
)

// identIndexReadOnLine 報告該行是否含「直接變數基底」索引讀取 `base[i]`：base 結尾為
// 識別符 / `)` / `]`，且 `[` 之後不是範圍 `[0..`、不是 `[?]`、也不是空括號
// （切片型別 `[]T`）。DotExpression 基底 `.[i]` / `.field[i]` 因 `[` 前為 `.`
// 而不匹配，故不被當作可處理的直接索引讀取。
//
// 注意：使用手動掃描而非 regexp，因 Go 的 RE2 引擎不支援 `(?!...)` 負向先行斷言。
func identIndexReadOnLine(s string) bool {
	isBase := func(c byte) bool {
		return c == ')' || c == ']' ||
			(c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '_'
	}
	for i := 0; i < len(s); i++ {
		if s[i] != '[' {
			continue
		}
		if i == 0 || !isBase(s[i-1]) {
			continue
		}
		after := s[i+1:]
		if len(after) == 0 || after[0] == ']' { // []T 切片型別
			continue
		}
		if after[0] == '?' { // [?]
			continue
		}
		// 範圍 [0..n)：base 後緊跟數字且隨後出現 ".."
		if after[0] >= '0' && after[0] <= '9' {
			if end := strings.IndexByte(after, ']'); end >= 2 && after[1] == '.' && after[2] == '.' {
				continue
			}
		}
		if strings.IndexByte(after, ']') >= 0 {
			return true
		}
	}
	return false
}

// Migrated from build/transpiler.go: semantic-checker subsystem
// (validators + module/type resolution helpers).

// errVariantPayloadType 是内建 option 的 err 变体载荷型别，也就是 match 的
// `err ->` 臂里隐式绑定 `it` 的型别。它必须与 std/global.no 里
// `option { ok(v t), nil, err(e ...) }` 的宣告一致，且与 mir 侧
// Module.OptionErrRaw 一致——三者任一漂移，`it` 的型别就会和 codegen 真正
// 存进载荷槽的东西对不上（历史上 str 恰好是 24 字节能塞进槽，err.err 则是
// 装箱指针，读侧要解箱）。
const errVariantPayloadType = "err.err"

var validationFuncTypes map[string]string

// validationStructNames holds the set of struct type names defined in the
// current program. Used by ValidateUndefinedVars to distinguish struct type
// names (e.g. `s` in `s { x i64 }`) from struct instances (e.g. `s0 = s {}`).
// When a DotExpression like `s.x = 7` appears, if the receiver `s` is a struct
// type name but not a defined variable (instance), it's an error.
var validationStructNames map[string]bool

// validationDeclaredLocals holds the parser's function-wide declared variable
// set for the program currently being validated. It is used only to sharpen the
// diagnostic: a name that is declared somewhere (e.g. inside a nested block or
// another function) but not visible at the use site gets a hint about how to
// declare it in the enclosing scope. Guarded by validationMu.
var validationDeclaredLocals map[string]bool

func inferExprType(expr parser.Expression, varTypes map[string]string, funcTypes map[string]string, selfType string) string {
	if expr == nil {
		return ""
	}
	switch e := expr.(type) {
	case *parser.IntegerLiteral:
		// 十六進位字面量（0xNN）的推斷寬度必須跟字面量真實取值走，不能
		// 無腦壓成 byte：一個寬常數（如 sha256/hmac/hkdf 裡的 0x428a2f98）
		// 一旦被記成 i8，後續 `h = 0x428a2f98` 的變數雖然按字面量真實寬度
		// 存進 i64 全域槽，codegen 卻按 i8 讀取 → load 寬度不符 / 結果錯位，
		// 且在 `& 0xFFFFFFFF` 這類遮罩的 store 路徑對結果調 wrapIntToStorage
		//（假定輸入是 i64）直接 IR 驗證崩潰（'%cN' defined with type 'i8' but
		// expected 'i64'）。MIR 把所有整數存在 i64 槽，所以「塞得進單 byte 才
		// 給 byte，否則給 i64」既保留 0xFF 這類 byte/char 既有語境，又避免
		// 把多 byte 常數壓窄而破壞 crypto 等依賴寬位模式的正整數演算法。
		raw := e.Token.Literal
		if len(raw) > 2 && raw[0] == '0' && (raw[1] == 'x' || raw[1] == 'X') {
			if v, err := strconv.ParseUint(raw[2:], 16, 64); err == nil && v <= 0xFF {
				return "byte"
			}
			return "i64"
		}
		return "i64"
	case *parser.FloatLiteral:
		return "f64"
	case *parser.StringLiteral:
		return "str"
	case *parser.BooleanLiteral:
		return "bool"
	case *parser.CharLiteral:
		return "char"
	case *parser.RegexLiteral:
		return "regexp"
	case *parser.Identifier:
		// Implicit receiver: `.len` parses to DotExpression{Receiver: self}
		// (parser/expr.go), and an explicit `self.len` reaches here as the
		// bare Identifier "self". `self` is never a local, so without this
		// case its type resolves to "" and every self-field access looks like
		// an unknown receiver. The two DotExpression branches below already
		// special-case `self`; this makes the base case agree with them.
		if e.Value == "self" && selfType != "" {
			return selfType
		}
		if t, ok := varTypes[e.Value]; ok {
			// Function-type variable: return simplified "fn" marker
			if strings.HasPrefix(t, "fn(") {
				return "fn"
			}
			return t
		}
		return "" // 未知變數
	case *parser.CallExpression:
		// bigint 家族呼叫的型別補斷必須放在所有查表**之前**：下方 ident 分支
		// 有多處提前 return ""，而單檔 `no fmt` 解析時 funcTypes 為空、std
		// 尚未合併，`acc = bigint.zero()` 會推不出型別 ⇒ acc 被保守視為整數
		// ⇒ `acc = acc * radix` 上的 #{overflow=wrap} 被誤判為「有效」而保留。
		// 詳見 inferBigintCallType（只認確定回傳 bigint 的呼叫）。
		if t := inferBigintCallType(e, varTypes); t != "" {
			return t
		}
		// 1. 檢查內建函數
		if ident, ok := e.Function.(*parser.Identifier); ok {
			for _, m := range builtin.BuiltinMethodList {
				if m.MethodName == ident.Value {
					if len(m.Return) > 0 {
						return m.Return[0].String()
					}
				}
			}
			// 2. 檢查用戶定義的函數（含 extern）
			if retType, exists := funcTypes[ident.Value]; exists {
				// FFI ptr 型別在 Nolang 層以 i64 儲存（透過 ptrtoint/inttoptr 轉換）
				// ptr 可能是 "ptr <nil>"（不透明指標）或 "ptr T"（具型別指標）
				if strings.HasPrefix(retType, "ptr") {
					return "i64"
				}
				return retType
			}
			// 跨模組函數呼叫（定義在 std 模組中，vet 階段尚未 merge），
			// 對已知回傳 str 的函數直接推斷，避免變數型別缺失
			switch ident.Value {
			case "char-to-str", "i64-to-str", "f64-to-str", "bool-to-str", "byte-to-str":
				return "str"
			}
			// 合併/扁平化 std 程序中，方法呼叫被展平為
			// CallExpression{Function: Identifier "f64.sin"}（build/transpiler.go），
			// 且 ovfhndld 推斷路徑以 funcTypes=nil 呼叫本函式，上方查表全落空 →
			// 隱式 self 浮點方法（.sin()/.cos()/.exp() 等）推斷為 ""，變數未登記型別，
			// 下游 `s / c` 誤報整數溢位。此處補查 std 原始型別浮點方法預置表（仿
			// DotExpression 分支 220 行），扁平識別符 "f64.sin" 直接命中 key。
			if retType, exists := stdPrimitiveFloatMethodTypes[ident.Value]; exists {
				return retType
			}
			return ""
		}
		// 4. 檢查 struct 方法調用（DotExpression）
		if dot, ok := e.Function.(*parser.DotExpression); ok {
			// 注意：此處不得按方法名（to-f64 / to-f32）無條件回傳 f64/f32。
			// 模組函式 `yaml.to-f64()`（回 ?f64，見 std/yaml.no）、str 接收者
			// `'123'.to-f64()`（回 ?f64）、使用者自訂模組的 `m.to-f64()` 都可能
			// 叫這個名字；無條件回 f64 會截斷 resolveArgExprType → calleeResultType
			// 的簽名表查詢，把 `f-of(...)` 誤報成 6fgg3htw。接收者型別推不出就
			// 沉默（回 ""），交下游簽名表 / LLVM 驗證。浮點溢出規則另在
			// float_overflow.go:78-87 按方法名判定 to-f64/to-f32 的浮點性，
			// 不依賴這裡的回傳型別推斷。
			var typeName string
			if recv, ok := dot.Receiver.(*parser.Identifier); ok {
				if recv.Value == "self" {
					// 從當前方法的 self 參數獲取類型
					typeName = selfType
					if typeName == "" {
						// selfType 未透傳（如 registerInferredNonIntLet 以空 selfType 呼叫
						// 推斷）時，回退到型別表登記的接收者型別 `self`，使 `.sin()` 這類
						// 隱式 self 方法呼叫仍能解析回傳型別（否則 typeName 空 → 整個呼叫
						// 推斷失敗 → 冗餘標註刪除後 `s = .sin()` 誤報整數溢位）。
						typeName = varTypes["self"]
					}
				} else if recvType, exists := varTypes[recv.Value]; exists {
					typeName = recvType
				}
			} else if _, ok := dot.Receiver.(*parser.StringLiteral); ok {
				// 字串字面量接收者（如 '123'.to-i64()）→ str 型別
				typeName = "str"
			} else if innerDot, ok := dot.Receiver.(*parser.DotExpression); ok {
				// struct field 方法調用（如 .field.method() 即 self.field.method()）
				// 遞迴推斷接收者型別
				if innerRecv, ok := innerDot.Receiver.(*parser.Identifier); ok && innerRecv.Value == "self" {
					// self.field → 查 struct 定義取得 field 型別
					if validationStructFields != nil {
						if fields, ok := validationStructFields[selfType]; ok {
							if fieldType, ok := fields[innerDot.Property]; ok {
								typeName = fieldType
							}
						}
					}
				}
			} else if _, ok := dot.Receiver.(*parser.IndexExpression); ok {
				// 陣列元素接收者（如 arr[i].slice(...)）— 元素型別無法靜態推斷，
				// 返回空字串跳過型別檢查，由 LLVM 端驗證
				return ""
			}
			if typeName != "" {
				// 整數家族方法（to-str/to-i64 等）在 builtin/stdlib 以 int.* 統一註冊，
				// transpiler 也會將 i64.to-str() 重寫為 int.to-str()。校驗器同步歸一化，
				// 才能正確推斷回傳型別（例如 dns.no 的 a.to-str()）。
				if isValidationIntType(typeName) {
					switch dot.Property {
					case "to-str":
						return "str"
					case "to-i64":
						return "i64"
					case "to-u64":
						return "u64"
					case "to-bool":
						return "bool"
					case "to-f64":
						return "f64"
					case "to-f32":
						return "f32"
					}
				}
				// 掛起式異步通道方法：send 固定回傳 ?bool，recv 回傳 ?T
				// （T 為通道元素型別）。推斷出的 option 型別讓無標註的
				// `s = ch.send(v)` / `v = ch.recv()` 在 checker 與 MIR 一致。
				if strings.HasPrefix(typeName, "chan[") && strings.HasSuffix(typeName, "]") {
					switch dot.Property {
					case "send":
						return "?bool"
					case "recv":
						return "?" + typeName[len("chan["):len(typeName)-1]
					}
				}
				methodName := typeName + "." + dot.Property
				if retType, exists := funcTypes[methodName]; exists {
					return retType
				}
				// 查詢內建方法（如 i64.to-str, str.to-i64, str.to-bool 等）
				for _, m := range builtin.BuiltinMethodList {
					if m.MethodName == methodName && len(m.Return) > 0 {
						return m.Return[0].String()
					}
				}
				// std 原始型別浮點/捨入方法（f64.exp、f64.floor 等）以 #{buildin}
				// 定義於 std/number.no：單檔解析（`no fmt` 的冗餘判定）或 std 未合併
				// 的 vet 階段，funcTypes / BuiltinMethodList 都查不到，回傳型別在此
				// 預置表補斷（仿 ValidatePrintFormat 的 stdlibMethodTypes 做法）。
				// 僅限原始型別接收者——struct 名可能與方法名撞 key（如 f64.exp 的
				// "exp"），自定義 struct 方法必須走上方 funcTypes。
				if isValidationIntType(typeName) || typeName == "f64" || typeName == "f32" || typeName == "str" || typeName == "byte" || typeName == "char" || typeName == "bool" {
					if retType, exists := stdPrimitiveFloatMethodTypes[methodName]; exists {
						return retType
					}
				}
				// typeName 已知但方法定義在 std 模組中（vet 階段尚未 merge），
				// 無法推斷回傳型別；返回空字串跳過型別檢查，由 LLVM 端驗證
				// 例外：slice/array/str 的常用方法直接推斷，避免格式字串檢查誤報
				if ty.IsContainerRaw(typeName) {
					switch dot.Property {
					case "len", "cap", "index", "index-from":
						return "i64"
					case "slice", "copy", "repeat":
						return typeName
					case "to-str":
						return "str"
					}
				}
				return ""
			}
			// typeName 為空：可能是模組限定的內建呼叫（如 math.char-to-str(13)）。
			// 此時接收者是模組名（非本作用域變數），對應裸內建回傳 str。
			if recv, ok := dot.Receiver.(*parser.Identifier); ok {
				if _, isVar := varTypes[recv.Value]; !isVar {
					// 模組限定函數呼叫（如 math.sin、sha1.sha1）：
					// 接收者為模組名而非變數，以裸函數名查 funcTypes。
					//
					// 🔴 裸名 key 在合併後的 program 裡是**跨模組共用**的：
					// `dns.dial`、`quic.dial`、`proxy.dial` 都叫 `dial`，回傳型別
					// 卻分別是 `fd` / `?conn` / `fd`。命中裸名之後必須用 std 簽名
					// 表的**全名** `m.f` 對一次帳：兩者不一致就說明裸名命中的是別的
					// 模組的同名函式，此時寧可沉默（回空字串 ⇒ 下游跳過型別檢查），
					// 也不要把別人的型別套上去。
					//
					// 實際症狀（tls.no:5186/5242）：`tcpfd = dns.dial(host, port)`
					// 被記成 `?conn`，接著 `.fd = tcpfd` 報「cannot assign ?conn
					// value to fd field target」(15w45dqk) —— 而 dns.dial 其實回
					// 普通 `fd`（見 src/std/net/tls.no:5179 與 test/README §5.2m ②）。
					//
					// 注意這裡**不做正向查表**：std 表能解析出大量先前未知的型別，
					// 一律採用會把 `fd = net.net-dial(...)`（fd 是 i64 的 newtype）
					// 這類既有寫法打成硬錯誤。只在裸名已命中時做否決。
					if retType, exists := funcTypes[dot.Property]; exists {
						if t := stdEntryResultType(recv.Value + "." + dot.Property); t != "" && t != retType {
							return ""
						}
						return retType
					}
					switch recv.Value + "." + dot.Property {
					case "math.char-to-str":
						return "str"
					}
					switch dot.Property {
					case "char-to-str", "i64-to-str", "f64-to-str", "bool-to-str", "byte-to-str":
						return "str"
					}
				}
			}
		}
		// 接收者型別未知（如跨模組函數返回的變數、struct field 存取結果等），
		// 無法推斷回傳型別；返回空字串跳過型別檢查，由 LLVM 端驗證
		return ""
	case *parser.CoExpression:
		// `co f(x)` 的回傳型別與 `f(x)` 相同：monomorphization 在 checker
		// 之後的 ASTToHIR 階段才發生，此處 e.Call 仍是原始同步呼叫 f(x)。
		// 直接遞迴推斷內部呼叫，使 `r str = co echo(a)` 能正確取得 echo 的
		// 回傳型別，而非落入 default 預設的 i64（否則非 i64 回傳會報錯
		// "cannot assign i64 value to str variable"）。
		return inferExprType(e.Call, varTypes, funcTypes, selfType)
	case *parser.InfixExpression:
		// 簡單推斷：比較與邏輯運算返回 bool，算術返回左運算元型別，
		// 位元/移位運算僅在左運算元為具體整數型別時返回該型別（避免泛型型別參數回傳非整數型別）
		switch e.Operator {
		case "==", "!=", "<", ">", "<=", ">=", "&&", "||":
			return "bool"
		case "+", "-", "*", "/":
			// 根據左運算元推斷型別
			leftType := inferExprType(e.Left, varTypes, funcTypes, selfType)
			if leftType != "" {
				return leftType
			}
			// 左運算元未知時（如 `.to-f64()` 接收者型別不可知）回退右運算元，
			// 但只在右側是浮點時採用：`(i as f64) / 4.0` 的型別必須能推出 f64，
			// 否則變數型別留空 → `s + v` 上的 `#{overflow=inf}` 被判成無效。
			// 整數不做這個回退：那會把先前「未知即沉默」的整數運算記成 i64，
			// 在 std 上憑空長出 ovfhndld。
			rightType := inferExprType(e.Right, varTypes, funcTypes, selfType)
			if isFloatType(ty.StripOptionRaw(rightType)) {
				return ty.StripOptionRaw(rightType)
			}
			return ""
		case "&", "|", "^", "<<", ">>":
			// 位元/移位運算：僅當左運算元為具體整數型別時回傳該型別，
			// 否則返回空字串（未知型別），跳過型別檢查
			leftType := inferExprType(e.Left, varTypes, funcTypes, selfType)
			if leftType != "" && intTypeBits(leftType) > 0 {
				return leftType
			}
			return ""
		default:
			return ""
		}
	case *parser.CastExpression:
		// 強轉表達式的型別即目標型別
		if e.Type != nil {
			return e.Type.String()
		}
		return ""
	case *parser.PrefixExpression:
		if e.Operator == "!" {
			return "bool"
		}
		// 前綴正負號傳遞內層表達式的型別
		return inferExprType(e.Right, varTypes, funcTypes, selfType)
	case *parser.DotExpression:
		// Struct field access: look up receiver type in varTypes,
		// then resolve field type from validationStructFields.
		if validationStructFields != nil {
			var typeName string
			if recv, ok := e.Receiver.(*parser.Identifier); ok {
				if recv.Value == "self" {
					typeName = selfType
					if typeName == "" {
						typeName = varTypes["self"]
					}
				} else if t, exists := varTypes[recv.Value]; exists {
					typeName = t
				}
			} else if rt := inferExprType(e.Receiver, varTypes, funcTypes, selfType); rt != "" {
				// 巢狀路徑：`p.nodes[i].str-val` 的 Receiver 是 IndexExpression，
				// 不是純識別符。遞迴推斷它的型別（[4]json-value 的元素 → json-value），
				// 才能查到 `str-val` 這個欄位。沒有這一步，任何「陣列元素再取欄位」
				// 的路徑都推不出型別。
				// （舊註解說這會讓 checkReadOnlyLenAssign 在巢狀路徑失效、需要補洞 ——
				//  那是錯的：欄位的 `X.len = n` 本來就是支援的增長操作，見
				//  checkReadOnlyLenAssign 上的說明與 tests/len-assign-grow.no。）
				typeName = rt
			}
			if typeName != "" {
				// Unwrap optional `?T` to its inner struct type so field access
				// on an option value (`opt.field`) resolves against T's fields.
				// Handles both Nolang-style `?test-conn` and LLVM-style `%test-conn`.
				unwrapped := typeName
				if ty.IsOptionRaw(unwrapped) {
					unwrapped = unwrapped[1:]
				}
				unwrapped = strings.TrimPrefix(unwrapped, "%")
				if fields, ok := validationStructFields[unwrapped]; ok {
					if fieldType, ok := fields[e.Property]; ok {
						return fieldType
					}
				}
			}
		}
		// Array/slice/str .len and .cap property access returns i64.
		// str .len-bytes is the byte-length property (compiler builtin, mirrors old .len).
		if recv, ok := e.Receiver.(*parser.Identifier); ok {
			t := ""
			if recv.Value == "self" {
				t = selfType
				if t == "" {
					t = varTypes["self"]
				}
			} else if tt, exists := varTypes[recv.Value]; exists {
				t = tt
			}
			if t != "" && (strings.HasPrefix(t, "[]") || (strings.HasPrefix(t, "[") && strings.Contains(t, "]")) || t == "str") {
				switch e.Property {
				case "len", "cap", "len-bytes":
					return "i64"
				}
			}
		}
		return ""
	case *parser.IndexExpression:
		// Array/slice element access: str 下标返回 char（2026-09-06）。
		// txt 下标自 code-point 化後與 str 一致：`t[i]` 回傳碼點 char（越界 -1），
		// `t[i] = v` 亦以碼點寫入（重編碼＋搬移，255 位元組上限）。
		if e.Left != nil {
			lt := inferExprType(e.Left, varTypes, funcTypes, selfType)
			if lt == "str" || lt == "txt" {
				return "char"
			}
			// 陣列 / 切片元素型別：`[4]json-value` → `json-value`、`[]i64` → `i64`、
			// `[2][3]i64` → `[3]i64`（只剝最外層）。
			// 之前這裡一律回傳 ""，所以 `p.nodes[i].str-val` 這種「陣列元素再取欄位」
			// 的巢狀路徑完全推不出型別，任何依賴推斷的檢查（唯讀容器欄位寫入等）
			// 在巢狀路徑上都無從下手。
			if strings.HasPrefix(lt, "[") {
				if elem := extractArrayElemType(lt); elem != "" {
					return elem
				}
			}
		}
		// 其他下标无法在此可靠推断元素类型
		return ""
	case *parser.SliceExpression:
		// Slicing [N]T returns []T; slicing str returns str
		if e.Left != nil {
			leftType := inferExprType(e.Left, varTypes, funcTypes, selfType)
			if ty.IsContainerRaw(leftType) {
				if idx := strings.LastIndex(leftType, "]"); idx >= 0 && idx+1 < len(leftType) {
					return "[]" + leftType[idx+1:]
				}
			}
			if leftType == "str" {
				return "str"
			}
			return leftType
		}
		return ""
	case *parser.GroupedExpression:
		return inferExprType(e.Expression, varTypes, funcTypes, selfType)
	case *parser.ConditionalExpression:
		// 三元運算子：從兩分支推斷型別
		consequenceType := inferExprType(e.Consequence, varTypes, funcTypes, selfType)
		alternativeType := inferExprType(e.Alternative, varTypes, funcTypes, selfType)
		if consequenceType == alternativeType && consequenceType != "" {
			return consequenceType
		}
		if consequenceType != "" {
			return consequenceType
		}
		return ""
	case *parser.StructLiteral:
		// A struct literal `name{}` has the type of the struct itself.
		if e.Type != "" {
			return e.Type
		}
		// 無顯式型別名：左側賦值目標已標示型別，返回空字串由型別檢查器跳過
		return ""
	case *parser.ArrayLiteral:
		// Array literal v[1, 2, ...] → infer type from elements
		if len(e.Elements) > 0 {
			elemType := inferExprType(e.Elements[0], varTypes, funcTypes, selfType)
			if elemType != "" {
				return fmt.Sprintf("[%d]%s", len(e.Elements), elemType)
			}
		}
		return ""
	case *parser.SliceLiteral:
		// Slice literal [1, 2, ...] → infer type from elements
		if len(e.Elements) > 0 {
			elemType := inferExprType(e.Elements[0], varTypes, funcTypes, selfType)
			if elemType != "" {
				return fmt.Sprintf("[]%s", elemType)
			}
		}
		return ""
	case *parser.FunctionLiteral:
		// Phase 1: anonymous function literals are typed with the simplified "fn" marker.
		// Phase 2 may derive the precise FunctionType signature.
		return "fn"
	case *parser.MapLiteral:
		// Map literal { k:v, ... } → infer type from associated MapType if present
		if e.MapType != nil {
			return e.MapType.String()
		}
		// Fallback: infer from first pair's key/value types
		if len(e.Pairs) > 0 {
			keyType := inferExprType(e.Pairs[0].Key, varTypes, funcTypes, selfType)
			valType := inferExprType(e.Pairs[0].Value, varTypes, funcTypes, selfType)
			if keyType != "" && valType != "" {
				return "[" + keyType + "]" + valType
			}
		}
		return ""
	case *parser.SurfaceMatch:
		// S1：糖形態 match 作為值，型別由各臂末值**統一**得出（2026-11-20 規定）：
		//
		//   - 全臂都是 t            → t
		//   - t 與 ?t 共存          → ?t
		//   - no 臂（return / break / continue / `_` 丟棄）是么元，被吸收：
		//     t|no = t、?t|no = ?t
		//   - 推斷不出型別的臂（""）忽略，以有型別的臂為準
		//   - 基型不一致（如 i64 vs str）→ 衝突：此處回 ""，由 validateStmtTypes
		//     的值 match 臂一致性檢查報錯（inferExprType 沒有錯誤通道）。
		//
		// 舊行為「第一個非空臂的型別即整個 match 的型別」已廢除——那是 `n =
		// ARR[0] + 1: { ok -> it; -> ARR[0] }` 被推斷成 plain i64、`r = n` 放行
		// 隱含解包的根源。
		u, _, _, _ := surfaceMatchValueType(e, varTypes, funcTypes, selfType)
		return u
	case *parser.IfExpression:
		// `x = cond -> v` (short-circuit pipeline) and `x = subject: { arms }`
		// (a match used as a value) both lower to an if-chain whose VALUE is an
		// arm's trailing expression. Falling through to the `default` returned
		// "i64" for every one of them, so `s = cond -> 'new'` failed with
		// "cannot assign i64 value to str variable" — and so did the
		// pre-existing match-as-value form. The else-chain is itself an
		// IfExpression, so recursing into the alternative walks to the last arm.
		if t := blockTrailingExprType(e.Consequence, varTypes, funcTypes, selfType); t != "" {
			return t
		}
		return blockTrailingExprType(e.Alternative, varTypes, funcTypes, selfType)
	default:
		return "i64"
	}
}

// blockTrailingExpr reports the value expression a block yields when it is used
// as an expression: its last statement, when that statement is a bare
// expression (MIR captures exactly that; see captureArmValue). A block ending in
// an assignment or a call-with-no-value yields nothing, hence nil.
func blockTrailingExpr(b *parser.BlockStatement) parser.Expression {
	if b == nil || len(b.Statements) == 0 {
		return nil
	}
	last := b.Statements[len(b.Statements)-1]
	es, ok := last.(*parser.ExpressionStatement)
	if !ok {
		return nil
	}
	return es.Expression
}

// blockTrailingExprType reports the type of the value a block yields when it is
// used as an expression: its last statement, when that statement is a bare
// expression (MIR captures exactly that; see captureArmValue). A block ending in
// an assignment or a call-with-no-value yields nothing, hence "".
func blockTrailingExprType(b *parser.BlockStatement, varTypes map[string]string, funcTypes map[string]string, selfType string) string {
	if e := blockTrailingExpr(b); e != nil {
		return inferExprType(e, varTypes, funcTypes, selfType)
	}
	return ""
}

type ValidateResult struct {
	Line      int
	Column    int
	EndColumn int
	File      string // 来源文件（节点级，用于合併模式下跳过 std）；空则由 RunAllLints 回退归因
	Message   string
	TraceID   string
	// Fixes 是該診斷可套用的修復建議（Nolang 源片段 + 替換 span）。為空表示無修復。
	Fixes []parser.DiagnosticFix
}

func ValidateEmbedAnnotations(program *parser.Program, sourcePath string) []ValidateResult {
	var results []ValidateResult
	for _, stmt := range program.Statements {
		ls, ok := stmt.(*parser.LetStatement)
		if !ok {
			continue
		}
		// 查找 embed 註解（經由 side-table）
		var embedPath string
		var embedEntry *parser.AnnotationEntry
		for _, annot := range program.Sem.AnnotationsOf(ls) {
			if annot.Key != "embed" {
				continue
			}
			embedEntry = annot
			if sv, ok := annot.Value.(*parser.AnnotationStringValue); ok {
				embedPath = sv.Value
			} else if iv, ok := annot.Value.(*parser.AnnotationIdentValue); ok {
				embedPath = iv.Value
			}
		}
		if embedEntry == nil {
			continue
		}

		line := ls.Token.Line
		col := ls.Token.Column

		// 規則 2：不能與顯式 Value 共存
		if ls.Value != nil {
			results = append(results, ValidateResult{
				TraceID: "6qca9xu4",
				Line:    line,
				Column:  col,
				Message: i18n.T("6qca9xu4", "embed: cannot combine with explicit value"),
			})
		}

		// 規則 1：必須是 []byte / [N]byte / fs.embed 類型
		if ls.Type == nil {
			results = append(results, ValidateResult{
				TraceID: "238u1xr7",
				Line:    line,
				Column:  col,
				Message: i18n.T("238u1xr7", "embed: only []byte / [N]byte / fs.embed declarations are supported, got untyped declaration"),
			})
		} else {
			typeStr := ls.Type.String()
			isByteSlice := false
			isFsEmbed := false
			// 檢查是否為 []byte 或 [N]byte
			if st, ok := ls.Type.(*parser.SliceType); ok {
				if et, ok := st.Elem.(*parser.NamedType); ok {
					if et.Value == "byte" || et.Value == "u8" {
						isByteSlice = true
					}
				}
			}
			if at, ok := ls.Type.(*parser.ArrayType); ok {
				if et, ok := at.Elem.(*parser.NamedType); ok {
					if et.Value == "byte" || et.Value == "u8" {
						isByteSlice = true
					}
				}
			}
			// 檢查是否為 fs.embed（目錄嵌入）
			if nt, ok := ls.Type.(*parser.NamedType); ok {
				if nt.Value == "fs.embed" {
					isFsEmbed = true
				}
			}
			if !isByteSlice && !isFsEmbed {
				results = append(results, ValidateResult{
					TraceID: "4y6hz2la",
					Line:    line,
					Column:  col,
					Message: i18n.T("4y6hz2la", "embed: only []byte / [N]byte / fs.embed declarations are supported, got %s", typeStr),
				})
			}
		}

		// 規則 3：文件/目錄必須存在
		if embedPath != "" {
			// 與 import 路徑一致：前置 "/" 表示相對於工作區根目錄（不是文件系統絕對路徑）
			embedRel := strings.TrimPrefix(embedPath, "/")
			resolvedPath := filepath.Join(pkg.ResolveEmbedBase(sourcePath), embedRel)
			info, err := os.Stat(resolvedPath)
			if err != nil {
				results = append(results, ValidateResult{
					TraceID: "14ki3f1w",
					Line:    line,
					Column:  col,
					Message: i18n.T("14ki3f1w", "embed: file not found: %s (resolved: %s)", embedPath, resolvedPath),
				})
			} else if ls.Type != nil {
				// 規則 3b：fs.embed 類型必須指向目錄；[]byte/[N]byte 類型必須指向文件
				isFsEmbedType := false
				if nt, ok := ls.Type.(*parser.NamedType); ok && nt.Value == "fs.embed" {
					isFsEmbedType = true
				}
				if isFsEmbedType && !info.IsDir() {
					results = append(results, ValidateResult{
						TraceID: "nwtpvei9",
						Line:    line,
						Column:  col,
						Message: i18n.T("nwtpvei9", "embed: fs.embed requires a directory, got file: %s (resolved: %s)", embedPath, resolvedPath),
					})
				}
				if !isFsEmbedType && info.IsDir() {
					results = append(results, ValidateResult{
						TraceID: "vr0eh0yz",
						Line:    line,
						Column:  col,
						Message: i18n.T("vr0eh0yz", "embed: []byte requires a file, got directory: %s (resolved: %s). Use fs.embed type for directory embedding", embedPath, resolvedPath),
					})
				}
			}
		}
	}
	return results
}

// declaredResults returns the declared result parameters of a function/method
// definition, with the implicit `self` receiver stripped for method
// definitions. It is a thin alias for parser.DeclaredResults, which owns the
// rationale and the method-semantics contract.
//
// Within this package every read of `Results[0]` as "the return type" must go
// through it, otherwise a method gets misread as returning its receiver type
// (e.g. `sym = ht.decode-symbol(br)` -> "cannot assign bz-huffman value to
// i64 variable 'sym'").
func declaredResults(fd *parser.FunctionDefinition) []*parser.Parameter {
	return parser.DeclaredResults(fd)
}

// ValidateDeprecatedLen reports deprecated bare `.len` property reads on
// str / array / slice / vec receivers. The property form is being phased out
// in favor of the `.len()` method (containers) and `.len-bytes()` / `.len()`
// (str). vec.no and byte.no are exempt because they implement the container
// types and legitimately read the backing `len` field.
//
// The results are collected like other ValidateTypes results: `no vet`
// surfaces them as diagnostics (non-fatal), while `no build` treats them as
// errors. This lets the diagnostic drive the migration and, once the codebase
// is fully migrated, enforce the deprecation.
func ValidateDeprecatedLen(program *parser.Program) []ValidateResult {
	var results []ValidateResult

	funcTypes := make(map[string]string)
	for _, stmt := range program.Statements {
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			// declaredResults drops the implicit `self` receiver of methods, so
			// rs[0] is the real return type (absent for void methods).
			if rs := declaredResults(fd); len(rs) > 0 && rs[0].Type != nil {
				funcTypes[fd.Name] = rs[0].Type.String()
			}
		}
	}

	for _, stmt := range program.Statements {
		// Skip monomorphized instances (generated, not source).
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			if strings.Contains(fd.Name, "__") {
				continue
			}
		}
		// Exempt the builtin type implementations: they read the backing `len`
		// field. str.no's `str.len-bytes` reads it for byte length; vec.no /
		// byte.no's `[...].len` / `[]byte.len` read it for element count.
		// Match by full path under src/std, NOT just basename — otherwise test
		// files that reuse the impl names (e.g. test-std/src/str.no,
		// test-std/src/vec.no) would be wrongly exempted and left un-migrated.
		srcFile := program.Sem.SourceFileOf(stmt)
		if strings.Contains(srcFile, "src/std/") {
			base := srcFile
			if i := strings.LastIndex(base, "/"); i >= 0 {
				base = base[i+1:]
			}
			if base == "vec.no" || base == "byte.no" || base == "str.no" {
				continue
			}
		}

		var selfType string
		varTypes := make(map[string]string)
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			// The implicit receiver sits at Results[0] (parser/decl.go); its
			// type is the struct this function is a method of. Needed so that
			// `self` / `.field` receivers can be resolved below.
			if fd.IsMethodDef && len(fd.Results) > 0 && fd.Results[0].Name == "self" && fd.Results[0].Type != nil {
				selfType = fd.Results[0].Type.String()
			}
			for _, p := range fd.Parameters {
				if p.Type != nil && p.Type.String() != "" {
					varTypes[p.Name] = p.Type.String()
				}
			}
			if fd.Body != nil {
				walkStmtForLen(fd.Body, varTypes, funcTypes, selfType, &results)
			}
			continue
		}
		walkStmtForLen(stmt, varTypes, funcTypes, selfType, &results)
	}
	return results
}

// lenKind classifies a receiver type for the `.len` deprecation.
//
//	"str"       → str / str-long  (use .len-bytes() / .len())
//	"container" → array / slice / vec (use .len())
//	"skip"      → not a builtin container/str (e.g. a struct with a len field)
//	""          → unknown (still reported; default to container migration)
func lenKind(t string) string {
	switch t {
	case "str", "str-long":
		return "str"
	}
	if t == "" {
		return ""
	}
	if strings.HasPrefix(t, "[") || strings.HasPrefix(t, "vec") || strings.HasPrefix(t, "[]") {
		return "container"
	}
	return "skip"
}

// isStructLenField reports whether `t` names a user struct that declares a real
// `len` FIELD. A bare `recv.len` on such a struct is a legitimate field access,
// not the deprecated container/str `.len` property, and must not be flagged.
func isStructLenField(t string) bool {
	if t == "" {
		return false
	}
	unwrapped := ty.StripOptionRaw(t)
	unwrapped = strings.TrimPrefix(unwrapped, "%")
	if fields, ok := validationStructFields[unwrapped]; ok {
		if _, has := fields["len"]; has {
			return true
		}
	}
	return false
}

func walkStmtForLen(stmt parser.Statement, varTypes, funcTypes map[string]string, selfType string, results *[]ValidateResult) {
	if stmt == nil {
		return
	}
	switch s := stmt.(type) {
	case *parser.LetStatement:
		if s.Value != nil {
			if t := inferExprType(s.Value, varTypes, funcTypes, selfType); t != "" {
				if _, exists := varTypes[s.Name.Value]; !exists {
					varTypes[s.Name.Value] = t
				}
			}
			walkExprForLen(s.Value, varTypes, funcTypes, selfType, results)
		}
	case *parser.MultiAssignStatement:
		// Targets are identifiers/index expressions (assignment, not a read);
		// only the RHS is a value read.
		walkExprForLen(s.Value, varTypes, funcTypes, selfType, results)
	case *parser.UnwrapAssignStatement:
		walkExprForLen(s.Value, varTypes, funcTypes, selfType, results)
	case *parser.ReturnStatement:
		walkExprForLen(s.ReturnValue, varTypes, funcTypes, selfType, results)
	case *parser.ExpressionStatement:
		walkExprForLen(s.Expression, varTypes, funcTypes, selfType, results)
	case *parser.BlockStatement:
		for _, sub := range s.Statements {
			walkStmtForLen(sub, varTypes, funcTypes, selfType, results)
		}
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		for _, sub := range blockMatchChildStatements(s) {
			walkStmtForLen(sub, varTypes, funcTypes, selfType, results)
		}
	case *parser.ForStatement:
		walkStmtForLen(s.Init, varTypes, funcTypes, selfType, results)
		walkExprForLen(s.Condition, varTypes, funcTypes, selfType, results)
		walkStmtForLen(s.Update, varTypes, funcTypes, selfType, results)
		if s.IterRange != nil {
			walkExprForLen(s.IterRange.Range, varTypes, funcTypes, selfType, results)
			walkExprForLen(s.IterRange.RangeExpr, varTypes, funcTypes, selfType, results)
		}
		if s.Body != nil {
			walkStmtForLen(s.Body, varTypes, funcTypes, selfType, results)
		}
	case *parser.FunctionDefinition:
		if s.Body != nil {
			walkStmtForLen(s.Body, varTypes, funcTypes, selfType, results)
		}
	default:
		// Other statement kinds carry no nested `.len` reads we care about.
	}
}

func walkBlockForLen(b *parser.BlockStatement, varTypes, funcTypes map[string]string, selfType string, results *[]ValidateResult) {
	if b == nil {
		return
	}
	for _, sub := range b.Statements {
		walkStmtForLen(sub, varTypes, funcTypes, selfType, results)
	}
}

func walkExprForLen(expr parser.Expression, varTypes, funcTypes map[string]string, selfType string, results *[]ValidateResult) {
	if expr == nil {
		return
	}
	// A nil *parser.X stored inside an Expression interface is a *typed-nil*
	// value: it evades the `expr == nil` check above and still matches a case
	// in the type switch below, where dereferencing e.Field then panics
	// (e.g. a RangeExpression with a missing bound holds a typed-nil child).
	// Guard against it so `no vet <dir>` / `no build` never crash on such ASTs.
	if rv := reflect.ValueOf(expr); rv.Kind() == reflect.Ptr && rv.IsNil() {
		return
	}
	switch e := expr.(type) {
	case *parser.DotExpression:
		if e.Property == "len" {
			recvType := inferExprType(e.Receiver, varTypes, funcTypes, selfType)
			// Flag the deprecated `.len` *property* read on every builtin
			// container / str receiver, PLUS unknown-typed receivers (we
			// cannot always statically resolve `awy`/function-return types,
			// but a bare `.len` there is still the deprecated property).
			// The only legitimate bare `.len` is a real field access on a
			// user struct that actually declares a `len` field — skip those.
			if !isStructLenField(recvType) {
				kind := lenKind(recvType)
				if kind == "" {
					// Unknown receiver: default to the container form
					// (recv.len() is valid for both containers and str
					// codepoint count; str.byte-length callers are detected
					// when the type is statically known as str below).
					kind = "container"
				}
				msg := ""
				msgID := ""
				// The ID is repeated as a literal at both the T call and the
				// TraceID assignment: the catalog generator only accepts a
				// literal ID at the T call site (a computed one cannot be
				// keyed), and the printed TraceID must be the same token.
				switch kind {
				case "str":
					msg = i18n.T("rhajr9l9", "deprecated: str.len property is removed; use s.len-bytes() for byte length or s.len() for codepoint count")
					msgID = "rhajr9l9"
				default:
					msg = i18n.T("gf3kb05g", "deprecated: recv.len property is removed; use recv.len() for element count")
					msgID = "gf3kb05g"
				}
				*results = append(*results, ValidateResult{
					Line:    e.Token.Line,
					Column:  e.Token.Column,
					Message: msg,
					TraceID: msgID,
				})
			}
		}
		// Always recurse into receiver (e.g. a.b.len → walk a.b).
		walkExprForLen(e.Receiver, varTypes, funcTypes, selfType, results)
	case *parser.CallExpression:
		// A method call `recv.len()` must NOT be flagged: only walk the
		// receiver. A bare `.len` passed as an argument IS a read and is
		// reached through the argument walk below.
		if dot, ok := e.Function.(*parser.DotExpression); ok {
			walkExprForLen(dot.Receiver, varTypes, funcTypes, selfType, results)
		} else {
			walkExprForLen(e.Function, varTypes, funcTypes, selfType, results)
		}
		for _, a := range e.Arguments {
			walkExprForLen(a, varTypes, funcTypes, selfType, results)
		}
		for _, a := range e.GenericArgs {
			walkExprForLen(a, varTypes, funcTypes, selfType, results)
		}
	case *parser.InfixExpression:
		walkExprForLen(e.Left, varTypes, funcTypes, selfType, results)
		walkExprForLen(e.Right, varTypes, funcTypes, selfType, results)
	case *parser.PrefixExpression:
		walkExprForLen(e.Right, varTypes, funcTypes, selfType, results)
	case *parser.IndexExpression:
		walkExprForLen(e.Left, varTypes, funcTypes, selfType, results)
		walkExprForLen(e.Index, varTypes, funcTypes, selfType, results)
	case *parser.SliceExpression:
		walkExprForLen(e.Left, varTypes, funcTypes, selfType, results)
		walkExprForLen(e.Range, varTypes, funcTypes, selfType, results)
	case *parser.RangeExpression:
		walkExprForLen(e.Start, varTypes, funcTypes, selfType, results)
		walkExprForLen(e.End, varTypes, funcTypes, selfType, results)
	case *parser.ConditionalExpression:
		walkExprForLen(e.Condition, varTypes, funcTypes, selfType, results)
		walkExprForLen(e.Consequence, varTypes, funcTypes, selfType, results)
		walkExprForLen(e.Alternative, varTypes, funcTypes, selfType, results)
	case *parser.CastExpression:
		walkExprForLen(e.Expr, varTypes, funcTypes, selfType, results)
	case *parser.ArrayLiteral:
		for _, el := range e.Elements {
			walkExprForLen(el, varTypes, funcTypes, selfType, results)
		}
	case *parser.AssignExpression:
		// Left is a DotExpression write target; only walk the value.
		walkExprForLen(e.Value, varTypes, funcTypes, selfType, results)
	case *parser.SurfaceMatch:
		// S1：糖形態 match。對應 IfExpression 分支：走 Matched + 各臂 Condition /
		// MultiValuePatterns / Body。
		walkExprForLen(e.Matched, varTypes, funcTypes, selfType, results)
		for i := range e.Arms {
			arm := &e.Arms[i]
			if arm.Condition != nil {
				walkExprForLen(arm.Condition, varTypes, funcTypes, selfType, results)
			}
			for _, vp := range arm.MultiValuePatterns {
				if vp != nil {
					walkExprForLen(vp, varTypes, funcTypes, selfType, results)
				}
			}
			if arm.Body != nil {
				walkBlockForLen(arm.Body, varTypes, funcTypes, selfType, results)
			}
		}
	case *parser.IfExpression:
		walkExprForLen(e.Condition, varTypes, funcTypes, selfType, results)
		walkBlockForLen(e.Consequence, varTypes, funcTypes, selfType, results)
		walkBlockForLen(e.Alternative, varTypes, funcTypes, selfType, results)
	default:
		// literals, identifiers, function literals, etc.: nothing to recurse
	}
}

// ValidateTypes 是旧版入口（view=nil）；THIR 侧变体见 ValidateTypesTHIR。
func ValidateTypes(program *parser.Program) []ValidateResult {
	return runTypesCore(program, nil)
}

// runTypesCore 是 ValidateTypes / THIR 两变体共享的编排主体。view 作用面：
// funcTypes（含 extern）/ 重复签名键的 paramTypes / topLevelVarTypes / selfType
// 与 validateStmtTypes 内声明登记值，全部经 declTypeOf。推断面
// （inferExprType / matchArmBindings / valType 回填）与 hasRealTypeAnnotation
// （AST 糖面事实）保持原口径。末尾追加的子验证器（ValidateDeprecatedLen /
// ValidateDeprecatedPrintf / ValidateViewTypes / ValidateFieldTags /
// ValidateMultiOptionResults）两变体同调、无需换源。
func runTypesCore(program *parser.Program, view *THIRView) []ValidateResult {
	validationMu.Lock()
	defer validationMu.Unlock()
	var results []ValidateResult

	// 1. 收集所有函式名稱
	funcNames := make(map[string]bool)
	for _, stmt := range program.Statements {
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			funcNames[fd.Name] = true
		}
	}

	// 1.5 構建函數返回類型映射（含 extern 宣告）
	funcTypes := make(map[string]string)
	for _, stmt := range program.Statements {
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			// declaredResults drops the implicit `self` receiver of methods, so
			// rs[0] is the real return type (absent for void methods).
			if rs := declaredResults(fd); len(rs) > 0 && rs[0].Type != nil {
				funcTypes[fd.Name] = declTypeOfRaw(view, rs[0], rs[0].Type.String())
			}
		}
		if es, ok := stmt.(*parser.ExternStatement); ok {
			if len(es.Results) > 0 && es.Results[0].Type != nil {
				funcTypes[es.Name.Value] = declTypeOfRaw(view, es.Results[0], es.Results[0].Type.String())
			}
		}
	}

	// 預填 stdlib 方法回傳型別（定義在 src/std/*.no，在 ValidateTypes 之後才合併）
	stdlibMethodTypes := map[string]string{
		"str.index":       "i64",
		"str.slice":       "str",
		"str.contains":    "bool",
		"str.starts-with": "bool",
		"str.ends-with":   "bool",
		"str.to-upper":    "str",
		"str.to-lower":    "str",
		"str.trim":        "str",
		"str.repeat":      "str",
		"str.copy":        "str",
	}
	for k, v := range stdlibMethodTypes {
		if _, exists := funcTypes[k]; !exists {
			funcTypes[k] = v
		}
	}

	// 2. 檢查重複函式簽名（允許重載，但簽名不能重複）
	sigSeen := make(map[string]int) // signature → first seen line
	for _, stmt := range program.Statements {
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			var paramTypes []string
			for _, p := range fd.Parameters {
				paramTypes = append(paramTypes, declTypeOfRaw(view, p, p.Type.String()))
			}
			sig := fd.Name + "(" + strings.Join(paramTypes, ", ") + ")"
			// 使用複合 key：sig + "\x00" + platformKey（無平台註解則 suffix 為空）
			// 同簽名 + 同平台才算衝突；不同平台或通用 vs 平台特定不衝突
			fdPlatformKeys := program.Sem.PlatformKeysOf(fd)
			var sigKeys []string
			if len(fdPlatformKeys) == 0 {
				sigKeys = []string{sig + "\x00"}
			} else {
				sigKeys = make([]string, 0, len(fdPlatformKeys))
				for _, pk := range fdPlatformKeys {
					sigKeys = append(sigKeys, sig+"\x00"+pk)
				}
			}
			firstConflictLine := -1
			for _, k := range sigKeys {
				if firstLine, exists := sigSeen[k]; exists {
					firstConflictLine = firstLine
					break
				}
			}
			if firstConflictLine >= 0 {
				results = append(results, ValidateResult{
					TraceID: "uvws00l4",
					Line:    fd.Token.Line,
					Column:  fd.Token.Column,
					Message: i18n.T("uvws00l4", "duplicate function definition '%s' (first defined at line %d)", sig, firstConflictLine),
				})
			} else {
				for _, k := range sigKeys {
					sigSeen[k] = fd.Token.Line
				}
			}
		}
	}

	// 3. 遍歷頂層語句做型別檢查
	// 收集 struct 定義的欄位型別，供 inferExprType 解析 self.field.method() 接收者型別
	validationStructFields = collectStructFields(program)
	// 收集單具體型別別名（name = known-type，非 union、非 function-type），
	// 供 isConcreteType / isArgTypeCompatible 實施 newtype 語義。
	validationConcreteTypeAliases = collectConcreteTypeAliases(program)
	// 合併預載入的 std 模組別名（如 fs.no 的 fd=i64），使跨模組 newtype 檢查生效。
	// std 模組別名由 sync.Once 快取提供（CollectStdConcreteAliases），
	// 避免並行構建時的資料競爭。
	for k, v := range CollectStdConcreteAliases() {
		if _, exists := validationConcreteTypeAliases[k]; !exists {
			validationConcreteTypeAliases[k] = v
		}
	}
	// 收集 union 型別別名（如 num=int|float、string=str|txt），供
	// isArgTypeCompatible 接受「具體成員實參 → union 別名形參」。
	// 當前檔案別名優先，再合併 std 模組別名（CollectStdUnionAliases，
	// sync.Once 快取），使跨模組函數的 union 形參不被 6fgg3htw 誤報。
	unionAliases, _ := ValidateUnionTypes(program)
	for k, v := range CollectStdUnionAliases() {
		if _, exists := unionAliases[k]; !exists {
			unionAliases[k] = v
		}
	}
	validationUnionTypeAliases = unionAliases
	// 先收集所有頂層變數的顯式型別，供跨語句型別推斷使用
	// （如 `z f64 = 2.0` 之後 `a = z * z` 需知道 z 是 f64）
	topLevelVarTypes := make(map[string]string)
	for _, stmt := range program.Statements {
		if ls, ok := stmt.(*parser.LetStatement); ok {
			// parser 會為推斷型別的 let 合成 `type: T, inferred: true` 標注
			// （如 `cnt = ARR[0]` 猜 plain i64）。那是 parser 的猜測，不得在
			// checker 推斷／升格之前先行登記，否則 safe-index 捕獲會被提前釘成
			// plain，升格分支看不見它（真正型別是 ?i64）。只有使用者親手寫的
			// 標注才先登記。
			if ls.Type != nil && ls.Type.String() != "" && ls.Type.String() != ls.Name.Value && !isInferredType(ls.Type) {
				if _, exists := topLevelVarTypes[ls.Name.Value]; !exists {
					topLevelVarTypes[ls.Name.Value] = declTypeOfRaw(view, ls, ls.Type.String())
				}
			}
		}
	}
	// 頂層語句共用同一份 varTypes：let 依序登記的推斷型別必須對後續語句可見，
	// 否則 `n = ARR[0] + 1: { ok -> it; -> ARR[0] }` 之後 `m i64 = n` 看不到 n 的
	// ?i64，?i64 → i64 的隱含解包就不會開火（與函式體內口頭一致）。
	for i, stmt := range program.Statements {
		// 判斷是否為 struct 方法
		selfType := ""
		// 型別參數集合逐語句重置：只有真的在泛型模板裡才非 nil，
		// 避免上一個函式的參數名洩漏到後面的普通函式（見 typeMentionsGenericParam）。
		validationGenericParams = nil
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			if len(fd.Results) > 0 && fd.Results[0].Name == "self" {
				selfType = declTypeOfRaw(view, fd.Results[0], fd.Results[0].Type.String())
			}
			validationGenericParams = genericParamSetOf(fd)
			// 跳過單態化生成的函式（函式名含 '__'），因為這些函式
			// 由編譯器自動生成，其型別檢查應在泛型模板層面完成。
			// 單態化後的函式體中 i64 字面量賦值給特化類型（如 f64、u8）
			// 是合法的，代碼生成器會正確處理轉換。
			if strings.Contains(fd.Name, "__") {
				continue
			}
			// 泛型模板函式（GenericParams 非空，或方法名以 '[' 開頭如 `[]t.to-str`）
			// 也照常檢查函式體。型別參數 t 讓「t 傳給期望 i64 的參數」這類判斷在
			// 特化前無法完成，但各驗證器對「型別查不到」一律向寬鬆方向失敗，因此
			// 只有確實判得出來的規則才會開火 —— 這正是要的結果：
			// `n i64 = 0` 之後 `n = n + 1` 的型別是明文 i64 與 `+`，與 t 無關。
			//
			// 2026-12-10 收緊：此前這裡整段 `continue` 跳過，代價是 std 有 54 處
			// 同類硬錯誤（plain 目標接 ?T 算術）從未被檢查過，只在被實例化後以
			// 裸 payload 靜默回繞。逐處改寫成顯式解包後才開這個閘
			// （見 src/std 各檔的 `x = x + 1: { ok -> it  -> <原值> }`）。
			//
			// 仍然跳過的只有上面那支：單態化生成的 `__` 前綴函式是特化後的產物，
			// 型別已被替換掉，重複檢查只會誤報。
		}
		// 使用預填的頂層變數型別，避免跨語句型別推斷失敗
		errs := validateStmtTypes(stmt, funcNames, funcTypes, selfType, topLevelVarTypes, i == len(program.Statements)-1, program.Sem, "", view)
		// 合併模式下同一份 Program 同時含入口與多個 `#` 導入模組的語句，
		// 而型別診斷本身不帶位置歸因。這裡統一用語句級 SourceFile 補上，
		// 讓呼叫方（build.validateMergedProgram）能把 std 內部的既有診斷
		// 與用戶模組的真實錯誤分開。單檔路徑的 SourceFile 就是入口本身，
		// 下游 validateResultToLint 仍會丟棄此欄位，CLI 輸出不變。
		for i := range errs {
			if errs[i].File == "" {
				errs[i].File = program.Sem.SourceFileOf(stmt)
			}
		}
		results = append(results, errs...)
	}

	// Deprecated `.len` property pass (drives + enforces the .len() migration).
	results = append(results, ValidateDeprecatedLen(program)...)

	// Removed print-family builtins (printf / eprintf). The names stay in the
	// symbol table so a call still resolves; calling one is a hard error with a
	// migration hint, instead of the backend's "unknown callee fmt-int".
	results = append(results, ValidateDeprecatedPrintf(program)...)

	// View (`&T`) placement rules: methods' result lists only, borrowing the
	// receiver's own type.
	results = append(results, ValidateViewTypes(program)...)

	// Field-level tag annotations (`#{inline}`): placement and acyclicity.
	results = append(results, ValidateFieldTags(program)...)

	// At most ONE `?T` result parameter per function: `?T` is the (single)
	// error channel, so two of them make `?=` unable to say which value failed.
	results = append(results, ValidateMultiOptionResults(program)...)

	// 未知欄位 / 成員：接收者型別已知是 struct，卻存取了它沒有的成員。
	// 這類寫法以前沒有任何診斷，會以 str-len / bug #85 / 靜默垃圾值三種面具
	// 出現（見 unknown_field.go 開頭的動機）。語料普查（src/std + test +
	// tests + example，約 600 檔）零誤報後才開成硬錯誤。
	results = append(results, ValidateUnknownFields(program)...)

	// `co` 的目標必須是「過程」：無宣告回傳值（方法的隱式 self 不算）。
	// 語句位置由 parser 保證（co 不是值），這裡只管被呼叫者。
	results = append(results, ValidateCoSpawn(program)...)

	// spawn 层级：co 目标函数可达闭包内不得再 th / pr，th 目标函数可达闭包内不得再 pr。
	// 块形态（co { ... } / th { ... }）由 parser 词法作用域栈拦截。
	results = append(results, ValidateSpawnHierarchy(program)...)

	// `th` 引入的外部变量安全：只能是线程安全类型（atomic.word /
	// sync.mutex / sync.rwlock / sync.cond / chan[T]）或只读的。
	results = append(results, ValidateThreadCapture(program, view)...)

	// `no` 是無居民的型別：它只能作為 `?` 的載荷（`?no` = nil / err），
	// 不能當變數 / 參數 / 回傳 / 欄位的值型別；`?no` 也只能賦 nil 與 err。
	results = append(results, ValidateNoType(program)...)

	// option 專屬臂（ok/nil/err）要求主體靜態型別是 `?T`：plain 主體的 ok 臂
	// 恆 false，過去被靜默跳過（nossh B1 踩坑），現在報型別不符。
	results = append(results, ValidateOptionPatternOnPlainSubject(program)...)

	// 收斂：n0val003（`?no` 主體的 ok 臂）已精準報告該處錯誤，其 ok 臂解包出的
	// `no` 再參與臂型別統一會產生誤導性的 kv3rm9ws「no vs bool」——同一處錯誤
	// 報兩條。这里按被 n0val003 標記的 match 主語位置移除對應的 kv3rm9ws。
	// 只有 n0val003 實際命中（結果中有其 TraceID）時才收斂，避免誤傷其他
	// 真正需要 kv3rm9ws 的臂型別衝突。
	n0val003Fired := false
	for _, r := range results {
		if r.TraceID == noTypeOkArmTraceID {
			n0val003Fired = true
			break
		}
	}
	if n0val003Fired {
		suppress := map[string]bool{}
		for sm := range noTypeOkArmMatches(program) {
			if sm.Matched == nil {
				continue
			}
			pos := sm.Matched.Pos()
			suppress[diagPosKey(pos.Line, pos.Column)] = true
		}
		if len(suppress) > 0 {
			kept := results[:0]
			for _, r := range results {
				if r.TraceID == "kv3rm9ws" && suppress[diagPosKey(r.Line, r.Column)] {
					continue
				}
				kept = append(kept, r)
			}
			results = kept
		}
	}

	return results
}

// diagPosKey 把一條診斷的位置歸一成字串鍵，供收斂去重比對。
func diagPosKey(line, column int) string {
	return strconv.Itoa(line) + ":" + strconv.Itoa(column)
}
func ValidateUnionTypes(program *parser.Program) (map[string]*parser.TypeAlias, []ValidateResult) {
	aliases := make(map[string]*parser.TypeAlias)
	var results []ValidateResult

	// Pass 1: 收集所有 type alias
	for _, stmt := range program.Statements {
		ta, ok := stmt.(*parser.TypeAlias)
		if !ok {
			continue
		}
		if _, exists := aliases[ta.Name]; exists {
			results = append(results, ValidateResult{
				TraceID: "2trc49mk",
				Line:    ta.Token.Line,
				Column:  ta.Token.Column,
				Message: i18n.T("2trc49mk", "duplicate type alias %q", ta.Name),
			})
			continue
		}
		aliases[ta.Name] = ta
	}

	// Pass 2: 對函數的 variadic 參數，若類型是 union alias 名稱，
	// 記到 SemanticContext.VariadicUnion（side-table，S5 stage 4），
	// 供 codegen 單態化。
	for _, stmt := range program.Statements {
		fd, ok := stmt.(*parser.FunctionDefinition)
		if !ok || !fd.IsVariadic {
			continue
		}
		if len(fd.Parameters) == 0 {
			continue
		}
		last := fd.Parameters[len(fd.Parameters)-1]
		if last.Type == nil {
			continue
		}
		// variadic 參數型別以 []t 表示（"切片"）；內部元素名稱就是 union 名
		typeName := strings.TrimPrefix(last.Type.String(), "[]")
		if typeName == "" {
			continue
		}
		if ta, ok := aliases[typeName]; ok && ta.IsUnion() {
			program.Sem.SetVariadicUnionOf(fd, typeName)
		}
	}

	// Pass 3: 對函數的參數或結果型別，若整個函數只使用同一個 union alias
	// （非 variadic 情況，例如 abs = (a num) (r num)），標記為 GenericUnion
	// （side-table，S5 stage 4）供 codegen 單態化。
	for _, stmt := range program.Statements {
		fd, ok := stmt.(*parser.FunctionDefinition)
		if !ok || fd.IsVariadic {
			continue
		}
		if program.Sem.GenericUnionOf(fd) != "" {
			continue
		}
		unionName := findSingleUnionName(fd, aliases)
		if unionName != "" {
			program.Sem.SetGenericUnionOf(fd, unionName)
		}
	}

	return aliases, results
}
func findSingleUnionName(fd *parser.FunctionDefinition, aliases map[string]*parser.TypeAlias) string {
	unionNames := make(map[string]bool)
	for _, p := range fd.Parameters {
		name := collectUnionNamesFromType(p.Type, aliases)
		for n := range name {
			unionNames[n] = true
		}
	}
	for _, r := range fd.Results {
		name := collectUnionNamesFromType(r.Type, aliases)
		for n := range name {
			unionNames[n] = true
		}
	}
	if len(unionNames) == 1 {
		for n := range unionNames {
			return n
		}
	}
	return ""
}
func collectUnionNamesFromType(t parser.Type, aliases map[string]*parser.TypeAlias) map[string]bool {
	out := make(map[string]bool)
	if t == nil {
		return out
	}
	switch ty := t.(type) {
	case *parser.NamedType:
		if ta, ok := aliases[ty.Value]; ok && ta.IsUnion() {
			out[ty.Value] = true
		}
	case *parser.SliceType:
		sub := collectUnionNamesFromType(ty.Elem, aliases)
		for n := range sub {
			out[n] = true
		}
	case *parser.ArrayType:
		sub := collectUnionNamesFromType(ty.Elem, aliases)
		for n := range sub {
			out[n] = true
		}
	case *parser.PointerType:
		sub := collectUnionNamesFromType(ty.Type, aliases)
		for n := range sub {
			out[n] = true
		}
	case *parser.ViewType:
		sub := collectUnionNamesFromType(ty.Type, aliases)
		for n := range sub {
			out[n] = true
		}
	case *parser.NullableType:
		sub := collectUnionNamesFromType(ty.Type, aliases)
		for n := range sub {
			out[n] = true
		}
	case *parser.FunctionType:
		// Function types do not contribute union alias names.
	}
	return out
}
func FlattenUnion(name string, aliases map[string]*parser.TypeAlias) []parser.Type {
	// 內建類型（不可遞迴展開，視為葉節點）
	switch name {
	case "i8", "i16", "i32", "i64", "i128",
		"u8", "u16", "u32", "u64", "u128",
		"f32", "f64",
		"bool", "byte", "char", "str", "txt":
		return []parser.Type{&parser.NamedType{Value: name}}
	}
	ta, ok := aliases[name]
	if !ok {
		// 未知型別，當作泛型變量返回
		return []parser.Type{&parser.NamedType{Value: name}}
	}
	if ta.Union != nil {
		var out []parser.Type
		for _, t := range ta.Union.Types {
			if nt, ok := t.(*parser.NamedType); ok {
				// 對 union 的成員再做遞迴展開
				out = append(out, FlattenUnion(nt.Value, aliases)...)
			} else {
				out = append(out, t)
			}
		}
		return out
	}
	if ta.Type != nil {
		if nt, ok := ta.Type.(*parser.NamedType); ok {
			return FlattenUnion(nt.Value, aliases)
		}
		return []parser.Type{ta.Type}
	}
	return nil
}

// isAllCapsConst returns true if the name looks like an ALL-CAPS constant
// (e.g. SQLITE-OK, MYSQL-RECV-BUF, CLIENT-PROTOCOL-41). Used to skip
// undefined-variable checks for constants from externally imported modules
// that were filtered out by lib.no during module merging.
func isAllCapsConst(name string) bool {
	if name == "" {
		return false
	}
	hasUpper := false
	for _, ch := range name {
		switch {
		case ch >= 'A' && ch <= 'Z':
			hasUpper = true
		case ch >= '0' && ch <= '9':
			// digits allowed
		case ch == '-':
			// hyphens allowed
		default:
			return false
		}
	}
	return hasUpper
}

func isValidVarName(name string) bool {
	if name == "" {
		return true
	}
	// `_` 是語言級顯式捨棄識別符（`_ = expr` 是三條 option 消費路徑之一），
	// checker 多處按名字 `"_"` 豁免；命名規則不得把它判違規，否則 std
	// 既有的 `_` 綁定（如 crypto/ecdsa.no）會被強制報錯。
	if name == "_" {
		return true
	}
	for i, ch := range name {
		if i == 0 {
			// 不能以數字開頭
			if ch >= '0' && ch <= '9' {
				return false
			}
		}
		if ch != '-' && (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') {
			return false
		}
	}
	return true
}
func ValidateNaming(program *parser.Program) []ValidateResult {
	var results []ValidateResult

	// 只認「真正的模組級全域」：頂層 LetStatement 名字與頂層 MultiAssign 目標。
	// 不可复用 CollectDefinedVars——它把 Sem.DeclaredVars（parser 在*任意作用域*
	// 見到 LetStatement 就登記，含函式體局部，見 parser/stmt.go）也併進來，
	// 導致 checkNaming 把 Ff/X 這類局部大寫名當成全域重賦值而跳過，命名規則
	// 對區域變數形同虛設。函式/型別/接口名也不適合在此豁免：函式名本身有
	// x6swm2kk 分支校驗，函式體內的同名局部宣告也必須守小寫連字號規則。
	globalVars := make(map[string]bool)
	for _, stmt := range program.Statements {
		if ls, ok := stmt.(*parser.LetStatement); ok && ls.Name != nil {
			globalVars[ls.Name.Value] = true
		}
		if mas, ok := stmt.(*parser.MultiAssignStatement); ok {
			for _, target := range mas.Targets {
				if ident, ok := target.(*parser.Identifier); ok {
					globalVars[ident.Value] = true
				}
			}
		}
	}

	for _, stmt := range program.Statements {
		switch s := stmt.(type) {
		case *parser.LetStatement:
			// 頂層全域宣告本身也要守命名規範（含「中間不得出現底線」）。
			// 過去這裡直接 `continue` 跳過，導致 `tmp__1 = ...` 這類頂層
			// 變數名逃過檢查（checkNaming 只下鑽區域變數，且對全域重賦值
			// 整條豁免）。現在就地檢查宣告名，與區域變數同級（TraceID 2dhoris2）。
			if s.Name != nil {
				if msg := namingViolation(s.Name.Value); msg != "" {
					results = append(results, ValidateResult{
						TraceID: "2dhoris2",
						File:    program.Sem.SourceFileOf(stmt),
						Line:    s.Name.Token.Line,
						Column:  s.Name.Token.Column,
						Message: msg,
					})
				}
			}
			continue
		case *parser.MultiAssignStatement:
			// 頂層多指派目標（如 `a, b = f()`）同樣要守命名規範。
			for _, target := range s.Targets {
				if ident, ok := target.(*parser.Identifier); ok {
					if msg := namingViolation(ident.Value); msg != "" {
						results = append(results, ValidateResult{
							TraceID: "2dhoris2",
							File:    program.Sem.SourceFileOf(stmt),
							Line:    ident.Token.Line,
							Column:  ident.Token.Column,
							Message: msg,
						})
					}
				}
			}
			continue
		default:
			results = append(results, checkNaming(program.Sem, stmt, program.Sem.SourceFileOf(stmt), globalVars)...)
		}
	}
	// 宣告名之外，型別名也要守同一條規則：struct 定義名、顯式型別標註、
	// struct 字面量的點分型別名（net.Conn / pkg.Sub.K）；見 naming_type_refs.go。
	results = append(results, validateTypeNameNaming(program)...)
	return results
}

// namingViolation 回報一個識別符違反命名規範的診斷訊息；合法則回 ""。
// 豁免：顯式捨棄 `_`、編譯器合成 `__` 前綴、模組級 ALL-CAPS 常數（如
// LEVEL-ERROR）、以及單一前導底線的模組私有名（如 std 的
// `_days-in-month` / `_RE-QUANT-NONE`）。
//
// 前導底線與「中間底線」是兩件事：使用者要求禁的是 `tmp__1` 這種把底線
// 夾在名字中間的寫法；單一 `_` 前綴是 std 既有的私有標記，且函式名含底線
// 在 checkNaming 早已整條豁免、合成變數也走 `__` 前綴豁免，頂層宣告比照
// 辦理才不會對既有 std 產生假警報。去掉前導底線後仍要過同一套規則，所以
// `_foo_bar`、`_Foo` 這類「前導 + 中間底線 / 大寫」依然違規。
func namingViolation(name string) string {
	if name == "" {
		return ""
	}
	if name == "_" || strings.HasPrefix(name, "__") {
		return ""
	}
	if isAllCapsConst(name) {
		return ""
	}
	if bare := strings.TrimPrefix(name, "_"); bare != name {
		if isAllCapsConst(bare) || isValidVarName(bare) {
			return ""
		}
	}
	if !isValidVarName(name) {
		return namingMessage(name)
	}
	return ""
}

// checkNaming 遞迴檢查命名規範。file 由外層頂層語句傳入（合併模式只有頂層語句被
// SetSourceFile 標記），讓診斷能正確歸屬到語句實際來源檔。
func checkNaming(sem *parser.SemanticContext, stmt parser.Statement, file string, globalVars map[string]bool) []ValidateResult {
	var results []ValidateResult
	if f := sem.SourceFileOf(stmt); f != "" {
		file = f
	}
	switch s := stmt.(type) {
	case *parser.FunctionDefinition:
		// Skip naming-convention checks for functions explicitly marked
		// (e.g. compiler-generated monomorphized or overload-mangled functions
		// whose names contain underscores). The IsSkipNamingCheck flag is set
		// by compiler passes; currently no pass sets it, reserving the hook
		// for future stdlib-wide filtering.
		if s.IsSkipNamingCheck || strings.Contains(s.Name, "_") {
			if s.Body != nil {
				for _, bStmt := range s.Body.Statements {
					results = append(results, checkNaming(sem, bStmt, file, globalVars)...)
				}
			}
			return results
		}
		// For methods like "[]t.desc", only validate the method name part (after the last '.')
		nameToCheck := s.Name
		if lastDot := strings.LastIndex(s.Name, "."); lastDot >= 0 {
			nameToCheck = s.Name[lastDot+1:]
		}
		if !isValidVarName(nameToCheck) {
			results = append(results, ValidateResult{
				TraceID: "x6swm2kk",
				File:    file,
				Line:    s.Token.Line,
				Column:  s.Token.Column,
				Message: i18n.T("x6swm2kk", "'%s' should use only lowercase letters and hyphens", s.Name),
			})
		}
		if s.Body != nil {
			for _, bStmt := range s.Body.Statements {
				results = append(results, checkNaming(sem, bStmt, file, globalVars)...)
			}
		}
	case *parser.LetStatement:
		// Skip reassignments of known global variables (e.g., RAND-COUNTER).
		// Local variables with uppercase names (e.g., C) are still flagged.
		if s.Name != nil && globalVars[s.Name.Value] {
			return results
		}
		// 跳過編譯器合成變數（雙底線前綴 `__` 慣例，如 index-out 降級產生的
		// `__idx_out_L_C`、unwrap 降級的 `__unwrap_N`、回填位圖 `__ret_init_bitmap`）。
		// 這些名稱含底線/數字會違反命名規範，但屬內部產物，不應對使用者報警。
		if s.Name != nil && strings.HasPrefix(s.Name.Value, "__") {
			return results
		}
		// 註：點號名字（`recv.field`）不可能出現在這裡——產生它的點號欄位型別
		// 宣告已被 parser 移除（見 parser/stmt.go 的相關註解），而模組前綴改名
		// 只作用於頂層 LetStatement，本函式已在上方跳過。故不需要為點號名字
		// 開任何豁免（曾誤以 IsFieldDecl 旗標處理，該旗標已隨語法一併移除）。
		if s.Name != nil && !isValidVarName(s.Name.Value) {
			results = append(results, ValidateResult{
				TraceID: "2dhoris2",
				File:    file,
				Line:    s.Name.Token.Line,
				Column:  s.Name.Token.Column,
				Message: namingMessage(s.Name.Value),
			})
		}
	case *parser.BlockStatement:
		for _, bStmt := range s.Statements {
			results = append(results, checkNaming(sem, bStmt, file, globalVars)...)
		}
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		for _, bStmt := range blockMatchChildStatements(s) {
			results = append(results, checkNaming(sem, bStmt, file, globalVars)...)
		}
	case *parser.ForStatement:
		// `(cond) { … }` 循环糖与 `for x <- …` 都解析為 ForStatement，其 Body
		// 必須下鑽，否則迴圈體內的區域宣告（如 `Yy = 3`）永遠逃過命名檢查。
		if s.Body != nil {
			for _, bStmt := range s.Body.Statements {
				results = append(results, checkNaming(sem, bStmt, file, globalVars)...)
			}
		}
	case *parser.ExpressionStatement:
		if ifExpr, ok := s.Expression.(*parser.IfExpression); ok {
			if ifExpr.Consequence != nil {
				results = append(results, checkNaming(sem, ifExpr.Consequence, file, globalVars)...)
			}
			if ifExpr.Alternative != nil {
				results = append(results, checkNaming(sem, ifExpr.Alternative, file, globalVars)...)
			}
		} else if sm, ok := s.Expression.(*parser.SurfaceMatch); ok {
			// S1：糖形態 match 是 SurfaceMatch；逐臂體下鑽命名檢查。
			for _, arm := range sm.Arms {
				if arm.Body != nil {
					results = append(results, checkNaming(sem, arm.Body, file, globalVars)...)
				}
			}
		}
	}
	return results
}
func ValidateAsyncNaming(program *parser.Program) []ValidateResult {
	var results []ValidateResult
	for _, stmt := range program.Statements {
		walkStatementsForAsync(program.Sem, stmt, program.Sem.SourceFileOf(stmt), &results)
	}
	return results
}

// walkStatementsForAsync 遞迴走訪語句。file 為外層頂層語句的來源檔（合併模式只有
// 頂層語句被 SetSourceFile 標記），供診斷歸屬使用。
func walkStatementsForAsync(sem *parser.SemanticContext, stmt parser.Statement, file string, results *[]ValidateResult) {
	if stmt == nil {
		return
	}
	if f := sem.SourceFileOf(stmt); f != "" {
		file = f
	}
	switch s := stmt.(type) {
	case *parser.FunctionDefinition:
		if s.Body != nil {
			for _, b := range s.Body.Statements {
				walkStatementsForAsync(sem, b, file, results)
			}
		}
	case *parser.LetStatement:
		if s.Value != nil {
			if fnLit, ok := s.Value.(*parser.FunctionLiteral); ok {
				if fnLit.Body != nil {
					for _, b := range fnLit.Body.Statements {
						walkStatementsForAsync(sem, b, file, results)
					}
				}
			}
		}
	case *parser.BlockStatement:
		for _, b := range s.Statements {
			walkStatementsForAsync(sem, b, file, results)
		}
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		for _, b := range blockMatchChildStatements(s) {
			walkStatementsForAsync(sem, b, file, results)
		}
	case *parser.ExpressionStatement:
		if s.Expression != nil {
			if ifExpr, ok := s.Expression.(*parser.IfExpression); ok {
				if ifExpr.Consequence != nil {
					for _, b := range ifExpr.Consequence.Statements {
						walkStatementsForAsync(sem, b, file, results)
					}
				}
				if ifExpr.Alternative != nil {
					for _, b := range ifExpr.Alternative.Statements {
						walkStatementsForAsync(sem, b, file, results)
					}
				}
			}
			// S1：糖形態 match 是 SurfaceMatch；逐臂體下鑽 async 命名檢查。
			if sm, ok := s.Expression.(*parser.SurfaceMatch); ok {
				for _, arm := range sm.Arms {
					if arm.Body != nil {
						for _, b := range arm.Body.Statements {
							walkStatementsForAsync(sem, b, file, results)
						}
					}
				}
			}
		}
	case *parser.ForStatement:
		if s.Body != nil {
			for _, b := range s.Body.Statements {
				walkStatementsForAsync(sem, b, file, results)
			}
		}
	}
}
func ValidateUnusedVars(program *parser.Program, mainVarNames map[string]bool) []ValidateResult {
	var results []ValidateResult

	// Collect top-level LetStatement names
	topLevelVars := make(map[string]struct{ line, column int })
	// varFiles 記錄每個變數定義所在的來源檔（合併模式下區分導入模組的副本）。
	varFiles := make(map[string]string)
	var varOrder []string

	for _, stmt := range program.Statements {
		if ls, ok := stmt.(*parser.LetStatement); ok {
			if ls.Name != nil && ls.Name.Value != "_" {
				// When mainVarNames is provided (no vet path with merged program),
				// skip variables that belong to imported modules — only check
				// variables defined in the main source file.
				if mainVarNames != nil && !mainVarNames[ls.Name.Value] {
					continue
				}
				topLevelVars[ls.Name.Value] = struct{ line, column int }{
					line:   ls.Name.Token.Line,
					column: ls.Name.Token.Column,
				}
				varFiles[ls.Name.Value] = program.Sem.SourceFileOf(ls)
				varOrder = append(varOrder, ls.Name.Value)
			}
		}
	}

	if len(topLevelVars) == 0 {
		return nil
	}

	// Walk entire AST to find references
	usedVars := make(map[string]bool)
	for _, stmt := range program.Statements {
		markReferencesInStatement(stmt, topLevelVars, usedVars)
	}

	// Report unused top-level variables
	for _, name := range varOrder {
		if !usedVars[name] {
			def := topLevelVars[name]
			results = append(results, ValidateResult{
				TraceID:   "6kryrbsq",
				File:      varFiles[name],
				Line:      def.line,
				Column:    def.column,
				EndColumn: def.column + len(name) - 1,
				Message:   i18n.T("6kryrbsq", "'%s' is defined but never used", name),
				Fixes: []parser.DiagnosticFix{{
					Description: "prefix the name with '_' to silence this hint, or remove the declaration if it is not needed",
				}},
			})
		}
	}

	return results
}
func markReferencesInStatement(stmt parser.Statement, varSet map[string]struct{ line, column int }, usedVars map[string]bool) {
	switch s := stmt.(type) {
	case *parser.LetStatement:
		// Don't count the variable name itself as a usage
		if s.Value != nil {
			markReferencesInExpr(s.Value, varSet, usedVars)
		}

	case *parser.ExpressionStatement:
		if s.Expression != nil {
			markReferencesInExpr(s.Expression, varSet, usedVars)
		}

	case *parser.FunctionDefinition:
		if s.Body != nil {
			for _, inner := range s.Body.Statements {
				markReferencesInStatement(inner, varSet, usedVars)
			}
		}

	case *parser.ReturnStatement:
		if s.ReturnValue != nil {
			markReferencesInExpr(s.ReturnValue, varSet, usedVars)
		}

	case *parser.BlockStatement:
		for _, inner := range s.Statements {
			markReferencesInStatement(inner, varSet, usedVars)
		}

	case *parser.BlockMatchStatement:
		// 只在塊 match 主體 / 臂體裡被用到的變數也算是「已使用」；漏了這個
		// case 會讓 ValidateUnusedVars 誤報 unused variable。
		for _, inner := range blockMatchChildStatements(s) {
			markReferencesInStatement(inner, varSet, usedVars)
		}

	case *parser.ForStatement:
		if s.Init != nil {
			markReferencesInStatement(s.Init, varSet, usedVars)
		}
		if s.Condition != nil {
			markReferencesInExpr(s.Condition, varSet, usedVars)
		}
		if s.Update != nil {
			markReferencesInStatement(s.Update, varSet, usedVars)
		}
		// Walk IterRange (e.g., `i <- [0..N)` — the range expression may reference vars)
		if s.IterRange != nil {
			if s.IterRange.Range != nil {
				if s.IterRange.Range.Start != nil {
					markReferencesInExpr(s.IterRange.Range.Start, varSet, usedVars)
				}
				if s.IterRange.Range.End != nil {
					markReferencesInExpr(s.IterRange.Range.End, varSet, usedVars)
				}
			}
			if s.IterRange.RangeExpr != nil {
				markReferencesInExpr(s.IterRange.RangeExpr, varSet, usedVars)
			}
		}
		// Walk CountExpr (for `{ } * N` counted loops)
		if s.CountExpr != nil {
			markReferencesInExpr(s.CountExpr, varSet, usedVars)
		}
		if s.Body != nil {
			for _, inner := range s.Body.Statements {
				markReferencesInStatement(inner, varSet, usedVars)
			}
		}

	case *parser.MultiAssignStatement:
		// Multi-assignment: targets, value = func(args)
		// Walk targets (they may reference vars via index expressions)
		for _, target := range s.Targets {
			markReferencesInExpr(target, varSet, usedVars)
		}
		if s.Value != nil {
			markReferencesInExpr(s.Value, varSet, usedVars)
		}
	}
}
func markReferencesInExpr(expr parser.Expression, varSet map[string]struct{ line, column int }, usedVars map[string]bool) {
	switch e := expr.(type) {
	case *parser.Identifier:
		if _, exists := varSet[e.Value]; exists {
			usedVars[e.Value] = true
		}

	case *parser.InfixExpression:
		if e.Left != nil {
			markReferencesInExpr(e.Left, varSet, usedVars)
		}
		if e.Right != nil {
			markReferencesInExpr(e.Right, varSet, usedVars)
		}

	case *parser.PrefixExpression:
		if e.Right != nil {
			markReferencesInExpr(e.Right, varSet, usedVars)
		}

	case *parser.CallExpression:
		if e.Function != nil {
			markReferencesInExpr(e.Function, varSet, usedVars)
		}
		for _, arg := range e.Arguments {
			markReferencesInExpr(arg, varSet, usedVars)
		}

	case *parser.DotExpression:
		if e.Receiver != nil {
			markReferencesInExpr(e.Receiver, varSet, usedVars)
		}

	case *parser.GroupedExpression:
		if e.Expression != nil {
			markReferencesInExpr(e.Expression, varSet, usedVars)
		}

	case *parser.IfExpression:
		if e.Condition != nil {
			markReferencesInExpr(e.Condition, varSet, usedVars)
		}
		if e.Consequence != nil {
			for _, inner := range e.Consequence.Statements {
				markReferencesInStatement(inner, varSet, usedVars)
			}
		}
		if e.Alternative != nil {
			for _, inner := range e.Alternative.Statements {
				markReferencesInStatement(inner, varSet, usedVars)
			}
		}

	case *parser.ArrayLiteral:
		for _, elem := range e.Elements {
			markReferencesInExpr(elem, varSet, usedVars)
		}

	case *parser.SliceLiteral:
		for _, elem := range e.Elements {
			markReferencesInExpr(elem, varSet, usedVars)
		}

	case *parser.IndexExpression:
		if e.Left != nil {
			markReferencesInExpr(e.Left, varSet, usedVars)
		}
		if e.Index != nil {
			markReferencesInExpr(e.Index, varSet, usedVars)
		}

	case *parser.AssignExpression:
		if e.Left != nil {
			markReferencesInExpr(e.Left, varSet, usedVars)
		}
		if e.Value != nil {
			markReferencesInExpr(e.Value, varSet, usedVars)
		}

	case *parser.FunctionLiteral:
		if e.Body != nil {
			for _, inner := range e.Body.Statements {
				markReferencesInStatement(inner, varSet, usedVars)
			}
		}

	case *parser.SliceExpression:
		if e.Left != nil {
			markReferencesInExpr(e.Left, varSet, usedVars)
		}
		if e.Range != nil {
			if e.Range.Start != nil {
				markReferencesInExpr(e.Range.Start, varSet, usedVars)
			}
			if e.Range.End != nil {
				markReferencesInExpr(e.Range.End, varSet, usedVars)
			}
		}

	case *parser.ConditionalExpression:
		if e.Condition != nil {
			markReferencesInExpr(e.Condition, varSet, usedVars)
		}
		if e.Consequence != nil {
			markReferencesInExpr(e.Consequence, varSet, usedVars)
		}
		if e.Alternative != nil {
			markReferencesInExpr(e.Alternative, varSet, usedVars)
		}

	case *parser.StructLiteral:
		for _, f := range e.Fields {
			if f.Value != nil {
				markReferencesInExpr(f.Value, varSet, usedVars)
			}
		}

	case *parser.StringLiteral:
		// Named format strings like 'pi = {pi:.2f}' reference variables
		// via {name[:spec]} fields. Parse the literal and mark each
		// referenced name as used so ValidateUnusedVars does not flag
		// variables that are only consumed inside a format string.
		segments, err := parser.ParseFormatString(e.Value)
		if err != nil {
			return
		}
		for _, seg := range segments {
			if seg.Field == nil {
				continue
			}
			if seg.Field.IsExpr {
				// Expression field: parse and mark all identifiers as used
				l := lexer.New(seg.Field.Name)
				p := parser.New(l)
				prog := p.ParseProgram()
				if len(p.Errors()) > 0 {
					continue
				}
				for _, s := range prog.Statements {
					markReferencesInStatement(s, varSet, usedVars)
				}
				continue
			}
			if _, exists := varSet[seg.Field.Name]; exists {
				usedVars[seg.Field.Name] = true
			}
		}

	case *parser.SurfaceMatch:
		// S1：糖形態下臂體對本 walker 不可見，頂層變數的唯一引用若落在臂內
		// 就會被誤報 unused（trace 6kryrbsq 的主要來源）。詳見 sugar_walk.go。
		walkSurfaceMatchChildren(e, nil,
			func(x parser.Expression) { markReferencesInExpr(x, varSet, usedVars) },
			func(s parser.Statement) { markReferencesInStatement(s, varSet, usedVars) })
	}
}
func CollectDefinedVars(program *parser.Program) map[string]bool {
	definedVars := make(map[string]bool)
	// 接口合併方法集（見 checker/iface_merge.go）。推遲到首次需要時才建：
	// 無介面的程式（絕大多數）就不必付這筆帳。
	var mergeSet *InterfaceSet
	mergedMethods := func(name string) []*parser.InterfaceMethod {
		if mergeSet == nil {
			mergeSet, _ = ResolveInterfaces(program)
		}
		return mergeSet.MethodsOf(name)
	}
	for _, stmt := range program.Statements {
		if ls, ok := stmt.(*parser.LetStatement); ok && ls.Name != nil {
			definedVars[ls.Name.Value] = true
		}
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			definedVars[fd.Name] = true
		}
		if es, ok := stmt.(*parser.ExternStatement); ok && es.Name != nil {
			definedVars[es.Name.Value] = true
		}
		if ta, ok := stmt.(*parser.TypeAlias); ok {
			definedVars[ta.Name] = true
		}
		// Collect interface method names as "InterfaceName.methodName"
		// (e.g. "db.query", "rows.scan-int") so that vet doesn't flag
		// calls to interface methods as undefined after module merging
		// rewrites them to "module.InterfaceName.methodName".
		if id, ok := stmt.(*parser.InterfaceDefinition); ok {
			for _, m := range id.Methods {
				definedVars[id.Name+"."+m.Name] = true
			}
			// 接口合併：父接口的方法也要掛在【子接口】名下。跨模組調用經模組
			// 前綴改寫後是 `module.serialize.to-json`，不註冊就會被誤報
			// is not defined。
			for _, m := range mergedMethods(id.Name) {
				definedVars[id.Name+"."+m.Name] = true
			}
		}
		// MultiAssignStatement targets (e.g. `a, b = func()`) define
		// variables at the top level. Collect them so that after the
		// transpiler rewrites MultiAssign to nested-call syntax
		// (bar(a, b)), the targets are still recognized as defined.
		if mas, ok := stmt.(*parser.MultiAssignStatement); ok {
			for _, target := range mas.Targets {
				if ident, ok := target.(*parser.Identifier); ok {
					definedVars[ident.Value] = true
				}
			}
		}
	}
	// Also pick up variables registered in the semantic context's
	// DeclaredVars map. The transpiler registers MultiAssignStatement
	// targets here before converting them to nested-call syntax, so
	// the merged program (where MultiAssignStatement no longer exists)
	// still has the variable names available.
	//
	// Names that ARE lexically declared in the AST (LetStatement /
	// MultiAssign / UnwrapAssign / match-arm binding) must NOT be promoted
	// to globals: they resolve only inside their enclosing scope, which is
	// enforced by the scope-aware walk in checkUndefinedVarsInStmt. Without
	// this filter a variable assigned only inside an untaken branch would
	// look globally defined and slip through to codegen as an uninitialized
	// slot (r24 / defect 174).
	if program.Sem != nil {
		lexical := collectLexicalDeclNames(program)
		for name := range program.Sem.DeclaredVars {
			if !lexical[name] {
				definedVars[name] = true
			}
		}
	}
	return definedVars
}

// collectLexicalDeclNames walks the AST and returns every name introduced by a
// lexical declaration (local variable binding, multi-assign target, `?=`
// target, or match-arm binding). Used by CollectDefinedVars to keep those
// names out of the global set so they are only visible in their own scope.
func collectLexicalDeclNames(program *parser.Program) map[string]bool {
	out := make(map[string]bool)
	if program == nil {
		return out
	}
	visited := make(map[uintptr]bool)
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		if !v.IsValid() {
			return
		}
		switch v.Kind() {
		case reflect.Ptr:
			if v.IsNil() || !v.CanInterface() {
				return
			}
			ptr := v.Pointer()
			if visited[ptr] {
				return
			}
			visited[ptr] = true
			switch n := v.Interface().(type) {
			case *parser.LetStatement:
				if n.Name != nil && n.Name.Value != "" {
					out[n.Name.Value] = true
				}
			case *parser.MultiAssignStatement:
				for _, t := range n.Targets {
					if id, ok := t.(*parser.Identifier); ok && id.Value != "" {
						out[id.Value] = true
					}
				}
			case *parser.UnwrapAssignStatement:
				if n.Name != nil && n.Name.Value != "" {
					out[n.Name.Value] = true
				}
			case *parser.SurfaceMatch:
				for i := range n.Arms {
					for _, b := range matchArmBindings(n, &n.Arms[i], "") {
						if b.Name != "" {
							out[b.Name] = true
						}
					}
				}
			}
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
		case reflect.Slice:
			for i := 0; i < v.Len(); i++ {
				walk(v.Index(i))
			}
		}
	}
	walk(reflect.ValueOf(program.Statements))
	return out
}

// collectUnwrapTargetNames collects the target names of all `?=` statements
// reachable from v, without descending into nested function bodies (those get
// their own function scope).
func collectUnwrapTargetNames(v reflect.Value, out map[string]bool) {
	if !v.IsValid() {
		return
	}
	visited := make(map[uintptr]bool)
	var walk func(reflect.Value)
	walk = func(v reflect.Value) {
		if !v.IsValid() {
			return
		}
		switch v.Kind() {
		case reflect.Ptr:
			if v.IsNil() || !v.CanInterface() {
				return
			}
			ptr := v.Pointer()
			if visited[ptr] {
				return
			}
			visited[ptr] = true
			switch n := v.Interface().(type) {
			case *parser.UnwrapAssignStatement:
				if n.Name != nil && n.Name.Value != "" {
					out[n.Name.Value] = true
				}
			case *parser.FunctionDefinition, *parser.FunctionLiteral,
				*parser.SemanticContext, *parser.CommentGroup,
				*parser.Comment, *parser.AnnotationEntry:
				return
			}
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
		case reflect.Slice:
			for i := 0; i < v.Len(); i++ {
				walk(v.Index(i))
			}
		}
	}
	walk(v)
}

// collectEnumVariantNames registers bare enum variant constructors as defined
// values. Imported modules need the same treatment as the entry program because
// undefined-variable validation runs before module merging.
func collectEnumVariantNames(statements []parser.Statement, definedVars map[string]bool) {
	for _, stmt := range statements {
		if ed, ok := stmt.(*parser.EnumDefinition); ok {
			for _, v := range ed.Values {
				definedVars[v.Name] = true
			}
		}
		if ted, ok := stmt.(*parser.TaggedEnumDefinition); ok {
			for _, v := range ted.Variants {
				definedVars[v.Name] = true
			}
		}
	}
}

func ValidateUndefinedVars(program *parser.Program, rootDir string, entryFile ...string) []ValidateResult {
	validationMu.Lock()
	defer validationMu.Unlock()
	var results []ValidateResult
	if program != nil && program.Sem != nil {
		validationDeclaredLocals = program.Sem.DeclaredVars
		defer func() { validationDeclaredLocals = nil }()
	}
	// entryFile identifies the file under validation (empty for standalone /
	// test callers). Its own statements carry an empty SourceFile, so it is the
	// fallback used to resolve the current module for self-module bare-call
	// suppression; imported-module statements use their own SourceFile.
	entry := ""
	if len(entryFile) > 0 {
		entry = entryFile[0]
	}

	// 1. Collect all defined names (shared first pass)
	definedVars := CollectDefinedVars(program)
	funcNames := make(map[string]bool) // function names

	// Collect function names (LetStatements and ExternStatements already
	// collected into definedVars by CollectDefinedVars above)
	for _, stmt := range program.Statements {
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			funcNames[fd.Name] = true
		}
		if es, ok := stmt.(*parser.ExternStatement); ok && es.Name != nil {
			funcNames[es.Name.Value] = true
		}
	}

	// 2. Collect module names (from #use + auto-imported known std modules)
	//    and also parse those module files for exported constants/functions.
	moduleNames := collectModuleNames(program)
	for _, m := range moduleNames {
		definedVars[m] = true
	}
	exported := collectModuleExports(program, moduleNames)
	for _, e := range exported {
		n := e.Name
		if n == "" {
			continue
		}
		if idx := strings.LastIndex(n, "."); idx > 0 {
			// Typed / union method (e.g. "num.sign", "i64.to-str"): register the
			// full name AND the short-name alias. Union methods dispatch by
			// argument type, so bare "sign(x)" / "abs(x)" is legal.
			definedVars[n] = true
			definedVars[n[idx+1:]] = true
			continue
		}
		// Plain name. Constants (non-empty Type/Value) and the 6 truly-global
		// functions (print/eprint/format/with-cap*/...) stay bare-callable. A
		// known std-module function (async.cancelled, math.max, ...) must be
		// module-qualified from another module, so it is NOT registered bare
		// here; unknown names (stdFuncModule=="") remain bare-permissive so we
		// never over-flag symbols the signature table does not describe.
		isConst := e.Type != "" || e.Value != ""
		if isConst || isTrulyGlobalStdFunc(n) || stdFuncModule(n) == "" {
			definedVars[n] = true
		}
	}

	// 3. Add explicitly imported function names from UseStatements
	//    (e.g., # /src/utils.greet → defines greet();
	//     # /src/utils.greet as myGreet → defines myGreet())
	for _, stmt := range program.Statements {
		if use, ok := stmt.(*parser.UseStatement); ok && use.Function != "" {
			if use.Alias != "" {
				definedVars[use.Alias] = true
			} else {
				definedVars[use.Function] = true
			}
		}
		if _, ok := stmt.(*parser.ExportStatement); ok {
			continue
		}
	}

	// 3b. Collect symbols from local module imports (paths starting with /)
	//     These include FFI declarations (#c), functions, constants, and enum
	//     variants from imported files like `# /sqlite-driver/sqlite`.
	//
	//     Transitive imports are handled via a worklist: when a module is
	//     loaded, its own UseStatements are added to the worklist so that
	//     transitively imported modules are also processed. This ensures
	//     that entry files can use functions from transitively imported
	//     modules without explicitly importing them (bug08 fix).
	if rootDir != "" {
		pkg, _ := pkg.LoadPackage(rootDir)

		// collectModuleSymbols processes a single module's statements,
		// adding defined names.
		var collectModuleSymbols func(modProg *parser.Program)
		visitedModules := make(map[string]bool) // dedup by module path

		collectModuleSymbols = func(modProg *parser.Program) {
			if modProg == nil {
				return
			}
			for _, ms := range modProg.Statements {
				if es, ok := ms.(*parser.ExternStatement); ok && es.Name != nil {
					definedVars[es.Name.Value] = true
					funcNames[es.Name.Value] = true
				}
				if fd, ok := ms.(*parser.FunctionDefinition); ok {
					definedVars[fd.Name] = true
					funcNames[fd.Name] = true
				}
				if ls, ok := ms.(*parser.LetStatement); ok && ls.Name != nil {
					definedVars[ls.Name.Value] = true
				}
			}
			collectEnumVariantNames(modProg.Statements, definedVars)
		}

		// collectRawModuleSymbols parses the raw module file directly
		// (bypassing lib.no export filtering) to collect ALL symbols
		// including unexported ones (e.g. _sqlite3-open, SQLITE-OK).
		// This is needed because the merged program includes full method
		// bodies that reference internal FFI functions and constants.
		collectRawModuleSymbols := func(filePath string) {
			if filePath == "" {
				return
			}
			rawProg := parseProgramFile(filePath)
			if rawProg == nil {
				return
			}
			for _, ms := range rawProg.Statements {
				if es, ok := ms.(*parser.ExternStatement); ok && es.Name != nil {
					definedVars[es.Name.Value] = true
					funcNames[es.Name.Value] = true
				}
				if fd, ok := ms.(*parser.FunctionDefinition); ok {
					definedVars[fd.Name] = true
					funcNames[fd.Name] = true
				}
				if ls, ok := ms.(*parser.LetStatement); ok && ls.Name != nil {
					definedVars[ls.Name.Value] = true
				}
			}
			collectEnumVariantNames(rawProg.Statements, definedVars)
		}

		// Build initial worklist from the entry program's UseStatements.
		var worklist []*parser.UseStatement
		for _, stmt := range program.Statements {
			use, ok := stmt.(*parser.UseStatement)
			if !ok {
				continue
			}
			worklist = append(worklist, use)
		}

		// Process the worklist, draining transitively.
		for len(worklist) > 0 {
			use := worklist[0]
			worklist = worklist[1:]

			// Dedup: skip modules we've already processed. `#/mod` and
			// `# mod` can share the same Path but resolve to different files.
			useKey := use.Path
			if use.CurrentPackage {
				useKey = "@/" + use.Path
			}
			if visitedModules[useKey] {
				continue
			}
			visitedModules[useKey] = true

			modProg := resolveUseModule(use, pkg, rootDir)
			if modProg == nil {
				continue
			}

			// Collect this module's symbols (from filtered exports)
			collectModuleSymbols(modProg)

			// Also collect ALL symbols (including unexported) from the
			// raw module file, because the merged program includes full
			// method bodies that reference internal FFI functions and
			// constants not in the lib.no export list.
			rawFilePath := resolveModuleFilePath(use, pkg, rootDir)
			collectRawModuleSymbols(rawFilePath)

			// Collect nested UseStatements for transitive processing.
			for _, ms := range modProg.Statements {
				if nestedUse, ok := ms.(*parser.UseStatement); ok {
					nestedKey := nestedUse.Path
					if nestedUse.CurrentPackage {
						nestedKey = "@/" + nestedUse.Path
					}
					if !visitedModules[nestedKey] {
						worklist = append(worklist, nestedUse)
					}
				}
			}
		}
	}

	// Collect enum variant names from EnumDefinition and TaggedEnumDefinition.
	collectEnumVariantNames(program.Statements, definedVars)

	// Collect struct type names so we can distinguish struct type names
	// (e.g. `s` in `s { x i64 }`) from struct instances (e.g. `s0 = s {}`).
	// Struct type names are NOT added to definedVars: they are type names,
	// not variables. Assigning a field on a type name (e.g. `s.x = 7`) is
	// an error — the user must instantiate first (`s0 = s {}` then `s0.x = 7`).
	validationStructNames = make(map[string]bool)
	for _, stmt := range program.Statements {
		if sd, ok := stmt.(*parser.StructDefinition); ok {
			validationStructNames[sd.Name] = true
		}
	}

	// 4. Walk statements and check for undefined references
	for _, stmt := range program.Statements {
		// Resolve the module this statement originated from so a module may
		// call its OWN std functions bare (self-module), while genuine
		// cross-module bare calls are still flagged.
		origin := program.Sem.SourceFileOf(stmt)
		if origin == "" {
			origin = entry
		}
		curModule := stdModuleForSourceFile(origin)
		results = append(results, checkUndefinedVarsInStmt(stmt, definedVars, funcNames, curModule)...)
	}

	return results
}

// stdModuleForSourceFile maps a source file path to the std module ShortName
// that owns it, or "" when the file is not a std module (user code, standalone
// test programs, empty paths). The path is normalized to its std-relative form
// (everything after a "/std/" component, ".no" trimmed) and matched against the
// known std modules by FullPath / ShortName.
func stdModuleForSourceFile(file string) string {
	if file == "" {
		return ""
	}
	norm := filepath.ToSlash(file)
	rel := norm
	if i := strings.LastIndex(norm, "/std/"); i >= 0 {
		rel = norm[i+len("/std/"):]
	} else if strings.HasPrefix(norm, "std/") {
		rel = norm[len("std/"):]
	}
	rel = strings.TrimSuffix(rel, ".no")
	if rel == "" || strings.Contains(rel, ".") {
		return ""
	}
	// rel 可能是 ShortName（"math"）或 FullPath（"crypto/rand"）：兩者都歸約到
	// 最後一段短名，直接查表即可（內嵌表 key 即 ShortName）。
	if _, ok := knownStdModules()[moduleShortName(rel)]; ok {
		return moduleShortName(rel)
	}
	return ""
}

// 註：此處原本有一個 methodDefNames()，以「被呼叫者的名字是否撞上某個方法
// 定義」反推「攤平後的首實參曾是接收者」。該做法已廢除，改走語義副表：
//
//   - 會漏：衝突改名的自由函式 `module.fn` 與某方法定義同名時，會被誤認成
//     方法呼叫（見 build/module_prefix.go 的命名空間共用問題）。
//   - 會誤：自由函式的首實參是按值傳入的，本就不該算「已賦值」。
//   - 根因：攤平的結果在 AST 上不可自證，只能靠名字字串猜。
//
// 現在改由攤平點（build/transpiler.go 的 resolveMethodCall）把
// 「這是一次被攤平的方法呼叫」寫進 parser.SemanticContext（parser.CalleeKind），
// 檢查側直接讀 `sem.CalleeOf(call) == parser.CalleeMethod`——事實顯式記錄，
// 不再依賴名字能否撞上某個定義。

func ValidateUninitOutputParams(program *parser.Program) []ValidateResult {
	var results []ValidateResult
	// 預計算應跳過校驗的內建樁（含同名多載延續定義）。
	suppressed := builtinSuppressedDefs(program)
	// 語義副表：攤平後的方法呼叫（`Type.m(recv, ...)`）第一個實參是被改寫的
	// 接收者，需與 DotExpression 形式一視同仁（理由見上方註釋）。
	sem := program.Sem
	for _, stmt := range program.Statements {
		fd, ok := stmt.(*parser.FunctionDefinition)
		if !ok || fd.Body == nil {
			continue
		}
		// #{buildin=NAME} 內建樁函式及其同名多載：真實實作位於
		// Go runtime，nolang 函式體不參與校驗，其 ?T 返回參數的讀取/賦值亦由
		// runtime 保證，故跳過檢查。
		if suppressed[fd] {
			continue
		}
		// Collect ?T output parameter names
		type nullableParam struct {
			name string
			line int
			col  int
		}
		var nullableParams []nullableParam
		// declaredResults 剔除方法定義的隱式 `self` 接收者，理由同
		// ValidateUnassignedReturns：接收者由呼叫方指標別名提供。
		for _, r := range declaredResults(fd) {
			if r.Name == "" {
				continue
			}
			if _, ok := r.Type.(*parser.NullableType); ok {
				nullableParams = append(nullableParams, nullableParam{
					name: r.Name,
					line: r.Token.Line,
					col:  r.Token.Column,
				})
			}
		}
		if len(nullableParams) == 0 {
			continue
		}
		// Collect all directly-assigned variable names in the body
		assigned := make(map[string]bool)
		collectAssignedNames(fd.Body.Statements, assigned, sem)
		// Collect all read variable names in the body
		read := make(map[string]bool)
		collectReadNames(fd.Body.Statements, read)
		// Check each ?T output param: read but not assigned → error
		for _, p := range nullableParams {
			if read[p.name] && !assigned[p.name] {
				results = append(results, ValidateResult{
					TraceID: "wdk3k728",
					File:    program.Sem.SourceFileOf(fd),
					Line:    p.line,
					Column:  p.col,
					Message: i18n.T("wdk3k728", "output parameter '%s' (?T) is read but never assigned in function body — uninitialized use of nullable output parameter", p.name),
					Fixes: []parser.DiagnosticFix{{
						Description: fmt.Sprintf("assign '%s' (e.g. `%s = ...`) before reading it in the function body", p.name, p.name),
					}},
				})
			}
		}
	}
	return results
}

// ValidateUnassignedReturns checks for named result parameters (output
// parameters) that are never explicitly assigned in the function body.
// The ret_init mechanism silently zero-fills such parameters, which can
// mask bugs where a function forgets to set a return value.  This check
// reports a warning (not an error) to make the oversight visible without
// blocking compilation, since zero-default returns are sometimes intentional.
func ValidateUnassignedReturns(program *parser.Program) []ValidateResult {
	var results []ValidateResult
	// 預計算應跳過校驗的內建樁（含同名多載延續定義）。
	suppressed := builtinSuppressedDefs(program)
	// 語義副表，理由同 ValidateUninitOutputParams。
	sem := program.Sem
	for _, stmt := range program.Statements {
		fd, ok := stmt.(*parser.FunctionDefinition)
		if !ok || fd.Body == nil {
			continue
		}
		// #{buildin=NAME} 註解標記的函式（及其同名多載延續定義）：
		// 命名返回參數由 codegen / 内建 / 出參引用在 nolang 源碼之外賦值，
		// 靜態檢查無法追蹤，故跳過「未賦值」檢查，避免對空體內建樁誤報
		// "result parameter 'X' is never assigned" (i3k422u3)。
		if suppressed[fd] {
			continue
		}
		// Collect named result parameters (non-nullable only; nullable
		// ones are already handled by ValidateUninitOutputParams).
		type retParam struct {
			name string
			typ  string
			line int
			col  int
		}
		var retParams []retParam
		// declaredResults 剔除方法定義的隱式 `self` 接收者：self 由呼叫方
		// 指標別名提供，函式體無須「賦值」，不應報未賦值。
		for _, r := range declaredResults(fd) {
			if r.Name == "" || r.Type == nil {
				continue
			}
			if _, ok := r.Type.(*parser.NullableType); ok {
				continue // nullable already checked by ValidateUninitOutputParams
			}
			retParams = append(retParams, retParam{
				name: r.Name,
				typ:  r.Type.String(),
				line: r.Token.Line,
				col:  r.Token.Column,
			})
		}
		if len(retParams) == 0 {
			continue
		}
		// Collect all directly-assigned variable names in the body
		assigned := make(map[string]bool)
		collectAssignedNames(fd.Body.Statements, assigned, sem)
		// Report any result parameter that is never assigned
		for _, p := range retParams {
			if !assigned[p.name] {
				results = append(results, ValidateResult{
					TraceID: "i3k422u3",
					File:    program.Sem.SourceFileOf(fd),
					Line:    p.line,
					Column:  p.col,
					Message: i18n.T("i3k422u3", "result parameter '%s' (%s) is never assigned in function body — will be zero-filled on return", p.name, p.typ),
					Fixes: []parser.DiagnosticFix{{
						Description: fmt.Sprintf("assign '%s' before returning, or drop the named result parameter and return a value explicitly", p.name),
					}},
				})
			}
		}
	}
	return results
}

// functionIsBuiltin 回報函式是否被 #{buildin=NAME} 註解標記（內建樁函式）。
// 優先讀取 FunctionDefinition.BuiltinStub 節點欄位（解析期由 attachAnnotations
// 填寫）；若該欄位因單態化/HIR 重建遺失，再以 program.Sem 註解副表兜底。
// 內建樁的真實實作位於 Go runtime，nolang 函式體不參與校驗與 codegen，故其
// 命名返回參數在 nolang 源碼中必然「未賦值」，相關返回值校驗應跳過。
func functionIsBuiltin(program *parser.Program, fd *parser.FunctionDefinition) bool {
	if fd.BuiltinStub {
		return true
	}
	if program.Sem != nil {
		for _, e := range program.Sem.AnnotationsOf(fd) {
			if e.Key == "buildin" {
				return true
			}
		}
	}
	return false
}

// builtinSuppressedDefs 預計算一組「應跳過返回值校驗」的函式定義指標集合。
// 包含兩類：
//  1. 自身被 #{buildin=...} 註解標記的內建樁函式；
//  2. 與上述函式「同名」的其餘多載定義。nolang 以連續同名 `name = ...`
//     表達 arity 多載，註解（#{buildin=...}）只掛在首個
//     定義上，其餘多載體同為空樁、命名返回參數同樣「未賦值」，故一併跳過
//     校驗，避免對內建多載（如 global.no 的 format 第二個多載
//     `format = (s str) (out str) { }`）誤報
//     "result parameter 'X' is never assigned" (i3k422u3)。
//
// 採用「同名群組」而非「緊鄰序列」判斷：no vet / lsp vet 在 std 重整或
// 多模組合併（merged program）後，多載陳述未必仍相鄰，但同名關係不變，
// 故以名稱聚類可穩定覆蓋整個多載群組。
//
// 重要：此集合僅用於校驗跳過，完全不影響 codegen。多載延續定義仍照常
// 編譯為一般函式（不會被標記為 builtin stub 而缺失符號定義），因此不會
// 引入「@format() 未定義」之類的 codegen 回歸。
func builtinSuppressedDefs(program *parser.Program) map[*parser.FunctionDefinition]bool {
	// 第一遍：收集所有「自身為 builtin」的函式名稱。
	// 來源有二：(a) 直接標記的函式定義（未經 strip 的場景，如單元測試）；
	// (b) program.BuiltinFuncNames，由 stripBuiltinStubs 在剝離內建樁時記錄，
	// 覆蓋「樁函式已被剝離、但同名多載延續定義仍在」的編譯/vet 管線場景。
	builtinNames := make(map[string]bool)
	for _, stmt := range program.Statements {
		fd, ok := stmt.(*parser.FunctionDefinition)
		if !ok {
			continue
		}
		if functionIsBuiltin(program, fd) || fd.BuiltinGroup {
			builtinNames[fd.Name] = true
		}
	}
	for name := range program.BuiltinFuncNames {
		builtinNames[name] = true
	}
	// 第二遍：同名的全部定義（含多載延續）一併跳過校驗。nolang 以連續同名
	// `name = ...` 表達 arity 多載，註解只掛在首個定義上；std 重整 / 多模組
	// 合併（merged program）後多載陳述未必仍相鄰，故以名稱聚類穩定覆蓋整個
	// 多載群組，避免對內建多載誤報 "result parameter 'X' is never assigned"。
	suppressed := make(map[*parser.FunctionDefinition]bool)
	for _, stmt := range program.Statements {
		fd, ok := stmt.(*parser.FunctionDefinition)
		if !ok {
			continue
		}
		if builtinNames[fd.Name] {
			suppressed[fd] = true
		}
	}
	return suppressed
}

// collectAssignedNames 收集 stmts 中所有「被寫入」的變數名（見
// assignTargetBaseName），以及「作為方法呼叫接收者而被改寫」的變數名。
//
// sem 是語義副表（program.Sem）：merged 程式中 `recv.m(args)` 已被攤平成
// `Type.m(recv, args)`，接收者（第一個實參）已無法從語法自證，只能靠攤平點
// 寫入的 `CalleeOf(call) == parser.CalleeMethod` 認出；否則 `ec.init(c, key)`
// 這類「以方法初始化出參」的函式會被誤報為「返回參數從未賦值」（i3k422u3）。
// sem 為 nil 時等同於「全部未記錄」（安全降級，只是不再認得攤平形態）。
func collectAssignedNames(stmts []parser.Statement, assigned map[string]bool, sem *parser.SemanticContext) {
	for _, stmt := range stmts {
		if stmt == nil {
			continue
		}
		switch s := stmt.(type) {
		case *parser.LetStatement:
			if s.Name != nil {
				assigned[s.Name.Value] = true
			}
			if s.Value != nil {
				collectAssignedNamesInExpr(s.Value, assigned, sem)
			}
		case *parser.MultiAssignStatement:
			for _, target := range s.Targets {
				if name := assignTargetBaseName(target); name != "" {
					assigned[name] = true
				}
			}
			if s.Value != nil {
				collectAssignedNamesInExpr(s.Value, assigned, sem)
			}
		case *parser.BlockStatement:
			collectAssignedNames(s.Statements, assigned, sem)
		case *parser.BlockMatchStatement:
			// 主體 / 臂體展開後是同一函式的扁平陳述，`?=` 目標也算已賦值；
			// 漏了會讓 ValidateUnassignedReturns 對結果參數誤報。
			// place-match 就地下標寫回（`out[i]: { ok -> it = v }`）同樣是
			// 對主體 base 的賦值，否則整批「只靠元素寫填結果參數」的函式
			// 會被誤報 "never assigned"（i3k422u3）。
			markSurfaceMatchPlaceAssign(s.Match, assigned)
			collectAssignedNames(blockMatchChildStatements(s), assigned, sem)
		case *parser.ForStatement:
			if s.Init != nil {
				collectAssignedNames([]parser.Statement{s.Init}, assigned, sem)
			}
			// A range-for loop variable (i <- [a..b): {...}) is always
			// assigned by the iteration, so it must not be flagged as
			// unassigned. This also covers the common idiom of using the
			// named result parameter itself as the loop variable
			// (e.g. `p <- [pos..n): {...}` populating result param `p`).
			if s.IterRange != nil && s.IterRange.Variable != "" {
				assigned[s.IterRange.Variable] = true
			}
			if s.Body != nil {
				collectAssignedNames(s.Body.Statements, assigned, sem)
			}
		case *parser.ExpressionStatement:
			if s.Expression != nil {
				collectAssignedNamesInExpr(s.Expression, assigned, sem)
			}
		case *parser.ReturnStatement:
			if s.ReturnValue != nil {
				collectAssignedNamesInExpr(s.ReturnValue, assigned, sem)
			}
		case *parser.UnwrapAssignStatement:
			// `v ?= expr` 把目標 v 寫入（上拋成功即賦值）；D9 下標寫入
			// `a[i] ?= v` 把 base 標記為已賦值。S3 後 ?= 存活到 checker，
			// 此分支缺失會讓上拋目標被 ValidateUnassignedReturns 誤報。
			if s.Name != nil {
				assigned[s.Name.Value] = true
			}
			if s.Target != nil {
				if name := assignTargetBaseName(s.Target); name != "" {
					assigned[name] = true
				}
			}
			if s.Value != nil {
				collectAssignedNamesInExpr(s.Value, assigned, sem)
			}
		}
	}
}
func collectAssignedNamesInExpr(expr parser.Expression, assigned map[string]bool, sem *parser.SemanticContext) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *parser.IfExpression:
		if e.Consequence != nil {
			collectAssignedNames(e.Consequence.Statements, assigned, sem)
		}
		if e.Alternative != nil {
			collectAssignedNames(e.Alternative.Statements, assigned, sem)
		}
	case *parser.ConditionalExpression:
		// ternary cond ? a : b — no statements, just expressions
	case *parser.SurfaceMatch:
		// S1：結果參數只在 match 臂體內被賦值（`n: { ok -> r = it, -> }`）時，
		// 少了這一支就會被誤報 "never assigned"（i3k422u3）。見 sugar_walk.go。
		markSurfaceMatchPlaceAssign(e, assigned)
		walkSurfaceMatchChildren(e, nil, nil, func(s parser.Statement) {
			collectAssignedNames([]parser.Statement{s}, assigned, sem)
		})
	case *parser.AssignExpression:
		// Nested assignment used as an expression (e.g. inside a loop body:
		// `dst[i] = i`, `dst.len = n`). The left side is the write target.
		if name := assignTargetBaseName(e.Left); name != "" {
			assigned[name] = true
		}
		if e.Value != nil {
			collectAssignedNamesInExpr(e.Value, assigned, sem)
		}
	case *parser.CallExpression:
		// A method call mutates its receiver: `out.init(c, key)`,
		// `entries.push(name)`, `p.init(...)`. If the receiver is a result
		// parameter, that parameter is effectively assigned, so it must not
		// be flagged as "never assigned". This is the same mutating-assignment
		// class as element/field writes (recall assignTargetBaseName resolves
		// `out.field` / `out[i]` to the base identifier `out`).
		if dot, ok := e.Function.(*parser.DotExpression); ok {
			if name := assignTargetBaseName(dot.Receiver); name != "" {
				assigned[name] = true
			}
		}
		// 同一件事的「攤平」形態：`Type.m(recv, args...)`。
		//
		// RunAllLints 跑在 merged 程式上，而合併 std 模組會觸發整程式
		// pass，把方法呼叫攤平成帶顯式 self 的自由函式呼叫
		// （build/transpiler.go：`ce.Function = &parser.Identifier{...}` +
		// 把接收者 unshift 進 Arguments）。攤平後語法上的 DotExpression
		// 已不存在，接收者變成**第一個實參**：
		//     enc-accept = (c conn, key [32]byte) (ec enc-conn) {
		//         ec.init(c, key)          ; 原始語法 → DotExpression 分支
		//     }
		//     ; merged：CallExpression{fn: Identifier{enc-conn.init},
		//     ;                        args: [ec, c, key]}   → 這裡
		// 少了這一支，`ec` 就會被誤報 "never assigned"（i3k422u3）。
		//
		// 判據來自**語義副表**，不再靠名字反推：攤平點
		// （build/transpiler.go 的 resolveMethodCall）在改寫當下會於
		// program.Sem 上記一筆 parser.CalleeMethod，這裡直接讀那個事實。
		//
		// 舊做法是「被呼叫者的名字是否撞上某個方法定義」，已廢除：
		// 它既會漏（衝突改名的自由函式 module.fn 與某方法同名時被誤認成
		// 方法，見 build/module_prefix.go 的命名空間共用問題），也會誤
		// （自由函式首實參按值傳入，本就不該算已賦值）。而且它依賴的是
		// 名字字串能否撞上某個定義這種脆弱推理，而不是一次顯式記錄。
		if sem.CalleeOf(e) == parser.CalleeMethod && len(e.Arguments) > 0 {
			if name := assignTargetBaseName(e.Arguments[0]); name != "" {
				assigned[name] = true
			}
		}
		collectAssignedNamesInExpr(e.Function, assigned, sem)
		for _, a := range e.Arguments {
			collectAssignedNamesInExpr(a, assigned, sem)
		}
	}
}

// assignTargetBaseName returns the root variable name an assignment target
// writes to. For `x = ...` it is "x"; for `x[i] = ...` / `x.field = ...` it
// resolves to "x" (the element/field write still mutates x, so x is assigned);
// nested forms (e.g. `a.b[i] = ...`) resolve to the leftmost identifier "a".
// Returns "" when the target has no identifiable base identifier.
//
// This matters for ValidateUnassignedReturns: a named result parameter that is
// populated via element or field assignment (out[i] = ..., out.field = ...) is
// genuinely assigned, so it must not be flagged as "never assigned".
func assignTargetBaseName(target parser.Expression) string {
	switch t := target.(type) {
	case *parser.Identifier:
		return t.Value
	case *parser.IndexExpression:
		return assignTargetBaseName(t.Left)
	case *parser.DotExpression:
		return assignTargetBaseName(t.Receiver)
	}
	return ""
}
func collectReadNames(stmts []parser.Statement, read map[string]bool, view ...*THIRView) {
	for _, stmt := range stmts {
		if stmt == nil {
			continue
		}
		switch s := stmt.(type) {
		case *parser.LetStatement:
			if s.Value != nil {
				collectReadNamesInExpr(s.Value, read, view...)
			}
		case *parser.MultiAssignStatement:
			for _, target := range s.Targets {
				switch t := target.(type) {
				case *parser.IndexExpression:
					// out[i] = val → reads out (to get data pointer) and i
					collectReadNamesInExpr(t.Left, read, view...)
					collectReadNamesInExpr(t.Index, read, view...)
				case *parser.DotExpression:
					// out.field = val → reads out (to get struct pointer)
					collectReadNamesInExpr(t.Receiver, read, view...)
				}
				// Identifier targets are pure writes — not reads
			}
			if s.Value != nil {
				collectReadNamesInExpr(s.Value, read, view...)
			}
		case *parser.BlockStatement:
			collectReadNames(s.Statements, read, view...)
		case *parser.BlockMatchStatement:
			// 塊 match 主體內 `x ?= f()` 就是對 f() 回傳 option 的消費；
			// 漏了這個 case 會讓 optunuse 把「只在塊 match 裡被消費」的
			// option 誤報成從未消費。
			collectReadNames(blockMatchChildStatements(s), read, view...)
		case *parser.ForStatement:
			if s.Init != nil {
				collectReadNames([]parser.Statement{s.Init}, read, view...)
			}
			if s.Condition != nil {
				collectReadNamesInExpr(s.Condition, read, view...)
			}
			if s.Update != nil {
				collectReadNames([]parser.Statement{s.Update}, read, view...)
			}
			if s.IterRange != nil {
				if s.IterRange.RangeExpr != nil {
					collectReadNamesInExpr(s.IterRange.RangeExpr, read, view...)
				}
				if s.IterRange.Range != nil {
					if s.IterRange.Range.Start != nil {
						collectReadNamesInExpr(s.IterRange.Range.Start, read, view...)
					}
					if s.IterRange.Range.End != nil {
						collectReadNamesInExpr(s.IterRange.Range.End, read, view...)
					}
				}
			}
			if s.Body != nil {
				collectReadNames(s.Body.Statements, read, view...)
			}
		case *parser.ExpressionStatement:
			if s.Expression != nil {
				collectReadNamesInExpr(s.Expression, read, view...)
			}
		case *parser.ReturnStatement:
			if s.ReturnValue != nil {
				collectReadNamesInExpr(s.ReturnValue, read, view...)
			}
		case *parser.UnwrapAssignStatement:
			// `v ?= expr` reads expr（上拋即消費），且 D9 下標寫入
			// `a[i] ?= v` 還讀取 base 與 index。s.Name 是純寫入，不登記。
			// S3 後 ?= 存活到 checker，此分支缺失會讓被上拋的 option 綁定
			// 被 optunuse 誤報成「從未消費」。
			if s.Value != nil {
				collectReadNamesInExpr(s.Value, read, view...)
			}
			if s.Target != nil {
				collectReadNamesInExpr(s.Target, read, view...)
			}
		}
	}
}

// collectFormatFieldReads 把具名格式字串（`'x={v}'`）裡的欄位名登記為「被讀取」。
// 只在 print 家族呼叫點呼叫（見 collectReadNamesInExpr 的 CallExpression 分支）。
//
// 欄位名可能是點路徑（`content.len`）或整段表達式（`{hash[i] & 255:02x}`，IsExpr），
// 兩者都取其**基底識別符**——那才是被讀取的變數。解析失敗（未配對的 `{`）時靜默略過：
// 這種字串在 MIR 端也不會被當格式字串處理。
func collectFormatFieldReads(s string, read map[string]bool) {
	if !strings.Contains(s, "{") {
		return
	}
	segs, err := parser.ParseFormatString(s)
	if err != nil {
		return
	}
	for _, seg := range segs {
		if seg.Field == nil {
			continue
		}
		name := seg.Field.Name
		if i := strings.IndexAny(name, ".[ "); i > 0 {
			name = name[:i]
		}
		if name != "" {
			read[name] = true
		}
	}
}

func collectReadNamesInExpr(expr parser.Expression, read map[string]bool, view ...*THIRView) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *parser.Identifier:
		read[e.Value] = true
	case *parser.CallExpression:
		collectReadNamesInExpr(e.Function, read, view...)
		// 具名格式字串的 `{field}` 欄位只在 **print 家族呼叫點**被替換成變數的值
		//（mir/hir2mir.go 的 reportUnloweredInterp 寫明：「substituted ONLY at a
		// print-family call site」），故此處是真正的**讀取**。
		//
		// 少了這一支，`#{overflow=wrap}` ⏎ `result = a + b` ⏎
		// `print('result: {result}')` 會被 optunuse 誤報成「從未被消費」——
		// tests/ 語料裡有 110 處這種寫法，全是偽陽性（interpolation 在 MIR 才降級，
		// checker 看到的仍是一個含 `{...}` 的 StringLiteral）。
		if id, ok := e.Function.(*parser.Identifier); ok && isPrintFormatCall(id.Value) {
			for _, arg := range e.Arguments {
				if sl, ok := arg.(*parser.StringLiteral); ok {
					collectFormatFieldReads(sl.Value, read)
				}
			}
		}
		for _, arg := range e.Arguments {
			collectReadNamesInExpr(arg, read, view...)
		}
	case *parser.DotExpression:
		// out.field → reads out (the receiver)
		collectReadNamesInExpr(e.Receiver, read, view...)
	case *parser.IndexExpression:
		// out[i] → reads out and i
		collectReadNamesInExpr(e.Left, read, view...)
		collectReadNamesInExpr(e.Index, read, view...)
	case *parser.SliceExpression:
		collectReadNamesInExpr(e.Left, read, view...)
		if e.Range != nil {
			if e.Range.Start != nil {
				collectReadNamesInExpr(e.Range.Start, read, view...)
			}
			if e.Range.End != nil {
				collectReadNamesInExpr(e.Range.End, read, view...)
			}
		}
	case *parser.InfixExpression:
		// 🔴 字符串拼接不算 option 的「消費」。`'v=' - a`（a 為 ?i64）會把
		// option 的底層位模式直接拼進字符串（實測輸出 12884901891），是沉默
		// 泄漏而非解包。真正的消費只有 ?= / match，以及 print/format 家族
		// 呼叫點的 `{field}` 插值（見上方 CallExpression 分支）。
		//
		// 只跳過**直接作為運算元的 Identifiers**：方法呼叫（`v.to-str()`）、
		// 下標等子樹仍須收集讀取，否則 `row - ' ' - v.to-str()` 會把 v
		// 的正常讀取也丟掉，與舊版入口產生 optunuse 口徑漂移。
		// 沒有傳 view 的其他呼叫方（未使用變數檢查）維持舊行為，不跳過任何讀取。
		if len(view) > 0 && isStrConcatInfix(view[0], e) {
			if e.Left != nil {
				if _, isIdent := e.Left.(*parser.Identifier); !isIdent {
					collectReadNamesInExpr(e.Left, read, view...)
				}
			}
			if e.Right != nil {
				if _, isIdent := e.Right.(*parser.Identifier); !isIdent {
					collectReadNamesInExpr(e.Right, read, view...)
				}
			}
			return
		}
		if e.Left != nil {
			collectReadNamesInExpr(e.Left, read, view...)
		}
		if e.Right != nil {
			collectReadNamesInExpr(e.Right, read, view...)
		}
	case *parser.PrefixExpression:
		if e.Right != nil {
			collectReadNamesInExpr(e.Right, read, view...)
		}
	case *parser.GroupedExpression:
		if e.Expression != nil {
			collectReadNamesInExpr(e.Expression, read, view...)
		}
	case *parser.IfExpression:
		if e.Condition != nil {
			collectReadNamesInExpr(e.Condition, read, view...)
		}
		if e.Consequence != nil {
			collectReadNames(e.Consequence.Statements, read, view...)
		}
		if e.Alternative != nil {
			collectReadNames(e.Alternative.Statements, read, view...)
		}
	case *parser.AssignExpression:
		// out.field = val → reads out (via DotExpression.Receiver)
		if dot, ok := e.Left.(*parser.DotExpression); ok {
			collectReadNamesInExpr(dot.Receiver, read, view...)
		}
		if idx, ok := e.Left.(*parser.IndexExpression); ok {
			collectReadNamesInExpr(idx.Left, read, view...)
			collectReadNamesInExpr(idx.Index, read, view...)
		}
		if e.Value != nil {
			collectReadNamesInExpr(e.Value, read, view...)
		}
	case *parser.ConditionalExpression:
		if e.Condition != nil {
			collectReadNamesInExpr(e.Condition, read, view...)
		}
		if e.Consequence != nil {
			collectReadNamesInExpr(e.Consequence, read, view...)
		}
		if e.Alternative != nil {
			collectReadNamesInExpr(e.Alternative, read, view...)
		}
	case *parser.ArrayLiteral:
		for _, elem := range e.Elements {
			collectReadNamesInExpr(elem, read, view...)
		}
	case *parser.SliceLiteral:
		for _, elem := range e.Elements {
			collectReadNamesInExpr(elem, read, view...)
		}
	case *parser.StructLiteral:
		for _, f := range e.Fields {
			if f.Value != nil {
				collectReadNamesInExpr(f.Value, read, view...)
			}
		}
	case *parser.MapLiteral:
		for _, pair := range e.Pairs {
			collectReadNamesInExpr(pair.Key, read, view...)
			collectReadNamesInExpr(pair.Value, read, view...)
		}
	case *parser.CastExpression:
		if e.Expr != nil {
			collectReadNamesInExpr(e.Expr, read, view...)
		}
	case *parser.SurfaceMatch:
		// S1：臂體內的讀取。本函式是 functionScopeFacts 的讀取側，餵
		// ValidateUnhandledOverflow 的 curReadNames ⇒ 少了這一支，只在臂內
		// 被消費的 option 會被誤報 optunuse。詳見 sugar_walk.go。
		walkSurfaceMatchChildren(e, nil,
			func(x parser.Expression) { collectReadNamesInExpr(x, read, view...) },
			func(s parser.Statement) { collectReadNames([]parser.Statement{s}, read, view...) })
		// Literals (Integer, String, Float, Char, Boolean, Byte, Nil, Regex) don't read variables
		// FunctionLiteral: don't recurse (nested function has its own scope)
	}
}

// ifaceBaseName 去掉型別/介面名的模組前綴，保留容器前綴：
// "sql.db" → "db"、"net.listener" → "listener"、"[]ord" → "[]ord"。
// 合併模組後，struct 的 Implements 條目與 InterfaceDefinition.Name 可能被加上
// 模組前綴（見 build/module_prefix.go），兩側都歸一為基名後才能配對。
func ifaceBaseName(name string) string {
	var prefix strings.Builder
	for len(name) > 0 && name[0] == '[' {
		j := strings.IndexByte(name, ']')
		if j < 0 {
			break
		}
		prefix.WriteString(name[:j+1])
		name = name[j+1:]
		name = strings.TrimPrefix(name, ".")
	}
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		name = name[i+1:]
	}
	return prefix.String() + name
}

// ValidateInterfaceImplementation 是旧版入口（view=nil）；THIR 侧变体见
// ValidateInterfaceImplementationTHIR。签名比对的型别字串经 declTypeOf
// 读 THIR 副表（view 非 nil 时），gate（p.Type != nil）与比对逻辑不动。
func ValidateInterfaceImplementation(program *parser.Program) []ValidateResult {
	return runInterfaceImplCore(program, nil)
}

// runInterfaceImplCore 是 ValidateInterfaceImplementation / THIR 两变体共享的
// 签名比对主体。view 语意与 collect 系相同：nil=legacy、非 nil 经 declTypeOf
// 读 THIR（接口方法 param/result 与 impl 方法 param/result 四处取值点）。
func runInterfaceImplCore(program *parser.Program, view *THIRView) []ValidateResult {
	var results []ValidateResult

	type ifaceMethod struct {
		Receiver string
		Name     string
		Params   []string // canonical type strings
		Results  []string
		Token    lexer.Token
	}
	ifaces := map[string][]ifaceMethod{} // interface name → merged methods
	// 接口合併：參與簽名校驗的是【合併後】的方法集（`db enter, leave { … }`
	// 與體內形 `serialize { json⏎ noml }` 同構）。先父（遞迴）後自身，同名同
	// 簽名去重，因此子接口繼承來的父接口方法同樣會被校驗。
	set, _ := ResolveInterfaces(program)
	for _, mi := range set.All() {
		var methods []ifaceMethod
		for _, m := range mi.Methods {
			// 門禁刻意不拆除：只校驗泛型接收者（t.method）形式。
			// std/database/sql.no 的 `db.query(sql str) (rs rows)` 與驅動實現
			// `db-sqlite.query = (sql str) (rs rows-sqlite)` 返回具體型別，
			// 放開到全部方法會產生假 ERROR。
			if !m.IsGenericReceiver {
				continue
			}
			im := ifaceMethod{Receiver: m.Receiver, Name: m.Name, Token: m.Token}
			for _, p := range m.Parameters {
				if p.Type != nil {
					im.Params = append(im.Params, declTypeOfRaw(view, p, p.Type.String()))
				}
			}
			for _, r := range m.Results {
				if r.Type != nil {
					im.Results = append(im.Results, declTypeOfRaw(view, r, r.Type.String()))
				}
			}
			methods = append(methods, im)
		}
		ifaces[mi.Name] = methods
	}

	// struct 自帶的 implements 清單（`db-mysql sql.db { ... }`）：只有明確宣告實作
	// 某介面的型別，才拿該介面的方法簽名去比對。若型別根本沒有 struct 定義（i8、str
	// 等內建型別無法寫 implements），則退回原本的隱式結構匹配——按方法名匹配所有介面。
	// 少了這層範圍限定，任何同名方法都會跟所有介面比對，std 的 `listener.close`（0 返回）
	// 會被 database/sql 的 `db { fs.close() (ok bool) }` 誤報。
	declaredIfaces := map[string]map[string]bool{} // base(struct name) → base(iface name)
	for _, stmt := range program.Statements {
		sd, ok := stmt.(*parser.StructDefinition)
		if !ok {
			continue
		}
		set := declaredIfaces[ifaceBaseName(sd.Name)]
		if set == nil {
			set = map[string]bool{}
			declaredIfaces[ifaceBaseName(sd.Name)] = set
		}
		for _, impl := range sd.Implements {
			set[ifaceBaseName(impl)] = true
		}
	}

	for _, stmt := range program.Statements {
		fd, ok := stmt.(*parser.FunctionDefinition)
		if !ok || !fd.IsMethodDef {
			continue
		}
		implType, implMethod, ok := splitDottedMethodName(fd.Name)
		if !ok {
			continue
		}
		// Dotted methods have self as the first output parameter (Results[0]),
		// inserted by parseMethodDefinition. Skip it for signature comparison.
		implParams := fd.Parameters
		implResults := fd.Results
		if len(implResults) > 0 && implResults[0].Name == "self" {
			implResults = implResults[1:]
		}
		// 節點級來源檔：合併模式下 std 的方法定義必須帶著自己的檔案，否則
		// RunAllLints 的行號範圍回退歸因會把 std 的行號對到被 vet 的主檔上。
		implFile := program.Sem.SourceFileOf(fd)
		implBase := ifaceBaseName(implType)
		implIfaces, knownType := declaredIfaces[implBase]
		if knownType && len(implIfaces) == 0 {
			continue // struct 定義存在但未宣告任何介面 → 不做簽名比對
		}
		for ifaceName, methods := range ifaces {
			if knownType && !implIfaces[ifaceBaseName(ifaceName)] {
				continue
			}
			for _, m := range methods {
				if m.Name != implMethod {
					continue
				}
				if len(implParams) != len(m.Params) {
					results = append(results, ValidateResult{
						TraceID:   "m5klw1rq",
						File:      implFile,
						Line:      fd.Token.Line,
						Column:    fd.Token.Column,
						EndColumn: fd.Token.Column + len(fd.Name),
						Message: i18n.T("m5klw1rq", "method '%s.%s' has %d parameter(s), interface expects %d",
							implType, implMethod, len(implParams), len(m.Params)),
					})
					continue
				}
				for i, p := range implParams {
					if p.Type == nil {
						continue
					}
					paramType := declTypeOfRaw(view, p, p.Type.String())
					expected := replaceIdentWord(m.Params[i], m.Receiver, implType)
					if paramType != expected {
						results = append(results, ValidateResult{
							TraceID:   "i933a48e",
							File:      implFile,
							Line:      p.Token.Line,
							Column:    p.Token.Column,
							EndColumn: p.Token.Column + len(p.Name),
							Message: i18n.T("i933a48e", "parameter %d of '%s.%s': expected '%s', got '%s'",
								i+1, implType, implMethod, expected, paramType),
						})
					}
				}
				if len(implResults) != len(m.Results) {
					results = append(results, ValidateResult{
						TraceID:   "iky4xsx4",
						File:      implFile,
						Line:      fd.Token.Line,
						Column:    fd.Token.Column,
						EndColumn: fd.Token.Column + len(fd.Name),
						Message: i18n.T("iky4xsx4", "method '%s.%s' has %d result(s), interface expects %d",
							implType, implMethod, len(implResults), len(m.Results)),
					})
				} else {
					for i, r := range implResults {
						if r.Type == nil {
							continue
						}
						resType := declTypeOfRaw(view, r, r.Type.String())
						expected := replaceIdentWord(m.Results[i], m.Receiver, implType)
						if resType != expected {
							results = append(results, ValidateResult{
								TraceID:   "9741sawd",
								File:      implFile,
								Line:      r.Token.Line,
								Column:    r.Token.Column,
								EndColumn: r.Token.Column + len(r.Name),
								Message: i18n.T("9741sawd", "result %d of '%s.%s': expected '%s', got '%s'",
									i+1, implType, implMethod, expected, resType),
							})
						}
					}
				}
			}
		}
	}
	return results
}
func splitDottedMethodName(name string) (string, string, bool) {
	idx := strings.LastIndex(name, ".")
	if idx < 0 {
		return "", "", false
	}
	implType := name[:idx]
	methodName := name[idx+1:]
	if implType == "" || methodName == "" {
		return "", "", false
	}
	return implType, methodName, true
}
func ValidateUseKeyword(program *parser.Program) []ValidateResult {
	var results []ValidateResult
	for _, stmt := range program.Statements {
		if us, ok := stmt.(*parser.UseStatement); ok && us.Token.Literal == "use" {
			results = append(results, ValidateResult{
				TraceID: "8yiio0ut",
				File:    program.Sem.SourceFileOf(us),
				Line:    us.Token.Line,
				Column:  us.Token.Column,
				Message: "'use' keyword is deprecated, use '#' instead (e.g., '# " + us.Path + "')",
			})
		}
	}
	return results
}
func ValidateUseAlias(program *parser.Program) []ValidateResult {
	var results []ValidateResult
	for _, stmt := range program.Statements {
		if us, ok := stmt.(*parser.UseStatement); ok && us.Token.Literal == "#" && us.AsKeyword {
			results = append(results, ValidateResult{
				TraceID: "tgutu5g0",
				File:    program.Sem.SourceFileOf(us),
				Line:    us.Token.Line,
				Column:  us.Token.Column,
				Message: i18n.T("tgutu5g0", "use '# %s.%s %s' instead of '# %s.%s as %s'", us.Path, us.Function, us.Alias, us.Path, us.Function, us.Alias),
			})
		}
	}
	return results
}

// ValidateUnusedImports reports module imports (`# /path`, `# pkg/mod`) whose
// binding is never referenced in the program. It is the checker-side counterpart
// of `no fmt`'s unused-import cleanup (src/fmt/imports.go rule 3).
//
// `# /path _` is the explicit escape hatch: `_` is the same "deliberately
// unused" marker used by unused variables (`_x` / `_` binding). It keeps the
// import alive for its side effects — notably the entry-file-direct-import
// workaround for cross-module constants (bug #85) — without raising a hint.
//
// Conservative boundaries (mirror fmt/imports.go): std/js/npm/URL-style paths,
// function imports (which carry a real bare-name binding), imports carrying a
// doc/comment, and any alias starting with `_` are left alone.
func ValidateUnusedImports(program *parser.Program) []ValidateResult {
	if program == nil {
		return nil
	}

	// Collect identifiers and dot-property names from every statement except
	// import/export directives. Dot properties are included because
	// `# a/b` binds `b`, which is most often spelled `a.b(...)`.
	used := map[string]bool{}
	body := make([]parser.Statement, 0, len(program.Statements))
	for _, stmt := range program.Statements {
		switch stmt.(type) {
		case *parser.UseStatement, *parser.ExportStatement:
			continue
		}
		body = append(body, stmt)
	}
	parser.WalkProgramNodes(&parser.Program{Statements: body}, func(n parser.Node) {
		switch v := n.(type) {
		case *parser.Identifier:
			used[v.Value] = true
		case *parser.DotExpression:
			used[v.Property] = true
		}
	})

	var results []ValidateResult
	for _, stmt := range program.Statements {
		u, ok := stmt.(*parser.UseStatement)
		if !ok {
			continue
		}
		// Function imports carry a real bare-name binding; leave them to the
		// existing unused-variable machinery.
		if u.Function != "" {
			continue
		}
		// The whole point of the `_` alias: keep the import, silence the hint.
		if u.Alias == "_" || strings.HasPrefix(u.Alias, "_") {
			continue
		}
		if u.GetDoc() != nil && len(u.GetDoc().List) > 0 {
			continue
		}
		if u.GetComment() != nil && len(u.GetComment().List) > 0 {
			continue
		}
		path := u.Path
		if path == "" {
			continue
		}
		first := path
		if i := strings.IndexByte(strings.TrimPrefix(first, "/"), '/'); i >= 0 {
			first = strings.TrimPrefix(first, "/")[:i]
		} else {
			first = strings.TrimPrefix(first, "/")
		}
		if first == "std" || first == "js" || first == "npm" || strings.Contains(first, ".") {
			continue
		}
		binding := u.Alias
		if binding == "" {
			binding = path
			if i := strings.LastIndexByte(binding, '/'); i >= 0 {
				binding = binding[i+1:]
			}
		}
		if binding == "" || used[binding] {
			continue
		}
		results = append(results, ValidateResult{
			TraceID:   "unimpuse",
			File:      program.Sem.SourceFileOf(u),
			Line:      u.Token.Line,
			Column:    u.Token.Column,
			EndColumn: u.Token.Column + len(u.Path) - 1,
			Message:   i18n.T("unimpuse", "import '%s' is never used; add a `_` alias (`# %s _`) to keep it as an intentional side-effect import, or remove the import", u.Path, u.Path),
			Fixes: []parser.DiagnosticFix{{
				Description: "add a `_` alias to silence this hint, or remove the import if it is not needed",
			}},
		})
	}
	return results
}

func ValidateRedundantTypeAnnotation(program *parser.Program) []ValidateResult {
	return ValidateRedundantTypeAnnotationWithExtern(program, ExternSigTables{})
}

// ValidateRedundantTypeAnnotationWithExtern 同上，但額外併入跨模組簽名表。
// `no fmt` 現在會注入 std / 本地模組簽名（見 build/fmt_signatures.go）；單檔
// validator 若仍只看本檔宣告，`x = mod.fn()` 的右值就推不出型別，正是上方
// 註解記錄的「vet 有、fmt 沒有」。舊函式委託零表，合併 vet 管道行為不變。
func ValidateRedundantTypeAnnotationWithExtern(program *parser.Program, ext ExternSigTables) []ValidateResult {
	validationMu.Lock()
	defer validationMu.Unlock()
	// inferExprType 的 DotExpression / self 欄位分支讀包級 validationStructFields。
	// 那張表平常是 ValidateTypes（build / vet 管道）的副作用：合併 vet 跑到
	// runLintRedundantTypeAnnot 時已填好，方法的隱式 `self` 又以 RESULT "self" T
	// 登記在 localTypes，故 `i i64 = .pos` 能被推斷成 i64 並報 tcpoxtfd；
	// 但預設 `no fmt` 的 fixRedundantTypeSource 是在全新單檔 parse 上直接呼叫
	// 本函式，表仍是 nil ⇒ 所有 `x = .field` 右值都推不出型別 ⇒ 提示靜默消失、
	// diff 全無。這正是「vet 有、fmt 沒有」的根因（與解析形態、std 合併無關）。
	//
	// 這裡在本次呼叫內自行建表：只在原本為空時補，避免覆蓋合併管道已算好的表；
	// 結束後還原，讓兩條管道看到同一份程式，也不污染後續 lint 步驟。
	if validationStructFields == nil {
		validationStructFields = collectStructFields(program)
		mergeExternStructFields(validationStructFields, ext.StructFields)
		defer func() { validationStructFields = nil }()
	}
	var results []ValidateResult
	// Build funcTypes for inferExprType。先放跨模組簽名，下面本檔宣告直接
	// 覆蓋同名鍵，維持「本地優先」。
	validationFuncTypes = make(map[string]string)
	mergeExternFuncTypes(validationFuncTypes, ext.FuncTypes)
	for _, stmt := range program.Statements {
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			// declaredResults drops the implicit `self` receiver of methods, so
			// rs[0] is the real return type (absent for void methods).
			if rs := declaredResults(fd); len(rs) > 0 && rs[0].Type != nil {
				validationFuncTypes[fd.Name] = rs[0].Type.String()
			}
		}
		if es, ok := stmt.(*parser.ExternStatement); ok {
			if len(es.Results) > 0 && es.Results[0].Type != nil {
				validationFuncTypes[es.Name.Value] = es.Results[0].Type.String()
			}
		}
	}
	varTypes := make(map[string]string)
	for _, stmt := range program.Statements {
		results = append(results, checkRedundantTypeInStmt(program.Sem, stmt, program.Sem.SourceFileOf(stmt), varTypes)...)
	}
	return results
}

// isFixedArrayAnnotation 判斷型別標註是否為定長陣列 [N]T / [?]T（可被 ?、&、* 包裝）。
// 這類標註永遠不冗餘：它是「選哪一種表示形式」的開關，而不是單純的型別提示。
// 只有寫了 [N]，parser 才會把右值的 SliceLiteral 轉成 ArrayLiteral；checker 的
// inferExprType 正是讀這個 ArrayLiteral 才回報出 [N]T，於是「標註 == 推斷型別」
// 成了標註自己造出來的循環論證。把標註刪掉重新解析，同一行就變成 `v = [...]`，
// 型別是堆上可增長的切片 []T，語意隨之改變（實測 [3]char .push() 後 .len() 仍為 3，
// []char 則變 4）。因此冗餘檢查與 `no fmt` 的預先移除都必須跳過定長陣列。
func isFixedArrayAnnotation(t parser.Type) bool {
	switch tt := t.(type) {
	case *parser.ArrayType:
		return true
	case *parser.NullableType:
		return isFixedArrayAnnotation(tt.Type)
	case *parser.ViewType:
		return isFixedArrayAnnotation(tt.Type)
	case *parser.PointerType:
		return isFixedArrayAnnotation(tt.Type)
	}
	return false
}

// annotationPinsUnionResult 報告「標註正在把聯集別名的結果釘成具體型別」。
//
// 典型形態是 `inf f64 = one.div(zero)`：`float.div` 在 std 宣告的回傳型別是
// 聯集別名 `float`（`float = f32 | f64`），而 inferExprType 會按**接收者的
// 具體型別**把結果升級成 `f64`，於是「標註 == 推斷」成立、tcpoxtfd 報冗餘、
// `no fmt` 把 `f64` 刪掉。但 codegen 側的聯集方法分派一旦拿不到接收者型別，
// 就退回非單態化的具體名 `f64.is-inf`（std 只定義了聯集方法 `float.is-inf`），
// 直接 unknown callee f64.is-inf [m1rcg000]；`sign(nan)` 還會落到整數分支，
// 比較 double 的位模式而得 1（test-std/src/num.no 的 sign(nan) == 0.0 即此）。
//
// 判準刻意只看宣告：接收者型別已知時，取「精確鍵的方法簽名」與「接收者所屬
// union 別名上的方法簽名」兩者之一，只要宣告的回傳型別與標註不同就視為單態化
// 釘——相等時（如 `m ?i64 = mw._mod-i64(…)`）標註仍是單純重複，照舊報冗餘。
// 接收者型別未知時一律回 false（寧可漏報，不可誤報），維持既有行為。
func annotationPinsUnionResult(value parser.Expression, varTypes map[string]string, annotatedType string) bool {
	if value == nil || annotatedType == "" || varTypes == nil {
		return false
	}
	call, ok := value.(*parser.CallExpression)
	if !ok || call.Function == nil {
		return false
	}
	dot, ok := call.Function.(*parser.DotExpression)
	if !ok || dot.Receiver == nil || dot.Property == "" {
		return false
	}
	recv, ok := dot.Receiver.(*parser.Identifier)
	if !ok {
		return false
	}
	recvType := strings.TrimPrefix(ty.StripOptionRaw(varTypes[recv.Value]), "%")
	if recvType == "" {
		return false
	}
	if rs := stdCallResultTypes(value, varTypes); len(rs) > 0 {
		return rs[0] != "" && rs[0] != annotatedType
	}
	for _, union := range unionAliasesForConcrete(recvType) {
		if r := stdMethodDeclaredResult(union, dot.Property); r != "" {
			return r != annotatedType
		}
	}
	return false
}

// unionMembersIndex 是「具體型別 → 包含它的 std union 別名」的懶建反向索引
// （`f64 → ["float", "num"]`）。用途見 annotationPinsUnionResult：聯集方法
// 綁在別名上（float.div），具體型別上的同名鍵（f64.div）並不存在。
var (
	unionMembersOnce  sync.Once
	unionMembersIndex map[string][]string
)

func unionAliasesForConcrete(concrete string) []string {
	if concrete == "" {
		return nil
	}
	unionMembersOnce.Do(func() {
		unionMembersIndex = make(map[string][]string)
		for name, ta := range CollectStdUnionAliases() {
			if ta == nil || ta.Union == nil {
				continue
			}
			for _, mt := range ta.Union.Types {
				if mt == nil {
					continue
				}
				key := mt.String()
				if key == "" || key == name {
					continue
				}
				unionMembersIndex[key] = append(unionMembersIndex[key], name)
			}
		}
	})
	return unionMembersIndex[concrete]
}

// stdMethodDeclaredResult 回傳 `prefix.method` 在 std 方法簽名表裡宣告的第一個
// 回傳型別；查不到、或該鍵被多個模組的同名結構體方法佔用（不可信）時回 ""。
//
// 與 stdCallResultTypes 共用同一批表與同一條「寧可漏報」邊界，差別只在於鎖定
// 哪個前綴（這裡由呼叫端指定 union 別名，而不是接收者型別）。
func stdMethodDeclaredResult(prefix, method string) string {
	if prefix == "" || method == "" || StdSigKey == "" {
		return ""
	}
	if stdSigsCache == nil && stdMethodSigsCache == nil {
		CollectStdModuleSignatures()
		if stdSigsCache == nil && stdMethodSigsCache == nil {
			return ""
		}
	}
	key := prefix + "." + method
	if structMethodIsAmbiguous(key) {
		return ""
	}
	for _, table := range []map[string]StdSigEntry{stdMethodSigsCache, stdSigsCache} {
		entry, ok := table[key]
		if !ok || len(entry.Results) == 0 {
			continue
		}
		if r := entry.Results[0]; r != "" && mentionsTypeVar(r) {
			return "" // 泛型未綁定：不猜
		}
		return entry.Results[0]
	}
	return ""
}

// isMapLiteralValue reports whether e is a map literal (`{ 'k': v, ... }`).
//
// Same reasoning as isFixedArrayAnnotation: the annotation is what makes the
// source PARSE as a map literal in the first place. Without a `[K]V`
// annotation the parser reads `r = { 'a': 'xy', 'b': 'longer' }` as a BLOCK
// (`expected variable name after ',', got STRING`), so advising its removal
// would turn working code into a parse error.
func isMapLiteralValue(e parser.Expression) bool {
	for {
		g, ok := e.(*parser.GroupedExpression)
		if !ok {
			break
		}
		e = g.Expression
	}
	_, ok := e.(*parser.MapLiteral)
	return ok
}

// checkRedundantTypeInStmt 遞迴掃描語句樹中的冗餘型別標註。file 由外層頂層語句逐層
// 傳入（合併模式只有頂層語句被 SetSourceFile 標記，巢狀語句的 SourceFile 為空），
// 節點若確有自身 SourceFile 則覆蓋——否則 tcpoxtfd 的行號是相對於來源檔的，
// RunAllLints 的行號範圍回退歸因會把 std 的提示對到被 vet 的主檔頭上。
// producesOptionIndex 報告 e 是否為「統一 option 規則下恆產生 option」的索引讀取。
//
// D6：整數 `+ - * / %` 之外，**索引讀取**（容器切片 / 定長陣列 / vec / str / txt）
// 的結果同樣恆為 `?elem`。因此寫在綁定目標上的 plain 標註（`c char = s[i]`、
// `v i64 = a[i]`）**不是**冗餘 —— 它與 `p i64 = pos + 1` 一樣，是那個把結果
// 拉回 plain 的開關（lower 期 `s.Type != nil` 即短路合成）。
//
// 判準刻意只看「是不是索引表達式」：#index-out 註解與 in-bounds 靜態證明
// （bounds.go）都會把某些讀取降回 plain，那些情形標註確實可省略，但少報一條
// 冗餘提示無害，多報一條則與 ValidateUnhandledIndex 的豁免正面衝突
// （一邊要使用者刪註解、一邊要使用者處理 option），故一律保守不報。
func producesOptionIndex(e parser.Expression) bool {
	_, ok := e.(*parser.IndexExpression)
	return ok
}

// isFieldAccessValue 報告 let 右值是否為欄位讀取（`.pos` / `cfg.pos`）。
//
// 這類右值上的型別標註**不是**單純的型別提示，而是 D1 option 算術的語意開關：
// 由欄位推斷型別時，下游 `i + N` 不再是「有號運算」、不產生 `?i64`，整批
// `i-optN = i + N` ＋ `i-optN: { ok -> i = it ... }` 的兩步解包退化成普通 i64；
// ok 臂變成「值與 ok 標籤常數比較」而永不命中，迴圈計數器原地不動。
//
// 實例（src/std/yaml.no:1328，parser.looks-like-map-entry）：
//
//	i i64 = .pos   → yaml.parse('abc') 正常
//	i = .pos       → 計數器不推進，!! 無限迴圈（實測被 SIGTERM 殺掉）
//
// `no vet` 曾對這行報 tcpoxtfd，`no fmt -fix=redundant` 甚至會照提示把 i64
// 刪掉 —— 那是把可用的 std 函式改成死循環的誤報，而 `no fmt` 因推斷上下文
// 缺失（見 ValidateRedundantTypeAnnotation）恰好沒刪，才沒釀成災。
//
// 與 producesOptionIndex 同口徑：只看右值形狀、不做下游資料流分析。欄位型別
// 也可能是 i64 的 newtype 別名，無法在單檔 cheaply 判定；寧可漏報一條風格
// 提示，也不能讓工具鏈改壞語義。
func isFieldAccessValue(e parser.Expression) bool {
	for {
		switch v := e.(type) {
		case *parser.GroupedExpression:
			e = v.Expression
		case *parser.PrefixExpression:
			e = v.Right
		case *parser.DotExpression:
			return true
		case *parser.ConditionalExpression:
			return isFieldAccessValue(v.Consequence) || isFieldAccessValue(v.Alternative)
		default:
			return false
		}
	}
}

func checkRedundantTypeInStmt(sem *parser.SemanticContext, stmt parser.Statement, file string, varTypes map[string]string) []ValidateResult {
	if stmt == nil {
		return nil
	}
	if f := sem.SourceFileOf(stmt); f != "" {
		file = f
	}
	switch s := stmt.(type) {
	case *parser.LetStatement:
		var results []ValidateResult
		if s.Type != nil && !isInferredType(s.Type) && s.Value != nil && s.Name != nil {
			annotatedType := s.Type.String()
			// 定長陣列標註決定表示形式（固定棧陣列 vs 堆切片），刪掉會改語意：不報冗餘。
			// map 字面量同理：沒了 `[K]V` 標註，`{ 'k': v }` 會被當成 block 解析。
			// 欄位讀取右值同理：標註是下游 `i + N` 是否產生 `?T` 的開關（見
			// isFieldAccessValue），刪掉會把 yaml.parse 改成死循環。
			if !isFixedArrayAnnotation(s.Type) && !isMapLiteralValue(s.Value) &&
				!isFieldAccessValue(s.Value) && !annotationPinsUnionResult(s.Value, varTypes, annotatedType) {
				inferredType := inferExprType(s.Value, varTypes, validationFuncTypes, "")
				if inferredType == "" {
					// 單檔解析（預設 `no fmt` / 單檔 vet）沒有合併 std 模組：跨模組
					// 呼叫如 `bigint.from-i64(2)` 在 inferExprType 的 funcTypes 裡查不到，
					// 回傳 ""，標註型別便永遠比不過推斷型別 ⇒ tcpoxtfd 不報、
					// `no fmt` 也就不會移除 `two bigint = ...` 的 bigint。
					// 改問烤進二進位的 std 簽名表（redundant_std_call.go），
					// 讓單檔路徑與 package-context vet 的口徑一致。
					inferredType = redundancyValueTypeForLet(s.Value, varTypes)
				}
				// D1：有號整數 `+ - * / %` 的結果恆為 `?T`，因此寫在目標上的 plain `T`
				// 標註**不是**冗餘 —— 2026-10-14 起它甚至是**錯誤**（D1 嚴格模式：
				// 見本檔 upgradeOptionArithTargetType）。少了這一條，D1 遷移時
				// 「補上 i64」與「刪掉多餘的 i64」兩條提示會互相打架，
				// `#{overflow=wrap} p i64 = pos + 1` 會被要求改成 `p = pos + 1`
				// —— 而後者才是唯一合法的形狀（接著用两段式 match 解包，見 optionUnwrapRecipe）。
				//
				// 判準沿用 ValidateUnhandledOverflow 的 isDirectOverflowValue
				// （同一套運算元型別推斷），避免兩處口徑漂移。
				optionProducing := !ty.IsOptionRaw(annotatedType) &&
					(isDirectOverflowValue(s.Value, varTypes, "") || producesOptionIndex(s.Value))
				if !optionProducing && inferredType != "" && inferredType == annotatedType {
					results = append(results, ValidateResult{
						TraceID: "tcpoxtfd",
						File:    file,
						Line:    s.Type.Pos().Line,
						Column:  s.Type.Pos().Column,
						Message: i18n.T("tcpoxtfd", "type annotation '%s' can be omitted (inferred from value)", annotatedType),
					})
				}
			}
			// Register the variable for subsequent checks
			varTypes[s.Name.Value] = annotatedType
		} else if (s.Type == nil || isInferredType(s.Type)) && s.Name != nil && s.Value != nil {
			// 未標註 let（無真實使用者標註）：補登記推斷型別，使後續依賴該變數型別的
			// 冗餘判定在單檔管道（no fmt / no vet 單檔，跳過 lowering）也能對齊合併管道。
			if s.Type != nil && isInferredType(s.Type) {
				// parser 對「字面量右值」的裸宣告（如 `k = 80`）會附上推斷型別節點
				// （typeNil=false 但 inferred=true），令上方首分支與 s.Type==nil 分支都落空 →
				// k 從未登記 → `port i64 = HTTP-DEFAULT-PORT` 這類「標註 == 整數 const 引用」
				// 單檔推不出。此處直接讀推斷節點型別登記（本 varTypes 僅 redundancy 局部使用，
				// 不影響溢位 lint）。推斷不準時兩側不相等 → 不報冗餘（安全方向）。
				if t := s.Type.String(); t != "" {
					varTypes[s.Name.Value] = t
				}
			} else {
				// s.Type == nil（右值是識別字 / 呼叫等無附上推斷型別者）：
				// registerInferredNonIntLet 登記「確定非整數」型別（如 f64 別名）。
				registerInferredNonIntLet(s, varTypes, validationFuncTypes)
				// 純整數字面量（非十六進位）的未標註 let：型別無歧義地為 i64，登記它以令
				// 單檔冗餘判定能解析 `port i64 = HTTP-DEFAULT-PORT` 這類「標註 == 常數字面量型別」。
				// registerInferredNonIntLet 刻意跳過整數以維持溢位保守口徑（未知→有號），但
				// 字面量本身無算術、無 option 溢出疑慮，且 i64 屬有號族 → 登記不削弱任何溢位
				// 檢查（operandIntKind 對 i64 與對未知同判 "signed"）。十六進位字面量除外
				// （推斷為 byte，刪標註會令下游 []byte 誤變 []i64）。
				if lit, ok := s.Value.(*parser.IntegerLiteral); ok {
					raw := lit.Token.Literal
					isHex := len(raw) > 2 && raw[0] == '0' && (raw[1] == 'x' || raw[1] == 'X')
					if !isHex && varTypes[s.Name.Value] == "" {
						varTypes[s.Name.Value] = "i64"
					}
				}
			}
		}
		return results
	case *parser.FunctionDefinition:
		if s.Body != nil {
			localTypes := make(map[string]string)
			for k, v := range varTypes {
				localTypes[k] = v
			}
			for _, p := range s.Parameters {
				if p.Type != nil {
					localTypes[p.Name] = p.Type.String()
				}
			}
			for _, r := range s.Results {
				if r.Name != "" && r.Type != nil {
					localTypes[r.Name] = r.Type.String()
				}
			}
			var results []ValidateResult
			for _, bs := range s.Body.Statements {
				results = append(results, checkRedundantTypeInStmt(sem, bs, file, localTypes)...)
			}
			return results
		}
	case *parser.BlockStatement:
		var results []ValidateResult
		for _, bs := range s.Statements {
			results = append(results, checkRedundantTypeInStmt(sem, bs, file, varTypes)...)
		}
		return results
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		var results []ValidateResult
		for _, bs := range blockMatchChildStatements(s) {
			results = append(results, checkRedundantTypeInStmt(sem, bs, file, varTypes)...)
		}
		return results
	}
	return nil
}
func ValidateDuplicateVars(program *parser.Program) []ValidateResult {
	var results []ValidateResult
	seen := make(map[string]struct{})
	moduleVals := moduleValueBindingNames(program)
	for _, stmt := range program.Statements {
		results = append(results, checkStmtDuplicateVars(program.Sem, stmt, program.Sem.SourceFileOf(stmt), seen, moduleVals)...)
	}
	return results
}

// moduleValueBindingNames 收集頂層值綁定的名字（排除函數字面量）。
//
// 與 build.collectModuleValueBindings 同口徑：頂層 `G = v` 是對模組存儲的賦值，
// 不是宣告，`G` 的重複出現是重新賦值（docs/design/NOLANG-OWNERSHIP-MODEL.md
// §1.3.2）。LSP 與 no vet 兩條路徑必須給出同一結論，否則編輯器會對一段能編譯
// 的程式碼持續報 "already declared"。
func moduleValueBindingNames(program *parser.Program) map[string]struct{} {
	names := make(map[string]struct{})
	if program == nil {
		return names
	}
	for _, stmt := range program.Statements {
		ls, ok := stmt.(*parser.LetStatement)
		if !ok || ls.Name == nil {
			continue
		}
		if _, isFunc := ls.Value.(*parser.FunctionLiteral); isFunc {
			continue
		}
		names[ls.Name.Value] = struct{}{}
	}
	return names
}

// checkStmtDuplicateVars 遞迴走訪語句。file 為外層頂層語句的來源檔（合併模式只有頂層
// 語句被 SetSourceFile 標記），供診斷歸屬使用。
func checkStmtDuplicateVars(sem *parser.SemanticContext, stmt parser.Statement, file string, seen map[string]struct{}, moduleVals map[string]struct{}) []ValidateResult {
	if f := sem.SourceFileOf(stmt); f != "" {
		file = f
	}
	switch s := stmt.(type) {
	case *parser.LetStatement:
		if s.Name == nil {
			return nil
		}

		// Detect parser-inferred types using the IsInferred flag.
		// Handles NamedType, NullableType (?T), SliceType, ArrayType, etc.
		// 另需讀 Program.Sem 的 InferredType side-table——lowering 在 S3 修復
		// 後不再就地寫 `s.Type = &NullableType{IsInferred: true}`，而是把 ?T
		// 字串記入語義副表。AST 上的 `s.Type == nil` 仍須判定為推斷型別，否則
		// duplicate 偵測與 ovfhndld HINT 路徑都會漏掉 24 個 corpus 文件。
		isInferred := isInferredType(s.Type)
		if !isInferred && sem != nil && sem.HasInferredType(s) {
			isInferred = true
		}

		// 計算複合 key：name + "\x00" + platformKey（無平台註解則 suffix 為空）
		// 同名 + 同平台才算衝突；不同平台或通用 vs 平台特定不衝突
		sPlatformKeys := sem.PlatformKeysOf(s)
		var compositeKeys []string
		if len(sPlatformKeys) == 0 {
			compositeKeys = []string{s.Name.Value + "\x00"}
		} else {
			compositeKeys = make([]string, 0, len(sPlatformKeys))
			for _, pk := range sPlatformKeys {
				compositeKeys = append(compositeKeys, s.Name.Value+"\x00"+pk)
			}
		}
		// Check for duplicate when:
		//   1. Real type annotation (not parser artifact where Type == Name, and not inferred), OR
		//   2. Uppercase constant name (e.g., `A = 0`, `SBOX = 1`) — even without type annotation
		hasRealTypeAnnotation := s.Type != nil && s.Type.String() != s.Name.Value && !isInferred
		isConst := isConstantName(s.Name.Value)
		// 模組值綁定的重新賦值不是宣告：`GN = 0` 之後 `GN = 100`（或函式體內連寫
		// 兩句 `GSTR = a` / `GSTR = b`）是對同一個模組槽的兩次寫入。顯式型別
		// （`G i64 = 1` 再來一次）仍算重複宣告。
		if !hasRealTypeAnnotation && moduleVals != nil {
			if _, isModuleVal := moduleVals[s.Name.Value]; isModuleVal {
				return nil
			}
		}
		if hasRealTypeAnnotation || isConst {
			for _, k := range compositeKeys {
				if _, exists := seen[k]; exists {
					return []ValidateResult{{
						TraceID: "379z4njd",
						File:    file,
						Line:    s.Token.Line,
						Column:  s.Token.Column,
						Message: i18n.T("379z4njd", "'%s' already declared in this scope", s.Name.Value),
						Fixes: []parser.DiagnosticFix{{
							Description: "rename the duplicate declaration, or remove it if it is redundant",
						}},
					}}
				}
			}
			// Real type annotation or uppercase constant — always register
			for _, k := range compositeKeys {
				seen[k] = struct{}{}
			}
		} else if isInferred {
			// Inferred type (e.g. `i = 0`): register only the first declaration,
			// allow subsequent re-assignments like `i = 4`
			anyExists := false
			for _, k := range compositeKeys {
				if _, exists := seen[k]; exists {
					anyExists = true
					break
				}
			}
			if !anyExists {
				for _, k := range compositeKeys {
					seen[k] = struct{}{}
				}
			}
		}
	case *parser.FunctionDefinition:
		if s.Body != nil {
			bodySeen := make(map[string]struct{})
			for _, bStmt := range s.Body.Statements {
				results := checkStmtDuplicateVars(sem, bStmt, file, bodySeen, moduleVals)
				if len(results) > 0 {
					return results
				}
			}
		}
	case *parser.BlockStatement:
		for _, bStmt := range s.Statements {
			results := checkStmtDuplicateVars(sem, bStmt, file, seen, moduleVals)
			if len(results) > 0 {
				return results
			}
		}
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		for _, bStmt := range blockMatchChildStatements(s) {
			results := checkStmtDuplicateVars(sem, bStmt, file, seen, moduleVals)
			if len(results) > 0 {
				return results
			}
		}
	}
	return nil
}
func ValidateDependencyImports(program *parser.Program, rootDir string) []ValidateResult {
	if rootDir == "" {
		return nil
	}
	pkg, _ := pkg.LoadPackage(rootDir)
	if pkg == nil || len(pkg.Dependencies) == 0 {
		return nil
	}

	var results []ValidateResult
	for _, stmt := range program.Statements {
		us, ok := stmt.(*parser.UseStatement)
		if !ok {
			continue
		}
		path := us.Path
		// Check if this is a URL-style path (first segment contains ".")
		first := strings.SplitN(path, "/", 2)[0]
		if !strings.Contains(first, ".") {
			continue
		}
		// Check if declared in dependencies
		if _, _, matched := pkg.MatchDependency(path); !matched {
			results = append(results, ValidateResult{
				TraceID: "tmqnqq9x",
				File:    program.Sem.SourceFileOf(us),
				Line:    us.Token.Line,
				Column:  us.Token.Column,
				Message: i18n.T("tmqnqq9x", "dependency not found: %q is not declared in package.noml dependencies", path),
			})
		}
	}
	return results
}
func ValidateExportSymbols(program *parser.Program, docPath string) []ValidateResult {
	// Only validate lib.no files
	if !strings.HasSuffix(docPath, "lib.no") {
		return nil
	}

	docDir := filepath.Dir(docPath)

	var results []ValidateResult
	for _, stmt := range program.Statements {
		es, ok := stmt.(*parser.ExportStatement)
		if !ok {
			continue
		}
		// CLI 嚴格模式：`@ /local/path` 與無空格的 `@/mod` 都不允許；合法形式
		// 是 `@ <包名>/path`（包名路徑）或 `@ /mod`（目前包模組）。保留舊寫法
		// 只會讓符號檢查以為模組不存在，這裡直接給出可 Action 的診斷。
		// CurrentPackage 形式的 Path 不帶前導 '/'，因此不會誤中這條規則。
		if pkg.EnforcePackagePaths() && strings.HasPrefix(es.Path, "/") {
			results = append(results, ValidateResult{
				TraceID: "2m7bq9wk",
				File:    program.Sem.SourceFileOf(es),
				Line:    es.Token.Line,
				Column:  es.Token.Column,
				Message: i18n.T("2m7bq9wk", "export %q: local paths starting with '/' are no longer allowed; use a package name registered in workspace.noml (e.g. 'nosql/src/image') instead", es.Path),
			})
			continue
		}
		if es.Function == "" {
			continue
		}

		// Resolve the module file path
		modFile := ""
		path := es.Path
		switch {
		case es.CurrentPackage:
			// `@ /mod` 是 lib.no 所在 package 內的模組，不是 workspace 本地路徑。
			modFile = pkg.ResolveCurrentPackageModule(docPath, "", path)
		case strings.HasPrefix(path, "std/") || path == "std":
			modFile = path + ".no"
		case strings.HasPrefix(path, "/"):
			// 寬鬆模式（編譯器測試夾具）保留原有 workspace 根相對解析。
			modFile = filepath.Join(docDir, strings.TrimPrefix(path, "/")) + ".no"
		default:
			// 包名前綴：`@ noimg/src/image` → <ws>/noimg/src/image.no。
			segs := strings.Split(path, "/")
			if len(segs) >= 2 {
				if wsRoot, found := pkg.FindWorkspaceRoot(docPath); found {
					if aliasDir, ok := pkg.ResolveWorkspaceAlias(segs[0], wsRoot); ok {
						modFile = filepath.Join(aliasDir, filepath.FromSlash(strings.Join(segs[1:], "/"))) + ".no"
					}
				}
			}
			if modFile == "" {
				modFile = filepath.Join(docDir, filepath.FromSlash(path)) + ".no"
			}
		}

		if modFile == "" {
			continue
		}

		// Parse the module file.
		// 「std/...」前綴是相對於 std 根的模組路徑，不是相對 CWD 的檔案路徑：
		// 直接 os.ReadFile 只在 CWD==src/ 時碰巧成立，從 repo root 跑 `no vet src/std`
		// 會找不到 std/err.no，再以 File="" 的行號回退歸因貼到無關目標檔（zlib.no:189
		// 假 ERROR 的來源）。故 disk 讀失敗時回退內嵌 StdFS（與 build 期嵌入的 std 一致）。
		source, err := os.ReadFile(modFile)
		if err != nil && (strings.HasPrefix(path, "std/") || path == "std") {
			source, err = nolang.StdFS.ReadFile(modFile)
		}
		if err != nil {
			results = append(results, ValidateResult{
				TraceID: "8dbrd5fk",
				File:    program.Sem.SourceFileOf(es),
				Line:    es.Token.Line,
				Column:  es.Token.Column,
				Message: i18n.T("8dbrd5fk", "module file not found: %s", modFile),
			})
			continue
		}

		l := lexer.NewCached(modFile, string(source))
		p := parser.New(l)
		modProg := p.ParseProgram()
		if len(p.Errors()) > 0 {
			continue
		}

		// Check if the function exists in the module
		found := false
		for _, modStmt := range modProg.Statements {
			switch s := modStmt.(type) {
			case *parser.FunctionDefinition:
				if s.Name == es.Function {
					found = true
				}
			case *parser.StructDefinition:
				if s.Name == es.Function {
					found = true
				}
			case *parser.EnumDefinition:
				if s.Name == es.Function {
					found = true
				}
			case *parser.TaggedEnumDefinition:
				if s.Name == es.Function {
					found = true
				}
			case *parser.InterfaceDefinition:
				if s.Name == es.Function {
					found = true
				}
			case *parser.LetStatement:
				if s.Name != nil && s.Name.Value == es.Function {
					found = true
				}
			}
		}

		if !found {
			results = append(results, ValidateResult{
				TraceID: "lr3c6kg5",
				Line:    es.Token.Line,
				Column:  es.Token.Column,
				Message: i18n.T("lr3c6kg5", "export references undefined symbol %q (not found in %s)", es.Function, modFile),
			})
		}
	}
	return results
}
func ValidateStringConcat(program *parser.Program, view *THIRView) []ValidateResult {
	var results []ValidateResult
	for _, stmt := range program.Statements {
		results = append(results, checkStringConcatInStmt(view, program.Sem, stmt, program.Sem.SourceFileOf(stmt))...)
	}
	return results
}

// ---------------------------------------------------------------------------
// 整數四則運算溢出 lint（#{overflow} 註解提示）
//
// 自 nolang「永不 panic」的設計約束出發，整數四則運算（有號與無號的 + - *，以及有號
// /）預設在溢出時回傳 option<int>（溢出 → err，正常 → ok(value)），與 codegen 的
// option-on-overflow 預設語意一致（見 src/build/llvm/expr.go 的 emitOverflowArith /
// emitOverflowDivOption）。本 lint 在 LSP / no vet 路徑對「未標註 #{overflow} 的整數
// 運算」發出 Hint，提示使用者可加：
//
//	#{overflow=wrap}    無聲 2's complement 回繞，回傳普通 int
//	#{overflow=clamp0}  下溢歸零，回傳普通 int
//	#{overflow=min}     飽和箝位到型別最小值
//	#{overflow=max}     飽和箝位到型別最大值
//	#{overflow=saturate} 飽和箝位到型別區間（min/max 取決於方向）
//
// 亦可用型別前綴形式指定具體型別，如 `#{overflow=u8-max}`、`#{overflow=i8-min}`，
// 精確控制某個窄型別的飽和界限。LSP 據此 Hint 的 Code（"overflow-wrap"）提供對應
// quickfix 插入註解。
//
// 為避免誤報，只有當左右運算元都可能為整數時才提示：整數字面量，或宣告型別為
// i*/u*/int 的識別字；確定為非整數（float / str / char / bool / byte / rune）的運算
// 元直接跳過。無法確定的運算元（如函式呼叫結果）保守視為有號整數（可能多提示，但不
// 會漏標註導致運行期 err 未被預期）。已標註的函式（FunctionDefinition.OverflowMode !=
// ""）或語句（語義副表 overflow 註解）整體跳過。
// ---------------------------------------------------------------------------

var signedIntTypeNames = map[string]bool{
	"int": true, "i8": true, "i16": true, "i32": true, "i64": true, "i128": true,
}

// unsignedIntTypeNames 是確定為「無號整數」的型別集合；這些型別的 + - * 同樣會因
// 溢出而（預設）回傳 option<int>，故也應提示 #{overflow} 註解。
var unsignedIntTypeNames = map[string]bool{
	"u8": true, "u16": true, "u32": true, "u64": true, "u128": true,
}

// nonIntTypeNames 是確定「非整數」（float / str / txt / char / bool / byte / rune）的
// 型別集合；這些型別的算術不回傳 option，故不應提示 #{overflow} 註解（避免誤報）。
// "float" 是型別別名（float = f32 | f64，現定義於 std/float.no），必須在此註冊，
// 否則 operandIntKind 對 float 型變數會保守回退為 "signed"，導致 float.div
// （`q = . / b`）被誤報為整數溢出。別名定義模組遷移（number.no → float.no）後，
// 合併 std 語境中的限定名為 "float.float"（舊形態 "number.float" 保留兼容），
// 兩種形態都必須註冊，否則單檔/合併兩條管道的型別名不一致會漏報。
// 注意："num"（= int | float）不得註冊——它含 int 分支，算術仍可能產生
// option（num.abs 的 `r = 0 - .` 在 std 合併語境下確需 #{overflow=wrap}）；
// 若在此註冊會使 `no fmt` 判其注解無效而誤刪，vet 反增硬錯（兩管道 AST 形態
// 不同：單檔解析時參數型別保留 NamedType "num"，合併 std 時已展開）。
var nonIntTypeNames = map[string]bool{
	"float": true, "number.float": true, "float.float": true,
	"f32": true, "f64": true,
	"str": true, "txt": true, "char": true, "bool": true, "byte": true, "rune": true,
}

// isBigintTypeName 判斷型別拼寫是否屬於 bigint（任意精度整數）家族。
//
// bigint 不是固定寬度整數：它內部以 vec 存位元組、按需擴容，運算永不回傳
// option<int>，因此 `#{overflow=...}` 對 bigint 算術沒有任何作用。把它與
// i8–i128 / u8–u128 區分開，是 `nolang-overflow-ineffective` 判定的前提。
//
// 兩種拼寫都要認：單檔解析是 `bigint`，合併 std 後 struct 名帶模組前綴
// （`bigint.bigint`）。option 包裹（`?bigint`）先剝一層再比對。
func isBigintTypeName(t string) bool {
	if t == "" {
		return false
	}
	t = ty.StripOptionRaw(t)
	return t == "bigint" || t == "bigint.bigint"
}

// overflowAnnotatedNode 報告節點是否攜帶 #{overflow=...} 註解。
//
// 與編譯期檢查 stmtOverflowAnnotated（ValidateUnhandledOverflow 使用）嚴格一致：
// 同時查詢 AnnotationsOf（ResolveProgram 後）與 RawAnnotationsOf（解析期 side-table），
// 並回退到節點的 OverflowMode 欄位。原因：活躍的「行註解」路徑
// （parser.applyLineOverflowAnnotations）只把溢出模式寫入陳述節點的 OverflowMode
// 欄位、不寫入 side-table；而 std 函式庫正是以「每條陳述前一行 #{overflow=wrap}」的
// 寫法逐站修復沉默泄漏。若本檢查只讀 AnnotationsOf，就會把這些已正確標註的程式
// 誤報為 ovf-int-default，與編譯期檢查（讀欄位）自相矛盾。兩者統一後，lint 與
// 編譯對「已標註」的判定一致，已帶 #{overflow} 的程式不再被重複報錯。
func overflowAnnotatedNode(sem *parser.SemanticContext, n parser.Node) bool {
	if sem == nil || n == nil {
		return false
	}
	hasOverflow := func(entries []*parser.AnnotationEntry) bool {
		for _, e := range entries {
			if e != nil && e.Key == "overflow" {
				return true
			}
		}
		return false
	}
	if hasOverflow(sem.AnnotationsOf(n)) || hasOverflow(sem.RawAnnotationsOf(n)) {
		return true
	}
	switch s := n.(type) {
	case *parser.ForStatement:
		return s.OverflowMode != ""
	case *parser.ExpressionStatement:
		return s.OverflowMode != ""
	case *parser.LetStatement:
		return s.OverflowMode != ""
	case *parser.ReturnStatement:
		return s.OverflowMode != ""
	case *parser.MultiAssignStatement:
		return s.OverflowMode != ""
	case *parser.UnwrapAssignStatement:
		// `v ?= a + b`：註解管轄的是右式的整數運算，parser 把它記在節點欄位上
		// （見 parser.setStmtOverflowMode），HIR 重建後 side-table 已不可用。
		return s.OverflowMode != ""
	}
	return false
}

// operandIntKind 啟發式判斷運算元「是否為整數」，回傳三者之一：
//   - "signed"  確定為有號整數，或無法確定（保守假定為有號整數）；
//   - "unsigned" 確定為無號整數；
//   - ""        確定為非整數（float / str / char / bool / byte / rune 等），
//     這些算術不回傳 option，不應提示 #{overflow}。
//
// 僅當運算元確定為非整數型別時傳回 ""，避免對 float / str 算術誤報（它們不回傳
// option，無 #{overflow} 之說）。
func operandIntKind(e parser.Expression, declared map[string]string) string {
	switch x := e.(type) {
	case *parser.IntegerLiteral:
		return "signed" // 整數字面量預設為有號
	case *parser.FloatLiteral:
		return "" // float 算術不回傳 option
	case *parser.StringLiteral, *parser.CharLiteral, *parser.BooleanLiteral, *parser.RegexLiteral:
		// str/txt 字面量（同一 StringLiteral 節點）、char、bool、regex 皆為確定
		// 非整數運算元：str/txt 的 `-` 是字串拼接、不產生 option<int>，不應提示
		// #{overflow}。此前這些字面量掉到尾部保守 `return "signed"`，導致
		// `'got=' - x.to-str()` 這類拼接被誤報為整數溢出。
		return ""
	case *parser.PrefixExpression:
		// 一元負號修飾整數字面量，如 -1
		if x.Operator == "-" {
			if _, ok := x.Right.(*parser.IntegerLiteral); ok {
				return "signed"
			}
		}
		return ""
	case *parser.GroupedExpression:
		// 括號包裹的運算式（如 `(x - 1.0) / (x + 1.0)` 中的 `(x - 1.0)`）：按內層
		// 運算式判定，否則會掉到尾部的保守 `return "signed"`，使 `(f64 - 1.0)` 這類
		// 明確浮點子運算被誤当成整數 → 外層 `/`、`*` 誤報 ovf-int-default。
		return operandIntKind(x.Expression, declared)
	case *parser.InfixExpression:
		// 巢狀的字串拼接鏈。`-` 是左結合，所以
		//     'A=[' - s - '] B=[' - s - ']'
		// 會被解析成 (((('A=' - s) - '] B=[') - s) - ']')；除了最內層以外，
		// 每個 `-` 的**左運算元本身就是一個 InfixExpression**。先前它掉到尾部
		// 「呼叫 / 索引 / 成員等：保守視為有號整數」，於是只要右運算元的型別
		// 無法解析（例如來自 `format(...)` / `.to-str()` 這類 lint 無從得知
		// 回傳型別的呼叫），兩側就都被判為「有號整數」⇒ 整條字串拼接鏈被
		// 誤報為整數溢出（實測：`tests/print-int-named-format.no:69`）。
		//
		// 遞迴求值：任一侧確定為非整數，這個子表達式就不是整數算術，
		// 因此外層也不該提示。注意「兩側皆為整數」時仍回 "signed"（而非
		// 依運算子推導 unsigned），以完全保留既有報告行為 —— 只有
		// 「確定非整數」這一種情形會改變結果。
		if operandIntKind(x.Left, declared) == "" || operandIntKind(x.Right, declared) == "" {
			return ""
		}
		return "signed"
	}
	if id, ok := e.(*parser.Identifier); ok {
		t, ok := declared[id.Value]
		if !ok {
			return "signed" // 未知型別：保守視為有號整數
		}
		// 浮點 option（?f64/?f32/?float 及其無限定的別名拼寫）的算術是 IEEE，
		// 不回傳 option<int>，不應提示 #{overflow}。過去直接用 "?f64" 查表 →
		// 四個集合都不命中 → 落到保守 "signed" → 與 floatOperandKind（已
		// StripOptionRaw）口徑不一致，同一算式同時得到整數與浮點兩條提示。
		//
		// 🔴 只對「浮點載荷」剝前綴：其餘 option（?i64/?byte/?char…）維持原
		// 保守查表口徑，不迥廣成「所有 option 按載荷判型」。尤其 ?byte 若剝
		// 前綴會命中 nonIntTypeNames → 注解被 0cccc2ei 判為無效而誤刪，但
		// codegen 對 byte/char 算術仍產生 option，刪後換來 ovfhndld 硬錯
		// （見 infixFlaggedByOvfLint 對裸 self 的保守注釋）。
		if base := ty.StripOptionRaw(t); ty.IsOptionRaw(t) &&
			(isFloatTypeStr(base) || isFloatType(base) || base == "float.float" || base == "number.float") {
			return ""
		}
		if signedIntTypeNames[t] {
			return "signed"
		}
		if unsignedIntTypeNames[t] {
			return "unsigned"
		}
		if nonIntTypeNames[t] || isBigintTypeName(t) {
			return ""
		}
		return "signed" // 其他已宣告型別（如 struct 別名）：保守視為有號
	}
	// 成員存取運算元（`.body - enc-str`、`b.n + 1`）：型別可由
	// validationStructFields + declared["self"] 解析出來時，按欄位型別分類。
	// 過去一律落到尾部「呼叫 / 索引 / 成員：保守視為可能是有號整數」，於是
	// str 欄位參與的 `-`（字串拼接）在**單檔** `no fmt` 語境被當成整數算術 ⇒
	// 該陳述被算進 relevant（超集）集合 ⇒ `no vet` 報 nolang-overflow-ineffective
	// 的註解，`no fmt` 依同一集合卻判定「有效」而拒絕移除
	// （src/std/net/multipart.no:616 / 676 的 `.body = .body - … - crlf`）。
	// 型別仍解析不出來（t == ""）時保持原來的保守判定，方向不變。
	if dot, ok := e.(*parser.DotExpression); ok {
		t := inferExprType(dot, declared, nil, "")
		if t == "" {
			return "signed" // 未知型別：與 Identifier 分支同口徑
		}
		if signedIntTypeNames[t] {
			return "signed"
		}
		if unsignedIntTypeNames[t] {
			return "unsigned"
		}
		if nonIntTypeNames[t] || isBigintTypeName(t) {
			return "" // 確定非整數（str / txt / char / bool / float / bigint…）
		}
		return "signed" // 其他已知型別（如 struct 別名）：保守視為有號
	}
	return "signed" // 呼叫 / 索引等：保守視為可能是有號整數
}

// overflowArithOps 是會因整數溢出而（預設）回傳 option<int> 的二元運算子。
// 對應 codegen 的 option-on-overflow 預設語意：+ - * 對有號與無號皆適用；
// 有號 / 只有 INT_MIN / -1 會溢出，無號 / 因 a/b <= a 永不溢出。
// 注意：% 不在列。std 有上千條未標註的 `%`（如 number.no gcd 的 `rb = ra % rb`）
// 實際不產生 option、編譯執行皆正常，若在此加入 % 會使 ovf-int-default/ovfhndld
// 新增大面積誤報（實測 src/std 新增 1600+ 錯誤）。但作者顯式標註的
// `%` 行（如 even/odd 的 `r = a % 2`、sha3 的 `m = n % 64`）在舊版確會產生
// option（刪註解後 fe0a5wt2），為不誤刪這類註解，`%` 僅在 fmt 相關性判定
// （infixFlaggedByOvfLint 的 relevanceOps 寬集）中納入，報告方向保持不變。
var overflowArithOps = map[string]bool{
	"+": true, "-": true, "*": true, "/": true,
}

// 整數算術在**任何**位置都可能溢出：值根（`x = a + b`）、呼叫實參（`f(a + 1)`）、
// match 臂、索引運算元（`arr[a + b]`）都一樣。所以 ovf-int-default 只發**一條**
// 訊息：給擁有它的那條陳述加 `#{overflow=...}` 註解，指定溢出時的取值。
// option 的疊加 / 短路 / 解包是另一條軸，不該由這條 hint 教；按語法位置切成
// 「值根版三選一 / 索引版只教註解」是錯的口徑（2026-11-11 已統一）。
//
// 註解**逐語句**生效：`#{overflow=wrap}` 寫在上一行 `sb2 = handshake[pos + i]`
// 只覆蓋那一條，管不到下一條的 `seed[8 + i]`。
//
// 與 option match 的關係：`arr[a + b]: { ok -> … -> _ }` 會被 resolveSubjectMatch
// 提升成 `__idx_L_C ?T`，下標溢位短路進同一個失敗臂 —— 那是**已經被消費**，
// 但失敗臂（常見 `-> _`）會把資料默默丟掉，使用者從未聲明要這個行為，
// 所以本 lint 照樣報、照樣只教加註解。

// walkExprForIntOverflow 遞迴收集表達式內所有「未標註且可能溢出的整數運算」InfixExpression。
// 規則（與 codegen 預設 option-on-overflow 語意一致）：
//   - + - *：左右運算元皆為整數（有號或無號，含未知型別）時提示；任一侧確定為
//     非整數（str / float 等）則跳過（該運算非整數算術）。
//   - /：僅當至少一側為有號整數時提示（無號除法永不溢出；有號除法 INT_MIN / -1 溢出）。
//
// line 為包容此表達式的「葉」語句所在行，僅作**回退值**：上報行號優先取運算子的
// 自身行（見下方 emit 處。容器可跨多行，用容器行會把塊內站點全塌到 header）。
// sem 用於遞迴進入 if 分支區塊時對其中的子語句做註解感知掃描。
func walkExprForIntOverflow(e parser.Expression, file string, line int, sem *parser.SemanticContext, declared, funcTypes map[string]string, emit func(file string, line, col int)) {
	if e == nil {
		return
	}
	switch x := e.(type) {
	case *parser.InfixExpression:
		if overflowArithOps[x.Operator] {
			lk := operandIntKind(x.Left, declared)
			rk := operandIntKind(x.Right, declared)
			if lk != "" && rk != "" {
				prompt := false
				if x.Operator == "/" {
					// 無號除法永不溢出：僅有號（含未知型別）一側才提示。
					if lk == "signed" || rk == "signed" {
						prompt = true
					}
				} else {
					prompt = true
				}
				if prompt {
					// 行號取**運算子自身**的行，而不是容器的行。容器可以跨多行
					// （`cond -> { … }` 的臂、語句位置裸塊、if 組），若一律用
					// `stmt.Pos().Line`，塊內每個站點的報告都會塌到 header 行：
					//   · 診斷指錯位置（`no vet` 顯示在 `cond -> {` 那行）；
					//   · 讀者與工具只能看到容器行，看不出真正溢出的運算站點。
					// Token 行號缺失時（少量合成節點）回退到容器行，保持舊行為。
					emitLine := x.Token.Line
					if emitLine == 0 {
						emitLine = line
					}
					emit(file, emitLine, x.Token.Column)
				}
			}
		}
		walkExprForIntOverflow(x.Left, file, line, sem, declared, funcTypes, emit)
		walkExprForIntOverflow(x.Right, file, line, sem, declared, funcTypes, emit)
	case *parser.PrefixExpression:
		walkExprForIntOverflow(x.Right, file, line, sem, declared, funcTypes, emit)
	case *parser.CallExpression:
		walkExprForIntOverflow(x.Function, file, line, sem, declared, funcTypes, emit)
		for _, a := range x.Arguments {
			walkExprForIntOverflow(a, file, line, sem, declared, funcTypes, emit)
		}
	case *parser.IfExpression:
		walkExprForIntOverflow(x.Condition, file, line, sem, declared, funcTypes, emit)
		if x.Consequence != nil {
			for _, s := range x.Consequence.Statements {
				walkStmtForOverflow(s, file, sem, declared, funcTypes, emit)
			}
		}
		if x.Alternative != nil {
			for _, s := range x.Alternative.Statements {
				walkStmtForOverflow(s, file, sem, declared, funcTypes, emit)
			}
		}
	case *parser.IndexExpression:
		// 只有下標位置是「被 `[...]` 消費」的純整數上下文；容器本身照舊。
		walkExprForIntOverflow(x.Left, file, line, sem, declared, funcTypes, emit)
		walkExprForIntOverflow(x.Index, file, line, sem, declared, funcTypes, emit)
	case *parser.AssignExpression:
		walkExprForIntOverflow(x.Left, file, line, sem, declared, funcTypes, emit)
		walkExprForIntOverflow(x.Value, file, line, sem, declared, funcTypes, emit)
	case *parser.ArrayLiteral:
		for _, el := range x.Elements {
			walkExprForIntOverflow(el, file, line, sem, declared, funcTypes, emit)
		}
	case *parser.SurfaceMatch:
		// S1：臂體與臂條件內的整數運算（`-> r = a - b`）在糖形態下否則不可見。
		// 見 sugar_walk.go。
		exprFn := func(sub parser.Expression) {
			walkExprForIntOverflow(sub, file, line, sem, declared, funcTypes, emit)
		}
		stmtFn := func(sub parser.Statement) {
			walkStmtForOverflow(sub, file, sem, declared, funcTypes, emit)
		}
		// 主體照常走查：`seed[8 + i]` 裡的 `8 + i` 仍然要報。下標算術即使被
		// lowering 提升成 `__idx ?T`、由 match 的失敗臂消費，也**不代表**使用者
		// 聲明了溢出行為——沒寫 `#{overflow=...}` 時溢位就落進失敗臂（`-> _` 靜默
		// 丟棄），這正是本 lint 要提示的點。`#{overflow=...}` 是逐語句生效的，
		// 上一行 `sb2 = handshake[pos + i]` 上的註解管不到 `8 + i`。
		walkSurfaceMatchChildren(x, nil, exprFn, stmtFn)
	}
}

// walkStmtForOverflow 註解感知地遍歷語句樹，對每個未標註的「葉」語句掃描其表達式
// 內的有號整數相減，並以**運算子所在行**（也就是註解該插入的位置）呼叫
// emit(file, line, col)。col 為運算子的欄位，供 LSP 高亮；file 為語句所屬來源檔。
//
// 行號用運算子而非容器陳述：容器可跨多行，用容器行會讓塊內每個站點都塌到 header，
// 診斷位置錯、逐條插入也插不回內層陳述（詳見 walkExprForIntOverflow 的 emit 處）。
//
// file 由外層（頂層函式 / 語句）逐層傳入，而非取節點自身的 SourceFile：合併模式下
// 只有頂層語句被 SetSourceFile 標記，嵌套語句的 SourceFile 為空；若在此處取空值，
// RunAllLints 的行號範圍回退歸因會把不同模組的同名行號張冠李戴（例如把 str.no 的
// 整數運算算到 byte.no 頭上）。節點若確有自身 SourceFile，則以該值覆蓋。
func walkStmtForOverflow(stmt parser.Statement, file string, sem *parser.SemanticContext, declared, funcTypes map[string]string, emit func(file string, line, col int)) {
	if stmt == nil {
		return
	}
	// 函式定義：受函式級註解管轄；以本函數自身作用域的宣告型別掃描。
	if fn, ok := stmt.(*parser.FunctionDefinition); ok {
		if fn.OverflowMode == "" && fn.Body != nil {
			fnFile := sem.SourceFileOf(fn)
			if fnFile == "" {
				fnFile = file
			}
			fnDeclared := collectFuncDeclared(fn, funcTypes, nil) // walker 無 view 參數：巢狀函式沿用 legacy 收集（值與 THIR 等價，影子對拍不受影響）
			if fn.Body != nil {
				// 巢狀函式內的多返回值解構目標型別（`p, q = f()`）同樣只在語義
				// 副表上，補齊後才不會把浮點運算元誤當有號整數。
				mergeMultiAssignTargetTypes(fnDeclared, sem, fn.Name, fn.Body.Statements)
			}
			for _, b := range fn.Body.Statements {
				walkStmtForOverflow(b, fnFile, sem, fnDeclared, funcTypes, emit)
			}
		}
		return
	}
	// 語句級註解：整條語句內的相減都受此註解管轄，跳過
	if overflowAnnotatedNode(sem, stmt) {
		return
	}
	if f := sem.SourceFileOf(stmt); f != "" {
		file = f
	}
	emitSubs := func(e parser.Expression) {
		if e != nil {
			walkExprForIntOverflow(e, file, stmt.Pos().Line, sem, declared, funcTypes, emit)
		}
	}
	switch s := stmt.(type) {
	case *parser.LetStatement:
		// 顯式宣告成 option 型別（`d ?i64 = x - 1`）是訊息明列的合法方案②
		// 「用 ?T 接收，再以 match / ?= 消費」，不該再報。lowering 亦會把
		// `t ?= a - b` 合成為 `__unwrap_N ?i64 = a - b`（見 lowerUnwrapAssign），
		// 故同一豁免同時覆蓋 `?=` 形式。此處與編譯期檢查 ValidateUnhandledOverflow
		// 的 declaredOption 豁免保持一致，否則 lint 會誤報、而 `no build` 卻通過。
		if s.Type != nil && ty.IsOptionRaw(s.Type.String()) && !isInferredType(s.Type) {
			return
		}
		// When s.Type is nil the variable has no explicit annotation in the source
		// (e.g. `q = . / b` where `q` is a function result param declared as `?int`).
		// If the target is a known option-type result param, the overflow IS being
		// handled — suppress the lint to avoid a false positive.
		//
		// 同一豁免也涵蓋 lowering 捕獲 pass 的產物：`a = b + c / d` 展開成
		// `a ?T = nil` 預宣告 + ok 臂 `a = b + __cap_1`（後者不帶型別節點），
		// `a` 由 collectLetsInStmts 以 `?T` 登記，故這裡讀得到。
		if s.Type == nil && s.Name != nil {
			if t := declared[s.Name.Value]; ty.IsOptionRaw(t) {
				return
			}
		}
		// `_ = expr`：顯式捨棄，求值本身在執行期安全（捕獲推斷走 option 路徑），
		// 使用者已表明不要這個值與其錯誤 → 與 ValidateUnhandledOverflow 一致地豁免。
		if s.Name != nil && s.Name.Value == "_" {
			return
		}
		emitSubs(s.Value)
	case *parser.ReturnStatement:
		emitSubs(s.ReturnValue)
	case *parser.ExpressionStatement:
		emitSubs(s.Expression)
	case *parser.MultiAssignStatement:
		emitSubs(s.Value)
	case *parser.UnwrapAssignStatement:
		// 顯式 `?=` 已主動處理溢出（將 option 上拋給呼叫者），是 ovf-int-default
		// 訊息明列的合法替代方案，不再重複提示。
	case *parser.ForStatement:
		emitSubs(s.Condition)
		if s.Init != nil {
			walkStmtForOverflow(s.Init, file, sem, declared, funcTypes, emit)
		}
		if s.Update != nil {
			walkStmtForOverflow(s.Update, file, sem, declared, funcTypes, emit)
		}
		if s.Body != nil {
			for _, b := range s.Body.Statements {
				walkStmtForOverflow(b, file, sem, declared, funcTypes, emit)
			}
		}
	case *parser.BlockStatement:
		for _, b := range s.Statements {
			walkStmtForOverflow(b, file, sem, declared, funcTypes, emit)
		}
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		for _, b := range blockMatchChildStatements(s) {
			walkStmtForOverflow(b, file, sem, declared, funcTypes, emit)
		}
	}
}

// collectFuncDeclared 收集單一函數體內可見的參數與 let 顯式型別，作用域限定在該
// 函數（不與其他函數 / std 模組的參數名撞名）。nolang vet 會把 std 模組合併進同一
// 個 program；若用全域 name→type map，使用者函數的 `a`/`b` 會被 std 中同名參數（多為
// u8/byte 等無號型別）覆寫，導致誤判（如把有號相減誤當無號、或把 float 相減誤報 /
// 漏報）。故必須按函數作用域收集。
//
// view 非 nil 時宣告值改讀 THIR 副表（declTypeOf：TypeOf 優先、AST 值兜底），
// 是 Stage 6C 的來源切換；nil 走 legacy 路徑零行為變化。gate 條件不變
// （params 僅 NamedType、results 任何型別），TypeOf 在相同 gate 下與原值等價
// （NamedType.String() ≡ nt.Value，見 thir_stage.go declTypeOf）。
func collectFuncDeclared(fn *parser.FunctionDefinition, funcTypes map[string]string, view *THIRView) map[string]string {
	types := map[string]string{}
	for _, p := range fn.FuncSignature.Parameters {
		if p.Type != nil {
			if nt, ok := p.Type.(*parser.NamedType); ok {
				types[p.Name] = declTypeOfRaw(view, p, nt.Value)
			}
		}
	}
	// Also register result params (including the implicit `self` receiver added
	// by the parser for method definitions, e.g. float.div → self has type "float").
	// Using Type.String() so that option result params like `q ?int` appear as "?int",
	// which walkStmtForOverflow uses to suppress the ovf-int-default false positive
	// when the overflow-aware result is being assigned to an already-option target.
	for _, p := range fn.FuncSignature.Results {
		if p.Type != nil {
			types[p.Name] = declTypeOfRaw(view, p, p.Type.String())
		}
	}
	if fn.Body != nil {
		collectLetsInStmts(fn.Body.Statements, types, funcTypes, view)
	}
	return types
}

// mergeMultiAssignTargetTypes 把「多返回值解構」目標（`p, q = fracs(2.0)` 的 p/q）
// 的型別併入宣告表，只補 AST 收集不到的鍵（既有條目原樣保留，AST 宣告優先）。
//
// 為什麼需要：這些目標在 AST 上沒有型別節點，只有 lowering 的
// registerMultiAssignTargetTypes 把它們寫進語義副表 —— 函式內落到
// sem.FuncVarTypes[funcName]，頂層（指令稿）落到 sem.VarTypes。少了這一步，
// p/q 在檢查器眼裡「型別未知」→ 被保守假定為有號整數 → 純浮點 `p + q` 被誤報
// 成未處理整數溢出（ovfhndld）與缺 `#{overflow}` 註解（xmicjezl）。
//
// 先查函式作用域表、再回退全域表：入口函式是由頂層陳述**合成**的（vet/build
// 會把指令稿包進隱式入口），此時 lowering 是以 curFuncName=="" 登記的，
// 只在 sem.VarTypes 上，合成的函式名查不到。全域表只按本體內的解構目標名
// 精確取用，不做整表合併，避免合併 std 時的同名汙染。
func mergeMultiAssignTargetTypes(dst map[string]string, sem *parser.SemanticContext, funcName string, body []parser.Statement) {
	if dst == nil || sem == nil || len(body) == 0 {
		return
	}
	names := map[string]bool{}
	multiAssignTargetNames(body, names)
	if len(names) == 0 {
		return
	}
	var fnVars map[string]*ty.Type
	if funcName != "" {
		fnVars = sem.FuncVarTypes[funcName]
	}
	for name := range names {
		if _, exists := dst[name]; exists {
			continue
		}
		if t, ok := fnVars[name]; ok && t != nil {
			dst[name] = t.Raw()
			continue
		}
		if t, ok := sem.VarTypes[name]; ok && t != nil {
			dst[name] = t.Raw()
		}
	}
}

// multiAssignTargetNames 收集陳述樹中所有 `a, b = expr` 的裸識別符目標名
// （遞迴區塊 / 迴圈 / if·match 臂體，但不跨越巢狀函式定義）。供頂層（指令稿）
// 作用域的型別合併使用：這些名字的型別只存在於 sem.VarTypes（全域表），
// 而全域表在合併 std 的 vet 下含其他模組的同名變數，故按名字精確取用，
// 不做整表合併，避免跨模組汙染。
func multiAssignTargetNames(stmts []parser.Statement, out map[string]bool) {
	for _, stmt := range stmts {
		switch s := stmt.(type) {
		case *parser.FunctionDefinition:
			// 巢狀函式作用域獨立，目標型別由各自 collectFuncDeclared 處理。
		case *parser.MultiAssignStatement:
			for _, tgt := range s.Targets {
				if id, ok := tgt.(*parser.Identifier); ok && id.Value != "" && id.Value != "_" {
					out[id.Value] = true
				}
			}
		case *parser.ExpressionStatement:
			// 語句級 guard `cond -> { p, q = f() }`：臂體是獨立陳述，其中的
			// 多返回值解構與 collectLetsInStmts 的 guard 下鑽同口徑必須遞迴，
			// 否則臂體內 p/q 的型別登錄不到，後續 `v = p + q` 把 float 載荷
			// 當成保守有號整數 → 誤報 ovf-int-default。
			if ifx, ok := s.Expression.(*parser.IfExpression); ok {
				if ifx.Consequence != nil {
					multiAssignTargetNames(ifx.Consequence.Statements, out)
				}
				if ifx.Alternative != nil {
					multiAssignTargetNames(ifx.Alternative.Statements, out)
				}
				break
			}
			// 合併程式中，頂層 `p, q = f()` 已被 appendTopLevelStatements 改寫成
			// 舊的巢狀呼叫語法 `f(...)(p, q)`（CallExpression 的 Function 本身
			// 又是一個 CallExpression，實參全為裸識別符）。這個形態同樣是
			// 「多返回值解構」，目標型別必須一併認出來，否則頂層 p/q 型別未知。
			call, ok := s.Expression.(*parser.CallExpression)
			if !ok || call == nil || len(call.Arguments) < 2 {
				break
			}
			if _, nested := call.Function.(*parser.CallExpression); !nested {
				break
			}
			for _, arg := range call.Arguments {
				if id, ok := arg.(*parser.Identifier); ok && id.Value != "" && id.Value != "_" {
					out[id.Value] = true
				}
			}
		case *parser.ForStatement:
			if s.Init != nil {
				multiAssignTargetNames([]parser.Statement{s.Init}, out)
			}
			if s.Update != nil {
				multiAssignTargetNames([]parser.Statement{s.Update}, out)
			}
			if s.Body != nil {
				multiAssignTargetNames(s.Body.Statements, out)
			}
		case *parser.BlockStatement:
			multiAssignTargetNames(s.Statements, out)
		case *parser.BlockMatchStatement:
			multiAssignTargetNames(blockMatchChildStatements(s), out)
		}
	}
}

// structFieldsMissing 在 validationMu 下回報 validationStructFields 尚未建立。
// 供 StatementsWithIntOverflow 決定是否要在本次呼叫內臨時建表（單檔 fmt / LSP
// 路徑），避免對已由 ValidateTypes 填好的合併表做無謂覆蓋。
func structFieldsMissing() bool {
	validationMu.Lock()
	defer validationMu.Unlock()
	return validationStructFields == nil
}

// snapshotValidationFuncTypes 在 validationMu 下拍一份 validationFuncTypes 快照，
// 供不持锁的型別收集路径（registerInferredNonIntLet）安全使用。写入方均在
// validationMu 下重建，故快照是一致视图。
func snapshotValidationFuncTypes() map[string]string {
	validationMu.Lock()
	defer validationMu.Unlock()
	if validationFuncTypes == nil {
		return nil
	}
	cp := make(map[string]string, len(validationFuncTypes))
	for k, v := range validationFuncTypes {
		cp[k] = v
	}
	return cp
}

// stdPrimitiveFloatMethodTypes 預置 std 原始型別方法（定義於 src/std/number.no，
// 多數為 `#{buildin}`）的回傳型別，鍵為 `type.method`。僅收錄確定非整數家族
// （f64/f32/str）的浮點與捨入方法，供 inferExprType 在 std 未合併（單檔 vet /
// `no fmt`）時補斷。口徑與 ValidatePrintFormat 的 stdlibMethodTypes 一致：
// 只補「查不到」的條目，不覆寫 funcTypes / BuiltinMethodList 的既有結果。
var stdPrimitiveFloatMethodTypes = map[string]string{
	"f64.exp": "f64", "f64.log": "f64", "f64.log10": "f64", "f64.log2": "f64",
	"f64.sqrt": "f64", "f64.cbrt": "f64", "f64.pow": "f64",
	"f64.sin": "f64", "f64.cos": "f64", "f64.tan": "f64",
	"f64.asin": "f64", "f64.acos": "f64", "f64.atan": "f64",
	"f64.sinh": "f64", "f64.cosh": "f64", "f64.tanh": "f64",
	"f64.degrees": "f64", "f64.radians": "f64",
	"f64.ceil": "f64", "f64.floor": "f64", "f64.round": "f64", "f64.trunc": "f64",
	"f32.exp": "f32", "f32.log": "f32", "f32.log10": "f32", "f32.log2": "f32",
	"f32.sqrt": "f32", "f32.cbrt": "f32",
	"f32.sin": "f32", "f32.cos": "f32", "f32.tan": "f32",
	"f32.asin": "f32", "f32.acos": "f32", "f32.atan": "f32",
	"f32.sinh": "f32", "f32.cosh": "f32", "f32.tanh": "f32",
	"f32.degrees": "f32", "f32.radians": "f32",
	"f32.ceil": "f32", "f32.floor": "f32", "f32.round": "f32", "f32.trunc": "f32",
}

// inferBigintCallType 只對「確定回傳 bigint 家族」的 std 呼叫補斷型別。
//
// 背景（nolang-overflow-ineffective 兩條管道的口徑不一致）：std/bigint.no 的
// bigint.zero() / bigint.from-i64() / bigint.shr() 等回傳 bigint（任意精度整數）。
// `no vet` 跑在合併程式上，validationFuncTypes 已裝好，能判出 acc 是 bigint，
// 故把 `acc = acc * radix` 上的 #{overflow=wrap} 正確判為無效；但 `no fmt` 跑在
// **單檔原始 AST** 上，funcTypes 為空、std 未合併，inferExprType 查表全落空 ⇒
// acc 型別未知 ⇒ operandIntKind / isIntExpr 都保守視為整數 ⇒ 註解被判「有效」
// 而保留。這正是 `./bin/no fmt -d src/std/txt.no` 沒有 diff 的原因。
//
// 直接查 embeddedStd*Sigs（由 stdsig_gen.go 的 init() 填入），不呼叫
// CollectStdModuleSignatures：後者在 StdSigKey 為空的場景（`go test ./fmt/`
// 等）會 os.Exit(1)。查表範圍刻意收窄到 bigint 模組 / bigint 變數的呼叫，且
// **只接受 bigint 家族回傳型別**，不改變其他呼叫的既有推斷結果。
func inferBigintCallType(call *parser.CallExpression, varTypes map[string]string) string {
	if call == nil {
		return ""
	}
	keys := make([]string, 0, 3)
	switch fn := call.Function.(type) {
	case *parser.Identifier:
		// 合併 / 攤平後的模組限定呼叫（bigint.zero）。
		if !strings.HasPrefix(fn.Value, "bigint.") {
			return ""
		}
		keys = append(keys, fn.Value)
	case *parser.DotExpression:
		recv, ok := fn.Receiver.(*parser.Identifier)
		if !ok {
			return ""
		}
		if t, isVar := varTypes[recv.Value]; isVar {
			if !isBigintTypeName(t) {
				return ""
			}
			// 合併語境的 struct 名帶模組前綴（bigint.bigint），兩張表都有對應鍵。
			keys = append(keys, ty.StripOptionRaw(t)+"."+fn.Property, "bigint."+fn.Property)
		} else if recv.Value == "bigint" || recv.Value == "self" {
			// 模組限定呼叫 bigint.zero()，或 bigint 方法體內的 self.foo()。
			if t := varTypes["self"]; isBigintTypeName(t) {
				keys = append(keys, ty.StripOptionRaw(t)+"."+fn.Property)
			}
			keys = append(keys, recv.Value+"."+fn.Property)
		} else {
			return ""
		}
	default:
		return ""
	}
	for _, key := range keys {
		for _, table := range []map[string]StdSigEntry{embeddedStdMethodSigs, embeddedStdFuncSigs} {
			if e, ok := table[key]; ok && len(e.Results) > 0 && isBigintTypeName(e.Results[0]) {
				return e.Results[0]
			}
		}
	}
	return ""
}

// registerInferredNonIntLet 對「未標註型別的 let」補一層推斷：僅當右值推斷結果
// 確定為非整數家族時才登記進型別表。整數家族（i64/u8/…）刻意不登記，維持既有
// 「未知 → 保守視為有號整數」口徑，避免把真正的未處理整數溢位洗白成漏報
// （見 overflow_inferred_float_test.go 的 control-int 對照組）。
//
// 背景缺陷（str.no:2046/2270，2026-10-05 math/number 拆分後暴露）：
// `base = bpw.exp()` 無標註，f64.exp 是 std/number.no 的 #{buildin} 方法，
// 未合併 std 時 lint 查不到回傳型別 → 保守視為整數 → `ax / base` 誤報；
// 而 `no fmt` 在推斷得到 f64 時會刪掉手加的 `base f64 =` 標註（冗餘），
// 兩邊口徑必須在此對齊：lint 也用推斷（刪標註後仍乾净），而非依賴標註存活。
func registerInferredNonIntLet(s *parser.LetStatement, types map[string]string, funcTypes map[string]string) {
	if s.Name == nil || s.Type != nil || s.Value == nil || types == nil {
		return
	}
	// 右值是「型別已知」的裸識別字（如方法接收者 `.`=self，或另一個已標註變數）
	// 時，直接別名登記其確定型別（含整數家族）。這不是算術推斷，型別無不確定性；
	// 若不登記，`n = .`（u128 接收者）會令 n 型別未知 → `n / d`（無號除法永不溢出）
	// 被 operandIntKind 保守當成有號 → 誤報 ovf-int-default。下方「整數家族不登記」
	// 的保守口徑只針對算術推斷結果，不針對這種確定的識別字別名。
	if id, ok := s.Value.(*parser.Identifier); ok {
		if t := types[id.Value]; t != "" {
			types[s.Name.Value] = t
			return
		}
	}
	// funcTypes 由呼叫端（collectFuncDeclared / collectTopLevelLets）在每次公開
	// validator 呼叫頂部用 snapshotValidationFuncTypes() 拍一次後傳入，避免對每個
	// 未標註 let 都複製整張 std 級巨型 map（合併 vet 下會 GC 抖動到近乎卡死）。
	it := inferExprType(s.Value, types, funcTypes, "")
	if it == "" || it == s.Name.Value {
		return
	}
	if signedIntTypeNames[it] || unsignedIntTypeNames[it] || ty.IsOptionRaw(it) || strings.HasPrefix(it, "fn") {
		return
	}
	if nonIntTypeNames[it] || isBigintTypeName(it) || strings.HasPrefix(it, "f32") || strings.HasPrefix(it, "f64") || strings.HasPrefix(it, "[]") || strings.HasPrefix(it, "[") {
		types[s.Name.Value] = it
	}
}

// collectLetsInStmts 遞迴收集區塊 / for / 巢狀函數體內的 let 顯式型別，寫入 types。
// 巢狀函數的參數作用域獨立，不寫入外層 types（由各自 collectFuncDeclared 處理）。
// view 語意與 collectFuncDeclared 相同：nil=legacy、非 nil 經 declTypeOf 讀 THIR。
func collectLetsInStmts(stmts []parser.Statement, types map[string]string, funcTypes map[string]string, view *THIRView) {
	for _, stmt := range stmts {
		switch s := stmt.(type) {
		case *parser.LetStatement:
			if s.Name != nil && s.Type != nil {
				if nt, ok := s.Type.(*parser.NamedType); ok {
					types[s.Name.Value] = declTypeOfRaw(view, s, nt.Value)
				} else {
					// `?T` 等非具名型別：以字串形式登記（`?i64`），供
					// walkStmtForOverflow 的 declared-option 豁免判定。lowering 的
					// 捕獲 pass 會合成 `a ?T = nil` 預宣告，其 ok 臂的最終賦值
					// （`a = b + __cap_1`）不帶型別節點，只能靠這裡登記的 `?T`
					// 認出「目標是 option → 溢出已就地捕獲」，否則該賦值會被
					// 誤報為 ovf-int-default（訊息卻正是推薦這種寫法）。
					types[s.Name.Value] = declTypeOfRaw(view, s, s.Type.String())
				}
				continue
			}
			registerInferredNonIntLet(s, types, funcTypes)
		case *parser.FunctionDefinition:
			if s.Body != nil {
				collectLetsInStmts(s.Body.Statements, types, funcTypes, view)
			}
		case *parser.ForStatement:
			if s.Init != nil {
				collectLetsInStmts([]parser.Statement{s.Init}, types, funcTypes, view)
			}
			// 迭代變數（`for ch <- s`）不是 let，原本從未登記型別；字串迭代的
			// 元素是 char，不登記會被保守當成整數，把 `ch - 32` 這類字元算術
			// 誤報為未處理的整數溢位（見 iterElemType）。
			if et := iterElemType(s.IterRange, types, ""); et != "" {
				types[s.IterRange.Variable] = et
			}
			if s.Body != nil {
				collectLetsInStmts(s.Body.Statements, types, funcTypes, view)
			}
		case *parser.BlockStatement:
			collectLetsInStmts(s.Statements, types, funcTypes, view)
		case *parser.ExpressionStatement:
			// 語句級 `cond -> { ... }`（guard）：臂體是獨立陳述，其中的首次賦值
			// `x = ...` 也是定義（LetStatement）。不下鑽就登記不到型別，臂體裡
			// `s = s + v` 的 v 型別未知 → 整條判不出浮點 → 已經寫好的
			// `#{overflow=inf}` 反被報成 fltovfms，而 `v = i.to-f64() / 4.0`
			// 的注解被判「對整數無效」。
			if ifx, ok := s.Expression.(*parser.IfExpression); ok {
				if ifx.Consequence != nil {
					collectLetsInStmts(ifx.Consequence.Statements, types, funcTypes, view)
				}
				if ifx.Alternative != nil {
					collectLetsInStmts(ifx.Alternative.Statements, types, funcTypes, view)
				}
			}
		case *parser.BlockMatchStatement:
			// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
			collectLetsInStmts(blockMatchChildStatements(s), types, funcTypes, view)
		}
	}
}

// iterElemType 推斷 `for x <- src` 迭代變數 x 的元素型別，供溢位校驗的型別表登記。
//
// 只對「確定非整數家族」的迭代源回傳型別——str 字面量 / 字串切片 / 型別為 str 的
// 識別字，其元素皆是 char；數值區間（`for i <- [0..3]`）與推斷不出的來源一律回
// ""，呼叫方據此不登記，維持既有的「型別未知 → 保守視為整數」語意。因此本函式
// 只會消除誤報，不會放寬整數溢位（+ - * / 預設 option<int>）的檢查。
//
// 動機：迭代變數原本從未進入型別表，於是
//
//	for ch <- s { u = ch - 32 }   // s str
//
// 裡的 ch 型別未知 → 被當成整數 → 字元減法被誤報 [ovfhndld]。char 本身不在
// isIntType 之內（其算術不產生 option），登記為 char 後即不再誤報。
func iterElemType(ie *parser.IterationExpr, varTypes map[string]string, selfType string) string {
	if ie == nil || ie.Variable == "" {
		return ""
	}
	// `for ch <- 'abc'`：迭代字串字面量，元素是 char。
	if ie.RangeStr != "" {
		return "char"
	}
	if ie.RangeExpr == nil {
		return ""
	}
	// 通道接收迴圈：每輪綁定三態 ?T（與 parser 的 iterVarType 同口徑）。
	// ChanValue 形態（body 不對迴圈變數 match）只要元素本身。
	if ie.IsChan {
		src := ie.RangeExpr
		if ie.IsSelect && len(ie.ChanSources) > 0 {
			src = ie.ChanSources[0]
		}
		if id, ok := src.(*parser.Identifier); ok {
			if st, ok := varTypes[id.Value]; ok {
				if strings.HasPrefix(st, "chan[") && strings.HasSuffix(st, "]") {
					// select 的第一層是通道本身：i 與 it 都是選中的 chan[T]。
					if ie.IsSelect {
						return st
					}
					elem := st[len("chan[") : len(st)-1]
					if ie.ChanValue {
						return elem
					}
					return "?" + elem
				}
			}
		}
		return ""
	}
	if _, ok := ie.RangeExpr.(*parser.StringLiteral); ok {
		return "char"
	}
	// `for ch <- s` / `for ch <- s[a..b]`：迭代源為 str 時元素是 char。
	// 陣列 / 切片 / 未知型別的迭代源一律回 "" → 不登記（保守路徑不變）。
	if inferExprType(ie.RangeExpr, varTypes, nil, selfType) == "str" {
		return "char"
	}
	return ""
}

// collectTopLevelLets 收集模組頂層 let 的顯式型別，供頂層（非函數）語句掃描使用。
// 非 let 的頂層陳述（for / 區塊）另行遞迴收集其內部型別，使頂層 `for ch <- s`
// 的迭代變數也能帶上 char 型別（見 iterElemType），避免字元算術被誤報。
// view 語意與 collectFuncDeclared 相同：nil=legacy、非 nil 經 declTypeOf 讀 THIR。
//
// includeFuncBodies=false 時略過 FunctionDefinition：函式體的 let 由
// collectFuncDeclared 在**各自函式作用域**收集，本來就不該進頂層表。`no vet`
// 會把 std 合併進同一 program，若把它們也收進來，使用者頂層語句
// `c = f(a + 1)` 會撞上 std 函式裡的 `c ?= ...`（合成 `c ?T`），被
// walkStmtForOverflow 的「option 重綁」豁免整條語句 ⇒ 漏報 xmicjezl
// （2026-11-11 實測：只有 `c` 不報，`b/d/e/i/n/s/t/x` 全報）。
// 這是 runIntOverflowCore 傳入的作用域限定；其它消費方（fmt 的
// StatementsWithIntOverflow / THIR 的 collectExprTypes）沿用原扁平表。
func collectTopLevelLets(program *parser.Program, funcTypes map[string]string, view *THIRView, includeFuncBodies bool) map[string]string {
	types := map[string]string{}
	if program == nil {
		return types
	}
	for _, stmt := range program.Statements {
		if _, isFn := stmt.(*parser.FunctionDefinition); isFn && !includeFuncBodies {
			continue
		}
		if ls, ok := stmt.(*parser.LetStatement); ok {
			if ls.Name != nil && ls.Type != nil {
				if nt, ok := ls.Type.(*parser.NamedType); ok {
					types[ls.Name.Value] = declTypeOfRaw(view, ls, nt.Value)
				} else {
					// 與 collectLetsInStmts 同：`?T` 以字串形式登記，讓頂層指令稿
					// 的捕獲賦值（`a = b + c / d` → `a ?T = nil` 預宣告）同樣豁免
					// ovf-int-default。
					types[ls.Name.Value] = declTypeOfRaw(view, ls, ls.Type.String())
				}
				continue
			}
			registerInferredNonIntLet(ls, types, funcTypes)
			continue
		}
		collectLetsInStmts([]parser.Statement{stmt}, types, funcTypes, view)
	}
	return types
}

// ValidateIntOverflow 對未標註 #{overflow} 的整數四則運算（有號與無號的 + - *，
// 以及有號 /）發出 Hint，提示可加 #{overflow=wrap|clamp0|min|max|saturate} 註解
// （亦支援型別前綴形式如 u8-max / i8-min）。
func ValidateIntOverflow(program *parser.Program) []ValidateResult {
	return runIntOverflowCore(program, nil)
}

// runIntOverflowCore 是 ValidateIntOverflow / ValidateIntOverflowTHIR 兩變體
// 共享的主體。view 非 nil 時（THIR 版）宣告型別表改由 THIR 副表提供
// （declTypeOf：TypeOf 優先、AST 值兜底）；view 為 nil（舊版）時行為逐位元
// 不變。注意本批次刻意**不**把 sem.FuncVarTypes gap-fill 與
// snapshotValidationFuncTypes 換成 THIR 來源：前者是 parser 階段的逐函數變數
// 型別表（lowering 顯式型別讓 AST 消失後的唯一記錄），後者是全域函式回傳型別
// 快照——兩者牽動 registerInferredNonIntLet 的推斷面，來源切換屬行為變更，
// 影子期禁（見 plan §4 6C「值等价的来源切换」）。
func runIntOverflowCore(program *parser.Program, view *THIRView) []ValidateResult {
	if program == nil {
		return nil
	}
	sem := program.Sem
	// 每次 validator 呼叫只拍一次 validationFuncTypes 快照（不随 let 复制），
	// 再往下透傳給 collect*；合併 std 级 vet 下避免 per-let 複製巨型 map 造成 GC 抖動。
	funcTypes := snapshotValidationFuncTypes()
	// 頂層 let 型別表對整棵 program 不變，提到迴圈外算一次即可（原本逐個頂層
	// 非函式語句重算，是 O(頂層語句 × 全部 let) 的 blowup）。
	topLevelDeclared := collectTopLevelLets(program, funcTypes, view, false)
	// 頂層多返回值解構目標（AST 上沒有型別節點）從語義副表補齊，語意同
	// 頂層多返回值解構目標（AST 上沒有型別節點）從語義副表補齊：缺這一步
	// `p, q = fracs(2.0)` 之後的 `p + q` 會被當成整數運算而誤報 xmicjezl。
	mergeMultiAssignTargetTypes(topLevelDeclared, sem, "", program.Statements)
	var results []ValidateResult
	emit := func(file string, line, col int) {
		// 所有站點共用同一條訊息：整數算術缺 `#{overflow=...}` 註解就報，
		// 只教「加註解指定溢位取值」。option 的接收 / 上拋 / match 解包是
		// 另一條軸，即便該站點已被 option match 消費也不影響這條 hint。
		msg := i18n.T("xmicjezl", "integer `a OP b` has no `#{overflow=...}` annotation, so its overflow behaviour is undeclared. Annotate the statement that owns it to state the value taken on overflow: `#{overflow=wrap}` (silent wraparound) / `clamp0` (underflow to zero) / `min` / `max` / `saturate` (saturating clamp), or a type-prefixed form such as `#{overflow=u8-max}`. The annotation is per statement, so one written on a neighbouring statement does not cover this one.")
		results = append(results, ValidateResult{
			File:    file,
			Line:    line,
			Column:  col,
			Message: msg,
			TraceID: "xmicjezl",
		})
	}
	for _, stmt := range program.Statements {
		if fn, ok := stmt.(*parser.FunctionDefinition); ok {
			if fn.OverflowMode == "" && fn.Body != nil {
				// 作用域限定：僅用本函數自身的參數 / let 型別，避免與 std 模組
				// 同名參數互相污染（nolang vet 會合併 std 進同一 program）。
				declared := collectFuncDeclared(fn, funcTypes, view)
				// 併入 parser 階段的逐函數變數型別表（Sem.FuncVarTypes）：safe-index /
				// unwrap lowering 會把 `arg str = args[i]` 改寫為 match desugar（顯式
				// 型別的 let 從 AST 消失），僅靠 AST 收集會漏掉 arg → 保守視為整數 →
				// 對純字串拼接鏈（process.no cmd 的 `cmdline - ' "' - arg`）誤報
				// ovf-int-default；而 `no fmt`（skip-lowering 解析，讀得到原始型別）判其
				// 無效而刪註解 → 刪後 vet 反而新增報錯。sem 表保留了原始宣告型別，兩邊
				// 口徑自此一致。只補 AST 未登記的鍵、不覆寫既有條目（lowering 可能把
				// 同名變數後寫成 ?T，AST 原始型別優先）。
				if sem != nil && fn.Name != "" {
					for k, v := range sem.FuncVarTypes[fn.Name] {
						if _, exists := declared[k]; !exists {
							declared[k] = v.Raw()
						}
					}
				}
				file := program.Sem.SourceFileOf(fn)
				for _, b := range fn.Body.Statements {
					walkStmtForOverflow(b, file, sem, declared, funcTypes, emit)
				}
			}
			continue
		}
		walkStmtForOverflow(stmt, sem.SourceFileOf(stmt), sem, topLevelDeclared, funcTypes, emit)
	}
	return results
}

// StatementsWithIntOverflow 回傳「包含至少一個會溢出的整數運算」的陳述集合
// （含巢狀 for / 區塊 / 函式體內的葉陳述，以及包容它們的容器陳述）。
//
// 用途：判斷某條 #{overflow=...} 註解是否「實際生效」。若被標註的陳述不在本集合
// 中，該註解對整數溢出毫無作用（例如整行只是字串拼接，中劃線 `-` 是拼接而非減法），
// 應提示刪除、並在 `no fmt` 時移除。
//
// 與 ValidateIntOverflow / ValidateUnhandledOverflow 共用同一套型別推斷（inferExprType /
// isIntExpr / isDirectOverflowValue），且對「型別未知」的運算元保守視為整數（寧可多報，
// 因為這樣只會讓我們「保留」註解、不會「誤刪」有效的註解）。因此本集合是超集性質：
// 落在集合中的陳述未必真的需要註解，但不在集合中的陳述註解必定無效。
func StatementsWithIntOverflow(program *parser.Program) map[parser.Statement]bool {
	return StatementsWithIntOverflowWithExtern(program, ExternSigTables{})
}

// StatementsWithIntOverflowWithExtern 同上，但把跨模組簽名併入單檔推導表。
// 舊函式委託零表，合併 vet / LSP 的既有口徑完全不變。
func StatementsWithIntOverflowWithExtern(program *parser.Program, ext ExternSigTables) map[parser.Statement]bool {
	if program == nil {
		return nil
	}
	// inferExprType 的 DotExpression / self 欄位分支讀包級 validationStructFields。
	// 那張表平常是 ValidateTypes（build / vet 管道）的副作用，合併 vet 跑到
	// LintIneffectiveOverflow 時已填好；但預設 `no fmt`（fmtProcessFile）與 LSP
	// 是在全新單檔 parse 上直接呼叫本函式，表仍是 nil ⇒ 所有 `.field` 右值都推不出
	// 型別 ⇒ isIntExpr 對「型別未知」保守判為整數 ⇒ 純字串拼接的陳述被算進
	// relevant ⇒ 註解被判定「有效」而無法自動移除，即使 `no vet` 同一份程式已經
	// 報 nolang-overflow-ineffective。
	//
	// 這裡在本次呼叫內自行建表：只在原本為空時補（避免覆蓋合併管道已算好的表，
	// 那張表含 std 模組的結構），結束後還原，讓兩條管道看到同一份程式。
	// 與 ValidateRedundantTypeAnnotation 的同一處理同口徑（短臨界區，不跨
	// snapshotValidationFuncTypes 持鎖，避免非可重入互斥鎖自鎖）。
	if structFieldsMissing() {
		validationMu.Lock()
		restore := false
		if validationStructFields == nil {
			validationStructFields = collectStructFields(program)
			mergeExternStructFields(validationStructFields, ext.StructFields)
			restore = true
		}
		validationMu.Unlock()
		if restore {
			defer func() {
				validationMu.Lock()
				validationStructFields = nil
				validationMu.Unlock()
			}()
		}
	}
	relevant := map[parser.Statement]bool{}
	// 快照一次供闭包内 collectFuncDeclared 与主迴圈共用（同 ValidateIntOverflow）。
	funcTypes := snapshotValidationFuncTypes()
	if len(ext.FuncTypes) > 0 {
		if funcTypes == nil {
			funcTypes = make(map[string]string, len(ext.FuncTypes))
		}
		mergeExternFuncTypes(funcTypes, ext.FuncTypes)
	}
	topLevelDeclared := collectTopLevelLets(program, funcTypes, nil, true) // StatementsWithIntOverflow 非影子對拍入口：沿用 legacy 扁平表

	// 先宣告兩個遞迴閉包變數（互相參考），再於下方指派，避免前向參考未定義。
	var exprHasIntOverflow func(e parser.Expression, declared map[string]string, selfType string) bool
	var stmtHasIntOverflow func(stmt parser.Statement, declared map[string]string, selfType string) bool

	// exprHasIntOverflow 遞迴判斷表達式（含 if 分支陳述）是否含整數溢出運算。
	// 對 InfixExpression 直接取用 isDirectOverflowValue（頂層運算元皆為整數時回 true，
	// 未知型別保守視為整數）；對其它結構遞迴進子表達式 / 子陳述。
	// 注意：必須「窮盡遍歷」不得提前 return true——relevant 集合是在 stmtHasIntOverflow
	// 递归过程中副作用登记的，短路会遗漏后续兄弟语句（如 match 第二臂的 `x = x - 1`），
	// 使其永远不在集合中，`no fmt` 就会把管辖真实整数运算的 #{overflow} 注解误删。
	exprHasIntOverflow = func(e parser.Expression, declared map[string]string, selfType string) bool {
		if e == nil {
			return false
		}
		found := false
		switch x := e.(type) {
		case *parser.InfixExpression:
			if isDirectOverflowValue(x, declared, selfType) ||
				infixFlaggedByOvfLint(x, declared) ||
				// 浮點站點同樣屬「#{overflow} 有話可說」的陳述：`#{overflow=inf}`
				// 是明示接受 IEEE、`error` 更會把結果變成 `?f64`。少了這條，
				// 只含浮點算術的陳述被判無關，`no fmt` 會把這兩個註解當冗餘刪掉。
				isDirectFloatArith(x, declared) {
				found = true
			}
			if exprHasIntOverflow(x.Left, declared, selfType) {
				found = true
			}
			if exprHasIntOverflow(x.Right, declared, selfType) {
				found = true
			}
		case *parser.PrefixExpression:
			if exprHasIntOverflow(x.Right, declared, selfType) {
				found = true
			}
		case *parser.CallExpression:
			if exprHasIntOverflow(x.Function, declared, selfType) {
				found = true
			}
			for _, a := range x.Arguments {
				if exprHasIntOverflow(a, declared, selfType) {
					found = true
				}
			}
		case *parser.IfExpression:
			if exprHasIntOverflow(x.Condition, declared, selfType) {
				found = true
			}
			if x.Consequence != nil {
				for _, s := range x.Consequence.Statements {
					if stmtHasIntOverflow(s, declared, selfType) {
						found = true
					}
				}
			}
			if x.Alternative != nil {
				for _, s := range x.Alternative.Statements {
					if stmtHasIntOverflow(s, declared, selfType) {
						found = true
					}
				}
			}
		case *parser.IndexExpression:
			if exprHasIntOverflow(x.Left, declared, selfType) {
				found = true
			}
			if exprHasIntOverflow(x.Index, declared, selfType) {
				found = true
			}
		case *parser.DotExpression:
			// 接收者必須遞迴走查。方法呼叫 `recv.method(args)` 在原始 AST 裡是
			// CallExpression{Function: DotExpression{Receiver: recv}}，而
			// CallExpression 分支只走 Function 與 Arguments ⇒ 不收斂 Receiver 的
			// 話，`recv` 內的整數運算就被整棵漏掉。
			//
			// 這在「原始 AST」與「lowering 後」之間造成口徑不一致：
			// ValidateIntOverflow 跑在 **lowering 之後**的程式上，而 lowering 會把
			// 接收者 unshift 進 Arguments（見 checker.go 的攤平註釋），於是
			// `prev-len = .names[i - 1].len-bytes()` 的 `i - 1` 會被報為
			// ovf-int-default；但 `no fmt` 解析的是**未 lowering** 的原始程式，
			// 漏掉 Receiver ⇒ 判該 #{overflow=wrap} 無效而**刪除**，
			// 刪完 vet 立刻新增錯誤（實測 src/std/net/hpack.no 的
			// `prev-name-len = .dyn-names[i - 1].len-bytes()` 與
			// `prev-val-len = .dyn-values[i - 1].len-bytes()` 兩行）。
			//
			// relevant 集合必須是「需要註解的陳述」的**超集**，因此這裡一律
			// 往保守（保留註解）方向補齊。
			if exprHasIntOverflow(x.Receiver, declared, selfType) {
				found = true
			}
		case *parser.AssignExpression:
			if exprHasIntOverflow(x.Left, declared, selfType) {
				found = true
			}
			if exprHasIntOverflow(x.Value, declared, selfType) {
				found = true
			}
		case *parser.UnwrapAssignStatement:
			// 表達式位置的 `?=`（`y = a[i] ?= v` 這類把 `?=` 當值用的形態）。
			// 目標的索引算式（`a[total + i]`）與右式都可能是整數運算，漏掉
			// 任何一側都會讓管轄它的 #{overflow=...} 被判無效、由 `no fmt` 刪掉。
			// 陳述位置的 `?=` 由 stmtHasIntOverflow 的同名分支負責。
			if exprHasIntOverflow(x.Target, declared, selfType) {
				found = true
			}
			if exprHasIntOverflow(x.Value, declared, selfType) {
				found = true
			}
		case *parser.ArrayLiteral:
			for _, el := range x.Elements {
				if exprHasIntOverflow(el, declared, selfType) {
					found = true
				}
			}
		case *parser.SurfaceMatch:
			// S4：糖形態下 match 尚未展開為 if 鏈，臂體是 SurfaceMatch 的直接子
			// 節點。少了這一條，臂體內的整數運算對 relevant 完全不可見 ⇒
			// StatementsWithIntOverflow 漏登 ⇒ `no fmt` 把管轄真實運算的
			// #{overflow} 註解判成無效並刪除（basic.no 的 `r = 0 - a`）。
			walkSurfaceMatchChildren(x, nil, func(e parser.Expression) {
				if exprHasIntOverflow(e, declared, selfType) {
					found = true
				}
			}, func(s parser.Statement) {
				if stmtHasIntOverflow(s, declared, selfType) {
					found = true
				}
			})
		}
		return found
	}

	// stmtHasIntOverflow 遞迴判斷陳述（含其巢狀子陳述）是否含整數溢出運算；
	// 含溢出則標記該陳述與所有包容它的容器陳述為 relevant。
	stmtHasIntOverflow = func(stmt parser.Statement, declared map[string]string, selfType string) bool {
		if stmt == nil {
			return false
		}
		found := false
		switch s := stmt.(type) {
		case *parser.FunctionDefinition:
			fd := collectFuncDeclared(s, funcTypes, nil)
			ft := methodSelfType(s)
			if s.Body != nil {
				for _, b := range s.Body.Statements {
					if stmtHasIntOverflow(b, fd, ft) {
						found = true
					}
				}
			}
		case *parser.ForStatement:
			if exprHasIntOverflow(s.Condition, declared, selfType) {
				found = true
			}
			if s.Init != nil && stmtHasIntOverflow(s.Init, declared, selfType) {
				found = true
			}
			if s.Update != nil && stmtHasIntOverflow(s.Update, declared, selfType) {
				found = true
			}
			if s.Body != nil {
				for _, b := range s.Body.Statements {
					if stmtHasIntOverflow(b, declared, selfType) {
						found = true
					}
				}
			}
		case *parser.BlockStatement:
			for _, b := range s.Statements {
				if stmtHasIntOverflow(b, declared, selfType) {
					found = true
				}
			}
		case *parser.BlockMatchStatement:
			// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
			for _, b := range blockMatchChildStatements(s) {
				if stmtHasIntOverflow(b, declared, selfType) {
					found = true
				}
			}
		case *parser.LetStatement:
			if exprHasIntOverflow(s.Value, declared, selfType) {
				found = true
			}
		case *parser.ReturnStatement:
			if exprHasIntOverflow(s.ReturnValue, declared, selfType) {
				found = true
			}
		case *parser.ExpressionStatement:
			if exprHasIntOverflow(s.Expression, declared, selfType) {
				found = true
			}
		case *parser.MultiAssignStatement:
			if exprHasIntOverflow(s.Value, declared, selfType) {
				found = true
			}
		case *parser.UnwrapAssignStatement:
			// `v ?= expr`：值與目標（`a[i] ?= v` 的下標算式）兩側都可能是
			// 整數運算；只走 Value 會讓「目標裡有算術」的注解被判無效刪掉。
			if exprHasIntOverflow(s.Target, declared, selfType) {
				found = true
			}
			if exprHasIntOverflow(s.Value, declared, selfType) {
				found = true
			}
		}
		if found {
			relevant[stmt] = true
		}
		return found
	}

	for _, stmt := range program.Statements {
		if fn, ok := stmt.(*parser.FunctionDefinition); ok {
			fd := collectFuncDeclared(fn, funcTypes, nil)
			ft := methodSelfType(fn)
			if fn.Body != nil {
				for _, b := range fn.Body.Statements {
					if stmtHasIntOverflow(b, fd, ft) {
						relevant[stmt] = true
					}
				}
			}
			continue
		}
		declared := topLevelDeclared
		if stmtHasIntOverflow(stmt, declared, "") {
			relevant[stmt] = true
		}
	}
	return relevant
}

// OverflowAnnotationRelevance 回傳兩組資訊，供 `no fmt` 與 LSP 判斷並移除「無效」的
// #{overflow=...} 註解：
//
//   - relevant：與 StatementsWithIntOverflow 相同，是「含整數溢出運算」的陳述集合
//     （超集性質：落在集合中的陳述未必真的需要註解，但不在其中的註解必定無效）。
//   - governed：把「獨立成行」的 #{overflow=...} 註解節點（*parser.AnnotationStatement）
//     對應到它「行注解」語意下所管轄的下一條陳述（*parser.Statement；若後方沒有任何
//     被管轄的陳述則為 nil）。語意與 parser.applyLineOverflowAnnotations 完全一致：
//     連續的非 overflow 註解（如緊跟的 #{index-out=zero}）會被略過，直到遇到第一條非
//     註解陳述（即被管轄者）；若下一條是另一個含 overflow 的註解，則本註解不轄制任何
//     陳述（gov 為 nil）。
//
// 使用方式：formatter 在輸出 overflow 註解時，
//   - 對「附加」路徑（IDENT 起始陳述被 parser 直接附加的 overflow）以被標註陳述本身
//     查 relevant；
//   - 對「獨立節點」路徑以 governed 查 relevant。
//
// 兩組皆為 nil 時退回「保留所有 overflow 註解」的舊行為（不刪除），確保無型別資訊的
// 場景（如 LSP 純格式化）不會誤刪。
func OverflowAnnotationRelevance(program *parser.Program) (relevant map[parser.Statement]bool, governed map[*parser.AnnotationStatement]parser.Statement) {
	return overflowAnnotationRelevance(program, ExternSigTables{})
}

// OverflowAnnotationRelevanceWithExtern 同上，但讓 relevant 的整數運算判定
// 看得見跨模組回傳型別（否則單檔下 `x = mod.fn()` 一律被保守當成整數，
// 純字串拼接的陳述會被誤算進 relevant、無效 #{overflow} 註解因此刪不掉）。
func OverflowAnnotationRelevanceWithExtern(program *parser.Program, ext ExternSigTables) (relevant map[parser.Statement]bool, governed map[*parser.AnnotationStatement]parser.Statement) {
	return overflowAnnotationRelevance(program, ext)
}

func overflowAnnotationRelevance(program *parser.Program, ext ExternSigTables) (relevant map[parser.Statement]bool, governed map[*parser.AnnotationStatement]parser.Statement) {
	if program == nil {
		return nil, nil
	}
	relevant = StatementsWithIntOverflowWithExtern(program, ext)
	governed = map[*parser.AnnotationStatement]parser.Statement{}

	// scanList 在「同一個陳述列表」內掃描獨立 overflow 註解，並依行注解語意計算其
	// 管轄陳述（僅限同一列表內的下一條陳述——與 parser 逐區塊處理的語意一致）。
	scanList := func(stmts []parser.Statement) {
		for i, s := range stmts {
			as, ok := s.(*parser.AnnotationStatement)
			if !ok {
				continue
			}
			if !hasOverflowEntry(as.Entries) {
				continue
			}
			for j := i + 1; j < len(stmts); j++ {
				next := stmts[j]
				if next == nil {
					continue
				}
				if as2, isAnn := next.(*parser.AnnotationStatement); isAnn {
					if hasOverflowEntry(as2.Entries) {
						break
					}
					continue
				}
				governed[as] = next
				break
			}
		}
	}

	// collect 遞迴走遍所有陳述列表（頂層、函式體、區塊體、for 迴圈體），每個列表
	// 各自獨立掃描（與 parser 對每個 BlockStatement 呼叫 applyLineOverflowAnnotations
	// 的語意一致）。另必須下鑽 if/match 臂體（ExpressionStatement 或 Let 的值為
	// IfExpression）：被管辖语句以 `.` 开头时（如 `.len = cur + 1`）parser 不会把行
	// 注解附加到语句上，注解以独立 AnnotationStatement 形式留在臂块内；若此处不
	// 扫描，governed 查不到 → gov=nil → formatter 误删有效的 #{overflow} 注解。
	var collect func(stmts []parser.Statement)
	collectIf := func(ie *parser.IfExpression) {
		if ie == nil {
			return
		}
		if ie.Consequence != nil {
			collect(ie.Consequence.Statements)
		}
		if ie.Alternative != nil {
			collect(ie.Alternative.Statements)
		}
	}
	// collectSurfaceMatch 下鑽糖 match 的臂體。臂體必須以**整份列表**掃描
	// （walkSurfaceMatchArmBodies），否則「註解後面第一條陳述是誰」查不到、
	// governed 缺項，formatter 就會把有效的 #{overflow=wrap} 當成無效刪掉。
	// 臂條件 / 主語裡的巢狀 match 也一併下鑽。
	var collectSurfaceMatch func(sm *parser.SurfaceMatch)
	collectSurfaceMatch = func(sm *parser.SurfaceMatch) {
		if sm == nil {
			return
		}
		walkSurfaceMatchArmBodies(sm, nil, func(stmts []parser.Statement) { collect(stmts) })
		walkSurfaceMatchChildren(sm, nil, func(e parser.Expression) {
			if inner, ok := e.(*parser.SurfaceMatch); ok {
				collectSurfaceMatch(inner)
			}
		}, nil)
	}
	collect = func(stmts []parser.Statement) {
		scanList(stmts)
		for _, s := range stmts {
			switch v := s.(type) {
			case *parser.FunctionDefinition:
				if v.Body != nil {
					collect(v.Body.Statements)
				}
			case *parser.BlockStatement:
				collect(v.Statements)
			case *parser.BlockMatchStatement:
				// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
				collect(blockMatchChildStatements(v))
			case *parser.ForStatement:
				if v.Body != nil {
					collect(v.Body.Statements)
				}
			case *parser.ExpressionStatement:
				if ie, ok := v.Expression.(*parser.IfExpression); ok {
					collectIf(ie)
				}
				if sm, ok := v.Expression.(*parser.SurfaceMatch); ok {
					collectSurfaceMatch(sm)
				}
			case *parser.LetStatement:
				if ie, ok := v.Value.(*parser.IfExpression); ok {
					collectIf(ie)
				}
				if sm, ok := v.Value.(*parser.SurfaceMatch); ok {
					collectSurfaceMatch(sm)
				}
			}
		}
	}
	collect(program.Statements)
	return relevant, governed
}

// hasOverflowEntry 報告註解條目中是否含有 overflow 鍵。
func hasOverflowEntry(entries []*parser.AnnotationEntry) bool {
	for _, e := range entries {
		if e != nil && e.Key == "overflow" {
			return true
		}
	}
	return false
}

// methodSelfType 回傳方法定義接收者 self 的型別字串（如 "multipart-writer"），供
// inferExprType 推斷 self.x 成員型別；非方法定義回傳 ""。
//
// 🔴 接收者 `self` 是 parser 插到 **Results[0]** 的 out-param（decl.go 三處
// `Results = append([]*Parameter{selfParam}, ...)` 的註釋：「self 放在 Results 使
// codegen 將其 alias 到調用方的 receiver 指針」），**不是** Parameters[0]。舊實作讀
// Parameters[0] ⇒ 每個「帶至少一個輸入參數」的方法都拿到第一個**輸入**參數的型別
// （`multipart-writer.write-encrypted-file = (name str, ...)` 拿到 "str"），無參數
// 方法則拿到 ""。後果：`inferExprType(.field)` 在錯誤的型別上查不到欄位 ⇒ 回 "" ⇒
// isIntExpr 對「型別未知」保守判為整數 ⇒ `#{overflow=wrap}` 管轄的純字串拼接陳述
// 被算進 relevant（超集）集合 ⇒ `no vet` 報 nolang-overflow-ineffective，但
// `no fmt` 依同一集合判定「有效」而拒絕移除（src/std/net/multipart.no:616、676）。
func methodSelfType(fn *parser.FunctionDefinition) string {
	if fn == nil || !fn.IsMethodDef {
		return ""
	}
	if len(fn.FuncSignature.Results) > 0 {
		if r := fn.FuncSignature.Results[0]; r != nil && r.Name == "self" && r.Type != nil {
			return r.Type.String()
		}
	}
	return ""
}

// ValidateDivByZero 對整數除法 / 與取模 % 的零除數發出編譯期錯誤。兩條規則：
//
//  1. 除數是整數字面量 0（`10 / 0`、`a % 0`、`x / 0`）——trace onpn7zgb；
//  2. 除數是**非 0** 字面量，但落不進左運算元繼承來的窄型別、被截斷成 0
//     （`b % 256` 且 b 是 byte）——trace q7k2nzr4，見 narrowDivisorTruncatedToZero。
//
// 背景：Nolang 的整數除法/取模在 MIR 後端直接發射裸 sdiv/srem/udiv/urem，對零除數
// 沒有任何執行時期檢查。LLVM 語言參考明定「除以零是未定義行為（UB）」，除數為 0 時
// 產生 poison，且最佳化器會假設除數永遠非 0（如將 X/X 折疊成常數 1，前提正是 X≠0）。
// 這會造成靜默的錯誤結果甚至 trace/BPT trap，且同一支程式在 --js 後端語意完全不同
// （Infinity/NaN）。src/ 內搜尋不到任何 div-by-zero 防護，src/std/number.no 亦自註
// 「b 為 0 時行為未定義」。
//
// 兩條規則都與溢出檢查無關（不受 #{overflow} 註解豁免）。浮點 / 0.0 屬 IEEE-754 定義
// （±inf / nan），不在管轄範圍；執行時期才確定的零除數（如 `a / b` 且 b 來自外部輸入）
// 無法靜態偵測，留待未來的執行時期檢查處理。
func ValidateDivByZero(program *parser.Program, view *THIRView) []ValidateResult {
	if program == nil {
		return nil
	}
	var results []ValidateResult
	emit := func(file string, line, col int, msg, traceID string) {
		results = append(results, ValidateResult{
			File:    file,
			Line:    line,
			Column:  col,
			Message: msg,
			TraceID: traceID,
		})
	}
	for _, stmt := range program.Statements {
		walkStmtDivByZero(view, program.Sem, stmt, "", emit)
	}
	return results
}

// divZeroTraceID is the literal-zero divisor (`a / 0`, `a % 0`).
const divZeroTraceID = "onpn7zgb"

// divZeroNarrowTraceID is the literal divisor that only BECOMES zero after the
// operation's narrow type narrows it (`byte_val % 256`), see
// narrowDivisorTruncatedToZero.
const divZeroNarrowTraceID = "q7k2nzr4"

// narrowDivisorTruncatedToZero reports whether this `/` or `%` divides by a
// literal that is non-zero but truncates to 0 in the operation's own type.
//
// nolang takes an integer arithmetic result's type from its LEFT operand, and
// the right operand is coerced to that type. So `b % 256` with `b byte` computes
// `byte % (256 as byte)` = `b % 0`: the literal 256 does not fit in 8 bits, the
// coercion keeps the low 8 bits (0), and the divisor becomes a constant zero —
// which the runtime guard reports once per execution and then forces the result
// to 0.
//
// 實測（把本規則臨時關掉後跑 probe，2026-11-04）：`i byte = 5; i = (i + 1) % 256`
// 在執行期印出 "integer division or remainder by zero (the divisor is 0; result
// forced to 0)"，且 `i` 得 0 —— 是既成事實，不是推論。左運算元是 i64 時
// （`j = 0` 這種未標註 let 推成 i64）就完全正常，所以 `src/std/crypto/rc4.no`
// line 36/62/65 的 `% 256` 無事，而 line 95 原本的 `(s[i] + s[j]) % 256`
// （兩者都是 `?byte`）正是這個坑，金鑰流全錯、KAT 掛掉。
//
// Returns the literal value and the left operand's type spelling for the
// message. Conservative: an unknown type, a float/char/wide integer, or a
// non-literal divisor all answer ok=false, so nothing is reported on a guess.
func narrowDivisorTruncatedToZero(view *THIRView, x *parser.InfixExpression) (lit int64, raw string, ok bool) {
	if view == nil || x == nil {
		return 0, "", false
	}
	v, isLit := literalIntValue(x.Right)
	if !isLit || v == 0 {
		return 0, "", false // a literal 0 is already reported by divZeroTraceID
	}
	// 便宜閘門：最窄的整數型別是 8 位（byte / u8 / i8，見 ty/parse.go 的
	// intTable），故「截斷成 0」的字面量必然是 256 的倍數。先過這一關再碰
	// 型別表 —— TypeRefOf 的第三檔是**惰性全樹收集**，不能對每個 / 與 %
	// 都付一次代價（與 isFloatArithOperand 同一個消費紀律）。
	if v%256 != 0 {
		return 0, "", false
	}
	t := view.TypeRefOf(x.Left)
	if t == nil {
		return 0, "", false
	}
	// `?byte % 256` unwraps to its payload before the arithmetic (the option's
	// payload is what the operator sees in MIR).
	for i := 0; t.Kind == ty.Option && t.Elem != nil && i < 4; i++ {
		t = t.Elem
	}
	// 具名別名（`blk byte`）走 Canonical 才問得出位寬；報告仍用原名拼寫，
	// 使用者看到的才是自己寫的那個型別。
	shown := t
	ct := t.Canonical()
	if ct == nil || ct.Kind != ty.Int || ct.Bits <= 0 || ct.Bits >= 64 {
		return 0, "", false
	}
	if uint64(v)&((uint64(1)<<uint(ct.Bits))-1) != 0 {
		return 0, "", false // the literal survives the narrowing
	}
	return v, shown.Raw(), true
}

// literalIntValue returns the value of an integer literal, including a
// sign-prefixed one (`256`, `-256`). Non-literals answer ok=false.
func literalIntValue(e parser.Expression) (int64, bool) {
	switch v := e.(type) {
	case *parser.IntegerLiteral:
		return v.Value, true
	case *parser.PrefixExpression:
		if v.Operator == "-" {
			if n, ok := literalIntValue(v.Right); ok {
				return -n, true
			}
		}
	case *parser.GroupedExpression:
		return literalIntValue(v.Expression)
	}
	return 0, false
}

// isFloatArithOperand 報告運算元是否確定為浮點型別（f32 / f64 / float 家族）。
//
// 用途：DivByZero 的**型別確認精化**——除數是整數字面 0、但被除數是浮點時，
// 該除法走 LLVM fdiv（IEEE-754 定義：x/0.0 = ±inf，非 UB），不該報 div-by-zero。
// Nolang 允許 `f64 / 0` 混合運算（0 提升為 0.0），故此場景是真實誤報（摸底：
// float-div-int-zero / float-mod-int-zero 先前均誤報）。
//
// 判據走 THIRView.TypeOf（6C-optional 第二步的表達式級型別表）：被除數是
// Identifier / Call 等表達式節點，宣告檔（Inferred / Node.Type）答不出，只有
// 表達式表能答 —— 這正是本表的第一個生產消費方。
//
// 保守口徑：view 為 nil 或型別未知（回 ""）時返回 false → 維持舊版「一律報」
// 行為，不放過任何真 UB。只有「確定為浮點」才跳過。
func isFloatArithOperand(view *THIRView, e parser.Expression) bool {
	if view == nil || e == nil {
		return false
	}
	switch view.TypeOf(e) {
	case "f32", "f64", "float", "float.float", "number.float", "f32.float", "f64.float":
		return true
	}
	return false
}

// divZeroEmit is the sink both divisors walkers report through: the two rules
// (literal 0 / literal narrowed to 0) carry different messages and trace IDs.
type divZeroEmit func(file string, line, col int, msg, traceID string)

// walkStmtDivByZero 遞迴走訪陳述，對每個表達式呼叫 walkExprDivByZero。
// file 由頂層逐層傳入（同 walkStmtForOverflow 的歸因邏輯），故不取節點自身 SourceFile。
func walkStmtDivByZero(view *THIRView, sem *parser.SemanticContext, stmt parser.Statement, file string, emit divZeroEmit) {
	if stmt == nil {
		return
	}
	if f := sem.SourceFileOf(stmt); f != "" {
		file = f
	}
	switch s := stmt.(type) {
	case *parser.FunctionDefinition:
		if s.Body != nil {
			for _, b := range s.Body.Statements {
				walkStmtDivByZero(view, sem, b, file, emit)
			}
		}
	case *parser.LetStatement:
		walkExprDivByZero(view, sem, s.Value, file, emit)
	case *parser.ReturnStatement:
		walkExprDivByZero(view, sem, s.ReturnValue, file, emit)
	case *parser.ExpressionStatement:
		walkExprDivByZero(view, sem, s.Expression, file, emit)
	case *parser.MultiAssignStatement:
		walkExprDivByZero(view, sem, s.Value, file, emit)
	case *parser.UnwrapAssignStatement:
		walkExprDivByZero(view, sem, s.Value, file, emit)
	case *parser.ForStatement:
		walkExprDivByZero(view, sem, s.Condition, file, emit)
		if s.Init != nil {
			walkStmtDivByZero(view, sem, s.Init, file, emit)
		}
		if s.Update != nil {
			walkStmtDivByZero(view, sem, s.Update, file, emit)
		}
		if s.Body != nil {
			for _, b := range s.Body.Statements {
				walkStmtDivByZero(view, sem, b, file, emit)
			}
		}
	case *parser.BlockStatement:
		for _, b := range s.Statements {
			walkStmtDivByZero(view, sem, b, file, emit)
		}
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		for _, b := range blockMatchChildStatements(s) {
			walkStmtDivByZero(view, sem, b, file, emit)
		}
	}
}

// walkExprDivByZero 遞迴走訪表達式；對 / 與 % 且右運算元為整數字面量 0 的節點報錯。
// 6C-optional 第三批型別精化：被除數確定為浮點時跳過（fdiv 非 UB），見 isFloatArithOperand。
func walkExprDivByZero(view *THIRView, sem *parser.SemanticContext, e parser.Expression, file string, emit divZeroEmit) {
	if e == nil {
		return
	}
	switch x := e.(type) {
	case *parser.InfixExpression:
		if x.Operator == "/" || x.Operator == "%" {
			// 兩處 i18n.T 的 ID 都寫**字串字面量**：msgscan（catalog 新鮮度
			// 門禁）要求 message ID 是字面量，用 const 會被判成 "must be a
			// string literal"。字面量與下面兩個 const 同值，改一處必改兩處。
			if isLiteralZeroDivisor(x.Right) && !isFloatArithOperand(view, x.Left) {
				emit(file, x.Token.Line, x.Token.Column,
					i18n.T("onpn7zgb", "the divisor of an integer division or modulo is the literal constant 0, which is undefined behaviour in LLVM (sdiv/srem by zero) and produces unpredictable results. Add a runtime zero check, or have the function return the failure as an option."),
					divZeroTraceID)
			} else if lit, raw, ok := narrowDivisorTruncatedToZero(view, x); ok {
				emit(file, x.Token.Line, x.Token.Column,
					i18n.T("q7k2nzr4", "the divisor %d does not fit in %s, the narrow type this integer division or modulo inherits from its LEFT operand, so the literal is truncated to 0 and the operation always divides by zero (the result is forced to 0). Widen the operands to i64 first (e.g. `av i64 = arr[i]`) and divide in i64, or drop the operation if the value is already in range.", lit, raw),
					divZeroNarrowTraceID)
			}
		}
		walkExprDivByZero(view, sem, x.Left, file, emit)
		walkExprDivByZero(view, sem, x.Right, file, emit)
	case *parser.PrefixExpression:
		walkExprDivByZero(view, sem, x.Right, file, emit)
	case *parser.GroupedExpression:
		walkExprDivByZero(view, sem, x.Expression, file, emit)
	case *parser.CallExpression:
		walkExprDivByZero(view, sem, x.Function, file, emit)
		for _, a := range x.Arguments {
			walkExprDivByZero(view, sem, a, file, emit)
		}
	case *parser.SurfaceMatch:
		// S1：糖形態 match。對應 IfExpression 分支：只走各臂 Condition /
		// MultiValuePatterns / Body（不校 Matched，與降糖 IfExpression 不校
		// MatchedExpr 一致）。
		for i := range x.Arms {
			arm := &x.Arms[i]
			if arm.Condition != nil {
				walkExprDivByZero(view, sem, arm.Condition, file, emit)
			}
			for _, vp := range arm.MultiValuePatterns {
				if vp != nil {
					walkExprDivByZero(view, sem, vp, file, emit)
				}
			}
			if arm.Body != nil {
				for _, st := range arm.Body.Statements {
					walkStmtDivByZero(view, sem, st, file, emit)
				}
			}
		}
	case *parser.IfExpression:
		walkExprDivByZero(view, sem, x.Condition, file, emit)
		if x.Consequence != nil {
			for _, st := range x.Consequence.Statements {
				walkStmtDivByZero(view, sem, st, file, emit)
			}
		}
		if x.Alternative != nil {
			for _, st := range x.Alternative.Statements {
				walkStmtDivByZero(view, sem, st, file, emit)
			}
		}
	case *parser.IndexExpression:
		walkExprDivByZero(view, sem, x.Index, file, emit)
	case *parser.AssignExpression:
		walkExprDivByZero(view, sem, x.Left, file, emit)
		walkExprDivByZero(view, sem, x.Value, file, emit)
	case *parser.ArrayLiteral:
		for _, el := range x.Elements {
			walkExprDivByZero(view, sem, el, file, emit)
		}
	}
}

// isLiteralZeroDivisor 報告除數表達式是否為整數字面量 0（或前置負號包住的 0）。
// 浮點字面量 0.0 不算（IEEE-754 定義除法為 inf/nan，非 UB）。
func isLiteralZeroDivisor(e parser.Expression) bool {
	switch v := e.(type) {
	case *parser.IntegerLiteral:
		return v.Value == 0
	case *parser.PrefixExpression:
		if v.Operator == "-" {
			return isLiteralZeroDivisor(v.Right)
		}
	}
	return false
}

// ── Allocation size must be non-negative (compile-time) ────────────────────
//
// with-cap / with-len / with-len-cap write their cap/len operands into u32
// header fields (see mir.hdrTrunc) and read them back zero-extended. A negative
// literal therefore silently becomes a huge positive size: `with-len-cap(-1, 4)`
// used to report len=4294967295. The runtime codegen guard (emitAllocSizeGuard)
// traps on a negative value that reaches allocation, but a literal is knowable
// at compile time and must be rejected here so the mistake is caught at vet/build.
//
// This mirrors ValidateDivByZero: a surface-only AST walk (no type inference
// needed — literalIntValue folds sign-prefixed integer literals). Values that
// are only known at runtime are left to the codegen guard.
const negAllocTraceID = "negcap01"

// lenExceedsCapTraceID is the compile-time diagnostic for
// `with-len-cap(len, cap)` whose two literal sizes satisfy len > cap. The
// codegen trusts len <= cap when laying out the vec/str header; asking for a
// longer length than capacity builds an internally inconsistent buffer, so
// the mistake is rejected here alongside the negative-size check. Runtime
// values are still left to the codegen guard.
const lenExceedsCapTraceID = "lencap01"

// ValidateAllocSizeNonNegative reports invalid literal cap/len arguments to the
// allocation builtins (bare `with-cap(n)`, `with-len(n)`, `with-len-cap(len,cap)`
// and their `.with-cap` / `.with-len` / `.with-len-cap` method forms): negative
// sizes, and with-len-cap calls whose literal length exceeds literal capacity.
func ValidateAllocSizeNonNegative(program *parser.Program) []ValidateResult {
	if program == nil {
		return nil
	}
	var results []ValidateResult
	emit := func(file string, line, col int, msg, traceID string) {
		results = append(results, ValidateResult{
			File: file, Line: line, Column: col, Message: msg, TraceID: traceID,
		})
	}
	for _, stmt := range program.Statements {
		walkStmtAllocSize(semanticContextOf(program), stmt, "", emit)
	}
	return results
}

// semanticContextOf returns the program's semantic context (may be nil; the
// walkers treat a nil sem as "no per-node file override").
func semanticContextOf(program *parser.Program) *parser.SemanticContext {
	if program == nil {
		return nil
	}
	return program.Sem
}

type allocSizeEmit func(file string, line, col int, msg, traceID string)

// allocSizeLeafName returns the bare leaf of a call's callee for both an
// identifier (`with-len-cap`) and a dot expression (`x.with-len-cap`).
func allocSizeLeafName(fn parser.Expression) string {
	switch f := fn.(type) {
	case *parser.Identifier:
		return f.Value
	case *parser.DotExpression:
		return f.Property
	}
	return ""
}

// checkAllocSizeArgs checks the positions that are sizes for a given callee.
func checkAllocSizeArgs(fn parser.Expression, args []parser.Expression, file string, tok lexer.Token, emit allocSizeEmit) {
	leaf := allocSizeLeafName(fn)
	var positions []int
	var label string
	switch leaf {
	case "with-cap":
		positions, label = []int{0}, "capacity"
	case "with-len":
		positions, label = []int{0}, "length"
	case "with-len-cap":
		positions, label = []int{0, 1}, "length and capacity"
	default:
		return
	}
	for _, pos := range positions {
		if pos >= len(args) {
			continue
		}
		if v, ok := literalIntValue(args[pos]); ok && v < 0 {
			emit(file, tok.Line, tok.Column,
				i18n.T("negcap01", "the %s argument of %s is the negative literal %d; capacity and length must be non-negative (a negative value is stored into an unsigned size field and becomes a huge positive size)", label, leaf, v),
				negAllocTraceID)
		}
	}
	// with-len-cap(len, cap): both sizes must be literals to know the relation
	// at compile time — a runtime value is left to the codegen guard. A negative
	// operand was already reported above, so skip it here to avoid piling a
	// second diagnostic on the same call (e.g. with-len-cap(-1, -2) stays 2).
	if leaf == "with-len-cap" && len(args) >= 2 {
		if length, okL := literalIntValue(args[0]); okL && length >= 0 {
			if capacity, okC := literalIntValue(args[1]); okC && capacity >= 0 && length > capacity {
				emit(file, tok.Line, tok.Column,
					i18n.T("lencap01", "the length literal %d exceeds the capacity literal %d in %s; length must not be greater than capacity", length, capacity, leaf),
					lenExceedsCapTraceID)
			}
		}
	}
}

func walkStmtAllocSize(sem *parser.SemanticContext, stmt parser.Statement, file string, emit allocSizeEmit) {
	if stmt == nil {
		return
	}
	if sem != nil {
		if f := sem.SourceFileOf(stmt); f != "" {
			file = f
		}
	}
	switch s := stmt.(type) {
	case *parser.FunctionDefinition:
		if s.Body != nil {
			for _, b := range s.Body.Statements {
				walkStmtAllocSize(sem, b, file, emit)
			}
		}
	case *parser.LetStatement:
		walkExprAllocSize(sem, s.Value, file, emit)
	case *parser.ReturnStatement:
		walkExprAllocSize(sem, s.ReturnValue, file, emit)
	case *parser.ExpressionStatement:
		walkExprAllocSize(sem, s.Expression, file, emit)
	case *parser.MultiAssignStatement:
		walkExprAllocSize(sem, s.Value, file, emit)
	case *parser.UnwrapAssignStatement:
		walkExprAllocSize(sem, s.Value, file, emit)
	case *parser.ForStatement:
		walkExprAllocSize(sem, s.Condition, file, emit)
		walkStmtAllocSize(sem, s.Init, file, emit)
		walkStmtAllocSize(sem, s.Update, file, emit)
		if s.Body != nil {
			for _, b := range s.Body.Statements {
				walkStmtAllocSize(sem, b, file, emit)
			}
		}
	case *parser.BlockStatement:
		for _, b := range s.Statements {
			walkStmtAllocSize(sem, b, file, emit)
		}
	case *parser.BlockMatchStatement:
		for _, b := range blockMatchChildStatements(s) {
			walkStmtAllocSize(sem, b, file, emit)
		}
	}
}

func walkExprAllocSize(sem *parser.SemanticContext, e parser.Expression, file string, emit allocSizeEmit) {
	if e == nil {
		return
	}
	switch x := e.(type) {
	case *parser.CallExpression:
		checkAllocSizeArgs(x.Function, x.Arguments, file, x.Token, emit)
		walkExprAllocSize(sem, x.Function, file, emit)
		for _, a := range x.Arguments {
			walkExprAllocSize(sem, a, file, emit)
		}
	case *parser.DotExpression:
		walkExprAllocSize(sem, x.Receiver, file, emit)
	case *parser.InfixExpression:
		walkExprAllocSize(sem, x.Left, file, emit)
		walkExprAllocSize(sem, x.Right, file, emit)
	case *parser.PrefixExpression:
		walkExprAllocSize(sem, x.Right, file, emit)
	case *parser.GroupedExpression:
		walkExprAllocSize(sem, x.Expression, file, emit)
	case *parser.SurfaceMatch:
		for i := range x.Arms {
			arm := &x.Arms[i]
			walkExprAllocSize(sem, arm.Condition, file, emit)
			for _, vp := range arm.MultiValuePatterns {
				walkExprAllocSize(sem, vp, file, emit)
			}
			if arm.Body != nil {
				for _, st := range arm.Body.Statements {
					walkStmtAllocSize(sem, st, file, emit)
				}
			}
		}
	case *parser.IfExpression:
		walkExprAllocSize(sem, x.Condition, file, emit)
		if x.Consequence != nil {
			for _, st := range x.Consequence.Statements {
				walkStmtAllocSize(sem, st, file, emit)
			}
		}
		if x.Alternative != nil {
			for _, st := range x.Alternative.Statements {
				walkStmtAllocSize(sem, st, file, emit)
			}
		}
	case *parser.IndexExpression:
		walkExprAllocSize(sem, x.Index, file, emit)
	case *parser.AssignExpression:
		walkExprAllocSize(sem, x.Left, file, emit)
		walkExprAllocSize(sem, x.Value, file, emit)
	case *parser.ArrayLiteral:
		for _, el := range x.Elements {
			walkExprAllocSize(sem, el, file, emit)
		}
	}
}

// ─────────────────────────────────────────────────────────────
// 未處理的溢出 option（編譯硬錯誤）
//
// 背景：未標註 #{overflow=...} 的整數運算（+ - * /，有號/無號）在溢出時預設回傳
// option<int>（永不 panic）。這個 option 若不被處理，就會「沉默泄漏」：變數被推斷為
// option 但程式其實把它當普通 int 用，運行期語意漂移（且 codegen 的 option 是
// {tag,data} 結構，直接當 int 解引用會錯）。本規則在編譯期攔截這種「產生 option 卻
// 沒處理」的寫法，迫使程式設計師顯式二選一：
//   1. 加 #{overflow=wrap|clamp0|min|max|saturate} 註解 → 回普通 int；
//   2. 用 `x ?= a + b` 上拋（錯誤傳給呼叫者），或 match 解構，或顯式宣告 `x ?i64 = ...`。
//
// 與 overflowModeFromNode（codegen）保持一致：一個陳述的溢出模式若被 codegen 視為
// 「已標註」（wrap 等），本規則即視為「已處理」；反之預設 option 模式即視為「未處理」。
// 這保證檢查與實際 codegen 語意嚴格一致，不會誤報已正確標註的程式。

const unhandledOverflowTraceID = "ovfhndld"

// stmtOverflowAnnotated 報告陳述是否已被 #{overflow=...} 註解處理（與 codegen 的
// overflowModeFromNode 判定一致）：函式級註解不再視為作用域，故只看陳述自身。
// 同時查詢 Annotations（ResolveProgram 後）與 RawAnnotations（解析期），因為某些
// 校驗路徑（單檔 / 依賴模組 vet）只設定了 RawAnnotations 而未執行 ResolveProgram，
// 若只查 Annotations 會漏掉合法的 #{overflow} 註解，誤報未處理的溢出 option。
func stmtOverflowAnnotated(sem *parser.SemanticContext, stmt parser.Statement) bool {
	hasOverflow := func(entries []*parser.AnnotationEntry) bool {
		for _, e := range entries {
			if e != nil && e.Key == "overflow" {
				return true
			}
		}
		return false
	}
	if sem != nil {
		if hasOverflow(sem.AnnotationsOf(stmt)) || hasOverflow(sem.RawAnnotationsOf(stmt)) {
			return true
		}
	}
	switch s := stmt.(type) {
	case *parser.ForStatement:
		return s.OverflowMode != ""
	case *parser.ExpressionStatement:
		return s.OverflowMode != ""
	case *parser.LetStatement:
		return s.OverflowMode != ""
	case *parser.ReturnStatement:
		return s.OverflowMode != ""
	case *parser.MultiAssignStatement:
		return s.OverflowMode != ""
	case *parser.UnwrapAssignStatement:
		// `v ?= a + b` 的 overflow 註解記在節點欄位（parser.setStmtOverflowMode）。
		return s.OverflowMode != ""
	}
	return false
}

// isIntType 報告型別名是否屬整數家族（有號 / 無號 / byte）。這些型別的 + - * / 在
// 溢出時預設回傳 option<int>；非整數（str / char / bool / f64 / ptr / fn 等）的
// 同名運算子（如 str 的 `-` 是字串拼接）不回傳 option，不應被本規則提示。
func isIntType(t string) bool {
	switch t {
	case "i8", "i16", "i32", "i64", "i128",
		"u8", "u16", "u32", "u64", "byte", "int":
		return true
	}
	return false
}

// isDirectOverflowValue 報告表達式 v 的「結果本質」是否是一個未標註的整數溢出運算
// （+ - * /，運算元皆為整數）。即：v 去掉分組/括號包裹後，頂層是這類 InfixExpression，
// 且左右運算元經型別推斷皆為整數。若任一運算元確定為非整數（如 str 的 `-` 是字串
// 拼接），則回傳 false——那些語境下不會產生 option，誤報會污染 str.no / txt.no 等。
// varTypes 為當前函式作用域內「具型別標註的區域變數 / 參數」對照表；selfType 為方法
// 的接收者型別（用於 self.x 成員型別推斷）。兩者皆可能為空（未知變數保守視為整數）。
func isDirectOverflowValue(v parser.Expression, varTypes map[string]string, selfType string) bool {
	if v == nil {
		return false
	}
	if g, ok := v.(*parser.GroupedExpression); ok {
		return isDirectOverflowValue(g.Expression, varTypes, selfType)
	}
	inf, ok := v.(*parser.InfixExpression)
	if !ok {
		return false
	}
	if !overflowArithOps[inf.Operator] {
		return false
	}
	// 運算元必須都是整數（含未知型別，保守視為整數）；任一確定非整數則跳過。
	if !isIntExpr(inf.Left, varTypes, selfType) || !isIntExpr(inf.Right, varTypes, selfType) {
		return false
	}
	// 無號除法永不溢出：僅有號（含未知型別）一側才提示。
	if inf.Operator == "/" {
		lk := operandIntKind(inf.Left, varTypes)
		rk := operandIntKind(inf.Right, varTypes)
		if lk != "signed" && rk != "signed" {
			return false
		}
	}
	// i128 因 %option 無法容納，codegen 退化為回繞（普通 int），不產生 option。
	if inferExprType(inf.Left, varTypes, nil, selfType) == "i128" ||
		inferExprType(inf.Right, varTypes, nil, selfType) == "i128" {
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// D1 嚴格模式（2026-10-14）：綁定目標上的 plain 型別標註不是「把 option 拉回 plain」
// 的開關，而是把 err 分支靜默丟掉的隱含解包。
//
// 使用者明確要求：`k i64 = i + 1 #{overflow=wrap}` 必須是**錯誤**。理由是按設計
// 有號整數 `+ - * / %` 的結果恆為 `?T`，`#{overflow=...}` 註解只改變「失敗時怎麼
// 取值」（wrap／clamp0），**不改變結果型別**（見 parser/lowering.go
// inferOptionArith 的 D1 段）。因此帶不帶註解，只要**標註寫在收到算術的那一行**
// 就是同一件事：
//
//	k i64 = a + b                 ; 未標註
//	k i64 = a + b #{overflow=wrap}  ; 已標註
//
// 2026-11-08 收緊：**已存在的 plain 變數**（含結果參數）也必須拒絕。原本
// `x i64 = 0; x = a + b` 之類「標註寫在別行」的形狀靠 lowering 的
// captureTargetAllowsOption 否決 option 合成，被當成自洽的 plain 放行；那是實作
// 妥協而非語言語意（`#{}` 註解只改溢位取值，不改結果型別），如今同樣是硬錯誤：
//
//	k = a + b                     ; 無標註的新綁定 → lowering 就地合成 ?T，合法
//	x i64 = 0; x = a + b          ; plain 重指派 → ERROR（改用兩段式 match／`?=`）
//	f = (r i64) (r = a + b)       ; 結果參數重綁定 → ERROR
//
// 實作方式不是另立一條診斷，而是把「右值本質」升格為 `?T`，讓下方既有的
// 15w45dqk / 1mf3x79l 判定自然開火 —— 訊息、trace、硬錯誤分級全部沿用既有管道。
// ---------------------------------------------------------------------------

// ovfOptionArithRootOps 是「統一 option 規則」在**根運算子**位置涵蓋的整數算術，
// 與 parser/lowering.go isOptionArithOperator 逐字一致（含 %）。
//
// 刻意與本檔 lint 用的 overflowArithOps（只有 + - * /）不同：那張表服務 HINT，
// 報多無害（% 在 std 有上千條未標註站點）；本規則會**拒絕**程式，必須與 lowering
// 真正合成 `?T` 的條件對齊，否則會出現「vet 說非法、build 卻接受」的漂移。
// 實測釘死：`m = a % b` 之後 `q i64 = m` 確實觸發 15w45dqk，即 m 是 ?i64。
var ovfOptionArithRootOps = map[string]bool{
	"+": true, "-": true, "*": true, "/": true, "%": true,
}

// signedIntPayloadName 正規化一個「靜態可知的有號整數型別名」，mirror
// parser/lowering.go lowerSignedIntName：去指標前綴、去模組限定名，只接受
// int/i8/i16/i32/i64。
//
// i128 刻意排除：%option 容納不下 128-bit payload，codegen 對其退化為回繞
// （plain int），不產生 option。
func signedIntPayloadName(t string) (string, bool) {
	t = strings.TrimSpace(t)
	if t == "" || ty.IsOptionRaw(t) || ty.IsViewRaw(t) {
		return "", false
	}
	for strings.HasPrefix(t, "*") {
		t = strings.TrimSpace(t[1:])
	}
	if i := strings.LastIndex(t, "."); i >= 0 {
		t = t[i+1:]
	}
	switch t {
	case "int", "i8", "i16", "i32", "i64":
		return t, true
	}
	return "", false
}

// ovfOptionArithOperandType 回傳運算元的靜態有號整數型別；型別未知或非有號整數
// 回 ok=false。
//
// 🔴 與 HINT 路徑的 isIntExpr／operandIntKind（未知型別保守視為整數）**刻意不同**：
// 那兩條寧可多報，本路徑用於產生 ERROR，必須向「寬鬆」方向失敗 —— 一個解析不出
// 型別的運算元（跨模組呼叫結果、泛型參數、新類型別名）會讓整條表達式不合格，
// 於是**不報**。漏報一條明文型別的最壞結果是維持現狀（靜默），誤報一條的最壞
// 結果是讓原本能編譯的程式失敗。
func ovfOptionArithOperandType(e parser.Expression, varTypes map[string]string, selfType string) (string, bool) {
	switch x := e.(type) {
	case *parser.GroupedExpression:
		return ovfOptionArithOperandType(x.Expression, varTypes, selfType)
	case *parser.IntegerLiteral:
		return "i64", true
	case *parser.PrefixExpression:
		// 一元負號修飾的整數字面量（-1）
		if x.Operator == "-" {
			if _, ok := x.Right.(*parser.IntegerLiteral); ok {
				return "i64", true
			}
		}
		return "", false
	case *parser.Identifier:
		// parser 把裸 `.`（隱式 self）脫糖為 Token.Type==DOT、Value=="self" 的
		// Identifier；顯式寫的 `self` 也走這支。
		if x.Value == "self" || x.Value == "." {
			if selfType == "" {
				return "", false
			}
			return signedIntPayloadName(selfType)
		}
		return signedIntPayloadName(varTypes[x.Value])
	case *parser.DotExpression:
		// 欄位讀取運算元（`b.n + 1`）：型別由 validationStructFields 決定，
		// 與 Identifier 運算元同口徑。少了這支，ovfOptionArithPayloadType
		// 對欄位算術一律回 "" ⇒ `b.n = b.n + 1` 的 option→plain 靜默拆包
		// 抓不到（使用者 2026-11-09 點名）。查不到型別時
		// signedIntPayloadName 回 ok=false，維持向寬鬆方向失敗。
		return signedIntPayloadName(inferExprType(x, varTypes, nil, selfType))
	case *parser.InfixExpression:
		// 巢狀算術運算元（`a + b * c` 的右運算元 `b * c`）：遞迴取兩側較寬者。
		if !ovfOptionArithRootOps[x.Operator] {
			return "", false
		}
		lt, okLT := ovfOptionArithOperandType(x.Left, varTypes, selfType)
		rt, okRT := ovfOptionArithOperandType(x.Right, varTypes, selfType)
		if !okLT || !okRT {
			return "", false
		}
		if len(rt) > len(lt) {
			return rt, true
		}
		return lt, true
	}
	return "", false
}

// ovfOptionArithPayloadType 回傳「根為 + - * / % 且兩運算元皆為靜態有號整數」的
// 算術式的 option payload 型別（如 "i64"）；否則回 ""。
//
// 這個判斷與 lowering 決定「`x = a + b` 是否合成 ?T」的條件**完全相同**
// （inferOptionArith → signedIntOperandType → isOptionArithOperator），因此它
// 回答的是唯一有意義的問題：這個右值在統一 option 規則下**本來就是** option，
// 與是否帶 `#{overflow=...}` 註解無關。
func ovfOptionArithPayloadType(v parser.Expression, varTypes map[string]string, selfType string) string {
	if g, ok := v.(*parser.GroupedExpression); ok {
		return ovfOptionArithPayloadType(g.Expression, varTypes, selfType)
	}
	inf, ok := v.(*parser.InfixExpression)
	if !ok || !ovfOptionArithRootOps[inf.Operator] {
		return ""
	}
	lt, okLT := ovfOptionArithOperandType(inf.Left, varTypes, selfType)
	if !okLT {
		return ""
	}
	rt, okRT := ovfOptionArithOperandType(inf.Right, varTypes, selfType)
	if !okRT {
		return ""
	}
	if len(rt) > len(lt) {
		return rt
	}
	return lt
}

// placeWriteMayDropOverflow 判斷 place-match 臂內 `it = v` 的 v 是否會在寫回
// plain 槽位時丟掉溢位 err。
//
// 第一優先交給 ovfOptionArithPayloadType（靜態型別可見時最精確）。但它要求
// 兩個運算元都能從 varTypes 推出有號整數型別；實務上「值位 match 解包出來的
// 變數」（如 bzip2 的 `slot-at = tmp-base[l]: { ok -> it ... }`）在 checker 的
// varTypes 裡沒有紀錄，精確判定會回空而漏報 —— 偏偏那正是使用者點名的形狀。
//
// 因此補一條保守語法兜底：根運算子是 + - * / %、不是純字面量算術、
// 且算術樹裡不是「每個可辨識的非常數葉子都是 byte/char」（byte/char 算術不受
// option 管轄）時，一律視為 ?i64 並要求作者顯式消費。查不到型別的葉子按
// 預設整數 i64 處理 —— 寧可要求一行 `?=`，不可再靜默回繞。
func placeWriteMayDropOverflow(v parser.Expression, varTypes map[string]string, selfType string) (string, bool) {
	if p := ovfOptionArithPayloadType(v, varTypes, selfType); p != "" {
		return p, true
	}
	root := v
	for {
		g, ok := root.(*parser.GroupedExpression)
		if !ok {
			break
		}
		root = g.Expression
	}
	inf, ok := root.(*parser.InfixExpression)
	if !ok || !ovfOptionArithRootOps[inf.Operator] || isPureLiteralArith(v) {
		return "", false
	}
	// `-` 同時是字串串接運算子：`name - ': ' - value` 這類 place-match
	// 直寫（src/std/net/http.no 的 add-header）不是整數算術，不可誤報。
	if t := inferExprType(root, varTypes, nil, selfType); t != "" {
		if plain := stripModulePrefix(ty.StripOptionRaw(t)); !isIntType(plain) {
			return "", false
		}
	}
	allByte := true
	seen := false
	sawString := false
	var scan func(parser.Expression)
	scan = func(e parser.Expression) {
		switch x := e.(type) {
		case *parser.GroupedExpression:
			scan(x.Expression)
		case *parser.InfixExpression:
			scan(x.Left)
			scan(x.Right)
		case *parser.Identifier:
			seen = true
			t := varTypes[x.Value]
			if t != "byte" && t != "char" {
				allByte = false
			}
		case *parser.StringLiteral:
			// `it + '!'`、`name - ': ' - value` 是字串串接，不是整數算術。
			sawString = true
		case *parser.IntegerLiteral, *parser.FloatLiteral, *parser.BooleanLiteral:
			// 常數葉子既不提供 byte 證據，也不推翻 byte 判定。
		default:
			seen = true
			allByte = false
		}
	}
	scan(v)
	if sawString {
		return "", false
	}
	if !seen || !allByte {
		return "i64", true
	}
	return "", false
}

// isPureLiteralArith 回報一棵算術樹是否「葉子全是字面量」，與 parser/lowering.go
// 的 infixAllLiterals 逐字同構（那正是 rhsDefinitelyNonOption 用來拒絕 `?=` 的判據）。
//
// 純字面算術是編譯期常量，comptime 會折成單一 plain 字面量，運行期根本沒有
// option tag 可丟，因而不構成「option 當值傳遞」的隱含解包。若把它誤報成 `?T`，
// `no fmt --fix=unwrap` 會改寫成 `x ?= 0 - 1`，反而撞上 5l952ztl
// 「`?=` RHS 不是 option」——一個由誤報製造出來的非法修復。
func isPureLiteralArith(e parser.Expression) bool {
	switch v := e.(type) {
	case *parser.IntegerLiteral, *parser.FloatLiteral, *parser.StringLiteral,
		*parser.BooleanLiteral:
		return true
	case *parser.GroupedExpression:
		return isPureLiteralArith(v.Expression)
	case *parser.InfixExpression:
		return isPureLiteralArith(v.Left) && isPureLiteralArith(v.Right)
	}
	return false
}

// upgradeOptionArithTargetType 實作 D1 嚴格模式：當**本 let 帶著使用者親手寫下的
// plain 整數標註**、而右值本質是 option 算術時，回傳升格後的推斷型別 `?T`，
// 交由下方既有的 15w45dqk 判定開火（硬錯誤、訊息、trace 全部沿用既有管道）。
//
// 🔴 本函式只服務「標註就在這一行」的形狀；「標註在**前一行**、這行只是重指派」
// 與「結果參數重綁定」由 validateStmtTypes 後段的「已存在 plain 變數」分支處理
// （見 2026-11-08 收緊說明）。兩者合起來才構成完整的 D1，缺一不可：
//
//	k i64 = a + b            ; 本行明文標註 → 本函式升格 → ERROR
//	x i64 = 0; x = a + b     ; 前一行標註 → validateStmtTypes 升格 → ERROR
//	f = (r i64) { r = a + b } ; 結果參數   → validateStmtTypes 升格 → ERROR
//	k = a + b                ; 新綁定、本行無標註 → lowering 合成 `?T`
//	                          ; → 合法（k 就是 option，未消費由 optunuse 管）
//
// 後三者過去被當成「自洽 plain」放行，理由是 lowering 的 captureTargetAllowsOption
// 以「已存在變數不改型別」否決 option 合成；那是實作品面的妥協，不是語言語意，
// 2026-11-08 起已由使用者裁定撤銷。
//
// 已知會開火的形狀皆由呼叫端保證：
//   - explicitPlain == false（無標註／推斷標註）→ 不升格；
//   - targetType 已帶 `?`／`&`（目標本來就是 option／借用）→ 不升格；
//   - targetType 非整數家族 → 不升格（那類錯由別的規則負責）。
func upgradeOptionArithTargetType(explicitPlain bool, value parser.Expression, targetType string, varTypes map[string]string, selfType string) string {
	if !explicitPlain || value == nil || targetType == "" {
		return ""
	}
	if ty.IsOptionRaw(targetType) || ty.IsViewRaw(targetType) {
		return ""
	}
	// 目標必須是整數家族（有號／無號／byte）——option payload 落在整數上，
	// 對非整數目標升格只會產生意義含混的訊息（那類錯由別的規則負責）。
	if !isIntType(stripModulePrefix(targetType)) {
		return ""
	}
	if p := ovfOptionArithPayloadType(value, varTypes, selfType); p != "" {
		return "?" + p
	}
	return ""
}

// optionResultOfCallTarget 是 upgradeOptionArithTargetType 的**呼叫版**：當右值是
// 一個「可靜態判定回傳 option」的方法／模組限定呼叫時，回傳該 option 型別 `?T`，
// 交由既有的 15w45dqk 拒絕（訊息／trace／severity 全部沿用既有管道，與算術那一支
// 完全同構）。
//
// 呼叫端有兩處：本行明文 plain 標註（D1 原本的形狀），以及 validateStmtTypes 後段
// 的「已存在 plain 變數」重指派／結果參數（2026-11-08 收緊）。本函式只回答「右值
// 是不是 option」，不摻雜目標形狀的判斷。
//
// 為什麼需要這一支：`str.byte` / `txt.byte` 的回傳型別在 2026-10-21 改成 `?byte`
// （越界回 nil）之後，`b i64 = s.byte(j)` 會走到 MIR 的靜默拆包——option 的 payload
// 被讀出來存進 plain 變數，tag 直接丟棄，越界時拿到的是 0 而不是錯誤。算術路徑早有
// 對稱規則（D1 嚴格模式），呼叫路徑原本沒有：`inferExprType` 只查本 program 的
// funcTypes + Go builtin 表，而 std 簽名表（引數檢查 6fgg3htw／stdargtyp 早就查了）
// 從不參與回傳型別推斷，於是單檔 vet 下 `s.byte(j)` 推斷為 ""（未知）→ 整條型別比對
// 被 `inferredType != ""` 守衛跳過 → 一句話都不說。
//
// 🔴 邊界（與 arithmetic 那一支對齊的「寧可漏報、不可誤報」原則）：
//   - 只處理 **CallExpression + DotExpression 接收者**（`recv.method(...)` 與
//     模組限定的 `mod.fn(...)`）；
//   - 目標必須是 plain（`?T` / `&T` 由 optionTypesCompatible / 借用規則管）——
//     呼叫端負責擋，這裡只回答「右值是不是 option」；
//   - 接收者型別推斷不出來就回 ""（寧可漏報，不可誤報）；
//   - 結果仍帶型別變數的泛型方法（`?v`）由 stdMethodOptionResult 擋掉。
//
// bareOptionCtorPayload reports whether expr is a bare `ok(...)` / `err(...)`
// constructor call and returns the inner type of the option it builds, for use
// in diagnostics only.
//
// Why this is needed: inferExprType only consults the Go builtin table, the std
// signature table and this program's funcTypes. `ok` / `err` are syntax-level
// constructors and appear in none of them, so it returns "". Both assignment
// checks (the LetStatement one and the AssignExpression one) gate their
// 15w45dqk diagnostic on `inferredType != ""`, so the whole check is skipped and
// MIR writes the option's {tag, data} pair into a plain slot — `x i64 = ok(42)`
// yields 42, `x i64 = err('m', code.io)` yields the numeric code — with no
// diagnostic at all.
//
// Only the bare names count: `io.err(...)` is the stderr writer and `mod.ok(...)`
// is a user function, so a DotExpression callee is never an option constructor.
// `err(...)` always reports "err": its payload is `err.err`, but the diagnostic
// only needs "this is an option, not a plain value". For `ok(...)` the payload is
// inferred when possible and falls back to "option".
func bareOptionCtorPayload(expr parser.Expression, varTypes map[string]string, funcTypes map[string]string, selfType string) (string, bool) {
	call, ok := expr.(*parser.CallExpression)
	if !ok || call == nil {
		return "", false
	}
	ident, ok := call.Function.(*parser.Identifier)
	if !ok || ident == nil {
		return "", false
	}
	switch ident.Value {
	case "err":
		return "err", true
	case "ok":
		if len(call.Arguments) == 1 {
			if t := inferExprType(call.Arguments[0], varTypes, funcTypes, selfType); t != "" && !ty.IsOptionRaw(t) {
				return t, true
			}
		}
		return "option", true
	}
	return "", false
}

// plainScalarTarget reports whether t is a built-in scalar or container type,
// i.e. a type that can never be a user-defined tagged enum.
//
// `ok(...)` and `err(...)` are overloaded: against a `?T` target they are the
// option constructors, but against a tagged enum that declares variants of the
// same name they are variant constructors (`p a-res = ok(5)` in
// tests/tagged-enum.no). The checker cannot cheaply recover a type → variant
// table here, so the bare-constructor rejection is restricted to targets that
// are provably not enums. A user-named type is left alone: under-reporting a
// rare `x mytype = ok(5)` is preferable to breaking every tagged enum.
func plainScalarTarget(t string) bool {
	if t == "" || ty.IsOptionRaw(t) || ty.IsViewRaw(t) {
		return false
	}
	if t == "char" || isBuiltinType(t) {
		return true
	}
	return strings.HasPrefix(t, "[")
}

func optionResultOfCallTarget(value parser.Expression, varTypes map[string]string, selfType string) string {
	call, ok := value.(*parser.CallExpression)
	if !ok || call == nil {
		return ""
	}
	// 2026-11-24 收口：原本這裡自行分流「模組限定呼叫 → stdFuncOptionResult」
	// 與「接收者方法 → stdMethodOptionResult」，現在兩條路與 builtin/本地函式
	// 一起由 resolveCalleeSig 統一查表（sigs 傳 nil，故此處仍只認 std/builtin；
	// 本地函式回傳型別由 inferExprType 的 funcTypes 路徑負責，行為不變）。
	// 鍵規則、ambiguous 跳過、泛型結果拒絕全部集中在 callee_sig.go。
	return resolveCalleeSig(call, nil, varTypes, nil, selfType).optionResult()
}

// inferFieldTargetTypeFromTables 在 inferExprType 對 `obj.field` / `.field`
// 推不出型別時，從兩張已內嵌的 struct 欄位表補查。它只認**確定**的欄位宣告，
// 查不到就回 ""（上層向寬鬆方向放行），與 D1 一貫的「寧可漏報、不可誤報」一致。
//
// 為什麼需要：單檔 `no vet` 下 funcTypes 為空、std 尚未合併，`f.buf = s.byte(i)`
// 這類 std struct 欄位寫的目標型別過去永遠是 "" ⇒ 整條 15w45dqk 被跳過。
// 索引目標刻意不在本函式範圍內（見 11476 的 IndexExpression 註釋）。
func inferFieldTargetTypeFromTables(left parser.Expression, varTypes map[string]string, selfType string) string {
	dot, ok := left.(*parser.DotExpression)
	if !ok || dot == nil || dot.Property == "" {
		return ""
	}
	var ownerType string
	switch recv := dot.Receiver.(type) {
	case *parser.Identifier:
		if isImplicitSelfIdent(recv) || recv.Value == "self" {
			ownerType = selfType
		} else {
			ownerType = varTypes[recv.Value]
		}
	case *parser.DotExpression:
		ownerType = inferExprType(recv, varTypes, nil, selfType)
	}
	if ownerType == "" {
		return ""
	}
	keys := []string{ownerType}
	if base := baseTypeNameForMethod(ownerType); base != "" && base != ownerType {
		keys = append(keys, base)
	}
	for _, fields := range []map[string]map[string]string{validationStructFields, embeddedStdStructFields} {
		if fields == nil {
			continue
		}
		for _, key := range keys {
			if m, ok := fields[key]; ok {
				if t, exists := m[dot.Property]; exists && t != "" {
					return t
				}
			}
		}
	}
	return ""
}

// infixFlaggedByOvfLint 用與 ovf-int-default lint 走查（walkExprForIntOverflow）
// 完全相同的口径（operandIntKind）判定一個 + - * / 是否會被 lint 報告：若該 lint
// 會報，則其所在陳述必須進入 relevant 集合——否則 `no fmt` 刪掉注解後 lint/硬
// 檢查（ovfhndld）會反過來新增報錯（刪除方向不一致）。典型例子：char.to-upper 的
// `result = . - 32`——裸 `.`（隱式 self，parser 脫糖為 Value=="self" 的 Identifier）
// 在 method 的 declared 表裡被登記為接收者型別（如 char）→ operandIntKind 返
// 回 ""（確定非整族）→ isDirectOverflowValue 亦同 → 注解誤刪 → 編譯期 ovfhndld
// 報錯（codegen 對 char self 算術實際會產生 option）。因此本函式對裸 `.` 一律
// 保守視為有號整數（寧可多保留，不可誤刪）；relevant 取並集（超集）後即可保證：
// 只刪沒有任何檢查會要求的注解。
func infixFlaggedByOvfLint(inf *parser.InfixExpression, declared map[string]string) bool {
	if !relevanceOps[inf.Operator] {
		return false
	}
	lk := operandIntKind(inf.Left, declared)
	rk := operandIntKind(inf.Right, declared)
	// 裸 `.`（隱式 self）：operandIntKind 會因 declared["self"]=接收者型別
	//（char 等整族以外的名字）而判為非整；但 codegen 對 char/新類型整型
	// self 的算術實際仍產生 option，刪注解會換來 ovfhndld 硬錯。保守改判
	// 為 "signed"（僅影響保留方向，不會新增任何報錯）。
	if isImplicitSelfIdent(inf.Left) {
		lk = "signed"
	}
	if isImplicitSelfIdent(inf.Right) {
		rk = "signed"
	}
	if lk == "" || rk == "" {
		return false
	}
	if inf.Operator == "/" {
		// 與 walkExprForIntOverflow 一致：無號除法永不溢出，僅有號（含未知）側才報。
		return lk == "signed" || rk == "signed"
	}
	return true
}

// relevanceOps 是 fmt 「相關性」判定专用的寬運算子集：overflowArithOps 加上 %。
// codegen 對某些 `%` 表達式（取決於除數型別/常數性）仍會產生 option（實測：
// 刪除 even `r = a % 2` 的 wrap 註解後 r 推斷為 ?int、下游比較報 fe0a5wt2），
// 故作者写在 % 行上的 #{overflow} 一律保守視為有效（只影響保留方向）。
var relevanceOps = map[string]bool{
	"+": true, "-": true, "*": true, "/": true, "%": true,
}

// isImplicitSelfIdent 報告 e 是否為裸 `.`（隱式 self 接收者）：parser 將 `.`
// 脫糖為 Token.Type==DOT 且 Value=="self" 的 Identifier（顯式寫的 `self`
// 不帶 DOT token）。
func isImplicitSelfIdent(e parser.Expression) bool {
	id, ok := e.(*parser.Identifier)
	return ok && id != nil && id.Value == "self" && id.Token.Type == lexer.DOT
}

// isIntExpr 報告表達式 e 是否「確定為整數算術運算元」（用於判定 + - * / 是否會產生
// option<int>，即 ovfhndld 硬錯誤路徑）。與 ovf-int-default lint 走查的 operandIntKind
// 保持同一口径：任一側確定為非整數（str/txt 字面量、char/bool/float、或具名非整數型別
// 變數）時，整條 `-` 鏈即視為字串拼接，不應被當成整數溢出。
//
// 背景：舊實作只取 e 的「結果型別」(inferExprType) 判斷，但 `got - '/' - inner` 這類
// 字串拼接鏈的頂層 InfixExpression 結果型別為未知 ""，於是被保守視為整數 → 誤報
// ovfhndld（tests/match-it-scope.no:49/54/117 實報）。lint 路徑的 operandIntKind 因為
// 遞迴進 InfixExpression、遇 StringLiteral 即回 ""，從不誤報；本函式改採相同結構遞迴，
// 讓兩條路徑一致。
//
// 型別未知（如跨模組呼叫結果、未標註的區域變數）仍保守回傳 true，保留對真正未處理
// 整數溢出的報告——對照組（`x - 1`）必須照樣被報告，否則只是整條走查靜音造成的假通過。
func isIntExpr(e parser.Expression, varTypes map[string]string, selfType string) bool {
	switch x := e.(type) {
	case *parser.StringLiteral, *parser.CharLiteral, *parser.BooleanLiteral, *parser.RegexLiteral:
		return false // str/txt 字面量等：確定非整數，`-` 是字串拼接
	case *parser.GroupedExpression:
		// 括號包裹：按內層運算式判定（與 operandIntKind 同口徑），避免 `(x - 1.0)`
		// 這類浮點子運算因未展開而掉到尾部保守「型別未知 → 整數」路徑，誤報
		// ovfhndld。
		return isIntExpr(x.Expression, varTypes, selfType)
	case *parser.InfixExpression:
		// 字串拼接鏈：`-` 左結合，任一側確定非整數（字面量 / 具名非整數型別 /
		// 被捕獲的 option 子運算）即視為拼接，不產生 option<int>。與 ovf-int-default
		// lint 走查 operandIntKind 同一口径，修復 tests/match-it-scope.no:49/54/117
		// 的 ovfhndld 誤報（頂層 InfixExpression 結果型別未知 ""，舊實作只取結果
		// 型別而誤判為整數）。兩側皆整數時不在此短路，交給下方「結果型別」判斷。
		if !isIntExpr(x.Left, varTypes, selfType) || !isIntExpr(x.Right, varTypes, selfType) {
			return false
		}
	}
	// 結果型別判斷：推斷型別為非整數（含被捕獲的 option ?T、str/txt 標註變數）時
	// 不回報溢出——例如 `a = b + c / 2` 因除法被捕獲為 ?T，不屬沉默泄漏；這是與
	// 舊實作一致的既有可能性，必須保留以避免「被捕獲賦值」被誤報。
	t := inferExprType(e, varTypes, nil, selfType)
	if t == "" {
		return true // 未知型別：保守視為整數
	}
	return isIntType(t)
}

// optUnuseTraceID 是「option 綁定了卻從未消費」的診斷碼（D2）。
const optUnuseTraceID = "optunuse"

// OptUnuseTraceID 是 optUnuseTraceID 的導出別名。建置路徑（build/transpiler.go）
// 需要逐條依 trace 決定是否為硬錯誤：只有 optunuse 該讓 no build 失敗，ovfhndld
// 只是 HINT。見 lint.go 20d 的同一分級。
const OptUnuseTraceID = optUnuseTraceID

// functionScopeFacts 收集單一函式作用域的兩項事實，供 option 生命週期判定使用：
//
//  1. read：函式體內被讀取的識別符名集合（沿用既有的 collectReadNames——它已
//     顯式覆蓋 match 解構（IfExpression）、AssignExpression、for 的迭代範圍等
//     形態，不會隨 AST 新增節點而漂移）。
//  2. resultTypes：結果參數（out-param）名 → 簽名中宣告的型別。
//
// 結果參數會被**預先**計入 read。這是必要的：out-param 就是函式的回傳值，對它
// 賦值即等於「把值交給呼叫端」，本身就是消費。少了這一條，std 的
// `int.div = (b int) (q ?int) { q = . / b }` 會被誤報 optunuse —— 而那正是本
// 規則想鼓勵的寫法。resultTypes 同時讓呼叫端能區分「簽名已宣告 ?T 的結果參數」
// 與「lowering 剛替 `x = a + b` 合成的 ?T」，前者不該再報 ovfhndld HINT。
func functionScopeFacts(body []parser.Statement, results []*parser.Parameter, view *THIRView) (map[string]bool, map[string]string) {
	read := map[string]bool{}
	// 傳入 view：字符串拼接（- / +）中的标识符不算 option 的消費，
	// 而 print/format 家族的 {field} 插值仍算（CallExpression 分支）。
	collectReadNames(body, read, view)
	resultTypes := map[string]string{}
	for _, rp := range results {
		if rp == nil || rp.Name == "" {
			continue
		}
		t := ""
		if rp.Type != nil {
			t = declTypeOfRaw(view, rp, rp.Type.String())
		}
		resultTypes[rp.Name] = t
		read[rp.Name] = true
	}
	return read, resultTypes
}

// ValidateUnhandledOverflow 報告所有「可能溢出但未被處理」的整數運算，作為編譯
// 硬錯誤（亦由 RunAllLints 納入 no vet / LSP 診斷）。
// 旧版入口（view=nil）；THIR 侧变体见 ValidateUnhandledOverflowTHIR。
func ValidateUnhandledOverflow(program *parser.Program, mainFile string) []ValidateResult {
	return runUnhandledOverflowCore(program, mainFile, nil)
}

// runUnhandledOverflowCore 是 ValidateUnhandledOverflow / THIR 两变体共享的
// 走查主体。view 只作用于宣告型别登记值（seedVarTypes / functionScopeFacts /
// let / for-init 的 declTypeOf 取值点）与 option 宣告检查（`?T` 前缀判定的
// 字串来源）；inferExprType / iterElemType 的推断面保持 AST（影子期禁换源）。
func runUnhandledOverflowCore(program *parser.Program, mainFile string, view *THIRView) []ValidateResult {
	if program == nil {
		return nil
	}
	sem := program.Sem
	var results []ValidateResult

	// 同位置重複結果去重（no vet 會對同一模組做多次校驗傳遞，避免同一處被
	// 報告多次；同時防禦性過濾 walk 中可能的重複訪問）。
	seen := map[string]bool{}

	// 本檢查對使用者程式碼與標準函式庫（std）一體適用：merged/lowered 路徑下 std
	// 的型別歸因已透過「節點欄位攜帶 OverflowMode + 解析期 side-table」修正為可靠，
	// 故不再對 std 設豁免。std 自身的沉默泄漏已以 `#{overflow=wrap}` 逐站修復（見
	// src/std 各模組），撤豁免後 no build / no run / no vet 對 std 與使用者碼同標準。
	//
	// curFile 追蹤「當前所处函式來源檔」，取值依序為：陳述自身的 SourceFile
	// （模組合併後由 transpiler 填入）→ 外層傳入的 curFile → mainFile（目前
	// 被編譯/檢查的主檔案）。三層回退不可少：單檔 vet / LSP 路徑下主程式自身
	// 的陳述其 SourceFile 為空（見 ast.go CommentedNode 註解），若無 mainFile
	// 回退，直接 vet std/str.no 之類的標準庫檔案就會漏報。
	//
	// 合併程式中同一份 std 原始檔可能因載入路徑不同而帶兩種 SourceFile 字串
	// （如嵌入的絕對路徑 `/.../src/std/str.no` 與工作區磁碟的相對路徑
	// `src/std/str.no`），導致同一處被重複計入。去重鍵對路徑做 filepath.Abs
	// 正規化，使兩種形式歸併為同一處。

	// canonPath 正規化 SourceFile 以便跨載入路徑去重（見上）。
	canonPath := func(f string) string {
		if f == "" {
			return ""
		}
		// 標準庫同一份原始檔可能因載入路徑不同而帶兩種 SourceFile 字串
		// （嵌入的絕對路徑 /.../src/std/X.no 與工作區磁碟的 std/X.no /
		// src/std/X.no 等），統一為「std/X.no」模組相對形式以便去重。
		if i := strings.Index(f, "/std/"); i >= 0 {
			return "std" + f[i+len("/std/"):]
		}
		if strings.HasPrefix(f, "std/") {
			return f
		}
		if a, err := filepath.Abs(f); err == nil {
			return a
		}
		return f
	}

	walkStmt := func(stmt parser.Statement, fnReturnsOption, enclosingOverflow bool, varTypes map[string]string, selfType, curFile string) {
	}
	// valueCtx 標記該表達式處於「值上下文」（綁定右值 / 回傳值 / 呼叫實參），
	// 而非「陳述上下文」（值被丟棄）。match 作表達式使用時
	// （`result = x: { 2 -> 2 + 1 }`），臂末表達式就是臂的值，不是被丟棄的
	// 表達式陳述；若一律當丟棄處理會對這種寫法誤報「未處理溢出」。
	var walkExpr func(e parser.Expression, fnReturnsOption, enclosingOverflow, valueCtx bool, varTypes map[string]string, selfType, curFile string)

	// seedVarTypes 由函式參數（含方法 self 接收者）與結果名稱建立區域型別對照表，
	// 供 isDirectOverflowValue 判斷運算元是否為整數（排除 str - str 等字串拼接）。
	// 結果名稱必須一併登記（與 collectFuncDeclared 口徑一致）：具名返回值如
	// process.read-all 的 `content str` 在函式體内被重複賦值（拼接累加），若不登記
	// 則型別未知 → 保守視為整數 → 其拼接行的 #{overflow} 被 ovfhndld 硬錯要求，
	// 而 `no fmt` 的 relevant 集（讀得到結果型別）卻判其無效 → 刪除方向不一致。
	seedVarTypes := func(params, results []*parser.Parameter, isMethod bool) (map[string]string, string) {
		vt := map[string]string{}
		st := ""
		for i, p := range params {
			if p == nil || p.Name == "" || p.Type == nil {
				continue
			}
			vt[p.Name] = declTypeOfRaw(view, p, p.Type.String())
			if isMethod && i == 0 {
				st = declTypeOfRaw(view, p, p.Type.String())
			}
		}
		for _, r := range results {
			if r == nil || r.Name == "" || r.Type == nil {
				continue
			}
			vt[r.Name] = declTypeOfRaw(view, r, r.Type.String())
		}
		return vt, st
	}

	report := func(stmt parser.Statement, msg string, curFile string) {
		// key 必須含 curFile（正規化後）：合併後的 program 彙集了多個模組的陳述，
		// 不同檔案完全可能出現相同的 (line, col)，若不含檔案會互相吃掉而漏報；
		// 正規化則使同一檔案的絕對/相對兩種 SourceFile 歸併為同一處。
		key := fmt.Sprintf("%s|%d:%d:%s", canonPath(curFile), stmt.Pos().Line, stmt.Pos().Column, msg)
		if seen[key] {
			return
		}
		seen[key] = true
		// 填寫 File = curFile（陳述所屬模組），與 idxhndld 口徑一致：否則
		// ValidateResult.File 為空，RunAllLints 的行號→檔案回退會把 std 函式
		// （如 map.no 的成長運算）內的未處理溢位誤歸因到「行號恰落在呼叫端檔案
		// 某個函式行距範圍內」的測試檔案路徑，造成跨模組誤報。有了 File 後，
		// std 的溢位會正確歸屬到 src/std/...，不再污染測試檔案的診斷。
		results = append(results, ValidateResult{
			Line:    stmt.Pos().Line,
			Column:  stmt.Pos().Column,
			File:    curFile,
			Message: msg,
			TraceID: "ovfhndld",
		})
	}

	// curReadNames 保存「當前所在函式內被讀取的識別符名集合」（含結果參數），
	// curResultTypes 保存「結果參數名 → 簽名宣告型別」。兩者都是函式作用域，
	// 故在 FunctionDefinition / 方法字面量兩處 save/restore（與 varTypes 的
	// seedVarTypes 同一節奏）。見 functionScopeFacts。
	curReadNames := map[string]bool{}
	curResultTypes := map[string]string{}

	// reportOptUnuse 報告「option 綁定了卻從未被讀取」——既沒上拋（?=）也沒解包
	// （match / _ =），錯誤被靜默丟棄。D2 明定這是 ERROR（唯一會阻斷建置的新診斷），
	// 與 ovfhndld 的 HINT 分工不同。
	//
	// 判定刻意不區分「宣告式 ?T」與「推斷式 ?T」：兩者都是使用者手上的一個 option，
	// 未消費即泄漏。也不看 fnReturnsOption —— 在回傳 ?T 的函式裡 `x = a + b` 同樣
	// 不會自動上拋，仍必須自己解包或回傳。
	reportOptUnuse := func(stmt parser.Statement, name, curFile string) {
		msg := i18n.T("gubuo5cb", "option bound but never consumed: it is neither propagated (`?=`) nor unwrapped (`x: { ... }`), so the error is silently discarded. %s",
			optionUnwrapRecipe(name))
		key := fmt.Sprintf("%s|%d:%d:%s", canonPath(curFile), stmt.Pos().Line, stmt.Pos().Column, optUnuseTraceID)
		if seen[key] {
			return
		}
		seen[key] = true
		results = append(results, ValidateResult{
			Line:    stmt.Pos().Line,
			Column:  stmt.Pos().Column,
			File:    curFile,
			Message: msg,
			TraceID: "optunuse",
			// Description-only 修復建議：option 綁定後既不 `?=` 上拋、也不
			// match / `_ =` 解包，錯誤被靜默丟棄。最省事的做法是直接跑
			// `no fix --fix=unwrap`（unwraps_fix.go 已能自動改寫本 TraceID 站點）；
			// 手動則用訊息末尾 optionUnwrapRecipe 給的三種消費方式。此處只放
			// 一行提示（不重複 recipe），避免與 gubuo5cb 訊息末段疊字。
			Fixes: []parser.DiagnosticFix{{
				Description: "run `no fix --fix=unwrap` to auto-consume, or manually consume the option via `?=`, `x = expr: { ok -> ... -> ... }`, or `_ = expr`",
			}},
		})
	}

	walkExpr = func(e parser.Expression, fnReturnsOption, enclosingOverflow, valueCtx bool, varTypes map[string]string, selfType, curFile string) {
		if e == nil {
			return
		}
		switch x := e.(type) {
		case *parser.IfExpression:
			// 條件 if / match 解構：遞迴其分支體。enclosingOverflow 透過本參數向臂體
			// 內陳述傳遞——若外層陳述已被 #{overflow=...} 註解，臂體內的整數運算
			// 一併視為已處理（否則 `cond -> body` 臂體內的 `cp = cp + 1` 會被孤立上報）。
			// walkArm 逐條走臂體；在值上下文下，臂的最後一條「表達式陳述」即為
			// 該臂的值（不是被丟棄），跳過以免誤報。
			walkArm := func(stmts []parser.Statement) {
				for i, b := range stmts {
					if valueCtx && i == len(stmts)-1 {
						if _, isExprStmt := b.(*parser.ExpressionStatement); isExprStmt {
							continue
						}
					}
					walkStmt(b, fnReturnsOption, enclosingOverflow, varTypes, selfType, curFile)
				}
			}
			if x.Consequence != nil {
				walkArm(x.Consequence.Statements)
			}
			if x.Alternative != nil {
				walkArm(x.Alternative.Statements)
			}
		case *parser.GroupedExpression:
			walkExpr(x.Expression, fnReturnsOption, enclosingOverflow, valueCtx, varTypes, selfType, curFile)
		case *parser.PrefixExpression:
			walkExpr(x.Right, fnReturnsOption, enclosingOverflow, valueCtx, varTypes, selfType, curFile)
		case *parser.SurfaceMatch:
			// S1：臂體對本規則同樣必須可見——optunuse 判的是「option 綁定後
			// 有沒有被消費」，而消費最常發生在臂體裡。見 sugar_walk.go。
			walkSurfaceMatchChildren(x, varTypes,
				func(sub parser.Expression) {
					walkExpr(sub, fnReturnsOption, enclosingOverflow, valueCtx, varTypes, selfType, curFile)
				},
				nil)
			// 🔴 臂體不能用「逐條陳述」的口徑走：值上下文下每條臂的**最後一條
			// 表達式陳述是該臂的值**，不是被丟棄的陳述——與上方 IfExpression
			// 分支的 walkArm 同口徑。少了這層，`r = x: { w i64 -> w + 1 }` 這類
			// 值 match 會被誤報「整數運算結果被丟棄（未處理）」（實測：
			// tests/type-match.no 27:14 / 28:14 的 ovfhndld）。降糖形態不會誤報
			// 是因為臂體那時已是 IfExpression 的分支體、走 walkArm；糖形態下
			// 必須自己補上同一規則，否則兩種形態的口徑就漂移了。
			walkSurfaceMatchArmBodies(x, varTypes, func(stmts []parser.Statement) {
				for j, b := range stmts {
					if valueCtx && j == len(stmts)-1 {
						if _, isExprStmt := b.(*parser.ExpressionStatement); isExprStmt {
							continue
						}
					}
					walkStmt(b, fnReturnsOption, enclosingOverflow, varTypes, selfType, curFile)
				}
			})
		}
	}

	walkStmt = func(stmt parser.Statement, fnReturnsOption, enclosingOverflow bool, varTypes map[string]string, selfType, curFile string) {
		if stmt == nil {
			return
		}
		// 若本陳述自身已被 #{overflow=...} 註解，或其外層陳述（如緊鄰前置註解的
		// `cond -> body` 條件陳述）已被註解，則其整棵子樹（含 if/match 臂體、迴圈
		// 體內的整數運算）視同已處理，不再逐條陳述上報「未處理溢出」。這讓「行注解
		// 只作用下一條陳述」的語意正確涵蓋 `cond -> body` 這類單條件陳述內的整數
		// 運算，也使 275 個既有行注解能真正作用於其分支體內的溢出处。
		effOverflow := enclosingOverflow || stmtOverflowAnnotated(sem, stmt)
		switch s := stmt.(type) {
		case *parser.FunctionDefinition:
			fnOpt := false
			// declaredResults drops the implicit `self` receiver of methods, so
			// rs[0] is the real return type.
			if rs := declaredResults(s); len(rs) > 0 && rs[0] != nil && rs[0].Type != nil {
				if declaredIsOption(declTypeOf(view, rs[0], rs[0].Type.String())) {
					fnOpt = true
				}
			}
			cf := program.Sem.SourceFileOf(s)
			if cf == "" {
				cf = curFile
			}
			if cf == "" {
				cf = mainFile
			}
			vt, st := seedVarTypes(s.Parameters, declaredResults(s), s.IsMethodDef)
			// 併入 parser 副表的多返回值解構目標型別（`p, q = f()` 的 p/q 不在 AST
			// 上，只在 FuncVarTypes）；缺這一步 p/q 型別未知 → 浮點運算被保守當成
			// 有號整數 → 誤報未處理整數溢出。
			if s.Body != nil {
				mergeMultiAssignTargetTypes(vt, sem, s.Name, s.Body.Statements)
			}
			// 原始型別方法（如 `f64.log = () (res f64)`）的接收者 self 位於 Results[0]
			//（非 Parameters[0]），且被 declaredResults 剝除，故 seedVarTypes 得到的 st
			// 仍為空。此處從原始 Results 取回接收者型別並登記 self，使裸 `.`（self）在
			// 下游運算元型別推斷中能解析——否則 `x = .` 型別未知 → 其 `(x - 1.0)` 等被
			// 保守當成整數 → 對純浮點運算誤報 ovfhndld。不依賴 IsMethodDef（原始型別方法
			// 可能未設此旗標，但 Results[0]=="self" 就是接收者，與 collectFuncDeclared 一致）。
			if st == "" && len(s.Results) > 0 && s.Results[0] != nil &&
				s.Results[0].Name == "self" && s.Results[0].Type != nil {
				st = declTypeOfRaw(view, s.Results[0], s.Results[0].Type.String())
				vt["self"] = st
			}
			if s.Body != nil {
				// 函式體是獨立作用域，只受其自身註解約束；不繼承外層 enclosingOverflow，
				// 以免外層註解靜默掩蓋巢狀函式體內的真實泄漏。
				savedReads, savedResults := curReadNames, curResultTypes
				curReadNames, curResultTypes = functionScopeFacts(s.Body.Statements, s.Results, view)
				for _, b := range s.Body.Statements {
					walkStmt(b, fnOpt, false, vt, st, cf)
				}
				curReadNames, curResultTypes = savedReads, savedResults
			}
			return
		case *parser.LetStatement:
			// `name = (...) (...) {}` 方法定義：遞迴其函式體，自身非運算綁定。
			if fl, ok := s.Value.(*parser.FunctionLiteral); ok {
				fnOpt := false
				if len(fl.Results) > 0 && fl.Results[0] != nil && fl.Results[0].Type != nil {
					if declaredIsOption(declTypeOf(view, fl.Results[0], fl.Results[0].Type.String())) {
						fnOpt = true
					}
				}
				cf := program.Sem.SourceFileOf(s)
				if cf == "" {
					cf = curFile
				}
				if cf == "" {
					cf = mainFile
				}
				vt, st := seedVarTypes(fl.Parameters, fl.Results, false)
				if s.Name != nil {
					// 方法/閉包字面量的多返回值解構目標（`p, q = obj.split()` 之形）
					// 同樣只在 FuncVarTypes 上，補齊以免運算元型別未知。
					if fl.Body != nil {
						mergeMultiAssignTargetTypes(vt, sem, s.Name.Value, fl.Body.Statements)
					}
				}
				if fl.Body != nil {
					savedReads, savedResults := curReadNames, curResultTypes
					curReadNames, curResultTypes = functionScopeFacts(fl.Body.Statements, fl.Results, view)
					for _, b := range fl.Body.Statements {
						walkStmt(b, fnOpt, false, vt, st, cf)
					}
					curReadNames, curResultTypes = savedReads, savedResults
				}
				return
			}
			// 具型別標註的綁定就地登記進 varTypes（順序語句共享同一 map），使後續
			// 語句能據此判斷運算元型別（如 r str = ... 之後的 r - seg 才會被排除
			// 為字串拼接而非誤報整數溢出）。
			if s.Type != nil && s.Name != nil {
				varTypes[s.Name.Value] = declTypeOfRaw(view, s, s.Type.String())
			} else if s.Type == nil && s.Name != nil && s.Value != nil {
				// 未標註型別的綁定（`a = 'foo'`）也由初值推斷並登記：否則後續
				// 陳述中該變數型別「未知」會被保守視為整數，把字串拼接
				// （`c = a - b`，str 的 `-` 是拼接）誤報成未處理的整數溢出。
				// 推斷不出型別（如跨模組呼叫結果）時保持未知，仍走保守路徑。
				if t := inferExprType(s.Value, varTypes, nil, selfType); t != "" {
					varTypes[s.Name.Value] = t
				}
			}
			// 普通 `=`：未被註解處理且 LHS 未顯式宣告 ?T，且其結果本質是未標註溢出
			// 運算 → 沉默泄漏。函式回傳 ?T 時，區域 option 中間值是合約內預期行為 → 不報。
			//
			// LHS 為 `_`（`_ = expr`）是顯式捨棄：使用者已表明不要這個值與其錯誤，
			// 求值本身在執行期是安全的（捕獲推斷會讓除零/越界走 option 路徑，不 UB），
			// 故豁免。這與「裸表達式陳述」（無 `_ =`，下方 ExpressionStatement 分支）
			// 不同：後者多半是誤寫，仍報錯。
			declaredOption := s.Type != nil && declaredIsOption(declTypeOf(view, s, s.Type.String()))
			// S3 修復後 `x = a + b` 的推斷 ?T 改寫進 Program.Sem.InferredType，
			// AST `s.Type` 保持 nil——optunuse／ovfhndld 等「宣告為 option」的
			// 判定若只看 AST 會靜默把這些站點漏報成「未標註的新變數」。補一筆
			// side-table 讀取（同時也涵蓋 `a = v[i]` 等 synthesizeNullableType
			// 路徑寫入的推斷）。InferredType 也可能記錄值位 match 的 plain payload
			// 型別（如 str），因此必須檢查實際型別，不能把「有推斷事實」當成
			// 「是 option」。
			if !declaredOption && s.Name != nil && sem != nil && ty.IsOptionRaw(sem.InferredType(s)) {
				declaredOption = true
			}
			// 結果參數的型別寫在簽名上，不在陳述的型別節點上：`int.div = (b int) (q ?int) { q = . / b }`
			// 的 `q` 是顯式 `?int`，只是 `s.Type == nil`。少了這一條，簽名已宣告的
			// 結果參數會被當成「未標註的新變數」而多報一次 ovfhndld HINT。
			if !declaredOption && s.Name != nil {
				if rt, ok := curResultTypes[s.Name.Value]; ok && ty.IsOptionRaw(rt) {
					declaredOption = true
				}
			}
			discarded := s.Name != nil && s.Name.Value == "_"
			// inferredOption 區分「用戶顯式寫下的 ?T」與「lowering 為 `x = a + b`
			// 合成的 ?T」（NullableType.IsInferred，或 S3 修復後的
			// Program.Sem.InferredType side-table）。
			//
			// D2 的 ovfhndld HINT 只針對後者：用戶自己寫了 ?T 就代表他知道這是
			// option，不必再提示；而 `x = a + b` 由規則自動變成 ?T 時必須提示，
			// 否則「型別悄悄變成 option」對用戶完全不可見。M1a 之前這裡用
			// declaredOption 一刀切豁免，合成路徑因此既沒有 HINT 也沒有 ERROR。
			inferredOption := false
			if nt, ok := s.Type.(*parser.NullableType); ok && nt.IsInferred {
				inferredOption = true
			}
			if !inferredOption && sem != nil && ty.IsOptionRaw(sem.InferredType(s)) {
				inferredOption = true
			}
			explicitOption := declaredOption && !inferredOption
			// D2：option 型綁定若在本函式內從未被讀取 → 既沒上拋也沒解包，錯誤被
			// 靜默丟棄 → ERROR optunuse。此判定不受 fnReturnsOption 影響（回傳 ?T 的
			// 函式裡 option 同樣不會自動上拋），也不受 effOverflow 影響（D1：註解只改
			// 失敗時怎麼取值，不解包、也不消費）。
			// S3-c 行為保持：H0 軌下凍結的捕獲語句（CaptureFactOf(s) 非 nil 且 WasDeclared）
			// 在 AST 軌會被 maybeCaptureOptionAssign 就地替換成合成捕獲鏈，原語句站點消失、
			// 不產診斷；此處對同一站點補上豁免，使兩軌診斷一致（見
			// parser/dump/capture_checker_parity_test.go 的 known-diff 白名單）。用 if-init
			// 取出 cfCap：CaptureFactOf 對 nil sem/表皆回 nil，安全。WasDeclared 收窄到
			// 「目標此前已宣告」——全新目標的捕獲，AST 軌由合成預宣告 `x ?T = nil` 在原位置
			// 報 optunuse，H0 必須保留同一站點才能同鍵（WasDeclared=false 不抑制）。AST 軌下
			// 被捕獲語句已被替換，checker 永不對其呼叫本處，護欄恆不觸發 ⇒ AST 軌零變化。
			if cfCap := sem.CaptureFactOf(s); declaredOption && !discarded && s.Name != nil && !curReadNames[s.Name.Value] && (cfCap == nil || !cfCap.WasDeclared) {
				// D9 place-write 豁免：place-match `a[i]: { ok -> it = v }` 的 ok 臂裡，
				// `it` 是下標元素位置的綁定。編譯器為它合成 `it ?T = nil` 預宣告，臂內
				// `it = v` 把值寫回元素位置——寫回即消費，不是「option 綁定後從未消費」。
				// 故對隱含元素綁定名 `it` 豁免 optunuse。普通值-match 的 `it = matched`
				// 預宣告型別為 nil（非 ?T），本就不會觸發此分支，本豁免不影響那些路徑。
				if s.Name.Value == "it" {
					// 下標寫入的元素位置綁定：寫回即消費，跳過 optunuse。
				} else {
					reportOptUnuse(s, s.Name.Value, curFile)
				}
			}
			if !fnReturnsOption && !effOverflow && !s.IsSynthetic {
				// !s.IsSynthetic：合成陳述是 lowering 的內部產物（捕獲用的
				// `__cap_N ?T = expr`、預宣告 `a ?T = nil`），用戶看不到它們，
				// 對它們報 HINT 只會指向原始碼裡不存在的行。合成陳述仍參與
				// optunuse 判定（上方），因為捕獲展開後「用戶那個綁定是否被
				// 消費」只剩合成陳述可以承載。
				// S3-c 行為保持：H0 軌下被捕獲的綁定語句（CaptureFactOf(s) 非 nil）在 AST
				// 軌的載體全是合成陳述（__cap_N / 預宣告），已被上方 !s.IsSynthetic 豁免、
				// 不報 HINT；H0 看到凍結的使用者語句（非合成）會多報。此處對「確實被結構
				// 捕獲」的站點補上豁免，使兩軌一致（nested-safe-index 案）。CaptureFactOf
				// 對 nil sem 回 nil ⇒ sem==nil 時條件為真、照舊判定，不改變無副表情形。AST
				// 軌下被捕獲語句已被替換，護欄恆不觸發 ⇒ AST 軌零變化。
				if !explicitOption && !discarded && sem.CaptureFactOf(s) == nil && isDirectOverflowValue(s.Value, varTypes, selfType) {
					// 與 ovf-int-default 同一口徑：缺註解就只教加註解。option 的
					// 接收 / 上拋 / match 解包屬另一條軸，由 optunuse 負責攔截，
					// 不在這條 nolang-overflow HINT 裡做解包教學。
					report(s, i18n.T("8t1jaj02", "integer `a OP b` has no `#{overflow=...}` annotation, so `%s` is bound to a `?T` with undeclared overflow behaviour. Annotate the statement that owns it to state the value taken on overflow: `#{overflow=wrap}` (silent wraparound) / `clamp0` (underflow to zero) / `min` / `max` / `saturate` (saturating clamp), or a type-prefixed form such as `#{overflow=u8-max}`. The annotation is per statement; consuming the option is a separate concern.", s.Name.Value), curFile)
				}
			}
			if s.Value != nil {
				walkExpr(s.Value, fnReturnsOption, effOverflow, true, varTypes, selfType, curFile)
			}
		case *parser.ReturnStatement:
			// ⚠️ 這個分支目前**不可達**：Nolang 的 `return` 只做提前退出，不帶
			// 返回值（parser/stmt.go 的 parseReturnStatement 一律把 ReturnValue
			// 設為 nil，`return <expr>` 本身是解析錯誤），全倉也沒有任何地方把
			// ReturnValue 填成非 nil。保留它連同 28t42vw9 的文案，是為了在語言
			// 真的引入帶值 return 時不必重新發明這條診斷；一旦該形態出現，先
			// 確認這裡的判定（非 option 函式 + 直接溢出值）仍是想要的口徑。
			if !effOverflow {
				// 函式回傳 ?T 時，回傳 option 是合約內預期行為 → 不報。
				if isDirectOverflowValue(s.ReturnValue, varTypes, selfType) && !fnReturnsOption {
					report(s, i18n.T("28t42vw9", "the returned integer expression is an option<int> by default, but this function does not return an option type. Add a `#{overflow=wrap}` annotation to get a plain int back, or make the function return ?T and propagate with `result ?= expr` (or capture in place with `result = expr`)."), curFile)
				}
			}
			if s.ReturnValue != nil {
				walkExpr(s.ReturnValue, fnReturnsOption, effOverflow, true, varTypes, selfType, curFile)
			}
		case *parser.ExpressionStatement:
			if !fnReturnsOption && !effOverflow {
				if isDirectOverflowValue(s.Expression, varTypes, selfType) {
					report(s, i18n.T("m7egvbv0", "the integer expression is an option<int> by default and is discarded as an expression statement (unhandled). Add a `#{overflow=wrap}` annotation to get a plain int back, or propagate with `?=`, or discard explicitly with `_ = expr`."), curFile)
				}
			}
			if s.Expression != nil {
				walkExpr(s.Expression, fnReturnsOption, effOverflow, false, varTypes, selfType, curFile)
			}
		case *parser.UnwrapAssignStatement:
			// `?=` 上拋：已處理，跳過；但仍遞迴其體內巢狀陳述。
			if s.Value != nil {
				walkExpr(s.Value, fnReturnsOption, effOverflow, true, varTypes, selfType, curFile)
			}
		case *parser.ForStatement:
			// for 的 init 可能綁定迴圈變數（如 i i64 = 0），登記後續可據此判斷型別。
			if s.Init != nil {
				if ls, ok := s.Init.(*parser.LetStatement); ok && ls.Type != nil && ls.Name != nil {
					varTypes[ls.Name.Value] = declTypeOfRaw(view, ls, ls.Type.String())
				}
				walkStmt(s.Init, fnReturnsOption, effOverflow, varTypes, selfType, curFile)
			}
			// 迭代變數（`for ch <- s`）同樣要登記：字串迭代的元素是 char，
			// 不登記其型別未知 → 保守當成整數 → `ch - 32` 被誤報為未處理的
			// 整數溢位 [ovfhndld]。char 的算術不產生 option，見 iterElemType。
			if et := iterElemType(s.IterRange, varTypes, selfType); et != "" {
				varTypes[s.IterRange.Variable] = et
			}
			if s.Condition != nil {
				walkExpr(s.Condition, fnReturnsOption, effOverflow, true, varTypes, selfType, curFile)
			}
			if s.Update != nil {
				walkStmt(s.Update, fnReturnsOption, effOverflow, varTypes, selfType, curFile)
			}
			if s.Body != nil {
				for _, b := range s.Body.Statements {
					walkStmt(b, fnReturnsOption, effOverflow, varTypes, selfType, curFile)
				}
			}
		case *parser.BlockStatement:
			for _, b := range s.Statements {
				walkStmt(b, fnReturnsOption, effOverflow, varTypes, selfType, curFile)
			}
		case *parser.BlockMatchStatement:
			// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
			for _, b := range blockMatchChildStatements(s) {
				walkStmt(b, fnReturnsOption, effOverflow, varTypes, selfType, curFile)
			}
		case *parser.MultiAssignStatement:
			// a, b = f()：名稱型別由呼叫回傳值決定，難靜態得知，僅遞迴 RHS。
			if s.Value != nil {
				walkExpr(s.Value, fnReturnsOption, effOverflow, true, varTypes, selfType, curFile)
			}
		}
	}

	// 頂層順序陳述必須共享同一份 varTypes：此前每條頂層陳述都新建一個空 map，
	// 前一條陳述註冊的型別標註（如 `a f64 = arr[0]`）在後續陳述（`c f64 = a * b`）
	// 中不可見，運算元被當成「型別未知」而保守視為整數 → 對浮點/字串運算誤報
	// 「未處理整數溢出」（tmp-arr-test / test-str-concat 等）。函式體仍各自
	// 建立獨立作用域（seedVarTypes），不受影響。
	//
	// 頂層（指令稿）作用域同樣要算一次讀取集合：optunuse 的判定完全依賴
	// curReadNames，而它此前只在 FunctionDefinition / FunctionLiteral 分支被填。
	// 少了這一行，**所有頂層 option 綁定**都會被誤報成「從未被消費」——
	// tests/ 的指令稿（`f1 ?fs.file = fs.open(…)` ⏎ `f1: { err -> … }`）全中。
	// collectReadNames 不遞迴 FunctionDefinition 體，故這裡只收頂層讀取。
	curReadNames, curResultTypes = functionScopeFacts(program.Statements, nil, view)
	topTypes := map[string]string{}
	// 頂層多返回值解構（`p, q = fracs(2.0)`）的目標型別只在 sem.VarTypes 上，
	// 預先併入，否則 p/q 型別未知 → 浮點運算被當成有號整數而誤報未處理溢出。
	mergeMultiAssignTargetTypes(topTypes, program.Sem, "", program.Statements)
	for _, stmt := range program.Statements {
		walkStmt(stmt, false, false, topTypes, "", mainFile)
	}
	return results
}

// indexBaseVarRaw 取得變數（局部 / 參數）的容器型別原文，已剝 option。
//
// **只查 IdxLocalTypes**（lower 預掃描所得，按函數作用域），不退回
// FuncVarType / 全域 VarTypes —— 與本函式改寫前的 baseTypeOf 口徑一致：
//   - 全域快照會被其他函數的同名區域變數覆寫，把 `str` 索引誤判成陣列而誤報；
//   - FuncVarType 內部含全域回退，會把**模組頂層腳本變數**一併納入，使
//     `tests/*.no` 這類頂層腳本裡每一處裸索引讀／寫都新報錯。頂層腳本是否
//     納入是獨立議題（parser 側的 isSafeIndexBase 確實查了全域，兩側本來就
//     不一致），不在「取消 struct 欄位基底豁免」這一輪的範圍內。
//
// 函數作用域查不到就當「非容器」——寧漏報，不誤報。
func indexBaseVarRaw(sem *parser.SemanticContext, curFunc, name string) string {
	if name == "" || sem == nil {
		return ""
	}
	funcKeys := []string{curFunc}
	if i := strings.Index(curFunc, "."); i >= 0 {
		funcKeys = append(funcKeys, curFunc[i+1:])
	}
	if sem.IdxLocalTypes != nil {
		for _, cf := range funcKeys {
			if t, ok := sem.IdxLocalTypeRef(cf, name); ok && t != nil && t.Raw() != "" {
				return ty.StripOptionRaw(t.Raw())
			}
		}
	}
	return ""
}

// indexBaseContainerType 是 checker 側唯一的「索引基底容器型別」判定口徑，
// 與 parser.indexBaseContainerRaw 對齊 —— 兩者不一致就會出現「parser 已把索引
// 讀 option 化、checker 卻不要求消費」（漏報）或反向（報錯但無法修復）。
//
// 支援：直接變數、`.field[i]`（隱式 self）、`self.f[i]`、`obj.f[i]`、鏈式
// `a.b.f[i]`、以及元素作接收者的 `a[i].f[j]`。
//
// structFields 由呼叫方以 collectStructFields(program) **局部**建表傳入：包級的
// validationStructFields 在 merged vet 路徑下是合併前那份、且讀寫無鎖。
func indexBaseContainerType(sem *parser.SemanticContext, structFields map[string]map[string]string, curFunc, selfType string, idx *parser.IndexExpression) string {
	if idx == nil || idx.Left == nil {
		return ""
	}
	return indexBaseExprRaw(sem, structFields, curFunc, selfType, idx.Left)
}

func indexBaseExprRaw(sem *parser.SemanticContext, structFields map[string]map[string]string, curFunc, selfType string, e parser.Expression) string {
	switch b := e.(type) {
	case *parser.Identifier:
		return indexBaseVarRaw(sem, curFunc, b.Value)
	case *parser.GroupedExpression:
		return indexBaseExprRaw(sem, structFields, curFunc, selfType, b.Expression)
	case *parser.DotExpression:
		if b == nil {
			return ""
		}
		if rt := indexBaseReceiverRaw(sem, structFields, curFunc, selfType, b.Receiver); rt != "" {
			if fs, ok := structFields[rt]; ok {
				if ft, ok := fs[b.Property]; ok {
					return ty.StripOptionRaw(ft)
				}
			}
		}
		// 自由函數回退：無 self 時 `.field` 是對同名局部變數的存取
		//（與 parser.indexBaseContainerRaw 的最後一條回退同口徑）。
		if id, ok := b.Receiver.(*parser.Identifier); ok && id.Value == "self" && selfType == "" {
			return indexBaseVarRaw(sem, curFunc, b.Property)
		}
	}
	return ""
}

func indexBaseReceiverRaw(sem *parser.SemanticContext, structFields map[string]map[string]string, curFunc, selfType string, recv parser.Expression) string {
	switch r := recv.(type) {
	case *parser.Identifier:
		if r.Value == "self" && selfType != "" {
			return ty.StripOptionRaw(selfType)
		}
		return indexBaseVarRaw(sem, curFunc, r.Value)
	case *parser.GroupedExpression:
		return indexBaseReceiverRaw(sem, structFields, curFunc, selfType, r.Expression)
	case *parser.DotExpression:
		if r == nil {
			return ""
		}
		if rt := indexBaseReceiverRaw(sem, structFields, curFunc, selfType, r.Receiver); rt != "" {
			if fs, ok := structFields[rt]; ok {
				if ft, ok := fs[r.Property]; ok {
					return ty.StripOptionRaw(ft)
				}
			}
		}
	case *parser.IndexExpression:
		// `a[i].f`／`frames[cnt].data[j]`：先取 a 的容器型別，再取元素型別。
		if raw := indexBaseContainerType(sem, structFields, curFunc, selfType, r); raw != "" {
			return ty.StripOptionRaw(parser.ContainerElemType(raw))
		}
	}
	return ""
}

const unhandledIndexTraceID = "idxhndld"

// bareIndexUseTraceID：D11 新增「裸索引 option 當值用」硬錯誤的 TraceID。
// arr/vec/slice 的直接變數索引讀取 a[i] 恆回傳 ?T；若它被放在中綴 / 呼叫引數 /
// return 等「值位置」而未經任何顯式消費者（?= / match / ?T 綁定 / _ 丟棄），
// 舊檢查對這些巢狀位置完全不遍歷、optunuse 也只兜底 overflow，形成沉默漏洞。
// 本規則補上該缺口，並在 build 路徑（transpiler_validate.go）依此 TraceID 攔截。
// 照 IndexWriteTraceID 的雙常量模式導出，供 build 套件過濾。
const bareIndexUseTraceID = "idxbruse"

// BareIndexUseTraceID 是 bareIndexUseTraceID 的導出別名。
const BareIndexUseTraceID = bareIndexUseTraceID

// ValidateUnhandledIndex 報告所有「可能越界但未被處理」的 arr/vec/slice 索引
// （b[i]），作為診斷（亦由 RunAllLints 納入 no vet / LSP 診斷）。
//
// 背景：arr/vec/slice 的索引 b[i] 在越界時預設回傳 option<elem>（永不 panic），
// 與整數溢出同理。這個 option 若不被處理，就會「沉默泄漏」。D11 移除
// `#{index-out = DEF}` 註解後，使用者必須顯式消費該 option：
//   - `a ?= b[i]` 上拋（返回 ?T 的函式中 `a = b[i]` 由 lowering 就地捕獲）；
//   - 值 match / place·block match 解包；
//   - 宣告為 `?T` option 綁定或 `_ = b[i]` 顯式丟棄。
//
// 與 parser 的 isSafeIndexBase 保持一致：只有直接變數基底的 arr/vec/slice 索引
// 會產生此 option；struct field / map 基底與 str/txt 索引不在本規則範圍。
// 本函式同時產出兩種 TraceID：idxhndld（產生處 HINT）與 idxbruse（巢狀值位置
// 未消費的硬錯誤，見 runUnhandledIndexCore）。
// 旧版入口（view=nil）；THIR 侧变体见 ValidateUnhandledIndexTHIR。
func ValidateUnhandledIndex(program *parser.Program, mainFile string) []ValidateResult {
	return runUnhandledIndexCore(program, mainFile, nil)
}

// runUnhandledIndexCore 是 ValidateUnhandledIndex / THIR 两变体共享的走查主体。
// view 只作用于 option 宣告检查（`?T` 前缀判定的字串来源，经 declTypeOf）；
// 基底型别查询（sem.IdxLocalTypes / FuncVarType / VarType）已是副表，不动。
func runUnhandledIndexCore(program *parser.Program, mainFile string, view *THIRView) []ValidateResult {
	if program == nil {
		return nil
	}
	sem := program.Sem
	var results []ValidateResult
	seen := map[string]bool{}

	// D7 最终定案（2026-10-15 两层分离）：in-bounds 读取在用户侧仍产生 option，
	// 「内部消除」只是 codegen/MIR 优化，不改变用户可见的消费义务。故此处**不再**
	// 依据 inBoundsIdx 放过未处理的索引读取——in-bounds 与其它读取一样照常上报
	// idxhndld / optunuse。bounds.go 分析改由 codegen 消费（内部消除）与 rngidx
	// 降噪使用，不影响本检查的正确性判定。

	// 合併程式中同一份 std 原始檔可能因載入路徑不同而帶兩種 SourceFile 字串，
	// 去重鍵對路徑做 filepath.Abs 正規化（見 ValidateUnhandledOverflow）。
	canonPath := func(f string) string {
		if f == "" {
			return ""
		}
		if i := strings.Index(f, "/std/"); i >= 0 {
			return "std" + f[i+len("/std/"):]
		}
		if strings.HasPrefix(f, "std/") {
			return f
		}
		if a, err := filepath.Abs(f); err == nil {
			return a
		}
		return f
	}

	// lineHasIdentIndexRead 確認 file 的 line 行確實含一個「直接變數基底」索引讀取
	//（`name[i]`，name 為識別符 / `)` / `]`；排除切片型別 `[]T`、範圍 `[0..n)`、
	// `[?]`、以及 DotExpression 基底 `.[i]` / `.field[i]`）。合併 std 的 vet 會把
	// 跨模組索引誤歸因到錯誤檔案的某一行（該行實際無索引讀取，如方法呼叫、註解、
	// `}`），此過濾剔除這類誤報，只保留真正落在含索引讀取行上的診斷。
	srcLines := map[string][]string{}
	lineHasIdentIndexRead := func(file string, line int) bool {
		abs, err := filepath.Abs(file)
		if err != nil {
			abs = file
		}
		lines, ok := srcLines[abs]
		if !ok {
			data, e := os.ReadFile(abs)
			if e != nil {
				return true // 無法讀取則不過濾（保留診斷）
			}
			lines = strings.Split(string(data), "\n")
			srcLines[abs] = lines
		}
		if line < 1 || line > len(lines) {
			return false
		}
		return identIndexReadOnLine(lines[line-1])
	}

	report := func(idx *parser.IndexExpression, curFile string) {
		// 標準庫（std）不再豁免（自 2026-09-11 起，與 overflow 規則一致）。未處理
		// 越界索引必須逐站以 D11 的顯式消費方式（`?=` / match / ?T 綁定 / `_ =`）
		// 修復，使 `no vet` 與合併程式的 lint 對 std 保持乾淨。
		line, col := idx.Pos().Line, idx.Pos().Column
		// 剔除合併 std vet 的跨模組誤歸因：報告行必須確實含直接變數基底索引讀取。
		if !lineHasIdentIndexRead(curFile, line) {
			return
		}
		msg := i18n.T("ddvc98n2", "array/slice index `arr[i]` (and map `m[k]`) returns option<elem> on an out-of-range access by default. The `#{index-out=DEF}` annotation was removed in D11. Consume the option explicitly: propagate with `a ?= arr[i]`, use a value match or a place/block match on the index read, bind to a `?T` option target (e.g. `a ?elem = arr[i]`), or discard it explicitly with `_ = arr[i]`.")
		key := fmt.Sprintf("%s|%d:%d", canonPath(curFile), line, col)
		if seen[key] {
			return
		}
		seen[key] = true
		results = append(results, ValidateResult{
			Line:      line,
			Column:    col,
			EndColumn: idx.EndPos().Column,
			File:      curFile,
			Message:   msg,
			TraceID:   unhandledIndexTraceID,
		})
	}

	// reportBare 產出 D11 新增的「裸索引 option 當值用」硬錯誤（idxbruse）。
	// 與 report（idxhndld HINT）分流：此類索引讀取出現在中綴 / 呼叫引數 / return
	// 等巢狀「值位置」，過去完全沒有任何診斷。seenBare 與 seen 各自去重，避免
	// 同一行同時有 HINT 與 ERROR 時互相吃掉。
	seenBare := map[string]bool{}
	reportBare := func(idx *parser.IndexExpression, curFile string) {
		line, col := idx.Pos().Line, idx.Pos().Column
		if !lineHasIdentIndexRead(curFile, line) {
			return
		}
		msg := i18n.T("idxbruse", "bare index `arr[i]`/`m[k]` returns `?T` (D11 removed the `#{index-out=DEF}` annotation), but it is used here as a plain value without being consumed. Handle the option explicitly with a value match, `?=`, a place/block match, or a legal `?T` binding.")
		key := fmt.Sprintf("%s|%d:%d", canonPath(curFile), line, col)
		if seenBare[key] {
			return
		}
		seenBare[key] = true
		cf := curFile
		if cf == "" {
			cf = mainFile
		}
		results = append(results, ValidateResult{
			Line:      line,
			Column:    col,
			EndColumn: idx.EndPos().Column,
			File:      cf,
			Message:   msg,
			TraceID:   bareIndexUseTraceID,
		})
	}

	// structFields 是本程式的 struct 欄位表。**局部建表**而非讀包級
	// validationStructFields：merged vet（no vet src/std）走 SkipTypeChecks，
	// 包級表停留在合併前那次 ValidateTypes 的結果、且讀寫不受同一把鎖保護。
	structFields := collectStructFields(program)
	// baseTypeOf 取索引基底容器的型別字串：支援直接變數、`.field`（隱式 self）、
	// `self.field`、鏈式與「元素作接收者」。與 parser 側同口徑，見
	// indexBaseContainerType 的註解。
	baseTypeOf := func(curFunc, selfType string, idx *parser.IndexExpression) string {
		return indexBaseContainerType(sem, structFields, curFunc, selfType, idx)
	}

	// isSafeBase 複製 parser.isSafeIndexBase 的判定（arr/vec/slice/str/txt，
	// 基底含變數與 struct 欄位）。
	// baseTypeOf 已處理「合併 std vet 的 curFunc 多餘模組前綴」與「只查
	// IdxLocalTypes / 函數作用域、不使用全域 VarType 回退」兩點，避免同名參數
	// 污染（str 索引 b[0] 被誤判）。
	isSafeBase := func(curFunc, selfType string, idx *parser.IndexExpression) bool {
		return parser.ContainerElemType(baseTypeOf(curFunc, selfType, idx)) != ""
	}

	// isBareIndexTarget 判定該索引讀取是否為 D11 新硬錯誤的適用對象：
	// arr / 定長陣列 / vec（[]T / [N]T / vec[T]）的「裸 option 當值用」，排除
	//   - map `[K]V`：走 put/get，不產生越界 option（ContainerElemType 會把
	//     map 型別字串誤判為陣列，故必須先判 IsMapTypeString）；
	//   - str/txt 索引：D6 起它們的讀取本就產生 `?char`，但把它們升為硬錯誤
	//     會同時引爆 std 內數百處既有字串索引（本輪目標是寫側解包），仍由
	//     idxhndld HINT 覆蓋，留待獨立一批。
	isBareIndexTarget := func(curFunc, selfType string, idx *parser.IndexExpression) bool {
		lt := baseTypeOf(curFunc, selfType, idx)
		if lt == "" || lt == "str" || lt == "txt" {
			return false
		}
		if parser.IsMapTypeString(lt) {
			return false
		}
		return parser.ContainerElemType(lt) != ""
	}

	// lhsIsOption 報告指派目標（既存變數）的靜態型別是否為 ?T：option 目標會
	// 自動接納越界 option（不報）。
	lhsIsOption := func(curFunc, name string) bool {
		if name == "" || sem == nil {
			return false
		}
		if t, ok := sem.FuncVarType(curFunc, name); ok && ty.IsOptionRaw(t) {
			return true
		}
		if t, ok := sem.VarType(name); ok && ty.IsOptionRaw(t) {
			return true
		}
		return false
	}

	// Pass 1（D11 啟動）：收錄「已被顯式消費」的索引表達式指標，讓巢狀值位置的
	// walkExpr 不對這些形狀誤報新的硬錯誤。涵蓋：
	//   - `a ?= b[i]`（UnwrapAssignStatement.Value）
	//   - SurfaceMatch.Matched（值 match / place-match 主語）
	//   - 直接指派值索引讀取（由 report 以 idxhndld HINT 統一處理，避免雙重上報）
	//   - `_ = b[i]` 顯式丟棄、`?T` option 目標綁定、推斷 option 的 let（就地捕獲）
	//   - place-match `ok -> it = <索引讀>` 臂（其 RHS 亦是直接指派值）
	//   - map `[K]V` / struct-field 基底（self.x[i]）/ str/txt 索引：
	//     由 isBareIndexTarget 直接排除，不進入新規則。
	handled := map[*parser.IndexExpression]bool{}
	markHandled := func(e parser.Expression) {
		if idx, ok := e.(*parser.IndexExpression); ok {
			handled[idx] = true
		}
	}
	// `?=` 的 RHS 整體處於 option 傳播上下文：lowerUnwrapAssign 會為 RHS 中每一個
	// 可錯源（算術、安全索引、option 呼叫）綁定暫存並注入 nil/err 守衛，所以
	// RHS 子樹中所有 IndexExpression 都已被 `?=` 顯式消費。walkExpr 沿 Infix /
	// Call 下鑽時不應再把它們當「裸索引當值用」報 idxbruse。
	//
	// 典型誤報：`out ?= out + v[i]` —— `v[i]` 在 infix 內，舊版只 mark 頂層與
	// receiver chain 根，導致誤報。普通 `out = out + v[i]` 沒有消費者，仍須
	// 照舊報錯（TestBareIndexUseHardError 的 infix_combination 釘住這條底線）。
	//
	// `h ?= .names[i].to-lower()` 的鏈根索引由 SplitIndexReceiverChain 覆蓋，
	// 與 markRHSIndices 的結果交集，保持與 parser 同口徑。
	var markRHSIndices func(parser.Expression)
	markRHSIndices = func(e parser.Expression) {
		if e == nil {
			return
		}
		switch x := e.(type) {
		case *parser.IndexExpression:
			handled[x] = true
			markRHSIndices(x.Left)
			markRHSIndices(x.Index)
		case *parser.InfixExpression:
			markRHSIndices(x.Left)
			markRHSIndices(x.Right)
		case *parser.PrefixExpression:
			markRHSIndices(x.Right)
		case *parser.GroupedExpression:
			markRHSIndices(x.Expression)
		case *parser.CallExpression:
			markRHSIndices(x.Function)
			for _, a := range x.Arguments {
				markRHSIndices(a)
			}
		case *parser.ConditionalExpression:
			markRHSIndices(x.Condition)
			markRHSIndices(x.Consequence)
			markRHSIndices(x.Alternative)
		case *parser.CastExpression:
			markRHSIndices(x.Expr)
		case *parser.DotExpression:
			markRHSIndices(x.Receiver)
		case *parser.ArrayLiteral:
			for _, el := range x.Elements {
				markRHSIndices(el)
			}
		case *parser.SliceExpression:
			markRHSIndices(x.Left)
		case *parser.IfExpression:
			markRHSIndices(x.Condition)
		case *parser.SurfaceMatch:
			markRHSIndices(x.Matched)
		}
	}
	markHandledUnwrap := func(e parser.Expression) {
		markHandled(e)
		if root, _ := parser.SplitIndexReceiverChain(e); root != nil {
			handled[root] = true
		}
		markRHSIndices(e)
	}
	resolveFile := func(n parser.Node, curFile string) string {
		cf := program.Sem.SourceFileOf(n)
		if cf == "" {
			cf = curFile
		}
		if cf == "" {
			cf = mainFile
		}
		return cf
	}

	var walkStmt func(stmt parser.Statement, curFunc string, fnOpt bool, curFile, selfType string)
	var walkExpr func(e parser.Expression, curFunc string, curFile, selfType string)

	walkExpr = func(e parser.Expression, curFunc, curFile, selfType string) {
		if e == nil {
			return
		}
		switch x := e.(type) {
		case *parser.UnwrapAssignStatement:
			if x.Value != nil {
				markHandledUnwrap(x.Value)
				walkExpr(x.Value, curFunc, curFile, selfType)
			}
		case *parser.IfExpression:
			if x.Condition != nil {
				walkExpr(x.Condition, curFunc, curFile, selfType)
			}
			if x.Consequence != nil {
				for _, b := range x.Consequence.Statements {
					walkStmt(b, curFunc, false, curFile, selfType)
				}
			}
			if x.Alternative != nil {
				for _, b := range x.Alternative.Statements {
					walkStmt(b, curFunc, false, curFile, selfType)
				}
			}
		case *parser.GroupedExpression:
			walkExpr(x.Expression, curFunc, curFile, selfType)
		case *parser.PrefixExpression:
			walkExpr(x.Right, curFunc, curFile, selfType)
		case *parser.InfixExpression:
			walkExpr(x.Left, curFunc, curFile, selfType)
			walkExpr(x.Right, curFunc, curFile, selfType)
		case *parser.CallExpression:
			walkExpr(x.Function, curFunc, curFile, selfType)
			for _, a := range x.Arguments {
				walkExpr(a, curFunc, curFile, selfType)
			}
		case *parser.IndexExpression:
			// 巢狀「值位置」的裸索引 option（未顯式消費）→ D11 新硬錯誤。
			if isBareIndexTarget(curFunc, selfType, x) && !handled[x] {
				reportBare(x, curFile)
			}
			walkExpr(x.Left, curFunc, curFile, selfType)
			walkExpr(x.Index, curFunc, curFile, selfType)
		case *parser.AssignExpression:
			// 只遍歷 Value（RHS 值讀取）；Left 是寫入目標，不當作值讀取。
			walkExpr(x.Value, curFunc, curFile, selfType)
		case *parser.ArrayLiteral:
			for _, el := range x.Elements {
				walkExpr(el, curFunc, curFile, selfType)
			}
		case *parser.SliceExpression:
			walkExpr(x.Left, curFunc, curFile, selfType)
		case *parser.ConditionalExpression:
			walkExpr(x.Condition, curFunc, curFile, selfType)
			walkExpr(x.Consequence, curFunc, curFile, selfType)
			walkExpr(x.Alternative, curFunc, curFile, selfType)
		case *parser.CastExpression:
			walkExpr(x.Expr, curFunc, curFile, selfType)
		case *parser.DotExpression:
			walkExpr(x.Receiver, curFunc, curFile, selfType)
		case *parser.SurfaceMatch:
			// S1：值 match / place-match 的主語是顯式消費者，標為 handled；
			// 臂體子樹（含 `?=` 解包、臂內 RHS 索引讀）也要被看見。見 sugar_walk.go。
			markHandled(x.Matched)
			walkSurfaceMatchChildren(x, nil,
				func(sub parser.Expression) { walkExpr(sub, curFunc, curFile, selfType) },
				func(sub parser.Statement) { walkStmt(sub, curFunc, false, curFile, selfType) })
		}
	}

	walkStmt = func(stmt parser.Statement, curFunc string, fnOpt bool, curFile, selfType string) {
		if stmt == nil {
			return
		}
		switch s := stmt.(type) {
		case *parser.FunctionDefinition:
			fcf := resolveFile(s, curFile)
			fnOpt = false
			// declaredResults drops the implicit `self` receiver of methods, so
			// rs[0] is the real return type.
			if rs := declaredResults(s); len(rs) > 0 && rs[0] != nil && rs[0].Type != nil {
				if declaredIsOption(declTypeOf(view, rs[0], rs[0].Type.String())) {
					fnOpt = true
				}
			}
			// 方法接收者型別：declaredResults 刻意丟掉隱含 self，這裡直接取
			// Results[0]。Dot 基底（`.field[i]` / `self.field[i]`）的欄位查表全靠
			// 它，缺了會讓讀側判定與 parser 分叉（parser 已 option 化、checker 不報）。
			fnSelf := ""
			if len(s.Results) > 0 && s.Results[0] != nil && s.Results[0].Name == "self" && s.Results[0].Type != nil {
				if st := declTypeOf(view, s.Results[0], s.Results[0].Type.String()); st != nil {
					fnSelf = ty.StripOptionRaw(st.Raw())
				}
			}
			if s.Body != nil {
				for _, b := range s.Body.Statements {
					walkStmt(b, s.Name, fnOpt, fcf, fnSelf)
				}
			}
			return
		case *parser.LetStatement:
			// 直接指派值索引讀取由 report 以 idxhndld HINT 統一處理，標為 handled
			// 避免 walkExpr 對同一節點再產出新的硬錯誤（雙重上報）。
			//
			// 但**合成捕獲 let**（lower 期 maybeCaptureOptionAssign 把
			// `x = p[i] + 1` 降糖出的 `__cap_N = p[i]`，IsSynthetic=true）不在此列：
			// 那條索引讀取正是「裸 option 當值用」的實例，若沿用 markHandled 會讓
			// full-lowering 形狀（no build）靜默放行、而糖形狀（no vet / LSP）報錯，
			// 造成兩軌診斷不一致。合成 let 不走 report（下面 !IsSynthetic 才報
			// idxhndld），故放給 walkExpr 報 idxbruse 不會雙重上報，且兩形狀一致。
			if !s.IsSynthetic {
				markHandled(s.Value)
			} else if s.Name != nil && (strings.HasPrefix(s.Name.Value, "__match_subj_") || strings.HasPrefix(s.Name.Value, "__co_")) {
				// coalesce 糖（`??` / `?`）合成的 `__co_N = <left>`：紧接其后的
				// `__co_out_N = __co_N: { ok -> it … }` 就是这次索引读取的消费者，
				// 与 __match_subj_ 同口径放行（否则参数切片 `A[i] ?? 0` 会被判
				// 裸索引使用 idxbruse）。
				// 合成「索引主體歸一化」let：`let __match_subj_L_C ?elem = a[__idx_L_C]`。
				// 這是 D9/D11 把 `a[i]: { … }` 與 `a[i] ?= v` 降糖出來的中間綁定，
				// 緊接在後的那條 `if __match_subj == nil/err` 就是它的消費者——
				// 讀取已被顯式消費，不是「裸 option 當值用」，故與用戶顯式寫的
				// `x ?elem = a[i]` 同口徑放行。
				//
				// 為什麼不能「合成就放行」：捕獲鏈的 `__cap_N ?inner = p[i]`
				// （`x = p[i] + 1` 的降糖）要照舊報錯——那正是把越界 option 直接
				// 丟進算術的實例；故只認 __match_subj_ 這一個前綴（合成名不可
				// 用於用戶源碼，見 funcargs.go:isLoweringTempArg）。
				//
				// 缺這條的後果（D-A）：`?=` 在**非塊 match** 位置於解析期就地展開
				// 成 if 鏈，`?=` 目標的那次索引讀取變成上面這個合成 let 的 RHS，
				// 於是 a[i] ?= v 本身被判成裸索引使用而報 idxbruse——塊 match 內的
				// `?=` 因為 skipSugarExpand 保留糖節點、走 UnwrapAssignStatement
				// 分支（只下鑽 Value、不碰 Target），才恰好沒事。
				markHandled(s.Value)
			}
			// 非合成 `x = b[i]`：若 LHS 顯式宣告 ?T（option 本地）則已接納
			// 越界 option；否則（非 option 函式，或結果參數非 ?T）越界 option
			// 未被處理 → 報錯。LHS 為 `_`（`_ = b[i]`）是顯式捨棄 → 豁免。
			if !s.IsSynthetic {
				if idx, ok := s.Value.(*parser.IndexExpression); ok {
					discarded := s.Name != nil && s.Name.Value == "_"
					// D6 遺留的註解已作廢（D11 補洞）：顯式 **plain** 型別
					// （`c char = s[i]` / `v i64 = a[i]`）確實會讓 lower 期的
					// synthesizeNullableType 短路，但結論不是「自無未處理可言」，
					// 而是「連邊界檢查都沒發」——見下方 D11 補洞段。
					letType := ""
					if s.Type != nil {
						letType = declTypeOfRaw(view, s, s.Type.String())
					}
					plainDeclared := s.Type != nil && !ty.IsOptionRaw(letType)
					// S3：lowering 把 `a = arr[i]` 的 ?elem 推斷寫入 Program.Sem.
					// InferredType（synthesizeNullableType）。AST 上 s.Type 為空，
					// 與「顯式 ?T」走同一條豁免；plain 推斷型別不算 option。
					inferredOption := sem != nil && ty.IsOptionRaw(sem.InferredType(s))
					// D11 補洞：顯式 plain 型別**不是**「已消費」，而是「把 option
					// 連同邊界檢查一起關掉」。lowering 的 maybeCaptureOptionAssign
					// 對 `ls.Type != nil && !option` 直接 return（lowering.go:1451，
					// 註解寫著「交 checker 報錯」），synthesizeNullableType 因此從不
					// 執行；而此處過去又按「壓根不產生 option，自無未處理可言」放行。
					// 兩邊互推責任 ⇒ 誰都沒報，codegen 走的是裸 GEP + 裸 load
					//（IR 實測：`v i64 = data[p]` 全無 icmp/branch，p=-1 讀到緩衝區
					// 前一個位元組）。D11 的立場是索引讀取恆回傳 ?T，故這種宣告必須
					// 是硬錯誤，而不是靜默的無檢查讀取。
					if plainDeclared && isBareIndexTarget(curFunc, selfType, idx) {
						reportBare(idx, resolveFile(s, curFile))
					} else if isSafeBase(curFunc, selfType, idx) && !discarded && !plainDeclared && !(s.Type != nil && ty.IsOptionRaw(letType)) && !inferredOption {
						report(idx, resolveFile(s, curFile))
					}
				}
			}
			if s.Value != nil {
				walkExpr(s.Value, curFunc, curFile, selfType)
			}
		case *parser.ExpressionStatement:
			// `b = arr[i]`（既有變數的裸賦值）以 ExpressionStatement 包裹
			// AssignExpression 出現：LHS 為 ?T 或處於 option 函式（codegen 自動
			// wrap）時已接納；否則越界 option 未被處理 → 報錯。LHS 為 `_` 時豁免。
			if ae, ok := s.Expression.(*parser.AssignExpression); ok {
				markHandled(ae.Value)
				if idx, ok := ae.Value.(*parser.IndexExpression); ok {
					if isSafeBase(curFunc, selfType, idx) {
						handledByType := false
						if id, ok := ae.Left.(*parser.Identifier); ok {
							handledByType = id.Value == "_" || lhsIsOption(curFunc, id.Value)
						}
						if !handledByType && !fnOpt {
							report(idx, resolveFile(s, curFile))
						}
					}
				}
			}
			if s.Expression != nil {
				walkExpr(s.Expression, curFunc, curFile, selfType)
			}
		case *parser.UnwrapAssignStatement:
			markHandledUnwrap(s.Value)
			if s.Value != nil {
				walkExpr(s.Value, curFunc, curFile, selfType)
			}
		case *parser.ForStatement:
			if s.Init != nil {
				walkStmt(s.Init, curFunc, fnOpt, curFile, selfType)
			}
			if s.Condition != nil {
				walkExpr(s.Condition, curFunc, curFile, selfType)
			}
			if s.Update != nil {
				walkStmt(s.Update, curFunc, fnOpt, curFile, selfType)
			}
			if s.Body != nil {
				for _, b := range s.Body.Statements {
					walkStmt(b, curFunc, fnOpt, curFile, selfType)
				}
			}
		case *parser.BlockStatement:
			for _, b := range s.Statements {
				walkStmt(b, curFunc, fnOpt, curFile, selfType)
			}
		case *parser.BlockMatchStatement:
			// 塊 match 主語（若為索引讀取）是顯式消費者；主體 / 臂體與一般區塊同口徑下鑽。
			if s.Match != nil {
				markHandled(s.Match.Matched)
			}
			for _, b := range blockMatchChildStatements(s) {
				walkStmt(b, curFunc, fnOpt, curFile, selfType)
			}
		case *parser.MultiAssignStatement:
			markHandled(s.Value)
			if s.Value != nil {
				walkExpr(s.Value, curFunc, curFile, selfType)
			}
		case *parser.ReturnStatement:
			if s.ReturnValue != nil {
				walkExpr(s.ReturnValue, curFunc, curFile, selfType)
			}
		}
	}

	for _, stmt := range program.Statements {
		walkStmt(stmt, "", false, mainFile, "")
	}
	return results
}

const indexWriteTraceID = "idxwrite"

// IndexWriteTraceID 是 indexWriteTraceID 的導出別名：`no build` 需要按 TraceID
// 挑出下標直寫錯誤並阻斷建置（照 optUnuseTraceID / OptUnuseTraceID 的雙常量模式）。
const IndexWriteTraceID = indexWriteTraceID

// ValidateIndexWrite 報告所有「下標直寫」——`a[i] = v`（D9 定案：編譯錯誤）。
//
// 背景：讀側 `a[i]` 在越界時回傳 option（永不 panic），但寫側今天走
// `emitIndexStore` 的原始 GEP+store，**沒有任何邊界檢查**；常量越界只由
// `checkConstIndexBounds` 在編譯期攔，運行期越界就是 raw OOB write。讀側
// option / 寫側 raw 的不對稱是實打實的記憶體安全洞。
//
// 因此下標寫入必須先顯式解包，二選一：
//  1. place-match（多行；ok 臂的 `it` 綁定元素**位置**，可讀可寫）：
//     a[i]: {
//     ok -> it = v
//     -> _
//     } —— 越界臂由用戶自選行為；
//  2. 錯誤上拋：`a[i] ?= v` —— 越界時上拋 nil（要求所在函數有 option 結果參數）。
//
// 三道閘門（缺一即誤報）：
//   - `ae.IsSynthetic` 跳過：D9 place-write 降糖自己就產生 `a[__idx] = __place`，
//     不跳會把編譯器的產物當成用戶直寫（先例見本函式下方的 `!ae.IsSynthetic`）；
//   - map `[K]V` 放行：map 無下標寫入語義、走 put/get；且
//     `containerElemType("[str]i64")` 會把 map 型別字串誤判為陣列，故**必須先判
//     map 再判容器**；
//   - 只認直接變數基底（`*parser.Identifier`）：struct-field 基底
//     （`self.keys[i] = v`）是 wave 1 豁免區，其讀側本就走 legacy 非 option 路徑。
//
// 旧版入口（view=nil）；THIR 侧变体见 ValidateIndexWriteTHIR。
func ValidateIndexWrite(program *parser.Program, mainFile string) []ValidateResult {
	return runIndexWriteCore(program, mainFile, nil)
}

// isWithCapCall 判定 e 是否為「容量構造器」呼叫：`with-cap(n)` 或
// `with-len-cap(len, cap)`。二者都能構造 len=0 的緩衝，故一起進入豁免集合。
//
// 這是唯一的一類例外，理由是 len=0 的緩衝：直接下標寫入是**唯一**能把長度增長起來
// 的寫法，checker 建議的兩種正確形體對 len=0 緩衝都會靜默產出空字串
// （實測：place-match `buf[i]: { ok -> it = v }` 讀 i 越界回 nil，ok 臂永不執行
// ⇒ 結果是 `""`、len=0）。若把 with-len-cap 排除在豁免外，`with-len-cap(0, n)`
// 就會被要求改成一種必然靜默出錯的寫法。
//
// 適用範圍（2026-11-11 收窄）：**僅限非 str 容器** —— `[]byte` / `[]T` / 固定
// 陣列。`str` 已於同日全域禁止下標直寫（見 isContainerWriteBase 裡先於本豁免的
// 那次返回），逐位元組構造改走 `[]byte` 緩衝，所以 str 不再受益於此例外。
//
// `with-len(n)` 構造的是 len 已就位的緩衝：place-match 讀 i（i < len）落在 ok 臂、
// 寫回同位，行為與直接下標寫完全等價，因此**不豁免** —— 它與任何其他容器一樣
// 必須顯式解包。
func isWithCapCall(e parser.Expression) bool {
	call, ok := e.(*parser.CallExpression)
	if !ok {
		return false
	}
	id, ok := call.Function.(*parser.Identifier)
	if !ok {
		return false
	}
	switch id.Value {
	case "with-cap", "with-len-cap":
		return true
	}
	return false
}

// collectStrTxtResultParams 回傳某函式結果參數中**型別為 str 或 txt** 的名字集合。
//
// 用途（idxwrite 的第三個補漏）：IdxLocalTypes 只登記函式體內的 `x T = …`
// 顯式標註，所以
//
//	f = () (out str) {
//	    out = with-cap(4)          ; 沒有標註 ⇒ IdxLocalTypes 查不到
//	    out[0] = 65                ; 於是整條漏報
//	}
//
// 這種「結果參數 + with-cap 建造 str 緩衝」是 std 裡最常見的形狀之一
// （舊 docs 的 str.to-upper 範例就是），正是本輪禁用 str 下標直寫要堵的對象。
// 體內若已寫 `out str = …`，IdxLocalTypes 本就能查到，這裡只是補上缺標註那條。
//
// 2026-11-12：謂詞扩到 txt（`f = () (out txt) { out[0] = "中" }` 同樣是
// 「隱式改長度」的危險寫法）。其它容器的同類漏報屬既有的獨立缺口，不在此一併收緊。
func collectStrTxtResultParams(view *THIRView, fn *parser.FunctionDefinition) map[string]bool {
	set := map[string]bool{}
	if fn == nil {
		return set
	}
	for _, p := range fn.Results {
		if p == nil || p.Name == "" || p.Type == nil {
			continue
		}
		if st := declTypeOf(view, p, p.Type.String()); st != nil {
			switch ty.StripOptionRaw(st.Raw()) {
			case "str", "txt":
				set[p.Name] = true
			}
		}
	}
	return set
}

// collectTopLevelVarRawForIdx 採集頂層腳本變數的原始型別，**只服務**
// runIndexWriteCore 的 str|txt 判定（頂層裸名 / 頂層 struct 欄位兩種基底）。
//
// 刻意不復用 collectTopLevelLets：後者對無標註的 let 走
// registerInferredNonIntLet，那裡只登記 nonIntTypeNames / `f32|f64` / `[]` /
// `[` 前綴，**struct 名永不登記** —— 於是
//
//	b = box{ t: 'hi' }        ; 無標註 ⇒ 型別查不到
//	b.t[0] = "J"              ; 於是整條漏報（tests/byte.no 的洞）
//
// 這種「頂層 struct 字面量 + 欄位下標寫」是本輪收口 txt 時補的第四個登記點。
//
// 🔴 無標註時**只認 struct 字面量**，絕不做一般表達式推斷：`c = s`（s 是 str）
// 一旦被推斷成 str，頂層裸賦值的 str 推斷缺口就順帶收緊了，會直接翻紅
// tests/rule1-binding.no 這類**依賴**該缺口的語料 —— 那是獨立議題
// （test/README §5.2 盲區 1），不在本輪範圍內。
func collectTopLevelVarRawForIdx(program *parser.Program, view *THIRView) map[string]string {
	types := map[string]string{}
	if program == nil {
		return types
	}
	for _, stmt := range program.Statements {
		ls, ok := stmt.(*parser.LetStatement)
		if !ok || ls.Name == nil || ls.Name.Value == "" {
			continue
		}
		if ls.Type != nil {
			if nt, ok := ls.Type.(*parser.NamedType); ok {
				types[ls.Name.Value] = declTypeOfRaw(view, ls, nt.Value)
			} else {
				types[ls.Name.Value] = declTypeOfRaw(view, ls, ls.Type.String())
			}
			continue
		}
		if sl, ok := ls.Value.(*parser.StructLiteral); ok && sl.Type != "" {
			types[ls.Name.Value] = sl.Type
		}
	}
	return types
}

// topIndexBaseRaw 是頂層（curFunc == ""）版的 indexBaseExprRaw：同樣支援
// 直接變數 / 括號 / `.field` 鏈，差別只在變數型別來自上面那張頂層表。
//
// 呼叫方**只准**把它當「r == "str" || r == "txt"」的謂詞用，絕不能拿返回值
// 整體賦給 lt —— 一旦 lt 被填上，頂層 `[]byte` / `[]T` / `[N]T` 的直寫就會
// 掉進 isContainerWriteBase 末尾的 return true，而 capBases 只按函式名建鍵
// （頂層 curFunc 為空，沒有豁免），會把大批 tests/*.no 的頂層陣列寫翻紅。
func topIndexBaseRaw(topTypes map[string]string, structFields map[string]map[string]string, e parser.Expression) string {
	switch b := e.(type) {
	case *parser.Identifier:
		if raw, ok := topTypes[b.Value]; ok && raw != "" {
			return ty.StripOptionRaw(raw)
		}
	case *parser.GroupedExpression:
		return topIndexBaseRaw(topTypes, structFields, b.Expression)
	case *parser.DotExpression:
		if b == nil {
			return ""
		}
		if rt := topIndexBaseRaw(topTypes, structFields, b.Receiver); rt != "" {
			if fs, ok := structFields[rt]; ok {
				if ft, ok := fs[b.Property]; ok && ft != "" {
					return ty.StripOptionRaw(ft)
				}
			}
		}
	}
	return ""
}

// collectWithCapBases 走查一個函式體（不下钻巢狀函式定義——那是另一個作用域、
// 另有自己的鍵），回傳「曾被 `with-cap(...)` 指派過」的識別符名稱集合。
//
// 背景（idxwrite 誤報）：with-cap 建立的是 len=0 的容量緩衝，標準的「逐位元組填充」
// 構造慣例靠直接下標寫入 `buf[i] = b` 把長度增長起來（見 []byte 側的填充代碼）。
// checker 建議的兩種替代形體對 len=0 緩衝都會靜默產出空字串——
//   - place-match `buf[i]: { ok -> it = v / -> _ }`：讀取 i 越界為 nil，ok 臂永不執行；
//   - set-byte（現為私有的 `_set-byte`）：只寫既有 in-bounds 槽位，不增長長度。
//
// 因此「以 with-cap 建立、再用直接下標寫入增長」是這個慣例唯一能正確執行的寫法，
// idxwrite 不得對其報錯。本集合讓 ValidateIndexWrite 精確豁免這類基底：只有确实
// 由 with-cap 構造過的變數才豁免；以字面量陣列 / 固定陣列 / 切片 / **with-len**
// 建立的基底仍照報——with-len 的 len 已就位，place-match 讀 i 落在 ok 臂、寫回同位，
// 與直接下標寫完全等價（見 isWithCapCall），豁免它只是給直寫留一個無理由的後門。
//
// 2026-11-11：`str` 已全域退出本豁免（isContainerWriteBase 先判 str 並直接報錯），
// 本集合因此只服務 `[]byte` / `[]T` / 固定陣列。
func collectWithCapBases(body *parser.BlockStatement) map[string]bool {
	set := map[string]bool{}
	if body == nil {
		return set
	}
	var ws func(parser.Statement)
	var we func(parser.Expression)
	mark := func(e parser.Expression, val parser.Expression) {
		if isWithCapCall(val) {
			if id, ok := e.(*parser.Identifier); ok && id.Value != "" {
				set[id.Value] = true
			}
		}
	}
	ws = func(s parser.Statement) {
		switch x := s.(type) {
		case *parser.FunctionDefinition:
			return // 巢狀作用域，不在此鍵下收集
		case *parser.LetStatement:
			if x.Name != nil {
				mark(x.Name, x.Value)
			}
			if x.Value != nil {
				we(x.Value)
			}
		case *parser.ExpressionStatement:
			if x.Expression != nil {
				we(x.Expression)
			}
		case *parser.MultiAssignStatement:
			if x.Value != nil {
				we(x.Value)
			}
		case *parser.BlockStatement:
			for _, b := range x.Statements {
				ws(b)
			}
		case *parser.BlockMatchStatement:
			// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
			for _, b := range blockMatchChildStatements(x) {
				ws(b)
			}
		case *parser.ForStatement:
			if x.Init != nil {
				ws(x.Init)
			}
			if x.Condition != nil {
				we(x.Condition)
			}
			if x.Update != nil {
				ws(x.Update)
			}
			if x.Body != nil {
				for _, b := range x.Body.Statements {
					ws(b)
				}
			}
		case *parser.ReturnStatement:
			if x.ReturnValue != nil {
				we(x.ReturnValue)
			}
		}
	}
	we = func(e parser.Expression) {
		switch x := e.(type) {
		case *parser.AssignExpression:
			mark(x.Left, x.Value)
			if x.Value != nil {
				we(x.Value)
			}
		case *parser.IfExpression:
			if x.Condition != nil {
				we(x.Condition)
			}
			if x.Consequence != nil {
				for _, b := range x.Consequence.Statements {
					ws(b)
				}
			}
			if x.Alternative != nil {
				for _, b := range x.Alternative.Statements {
					ws(b)
				}
			}
		case *parser.GroupedExpression:
			we(x.Expression)
		case *parser.PrefixExpression:
			we(x.Right)
		case *parser.InfixExpression:
			we(x.Left)
			we(x.Right)
		case *parser.SurfaceMatch:
			walkSurfaceMatchChildren(x, nil,
				func(sub parser.Expression) { we(sub) },
				func(sub parser.Statement) { ws(sub) })
		case *parser.CallExpression:
			for _, a := range x.Arguments {
				we(a)
			}
		}
	}
	for _, b := range body.Statements {
		ws(b)
	}
	return set
}

// runIndexWriteCore 是 ValidateIndexWrite / THIR 两变体共享的走查主体。
// 本检查零 AST 型别直读：容器型别查询只走 sem.IdxLocalTypes（lower 预扫描
// 副表），故 view 目前无作用点——保留参数是为了三件套入口形态统一，且
// 未来基底型别查询迁 THIR 时不再改签名。
func runIndexWriteCore(program *parser.Program, mainFile string, view *THIRView) []ValidateResult {
	if program == nil {
		return nil
	}
	sem := program.Sem
	var results []ValidateResult
	seen := map[string]bool{}
	// capBases[curFunc] = 該函式內曾被 `with-cap(...)` 指派過的識別符名稱集合。
	// idxwrite 對此集合內的基底不報錯——with-cap 建立 len=0 容量緩衝，逐位元組
	// 填充靠直接下標寫入增長， checker 建議的替代形體對 len=0 緩衝會靜默產空字串。
	capBases := map[string]map[string]bool{}

	// 與 ValidateUnhandledIndex 同款：合併 std 的 vet 會讓同一份原始檔帶兩種
	// SourceFile 字串，去重鍵對路徑做正規化。
	canonPath := func(f string) string {
		if f == "" {
			return ""
		}
		if i := strings.Index(f, "/std/"); i >= 0 {
			return "std" + f[i+len("/std/"):]
		}
		if strings.HasPrefix(f, "std/") {
			return f
		}
		if a, err := filepath.Abs(f); err == nil {
			return a
		}
		return f
	}

	report := func(idx *parser.IndexExpression, curFile string, msg string, endCol int) {
		// 錨在基底識別符（`a` of `a[1] = 2`）而非 `[`：診斷跨到 EndColumn
		// 正好覆蓋整條指派，LSP 底線落在「哪個容器被直寫」上最直觀。
		// idx.Pos() 是 `[` 的位置（col 6），會讓底線從 `[` 起、漏掉容器名。
		p := idx.Pos()
		if id, ok := idx.Left.(*parser.Identifier); ok {
			p = id.Pos()
		}
		line, col := p.Line, p.Column
		key := fmt.Sprintf("%s|%d:%d", canonPath(curFile), line, col)
		if seen[key] {
			return
		}
		seen[key] = true
		results = append(results, ValidateResult{
			Line:      line,
			Column:    col,
			EndColumn: endCol,
			File:      curFile,
			Message:   msg,
			TraceID:   "idxwrite",
		})
	}

	// strIdxWriteMsg 是 place-match / ?= 两条 str|txt 索引写路径共用的诊断文案。
	// 两条路径互斥（no build 会把 ?= 降糖成 place-match；no vet 保留
	// UnwrapAssignStatement），但共用同一条消息与 i18n key，口径一致。
	strIdxWriteMsg := func() string {
		return i18n.T("stridxwr", "cannot write through an index of a str or txt (place-match `s[i]: { ok -> it = v }` is not allowed); strings are immutable positions: append with `s.push(c)` / `s.push-str(t)`, overwrite bytes with `s.fill(b)`, replace the whole value with `s = ...` / concatenation, or build a `[]byte` and call `to-str()`")
	}

	// structFields 局部建表（理由同 ValidateUnhandledIndex）。
	structFields := collectStructFields(program)
	// baseTypeOf 取索引基底容器的型別字串：支援直接變數、`.field`（隱式 self）、
	// `self.field`、鏈式與「元素作接收者」。與 parser 側同口徑，見
	// indexBaseContainerType。
	baseTypeOf := func(curFunc, selfType string, idx *parser.IndexExpression) string {
		return indexBaseContainerType(sem, structFields, curFunc, selfType, idx)
	}

	// 頂層腳本（curFunc == ""）的 str / txt 直寫補漏。
	//
	// indexBaseVarRaw 只查 IdxLocalTypes（按函數作用域），頂層 curFunc 是空字串
	// 恆查不到型別 —— 於是 `s str = with-cap(4)` ⏎ `s[0] = 89` 這種**腳本層**寫入
	// 一直是漏報，全域禁用 str 下標寫在腳本層形同開後門。
	//
	// 2026-11-12 起改用 collectTopLevelVarRawForIdx（頂層變數原始型別表），
	// 因為舊的 topStrNames 只處理 `*parser.Identifier` 基底，`b.t[0] = v`
	// （struct 欄位基底）永遠查不到。基底解析交給 topIndexBaseRaw。
	//
	// 🔴 仍然只認 str / txt 兩種型別，刻意不把頂層納入一般的容器判定：其它容器
	//（[]byte / []T / 固定陣列）的頂層判定是另一條獨立的歷史缺口
	//（見 indexBaseVarRaw 註解「頂層腳本是否納入是獨立議題」），本輪不動，
	// 以免順手把大量 `tests/*.no` 的頂層 []T 寫入一併翻成錯誤。
	topIdxTypes := collectTopLevelVarRawForIdx(program, view)
	// 結果參數（`f = () (out str) { … }`）的 str/txt 名單，理由同上。
	//
	// IdxLocalTypes 只登記函式體內的 `x T = …` 顯式標註，結果參數若在體內寫成
	// `out = with-cap(n)`（不帶標註）就查不到型別 —— `out[i] = v` 這個 str 緩衝
	// 建造的**經典形狀**因此整條漏報。這正是把 str 下標直寫禁掉要堵的那類代碼
	//（docs 舊範例 str.to-upper 就是 `out = with-cap(...)` + `out[i] = c`）。
	resStrTxtParams := map[string]map[string]bool{}

	// isContainerWriteBase 判定這個下標寫入是否落在 arr/vec/slice/str/txt 的
	// 容器基底上（**map 放行**：`m[k] = v` 是 put，任何鍵恒有定義、沒有越界分支）。
	// 基底形態不限於變數：`.limit[i]`（隱式 self）、`self.f[i]`、`a.b.f[i]` 一律
	// 納入 —— D11 之後「索引讀一律 option」的對稱要求，寫側不得再有 struct 欄位
	// 豁免區。
	isContainerWriteBase := func(curFunc, selfType string, idx *parser.IndexExpression) bool {
		// 基底型別必須先取：str / txt 的判定要排在 with-cap 豁免之前。
		lt := baseTypeOf(curFunc, selfType, idx)
		// 頂層腳本：IdxLocalTypes 查不到，改查頂層變數原始型別表（含 struct 欄位）。
		// 🔴 只允許把 str / txt 填進 lt，絕不寫 `lt = topIndexBaseRaw(...)` 的整體
		// 賦值 —— 那會讓頂層 []byte / []T / [N]T 的直寫一起翻紅（見該函式註解）。
		if lt == "" && curFunc == "" {
			if r := topIndexBaseRaw(topIdxTypes, structFields, idx.Left); r == "str" || r == "txt" {
				lt = r
			}
		}
		// 結果參數：`out = with-cap(n)` 沒標註時 IdxLocalTypes 查不到（見 resStrTxtParams）。
		if lt == "" && curFunc != "" {
			if id, ok := idx.Left.(*parser.Identifier); ok {
				funcKeys := []string{curFunc}
				if i := strings.Index(curFunc, "."); i >= 0 {
					funcKeys = append(funcKeys, curFunc[i+1:])
				}
				for _, cf := range funcKeys {
					if set, ok := resStrTxtParams[cf]; ok && set[id.Value] {
						// 這裡只需「非空且會命中下方早退」；str 與 txt 在此完全等價，
						// 故填 str 即可（不要據此字串做別的判斷）。
						lt = "str"
						break
					}
				}
			}
		}
		// str / txt 全域禁直寫（str 2026-11-11，txt 2026-11-12）：
		//
		// `s[i] = v` 過去靠下面的 with-cap 豁免放行，而該豁免同時也是「越界寫入
		// 已配置緩衝之外」的唯一來源 —— len=0 緩衝靠直寫增長，寫到 i >= cap 時
		// 就跨出配置區（見 codegen 的 ensureStrLongBuffer 增長護欄）。現在把這條
		// 豁免整條撤掉：
		//   - 逐位元組「構造」：一律 `x []byte = with-len-cap(n, n)` + `x[i] = b`
		//     + `x.slice(0, k).to-str()`（或 `x.to-str()`）；
		//   - 原位「變更」：`s.fill(val byte)` / place-match；
		//   - 增長：`s.push(c char)` / `s.push-str(s str)`（str）、
		//     `t.push(c char)` / `t.push-str(s)` / `t.push-txt(t)`（txt）。
		//
		// txt 與 str 同案處理的理由：`t[i] = v` 是**按碼點重編碼寫回**，長度會隨
		// 寫入隱式改變（i == 碼點數時等價追加、超 255 的部分靜默丟棄）—— 「一次
		// 下標寫偷偷改了長度」正是這條禁令要消滅的東西。txt 雖然沒有堆、沒有
		// 擴容，`_set-byte` 也只寫既有槽位，但長度照樣會被隱式改掉。
		//
		// 下標寫只剩 place-match `s[i]: { ok -> it = v }` —— 它由 D9 降糖產生的
		// 合成節點承載（IsSynthetic），本規則本來就跳過，且它以「讀」作閘門
		// （i >= len 靜默跳過），不會越界，也永不改變長度。
		//
		// 這不是「再多一種容器」：str 的元素是 char、txt 的元素也是 char，元素型別
		// 本身不是 option，所以下面「槽位即 option」的放行分支不會蓋到它們，
		// 這裡必須先返回。
		if lt == "str" || lt == "txt" {
			return true
		}
		// with-cap 豁免：基底若在本函式內曾被 `with-cap(...)` 指派過，它是
		// len=0 的容量緩衝，直接下標寫入是唯一能正確增長的寫法，不報 idxwrite。
		// 註：2026-11-11 起 str 已在上面提前返回，本豁免實際只服務
		// vec / []byte / arr 等非 str 容器。
		if ident, ok := idx.Left.(*parser.Identifier); ok && ident.Value != "" {
			funcKeys := []string{curFunc}
			if i := strings.Index(curFunc, "."); i >= 0 {
				funcKeys = append(funcKeys, curFunc[i+1:])
			}
			for _, cf := range funcKeys {
				if set, ok := capBases[cf]; ok && set[ident.Value] {
					return false
				}
			}
		}
		if lt == "" {
			return false
		}
		// 先判 map：`containerElemType("[str]i64")` 會把 map 誤判為陣列。
		if parser.IsMapTypeString(lt) {
			return false
		}
		elem := parser.ContainerElemType(lt)
		if elem == "" {
			return false
		}
		// 元素**本身**是 option（`[4]?i64` / `[]?i64` / `[K]?V`）⇒ 槽位承載的
		// 就是 ?T，`a[i] = v` 是「值 → option」的隱式提升（wrapOptionIfNeeded
		// 會包成 ok(v)），越界與否根本不影響這次寫入，故不是直寫錯誤。
		//
		// 這條與 D11 的「索引讀一律 option」互為對偶：讀 `a[i]` 因為**不確定
		// i 是否越界**才要 ?T；寫進一個本來就容納 ?T 的槽位沒有這個不確定性
		// ——值 T 提升為 ?T 永不失敗，所以既不需要 place-match 也不需要 `?=`。
		// 漏了這條，`slots [4]?i64` 這類「槽位即 option」的欄位只能靠 with-cap
		// 豁免，`self.slots[i] = v` 會被誤報 idxwrite。
		if ty.IsOptionRaw(elem) {
			return false
		}
		return true
	}

	// resolveFile 與 ValidateUnhandledIndex 同款：節點自帶 SourceFile 優先。
	resolveFile := func(nodeFile, curFile string) string {
		if nodeFile != "" {
			return nodeFile
		}
		if curFile != "" {
			return curFile
		}
		return mainFile
	}

	var walkStmt func(stmt parser.Statement, curFunc string, curFile, selfType string)
	var walkExpr func(e parser.Expression, curFunc string, curFile, selfType string)

	walkExpr = func(e parser.Expression, curFunc, curFile, selfType string) {
		if e == nil {
			return
		}
		switch x := e.(type) {
		case *parser.IfExpression:
			if x.Consequence != nil {
				for _, b := range x.Consequence.Statements {
					walkStmt(b, curFunc, curFile, selfType)
				}
			}
			if x.Alternative != nil {
				for _, b := range x.Alternative.Statements {
					walkStmt(b, curFunc, curFile, selfType)
				}
			}
		case *parser.GroupedExpression:
			walkExpr(x.Expression, curFunc, curFile, selfType)
		case *parser.PrefixExpression:
			walkExpr(x.Right, curFunc, curFile, selfType)
		case *parser.InfixExpression:
			walkExpr(x.Left, curFunc, curFile, selfType)
			walkExpr(x.Right, curFunc, curFile, selfType)
		case *parser.SurfaceMatch:
			// str / txt 不可索引修改：place-match `s[i]: { ok -> it = v }` 是
			// D9 直寫被 idxwrite 禁止後剩下的唯一寫回路徑，但 str 基底的
			// `it` 靜態型別是 char，右值稍不對就會被按位搬進 i8 槽（實測
			// `v str = 'b'` 寫成 0x01）。checker 必須在 surface 形態就攔下，
			// 讓 `no vet`（不走 lowering）也給出診斷。
			// 只攔「ok 臂真的寫了 it」；純讀取 match 仍合法。
			if idx, ok := x.Matched.(*parser.IndexExpression); ok {
				base := indexBaseContainerType(sem, structFields, curFunc, selfType, idx)
				if base == "str" || base == "txt" {
					hasWrite := false
					walkSurfaceMatchArmBodies(x, nil, func(stmts []parser.Statement) {
						for _, st := range stmts {
							switch n := st.(type) {
							case *parser.LetStatement:
								if n.Name != nil && n.Name.Value == "it" && n.Value != nil {
									hasWrite = true
								}
							case *parser.ExpressionStatement:
								if as, ok2 := n.Expression.(*parser.AssignExpression); ok2 && !as.IsSynthetic {
									if id, ok2 := as.Left.(*parser.Identifier); ok2 && id.Value == "it" {
										hasWrite = true
									}
								}
							}
						}
					})
					if hasWrite {
						report(idx, resolveFile(program.Sem.SourceFileOf(x), curFile), strIdxWriteMsg(), x.EndPos().Column)
					}
				}
			}
			// S1：臂體內的直寫下標（`a[1] = 2`）也要看得到。少了這一支，
			// 糖形態下整棵臂子樹對本規則不可見（診斷被靜默丟棄，而非報錯）。
			// 見 sugar_walk.go。
			walkSurfaceMatchChildren(x, nil,
				func(sub parser.Expression) { walkExpr(sub, curFunc, curFile, selfType) },
				func(sub parser.Statement) { walkStmt(sub, curFunc, curFile, selfType) })
		}
	}

	walkStmt = func(stmt parser.Statement, curFunc string, curFile, selfType string) {
		if stmt == nil {
			return
		}
		switch s := stmt.(type) {
		case *parser.FunctionDefinition:
			fcf := resolveFile(program.Sem.SourceFileOf(s), curFile)
			// 收集本函式內 by with-cap 構造過的基底，供 isContainerWriteBase 豁免。
			capBases[s.Name] = collectWithCapBases(s.Body)
			// 本函式的結果參數裡型別為 str / txt 的名字（見 resStrTxtParams）。
			if rs := collectStrTxtResultParams(view, s); len(rs) > 0 {
				resStrTxtParams[s.Name] = rs
			}
			// 方法接收者型別（見 indexBaseContainerType）：`.limit[i] = v` 這類
			// 欄位基底的容器型別全靠它查 struct 欄位表。
			fnSelf := ""
			if len(s.Results) > 0 && s.Results[0] != nil && s.Results[0].Name == "self" && s.Results[0].Type != nil {
				if st := declTypeOf(view, s.Results[0], s.Results[0].Type.String()); st != nil {
					fnSelf = ty.StripOptionRaw(st.Raw())
				}
			}
			if s.Body != nil {
				for _, b := range s.Body.Statements {
					walkStmt(b, s.Name, fcf, fnSelf)
				}
			}
			return
		case *parser.ExpressionStatement:
			if ae, ok := s.Expression.(*parser.AssignExpression); ok {
				// 合成節點跳過：D9 place-write 降糖自己就產生
				// `a[__idx] = __place`（IsSynthetic），不能把它當用戶直寫。
				if !ae.IsSynthetic {
					if idx, ok := ae.Left.(*parser.IndexExpression); ok {
						if isContainerWriteBase(curFunc, selfType, idx) {
							tgt := parser.ExprToString(ae.Left)
							val := parser.ExprToString(ae.Value)
							// 本语言 match 臂以换行分隔；`,` 與 `;` 均非臂分隔符，且 `;` 是注释
							// token。逗號形式 `{ ok -> it = v, -> _ }` 複製後被 parseExpression 的 default
							// 分支靜默吞掉、產生畸形臂（`-> _` 通配臂丟失），故推薦多行形式。
							msg := i18n.T("3lp1rtuc", "cannot assign through an index directly: `%s = %s`. An index read returns an option (nil when out of range), so writing straight through it turns an out-of-range access into an unchecked out-of-range write. Two correct spellings:\n  1) place-match: `it` in the ok arm is the element position, readable and writable\n     %s: {\n         ok -> it = %s\n         -> _\n     }\n  2) propagate the error (the enclosing function needs an option result parameter): `%s ?= %s`",
								tgt, val, tgt, val, tgt, val)
							report(idx, resolveFile(program.Sem.SourceFileOf(s), curFile), msg, s.EndPos().Column)
						}
					}
				}
			}
			if s.Expression != nil {
				walkExpr(s.Expression, curFunc, curFile, selfType)
			}
		case *parser.MultiAssignStatement:
			// `x, a[i] = f()`：下標出現在多指派目標裡，同樣是未經解包的直寫。
			for _, t := range s.Targets {
				if idx, ok := t.(*parser.IndexExpression); ok {
					if isContainerWriteBase(curFunc, selfType, idx) {
						tgt := parser.ExprToString(idx)
						msg := i18n.T("jwegl6bv", "multi-assignment target `%s` is written through an index without unwrapping: an index read returns an option (nil when out of range), so writing straight through it turns an out-of-range access into an unchecked out-of-range write. Split that target out into a place-match (`it` in the ok arm is the element position, readable and writable), or propagate with `?=` in a function that returns an option.",
							tgt)
						report(idx, resolveFile(program.Sem.SourceFileOf(s), curFile), msg, s.EndPos().Column)
					}
				}
			}
			if s.Value != nil {
				walkExpr(s.Value, curFunc, curFile, selfType)
			}
		case *parser.UnwrapAssignStatement:
			// `s[i] ?= v`：另一條 str|txt 索引寫路徑。no build 會把它降糖成
			// place-match 而在 lowering 層攔下；但 no vet 走 surface AST，
			// 保留 UnwrapAssignStatement（Target=IndexExpression），若不在這裡
			// 檢查就會漏報。與 place-match 同禁令、同診斷。非 str|txt 容器
			// 的 `?=` 是 D9 推薦寫法，必須放行。
			if s.Target != nil {
				if idx, ok := s.Target.(*parser.IndexExpression); ok {
					base := indexBaseContainerType(sem, structFields, curFunc, selfType, idx)
					if base == "str" || base == "txt" {
						report(idx, resolveFile(program.Sem.SourceFileOf(s), curFile), strIdxWriteMsg(), s.EndPos().Column)
					}
				}
			}
			if s.Value != nil {
				walkExpr(s.Value, curFunc, curFile, selfType)
			}
		case *parser.LetStatement:
			if s.Value != nil {
				walkExpr(s.Value, curFunc, curFile, selfType)
			}
		case *parser.ForStatement:
			if s.Init != nil {
				walkStmt(s.Init, curFunc, curFile, selfType)
			}
			if s.Condition != nil {
				walkExpr(s.Condition, curFunc, curFile, selfType)
			}
			if s.Update != nil {
				walkStmt(s.Update, curFunc, curFile, selfType)
			}
			if s.Body != nil {
				for _, b := range s.Body.Statements {
					walkStmt(b, curFunc, curFile, selfType)
				}
			}
		case *parser.BlockStatement:
			for _, b := range s.Statements {
				walkStmt(b, curFunc, curFile, selfType)
			}
		case *parser.BlockMatchStatement:
			// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
			for _, b := range blockMatchChildStatements(s) {
				walkStmt(b, curFunc, curFile, selfType)
			}
		}
	}

	for _, stmt := range program.Statements {
		walkStmt(stmt, "", mainFile, "")
	}
	return results
}

func checkStringConcatInStmt(view *THIRView, sem *parser.SemanticContext, stmt parser.Statement, file string) []ValidateResult {
	var results []ValidateResult
	if f := sem.SourceFileOf(stmt); f != "" {
		file = f
	}
	switch s := stmt.(type) {
	case *parser.ExpressionStatement:
		if s.Expression != nil {
			results = append(results, checkStringConcatInExpr(view, s.Expression, file)...)
		}
	case *parser.LetStatement:
		if s.Value != nil {
			results = append(results, checkStringConcatInExpr(view, s.Value, file)...)
		}
	case *parser.FunctionDefinition:
		if s.Body != nil {
			for _, bodyStmt := range s.Body.Statements {
				results = append(results, checkStringConcatInStmt(view, sem, bodyStmt, file)...)
			}
		}
	case *parser.BlockStatement:
		for _, bodyStmt := range s.Statements {
			results = append(results, checkStringConcatInStmt(view, sem, bodyStmt, file)...)
		}
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		for _, bodyStmt := range blockMatchChildStatements(s) {
			results = append(results, checkStringConcatInStmt(view, sem, bodyStmt, file)...)
		}
	case *parser.ReturnStatement:
		if s.ReturnValue != nil {
			results = append(results, checkStringConcatInExpr(view, s.ReturnValue, file)...)
		}
	case *parser.ForStatement:
		if s.Init != nil {
			results = append(results, checkStringConcatInStmt(view, sem, s.Init, file)...)
		}
		if s.Condition != nil {
			results = append(results, checkStringConcatInExpr(view, s.Condition, file)...)
		}
		if s.Update != nil {
			results = append(results, checkStringConcatInStmt(view, sem, s.Update, file)...)
		}
		if s.Body != nil {
			for _, bodyStmt := range s.Body.Statements {
				results = append(results, checkStringConcatInStmt(view, sem, bodyStmt, file)...)
			}
		}
	}
	return results
}

// isStringConcatSite 是 StringConcat 規則的單一判定口徑：`+` 且任一側為
// 字串拼接鏈的結果（見 isStringConcatChain），或兩側都確定為字串型別
// （THIR 精化）。ValidateStringConcat 的報告與 FixStringConcatOperators 的
// 改寫共用它——「lint 報什麼，fmt 就修什麼」，不出現第二套口徑。
//
// 2026-11-10 修：`'a' + x + 'b' + y + 'c'` 的 AST 是左結合的 InfixExpression
// 鏈，中間節點（如 `(... + 'b') + y`）兩側都不是字面量；THIR 又把外層 `+`
// 當成數值加法，給不出 str 型別 ⇒ 舊口徑漏報漏修，`no fmt` 只翻一半，
// 輸出 `'a' - x - 'b' + y - 'c'` 這種混合 `+`/`-` 的壞碼。現在「某一側
// 本身是拼接鏈」也算命中，整條鏈一致翻成 `-`。
func isStringConcatSite(view *THIRView, e *parser.InfixExpression) bool {
	if e.Operator != "+" {
		return false
	}
	if isStringConcatChain(view, e.Left) || isStringConcatChain(view, e.Right) {
		return true
	}
	// 6C-optional 第四批補報：`str_var + str_var`（兩側都確定為字串
	// 型別）也是字串拼接。保守口徑：兩側**都**確定為字串才報，
	// 任一側型別未知即不報（避免把數值 `+` 誤改成拼接 `-`）。
	return isStrConcatOperand(view, e.Left) && isStrConcatOperand(view, e.Right)
}

// isStringConcatChain 判斷運算元是否為「字串拼接鏈的結果」：
//
//   - 字串字面量（舊口徑的「任一側為 str 字面量」）
//   - '-' 中綴且鏈上確有字串（避免把數值減法 a - 1 誤當拼接）
//   - '+' 中綴且本身命中 isStringConcatSite（左結合鏈的上一節）
//   - 括號包裹時往內看一層
//
// 遞迴只沿運算元子樹向下，AST 無環；e 為 nil 或非上述節點時返回 false，
// 其餘型別（呼叫結果、欄位存取）仍交給 isStrConcatOperand 的保守精化。
func isStringConcatChain(view *THIRView, e parser.Expression) bool {
	switch x := e.(type) {
	case *parser.StringLiteral:
		return true
	case *parser.GroupedExpression:
		return isStringConcatChain(view, x.Expression)
	case *parser.InfixExpression:
		switch x.Operator {
		case "-":
			return isStringConcatChain(view, x.Left) || isStringConcatChain(view, x.Right)
		case "+":
			return isStringConcatSite(view, x)
		}
	}
	return false
}

// isStrConcatChainShape 是 isStringConcatChain 的無 view 形態版：只沿 AST
// 形態判定拼接鏈（字符串字面量 / 括號 / +/- 中綴）。供舊版
// ValidateUnhandledOverflow 使用，保證它與 THIR 版的 optunuse 診斷集合一致
// （thir_shadow_test 對拍兩版，口徑漂移會被抓到）。
func isStrConcatChainShape(e parser.Expression) bool {
	switch x := e.(type) {
	case *parser.StringLiteral:
		return true
	case *parser.GroupedExpression:
		return isStrConcatChainShape(x.Expression)
	case *parser.InfixExpression:
		if x.Operator == "-" || x.Operator == "+" {
			return isStrConcatChainShape(x.Left) || isStrConcatChainShape(x.Right)
		}
	}
	return false
}

// isStrConcatInfix 判定一個中綴節點是否為字符串拼接站點，覆蓋 Nolang 的
// 兩種形態：`-`（正規拼接）與 `+`（錯誤拼接寫法，ValidateStringConcat 會報）。
// 供 optunuse 的讀取收集使用：拼接不是 option 的消費，option 的位模式會被
// 直接拼進字符串（沉默泄漏）。
func isStrConcatInfix(view *THIRView, e *parser.InfixExpression) bool {
	if e == nil {
		return false
	}
	if view != nil {
		if isStringConcatSite(view, e) {
			return true
		}
		return e.Operator == "-" &&
			(isStringConcatChain(view, e.Left) || isStringConcatChain(view, e.Right))
	}
	// view==nil（ValidateUnhandledOverflow 舊版入口 / LSP）：走形態版拼接鏈，
	// 與上面 THIR 版同樣沿 +/- 鏈遞迴（如 `row - ' ' - v.to-str()`），避免
	// 兩版 optunuse 診斷集合漂移（thir_shadow_test 對拍會抓）。
	if e.Operator != "-" && e.Operator != "+" {
		return false
	}
	return isStrConcatChainShape(e.Left) || isStrConcatChainShape(e.Right)
}

func checkStringConcatInExpr(view *THIRView, expr parser.Expression, file string) []ValidateResult {
	var results []ValidateResult
	switch e := expr.(type) {
	case *parser.InfixExpression:
		if isStringConcatSite(view, e) {
			results = append(results, ValidateResult{
				TraceID: "a3yrogp1",
				File:    file,
				Line:    e.Token.Line,
				Column:  e.Token.Column,
				Message: i18n.T("a3yrogp1", "string concatenation: use '-' instead of '+'"),
			})
		}
		// Recurse into sub-expressions
		results = append(results, checkStringConcatInExpr(view, e.Left, file)...)
		results = append(results, checkStringConcatInExpr(view, e.Right, file)...)
	case *parser.CallExpression:
		for _, arg := range e.Arguments {
			results = append(results, checkStringConcatInExpr(view, arg, file)...)
		}
	case *parser.DotExpression:
		results = append(results, checkStringConcatInExpr(view, e.Receiver, file)...)
	case *parser.PrefixExpression:
		results = append(results, checkStringConcatInExpr(view, e.Right, file)...)
	case *parser.GroupedExpression:
		results = append(results, checkStringConcatInExpr(view, e.Expression, file)...)
	case *parser.IndexExpression:
		results = append(results, checkStringConcatInExpr(view, e.Left, file)...)
		results = append(results, checkStringConcatInExpr(view, e.Index, file)...)
	}
	return results
}

// isStrConcatOperand 報告運算元是否確定為字串型別（str / txt 家族）。
//
// 用途：StringConcat 的**型別精化補報**——`str_var + str_var` 是字串拼接
// （Nolang 用 `-` 拼接、`+` 不該用於 str），先前只認 StringLiteral 一侧而漏報。
// 判據走 THIRView.TypeOf（表達式級型別表，同 isFloatArithOperand）。
//
// 保守口徑：view 為 nil 或型別未知（回 ""）時返回 false → 不補報，維持舊版
// 「只認字面量」的報告集合。只有「確定為字串」才觸發。
func isStrConcatOperand(view *THIRView, e parser.Expression) bool {
	if view == nil || e == nil {
		return false
	}
	switch view.TypeOf(e) {
	case "str", "txt":
		return true
	}
	return false
}

// FixStringConcatOperators 把 ValidateStringConcat 報告的 `+` 字串拼接站點
// 就地翻轉為 `-`（走訪與判定口徑同報告側，見 isStringConcatSite）。`no fmt`
// 預設路徑在格式化前對糖 AST 調用本函數，formatter 由 AST 重渲染即完成
// 「自動替換」，用戶不必再手動改 HINT a3yrogp1。
//
// 只改 InfixExpression.Operator 欄位（不新建/搬移節點），對降糖與代碼生成
// 無旁路影響；冪等：翻轉後同一站點不再命中口徑，二次調用回傳 0。
// 回傳本次翻轉的站點數（0 = 未改動）。
func FixStringConcatOperators(program *parser.Program, view *THIRView) int {
	if program == nil {
		return 0
	}
	n := 0
	for _, stmt := range program.Statements {
		n += fixStringConcatInStmt(view, stmt)
	}
	return n
}

// fixStringConcatInStmt 與 checkStringConcatInStmt 同構（去掉檔案歸因），
// 兩者必須同步擴充走訪形態，否則會「報了不修」。
func fixStringConcatInStmt(view *THIRView, stmt parser.Statement) int {
	if stmt == nil {
		return 0
	}
	n := 0
	switch s := stmt.(type) {
	case *parser.ExpressionStatement:
		if s.Expression != nil {
			n += fixStringConcatInExpr(view, s.Expression)
		}
	case *parser.LetStatement:
		if s.Value != nil {
			n += fixStringConcatInExpr(view, s.Value)
		}
	case *parser.FunctionDefinition:
		if s.Body != nil {
			for _, bodyStmt := range s.Body.Statements {
				n += fixStringConcatInStmt(view, bodyStmt)
			}
		}
	case *parser.BlockStatement:
		for _, bodyStmt := range s.Statements {
			n += fixStringConcatInStmt(view, bodyStmt)
		}
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		for _, bodyStmt := range blockMatchChildStatements(s) {
			n += fixStringConcatInStmt(view, bodyStmt)
		}
	case *parser.ReturnStatement:
		if s.ReturnValue != nil {
			n += fixStringConcatInExpr(view, s.ReturnValue)
		}
	case *parser.ForStatement:
		if s.Init != nil {
			n += fixStringConcatInStmt(view, s.Init)
		}
		if s.Condition != nil {
			n += fixStringConcatInExpr(view, s.Condition)
		}
		if s.Update != nil {
			n += fixStringConcatInStmt(view, s.Update)
		}
		if s.Body != nil {
			for _, bodyStmt := range s.Body.Statements {
				n += fixStringConcatInStmt(view, bodyStmt)
			}
		}
	}
	return n
}

// fixStringConcatInExpr 與 checkStringConcatInExpr 同構（遞歸形態一致，
// 命中處由報告改為翻轉運算符）。
func fixStringConcatInExpr(view *THIRView, expr parser.Expression) int {
	var n int
	switch e := expr.(type) {
	case *parser.InfixExpression:
		if isStringConcatSite(view, e) {
			e.Operator = "-"
			n++
		}
		// Recurse into sub-expressions
		n += fixStringConcatInExpr(view, e.Left)
		n += fixStringConcatInExpr(view, e.Right)
	case *parser.CallExpression:
		for _, arg := range e.Arguments {
			n += fixStringConcatInExpr(view, arg)
		}
	case *parser.DotExpression:
		n += fixStringConcatInExpr(view, e.Receiver)
	case *parser.PrefixExpression:
		n += fixStringConcatInExpr(view, e.Right)
	case *parser.GroupedExpression:
		n += fixStringConcatInExpr(view, e.Expression)
	case *parser.IndexExpression:
		n += fixStringConcatInExpr(view, e.Left)
		n += fixStringConcatInExpr(view, e.Index)
	}
	return n
}

// ─────────────────────────────────────────────────────────────
// char 與非數值運算元的算術
// ─────────────────────────────────────────────────────────────

// ValidateCharArith 拒絕「char 與沒有數值意義的運算元做算術」。
//
// Nolang 的引號：`"..."` 是 char 字面量，`'...'` 是 str 字面量（即使只有一個碼點）。
// char 是 i32 碼點，與整數 / char / str 都能組合：
//
//	"x" - 1       ; 115     整數
//	"x" - c       ; 23      char
//	"x" - "y"     ; -1      char 差值（可為負 ⇒ char 算術按有號 i32 看）
//	"x" - s       ; "xhi"   str（char 隱式轉成單字元字串）
//
// 但 bool / f64 / 結構體 / 容器沒有位元組語意。舊行為把 bool 當 1、把 f64 截成 1，
// `"x" - flag` 靜默得到 119 —— 一個看似合理、實則毫無意義的數字，而且與
// `'x' - flag` 的 "xtrue"（str 拼接）不一致。這類組合一律報錯，逼出真正的意圖。
//
// 判據走 THIRView.TypeOf（表達式級型別表）：只認「確定為 char」與「確定為非數值」，
// 任一側型別未知即不報（與 StringConcat 的型別精化同屬保守口徑）。
func ValidateCharArith(program *parser.Program, view *THIRView) []ValidateResult {
	if program == nil || view == nil {
		return nil
	}
	var results []ValidateResult
	for _, stmt := range program.Statements {
		results = append(results, checkCharArithInStmt(view, program.Sem, stmt, program.Sem.SourceFileOf(stmt))...)
	}
	return results
}

func checkCharArithInStmt(view *THIRView, sem *parser.SemanticContext, stmt parser.Statement, file string) []ValidateResult {
	var results []ValidateResult
	if f := sem.SourceFileOf(stmt); f != "" {
		file = f
	}
	switch s := stmt.(type) {
	case *parser.ExpressionStatement:
		if s.Expression != nil {
			results = append(results, checkCharArithInExpr(view, s.Expression, file)...)
		}
	case *parser.LetStatement:
		if s.Value != nil {
			results = append(results, checkCharArithInExpr(view, s.Value, file)...)
		}
	case *parser.FunctionDefinition:
		if s.Body != nil {
			for _, bodyStmt := range s.Body.Statements {
				results = append(results, checkCharArithInStmt(view, sem, bodyStmt, file)...)
			}
		}
	case *parser.BlockStatement:
		for _, bodyStmt := range s.Statements {
			results = append(results, checkCharArithInStmt(view, sem, bodyStmt, file)...)
		}
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		for _, bodyStmt := range blockMatchChildStatements(s) {
			results = append(results, checkCharArithInStmt(view, sem, bodyStmt, file)...)
		}
	case *parser.ReturnStatement:
		if s.ReturnValue != nil {
			results = append(results, checkCharArithInExpr(view, s.ReturnValue, file)...)
		}
	case *parser.ForStatement:
		if s.Init != nil {
			results = append(results, checkCharArithInStmt(view, sem, s.Init, file)...)
		}
		if s.Condition != nil {
			results = append(results, checkCharArithInExpr(view, s.Condition, file)...)
		}
		if s.Update != nil {
			results = append(results, checkCharArithInStmt(view, sem, s.Update, file)...)
		}
		if s.Body != nil {
			for _, bodyStmt := range s.Body.Statements {
				results = append(results, checkCharArithInStmt(view, sem, bodyStmt, file)...)
			}
		}
	}
	return results
}

func checkCharArithInExpr(view *THIRView, expr parser.Expression, file string) []ValidateResult {
	var results []ValidateResult
	switch e := expr.(type) {
	case *parser.InfixExpression:
		if isCharArithOperator(e.Operator) {
			if bad, badType, ok := charArithBadOperand(view, e); ok {
				results = append(results, ValidateResult{
					TraceID: "k2m9xq4t",
					File:    file,
					Line:    e.Token.Line,
					Column:  e.Token.Column,
					Message: i18n.T("k2m9xq4t",
						"cannot apply arithmetic between `char` and `%s` (%s): a char is a single code point (i32) and only combines with integers, chars or strings. If you meant string concatenation, use a string literal — `'x' - %s` renders the operand through to-str",
						bad, badType, bad),
				})
			}
		}
		results = append(results, checkCharArithInExpr(view, e.Left, file)...)
		results = append(results, checkCharArithInExpr(view, e.Right, file)...)
	case *parser.CallExpression:
		for _, arg := range e.Arguments {
			results = append(results, checkCharArithInExpr(view, arg, file)...)
		}
	case *parser.DotExpression:
		results = append(results, checkCharArithInExpr(view, e.Receiver, file)...)
	case *parser.PrefixExpression:
		results = append(results, checkCharArithInExpr(view, e.Right, file)...)
	case *parser.GroupedExpression:
		results = append(results, checkCharArithInExpr(view, e.Expression, file)...)
	case *parser.IndexExpression:
		results = append(results, checkCharArithInExpr(view, e.Left, file)...)
		results = append(results, checkCharArithInExpr(view, e.Index, file)...)
	}
	return results
}

// isCharArithOperator reports whether op is arithmetic a char can take part in.
// Ordering/equality operators are out of scope here (ValidateStrOrdering owns
// those); bitwise operators are excluded because char is not a bit container.
func isCharArithOperator(op string) bool {
	switch op {
	case "+", "-", "*", "/", "%":
		return true
	}
	return false
}

// charArithBadOperand returns the offending operand — its source text and its
// type — when an arithmetic infix pairs a `char` with a value that has no
// numeric meaning.
func charArithBadOperand(view *THIRView, e *parser.InfixExpression) (string, string, bool) {
	lt, rt := view.TypeOf(e.Left), view.TypeOf(e.Right)
	if lt == "char" && isNonNumericType(rt) {
		return parser.ExprToString(e.Right), rt, true
	}
	if rt == "char" && isNonNumericType(lt) {
		return parser.ExprToString(e.Left), lt, true
	}
	return "", "", false
}

// isNonNumericType reports whether raw names a type with no byte/numeric
// meaning. Unknown ("") and unions are deliberately NOT flagged: an unresolved
// spelling must not turn into a false positive, and a union such as `num`
// carries an integer branch.
func isNonNumericType(raw string) bool {
	if raw == "" {
		return false
	}
	t := thirPool.Parse(raw)
	if t == nil {
		return false
	}
	switch t.Canonical().Kind {
	case ty.Bool, ty.Float:
		// No byte/numeric meaning for a code point. `"x" - 1.5` used to
		// truncate the double to 1 and answer 119.
		return true
	case ty.Int, ty.Char, ty.Str, ty.Txt, ty.Union, ty.Invalid, ty.Void:
		return false
	}
	// struct / map / slice / array / option / ptr / func / view
	return true
}

// ─────────────────────────────────────────────────────────────
// s[i] 性能告警（str/txt 码点下标 O(n)）
// ─────────────────────────────────────────────────────────────

// ValidateStrIndexComplexity 针对 str/txt 的 s[i] 码点下标给出性能告警。
//
// nolang 中 s[i] 的语义是「第 i 个码点（字符）」：当编译器无法证明 s 为纯 ASCII
// （0-127）时，每次下标都必须从串首前向迭代 UTF-8 才能定位第 i 个码点，时间复杂度
// O(n)。只有当 s 可被证明为纯 ASCII（字节数 == 码点数）时，下标退化为一次直接定址 O(1)。
//
// 本 lint 不禁止语法（warning 而非 error），仅提示：
//   - 若该串确实只会是 ASCII，声明时加 #{ascii} 或赋值为 ASCII 字面量即可获 O(1)；
//   - 若实际需要的是「第 i 个字节」，请用 s.byte(i)（永远 O(1)，供 UTF-8 编解码等使用）；
//   - 若需要遍历每个字符，直接 for c in s 即可（s[i] 本身已是码点）。
//
// 与 build/llvm/strchar_at.go 的 collectAsciiVars 证明规则保持一致，
// 使告警与实际生成的 O(1)/O(n) 路径一致。
// ValidateStrIndexComplexity 检查「在 for 循环体内对未证明为纯 ASCII 的 str/txt
// 使用 s[i] 下标」这一 O(n²) 反模式，给出 WARNING 级静态告警（不禁止语法）。
//
// 设计要点：
//   - 仅在循环体内告警。单独一次 s[i]（如 s[5]）只是 O(n)，不是性能灾难；真正反模式
//     是手动按码点下标遍历（for i <- [0..s.count()): { s[i] }），每次下标都从串首前向
//     迭代 UTF-8，整体退化为 O(n²)。
//   - 用节点级 file（从顶层语句的 SourceFile 继承、进入函数体时更新为该函数 SourceFile）
//     判定是否位于标准库 src/std/*，从而跳过 std 内部代码。合併模式下 std 与用户代码
//     行号都以 1 为基准相互重叠，行号→文件单映射会误判，故一律走节点级判定。
//   - 与 build/llvm/strchar_at.go 的 collectAsciiVars 证明规则保持一致，使告警与实际
//     生成的 O(1)/O(n) 路径一致：可证明 ASCII 时 s[i] 为 O(1)，不告警。
//
// 旧版入口（view=nil）；THIR 侧变体见 ValidateStrIndexComplexityTHIR。
func ValidateStrIndexComplexity(program *parser.Program) []ValidateResult {
	return runStrIndexCore(program, nil)
}

// runStrIndexCore 是 ValidateStrIndexComplexity / THIR 两变体共享的收集 + 走查
// 主体。view 只作用于 collectStrIndexTypes 的声明登记值（scopeTypes /
// funcReturns 的声明来源三处，经 declTypeOf）；exprTypeString 的推断面
// （字面量→str、标识符传播、调用回传）与 asciiVars 收集保持 AST 来源。
func runStrIndexCore(program *parser.Program, view *THIRView) []ValidateResult {
	var results []ValidateResult
	if program == nil {
		return nil
	}
	sem := program.Sem

	// 第一遍：收集可证明为纯 ASCII 的变量名，规则与 codegen 一致；同时自建
	// 类型表（scopeTypes[funcName][varName]）与函数返回类型表。自建类型表避免依赖
	// SemanticContext.VarTypes / FuncVarTypes —— 那些 map 会被全程序（含 std）污染，
	// 在 no vet 合併模式下查到的类型不可靠。
	asciiVars := map[string]bool{}
	scopeTypes := map[string]map[string]string{}
	funcReturns := map[string]string{}
	collectStrIndexTypes(program.Statements, sem, "", scopeTypes, funcReturns, asciiVars, view)

	for _, stmt := range program.Statements {
		results = append(results, checkStrIndexInStmt(stmt, sem, asciiVars, scopeTypes, "", false, program.Sem.SourceFileOf(stmt))...)
	}
	return results
}

// collectStrIndexAscii 收集可证明为纯 ASCII 的字符串变量，规则镜像 codegen 的
// collectAsciiVars：显式 #{ascii} 注解、字符串字面量、标识符传播、- 拼接两侧均 ASCII。
// funcName 用于 asciiVars 的作用域限定键（见 strIndexAsciiKey）。
func collectStrIndexAscii(stmts []parser.Statement, sem *parser.SemanticContext, asciiVars map[string]bool, funcName string) {
	for _, s := range stmts {
		switch st := s.(type) {
		case *parser.LetStatement:
			noteStrIndexASCIILet(st, sem, asciiVars, funcName)
			scanStrIndexExpr(st.Value, sem, asciiVars, funcName)
		case *parser.FunctionDefinition:
			if st.Body != nil {
				collectStrIndexAscii(st.Body.Statements, sem, asciiVars, st.Name)
			}
		case *parser.BlockStatement:
			collectStrIndexAscii(st.Statements, sem, asciiVars, funcName)
		case *parser.BlockMatchStatement:
			// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
			collectStrIndexAscii(blockMatchChildStatements(st), sem, asciiVars, funcName)
		case *parser.ExpressionStatement:
			scanStrIndexExpr(st.Expression, sem, asciiVars, funcName)
		case *parser.ReturnStatement:
			scanStrIndexExpr(st.ReturnValue, sem, asciiVars, funcName)
		}
	}
}

// collectStrIndexTypes 自建类型表（scopeTypes）与函数返回类型表（funcReturns），
// 从 AST 直接抽取，绕过被全程序污染的 SemanticContext.VarTypes。
//   - 显式类型注解 let x: str = ... → "str"
//   - 字符串字面量 let x = '...' → "str"
//   - 标识符传播 let x = y → 沿用 y 的类型
//   - 函数调用 let x = f() → 沿用 f 的返回类型
//   - 函数参数与返回类型也一并记录
//
// 同时顺带收集 asciiVars（调用 noteStrIndexASCIILet / scanStrIndexExpr）。
// view 非 nil 时声明登记值（let 声明型別 / param / funcReturns）经 declTypeOf
// 改读 THIR 副表；推断面（字面量、标识符传播、调用回传）保持 AST。
func collectStrIndexTypes(stmts []parser.Statement, sem *parser.SemanticContext, funcName string, scopeTypes map[string]map[string]string, funcReturns map[string]string, asciiVars map[string]bool, view *THIRView) {
	ensureScope := func(fn string) map[string]string {
		if scopeTypes[fn] == nil {
			scopeTypes[fn] = map[string]string{}
		}
		return scopeTypes[fn]
	}
	for _, s := range stmts {
		// std 檔案不參與收集。no vet 合併模式會把整個標準庫併入 program，而
		// asciiVars/scopeTypes 是以「變數名」為鍵（非作用域限定）。std 裡有大量
		// 名為 s / n / i / out / pos / val / target / limit … 的區域變數被賦予 ASCII
		// 字面量，一旦進入 asciiVars，使用者程式碼中的同名變數就會被誤判為
		// 「已證明純 ASCII」，使 STR_INDEX_COMPLEXITY 告警完全失效（實測 s 被 std 污染）。
		// std 本來也在回報端被 isStdSourceFile 跳過，此處提前排除可同時避免污染。
		if isStdSourceFile(sem.SourceFileOf(s)) {
			continue
		}
		switch st := s.(type) {
		case *parser.LetStatement:
			if st.Name != nil {
				scope := ensureScope(funcName)
				scope[st.Name.Value] = exprTypeString(st, st.Type, st.Value, scopeTypes, funcName, funcReturns, view)
			}
			noteStrIndexASCIILet(st, sem, asciiVars, funcName)
			scanStrIndexExpr(st.Value, sem, asciiVars, funcName)
		case *parser.FunctionDefinition:
			scope := ensureScope(st.Name)
			for _, p := range st.FuncSignature.Parameters {
				scope[p.Name] = declTypeOfRaw(view, p, typeNodeString(p.Type))
			}
			// declaredResults drops the implicit `self` receiver of methods.
			if rs := declaredResults(st); len(rs) > 0 {
				funcReturns[st.Name] = declTypeOfRaw(view, rs[0], typeNodeString(rs[0].Type))
			}
			if st.Body != nil {
				collectStrIndexTypes(st.Body.Statements, sem, st.Name, scopeTypes, funcReturns, asciiVars, view)
			}
		case *parser.BlockStatement:
			collectStrIndexTypes(st.Statements, sem, funcName, scopeTypes, funcReturns, asciiVars, view)
		case *parser.BlockMatchStatement:
			// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
			collectStrIndexTypes(blockMatchChildStatements(st), sem, funcName, scopeTypes, funcReturns, asciiVars, view)
		case *parser.ExpressionStatement:
			scanStrIndexExpr(st.Expression, sem, asciiVars, funcName)
		case *parser.ReturnStatement:
			scanStrIndexExpr(st.ReturnValue, sem, asciiVars, funcName)
		}
	}
}

// exprTypeString 推断一个 let 绑定的类型字符串。node 是 let 语句本身（供
// declTypeOf 查 THIR 副表）；显式宣告（typ != nil）走 declTypeOf，推断面
// （字面量、标识符传播、调用回传）保持 AST 来源——影子期禁换源。
func exprTypeString(node parser.Node, typ parser.Type, val parser.Expression, scopeTypes map[string]map[string]string, funcName string, funcReturns map[string]string, view *THIRView) string {
	if typ != nil {
		return declTypeOfRaw(view, node, typeNodeString(typ))
	}
	switch v := val.(type) {
	case *parser.StringLiteral:
		return "str"
	case *parser.Identifier:
		if t := lookupVarType(scopeTypes, funcName, v.Value); t != "" {
			return t
		}
	case *parser.CallExpression:
		if fname := callName(v.Function); fname != "" {
			if r, ok := funcReturns[fname]; ok {
				return r
			}
		}
	}
	return ""
}

// typeNodeString 将 AST 类型节点转为规范类型名（如 "str" / "txt"）。
func typeNodeString(t parser.Type) string {
	if t == nil {
		return ""
	}
	if nt, ok := t.(*parser.NamedType); ok {
		return nt.Value
	}
	return t.String()
}

// callName 提取调用表达式的函数名（Identifier 或 DotExpression 的 property）。
func callName(fn parser.Expression) string {
	switch f := fn.(type) {
	case *parser.Identifier:
		return f.Value
	case *parser.DotExpression:
		return f.Property
	}
	return ""
}

// lookupVarType 在自建类型表中按 (funcName, name) 查找变量类型，回退到全局作用域。
// 返回 "" 表示无法确定类型（调用方应跳过告警以避免误报）。
func lookupVarType(scopeTypes map[string]map[string]string, funcName, name string) string {
	if funcName != "" {
		if m, ok := scopeTypes[funcName]; ok {
			if t, ok := m[name]; ok {
				return t
			}
		}
	}
	if m, ok := scopeTypes[""]; ok {
		if t, ok := m[name]; ok {
			return t
		}
	}
	return ""
}

// strIndexAsciiKey 是 asciiVars 的作用域限定鍵。
//
// 「已證明純 ASCII」是**每個變數宣告**的性質，不是名稱的性質。原本 asciiVars 以裸
// 變數名為鍵，於是不同函式裡同名的區域變數（s / n / i / out / pos / val / target …）
// 會互相污染：只要任一處賦了 ASCII 字面量，其他所有同名變數都被誤判為「已證明
// ASCII」，使 STR_INDEX_COMPLEXITY 對這些名字**靜默失效**。以 funcName + NUL + name
// 為鍵即可消除同名跨作用域污染。頂層語句的 funcName 為 ""。
func strIndexAsciiKey(funcName, name string) string {
	return funcName + "\x00" + name
}

func noteStrIndexASCIILet(st *parser.LetStatement, sem *parser.SemanticContext, asciiVars map[string]bool, funcName string) {
	if st == nil || st.Name == nil {
		return
	}
	proven := hasStrIndexASCIIAnnotation(sem, st)
	if !proven {
		switch v := st.Value.(type) {
		case *parser.StringLiteral:
			proven = isASCIIString(v.Value)
		case *parser.Identifier:
			proven = asciiVars[strIndexAsciiKey(funcName, v.Value)]
		case *parser.InfixExpression:
			if v.Operator == "-" {
				l, lok := v.Left.(*parser.Identifier)
				r, rok := v.Right.(*parser.Identifier)
				if lok && rok {
					proven = asciiVars[strIndexAsciiKey(funcName, l.Value)] && asciiVars[strIndexAsciiKey(funcName, r.Value)]
				}
				if lr, ok := v.Left.(*parser.StringLiteral); ok {
					lok = isASCIIString(lr.Value)
				}
				if rr, ok := v.Right.(*parser.StringLiteral); ok {
					rok = isASCIIString(rr.Value)
				}
				if lok && rok {
					proven = true
				}
			}
		}
	}
	if proven {
		asciiVars[strIndexAsciiKey(funcName, st.Name.Value)] = true
	}
}

func hasStrIndexASCIIAnnotation(sem *parser.SemanticContext, n parser.Node) bool {
	if sem == nil || n == nil {
		return false
	}
	for _, e := range sem.AnnotationsOf(n) {
		if e != nil && e.Key == "ascii" {
			return true
		}
	}
	return false
}

func scanStrIndexExpr(e parser.Expression, sem *parser.SemanticContext, asciiVars map[string]bool, funcName string) {
	switch x := e.(type) {
	case *parser.SurfaceMatch:
		// S1：糖形態 match。對應 IfExpression 分支：只走各臂 Body（不校 Condition /
		// Matched，與降糖 IfExpression 只走 Consequence/Alternative 一致）。
		for i := range x.Arms {
			arm := &x.Arms[i]
			if arm.Body != nil {
				collectStrIndexAscii(arm.Body.Statements, sem, asciiVars, funcName)
			}
		}
	case *parser.IfExpression:
		if x.Consequence != nil {
			collectStrIndexAscii(x.Consequence.Statements, sem, asciiVars, funcName)
		}
		if x.Alternative != nil {
			collectStrIndexAscii(x.Alternative.Statements, sem, asciiVars, funcName)
		}
	case *parser.FunctionLiteral:
		if x.Body != nil {
			collectStrIndexAscii(x.Body.Statements, sem, asciiVars, funcName)
		}
	case *parser.CallExpression:
		scanStrIndexExpr(x.Function, sem, asciiVars, funcName)
		for _, a := range x.Arguments {
			scanStrIndexExpr(a, sem, asciiVars, funcName)
		}
	}
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// isStrLikeType 报告 surface 类型是否为 str/txt 系列。
// 同时兼容未来 str.ascii / txt.ascii 声明类型（含 ascii 字样）。
func isStrLikeType(t string) bool {
	switch t {
	case "str", "txt":
		return true
	}
	return strings.Contains(t, "ascii")
}

// isStdSourceFile 报告路径是否属于标准库（src/std/*）。no vet 合併模式会把 std 语句
// 并入 program，为避免对 std 内部代码刷屏告警，遇到 std 文件直接跳过。
func isStdSourceFile(path string) bool {
	if path == "" {
		return false
	}
	clean := filepath.ToSlash(path)
	for _, seg := range strings.Split(clean, "/") {
		if seg == "std" {
			return true
		}
	}
	return false
}

// checkStrIndexInStmt 递归遍历语句，收集其中的 IndexExpression 进行告警判定。
// funcName 为当前所在函数名（用于 scopeTypes 解析函数局部变量类型），顶层为 ""。
// scopeTypes 为自建类型表（见 collectStrIndexTypes）；sem 仍保留以兼容调用方。
// inLoop 表示当前是否处于某个 for 循环体内部 —— 仅在循环体里对 str/txt 做 s[i]
// 下标才告警（即手动按码点下标遍历的 O(n²) 反模式），单独一次下标（如 s[5]）或
// 直接 for c <- s 遍历不告警。
// checkStrIndexInStmt 递归遍历语句，收集其中的 IndexExpression 进行告警判定。
// funcName 为当前所在函数名（用于 scopeTypes 解析函数局部变量类型），顶层为 ""。
// scopeTypes 为自建类型表（见 collectStrIndexTypes）；sem 仍保留以兼容调用方。
// inLoop 表示当前是否处于某个 for 循环体内部 —— 仅在循环体里对 str/txt 做 s[i]
// 下标才告警（即手动按码点下标遍历的 O(n²) 反模式），单独一次下标（如 s[5]）或
// 直接 for c <- s 遍历不告警。
// file 为当前节点所属来源文件（从顶层语句的 SourceFile 继承，进入函数体时更新为该
// 函数的 SourceFile）。合併模式下 std 与用户代码的行号都以 1 为基准相互重叠，无法用
// 「行号→文件」单映射区分，故改用节点级 file 判定 —— std 文件（src/std/*）直接跳过。
func checkStrIndexInStmt(stmt parser.Statement, sem *parser.SemanticContext, asciiVars map[string]bool, scopeTypes map[string]map[string]string, funcName string, inLoop bool, file string) []ValidateResult {
	var results []ValidateResult
	if stmt == nil {
		return results
	}
	switch s := stmt.(type) {
	case *parser.ExpressionStatement:
		if s.Expression != nil {
			results = append(results, checkStrIndexInExpr(s.Expression, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
		}
	case *parser.LetStatement:
		if s.Value != nil {
			results = append(results, checkStrIndexInExpr(s.Value, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
		}
	case *parser.MultiAssignStatement:
		for _, t := range s.Targets {
			results = append(results, checkStrIndexInExpr(t, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
		}
		if s.Value != nil {
			results = append(results, checkStrIndexInExpr(s.Value, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
		}
	case *parser.UnwrapAssignStatement:
		if s.Value != nil {
			results = append(results, checkStrIndexInExpr(s.Value, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
		}
	case *parser.ReturnStatement:
		if s.ReturnValue != nil {
			results = append(results, checkStrIndexInExpr(s.ReturnValue, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
		}
	case *parser.FunctionDefinition:
		// 函数体沿用该函数自身的来源文件（std 函数 → src/std/*，据此跳过其内部代码）。
		fnFile := sem.SourceFileOf(s)
		if fnFile == "" {
			fnFile = file
		}
		if s.Body != nil {
			for _, b := range s.Body.Statements {
				results = append(results, checkStrIndexInStmt(b, sem, asciiVars, scopeTypes, s.Name, false, fnFile)...)
			}
		}
	case *parser.BlockStatement:
		for _, b := range s.Statements {
			results = append(results, checkStrIndexInStmt(b, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
		}
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		for _, b := range blockMatchChildStatements(s) {
			results = append(results, checkStrIndexInStmt(b, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
		}
	case *parser.ForStatement:
		// 循环头（Init/Condition/Update）不算「遍历体」，沿用当前 inLoop；
		// 仅循环体进入 inLoop=true，使 s[i] 在循环体内才触发告警。
		if s.Init != nil {
			results = append(results, checkStrIndexInStmt(s.Init, sem, asciiVars, scopeTypes, funcName, false, file)...)
		}
		if s.Condition != nil {
			results = append(results, checkStrIndexInExpr(s.Condition, sem, asciiVars, scopeTypes, funcName, false, file)...)
		}
		if s.Update != nil {
			results = append(results, checkStrIndexInStmt(s.Update, sem, asciiVars, scopeTypes, funcName, false, file)...)
		}
		if s.Body != nil {
			for _, b := range s.Body.Statements {
				results = append(results, checkStrIndexInStmt(b, sem, asciiVars, scopeTypes, funcName, true, file)...)
			}
		}
	}
	return results
}

// checkStrIndexInExpr 递归遍历表达式，对循环体内 str/txt 的 s[i] 下标（未证明 ASCII）
// 发出告警 —— 即手动按码点下标遍历的 O(n²) 反模式。
// checkStrIndexInExpr 递归遍历表达式，对循环体内 str/txt 的 s[i] 下标（未证明 ASCII）
// 发出告警 —— 即手动按码点下标遍历的 O(n²) 反模式。
// funcName 含义同 checkStrIndexInStmt；scopeTypes 为自建类型表；file 为当前节点所属
// 来源文件（节点级，避开合併模式下 std/用户行号重叠）；inLoop 表示当前是否处于 for
// 循环体内部，仅此时才告警。
func checkStrIndexInExpr(e parser.Expression, sem *parser.SemanticContext, asciiVars map[string]bool, scopeTypes map[string]map[string]string, funcName string, inLoop bool, file string) []ValidateResult {
	var results []ValidateResult
	if e == nil {
		return results
	}
	switch x := e.(type) {
	case *parser.IndexExpression:
		if inLoop && !isStdSourceFile(file) {
			if id, ok := x.Left.(*parser.Identifier); ok {
				dt := lookupVarType(scopeTypes, funcName, id.Value)
				dok := dt != ""
				if dok && isStrLikeType(dt) && !asciiVars[strIndexAsciiKey(funcName, id.Value)] {
					results = append(results, ValidateResult{
						Line:    x.Token.Line,
						Column:  x.Token.Column,
						File:    file,
						Message: i18n.T("iyvzh49e", "indexing a str/txt with s[i] inside a loop is O(n^2): each index has to walk the UTF-8 encoding from the start of the string to reach codepoint i, and the loop repeats that work. Options: (1) to iterate characters, use `c <- s` directly (it iterates by codepoint, O(n)); (2) if you only need bytes, use `s.byte(i)`; (3) if the string is provably pure ASCII (annotate the declaration with `#{ascii}`, or assign an ASCII literal), `s[i]` is O(1)."),
						TraceID: "iyvzh49e",
					})
				}
			}
		}
		results = append(results, checkStrIndexInExpr(x.Left, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
		results = append(results, checkStrIndexInExpr(x.Index, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
	case *parser.InfixExpression:
		results = append(results, checkStrIndexInExpr(x.Left, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
		results = append(results, checkStrIndexInExpr(x.Right, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
	case *parser.PrefixExpression:
		results = append(results, checkStrIndexInExpr(x.Right, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
	case *parser.GroupedExpression:
		results = append(results, checkStrIndexInExpr(x.Expression, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
	case *parser.DotExpression:
		results = append(results, checkStrIndexInExpr(x.Receiver, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
	case *parser.AssignExpression:
		results = append(results, checkStrIndexInExpr(x.Left, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
		results = append(results, checkStrIndexInExpr(x.Value, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
	case *parser.CallExpression:
		results = append(results, checkStrIndexInExpr(x.Function, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
		for _, a := range x.Arguments {
			results = append(results, checkStrIndexInExpr(a, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
		}
	case *parser.SurfaceMatch:
		// S1：糖形態 match。對應 IfExpression 分支：只走各臂 Condition /
		// MultiValuePatterns / Body（不校 Matched）。
		for i := range x.Arms {
			arm := &x.Arms[i]
			if arm.Condition != nil {
				results = append(results, checkStrIndexInExpr(arm.Condition, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
			}
			for _, vp := range arm.MultiValuePatterns {
				if vp != nil {
					results = append(results, checkStrIndexInExpr(vp, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
				}
			}
			if arm.Body != nil {
				for _, b := range arm.Body.Statements {
					results = append(results, checkStrIndexInStmt(b, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
				}
			}
		}
	case *parser.IfExpression:
		if x.Condition != nil {
			results = append(results, checkStrIndexInExpr(x.Condition, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
		}
		if x.Consequence != nil {
			for _, b := range x.Consequence.Statements {
				results = append(results, checkStrIndexInStmt(b, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
			}
		}
		if x.Alternative != nil {
			for _, b := range x.Alternative.Statements {
				results = append(results, checkStrIndexInStmt(b, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
			}
		}
	case *parser.FunctionLiteral:
		// 闭包体是独立作用域，不再视为「循环遍历体内」，重置 inLoop；
		// 闭包体是独立作用域，不再视为「循环遍历体内」，重置 inLoop；
		// 来源文件沿用外层 file（闭包无独立 SourceFile）。
		if x.Body != nil {
			for _, b := range x.Body.Statements {
				results = append(results, checkStrIndexInStmt(b, sem, asciiVars, scopeTypes, funcName, false, file)...)
			}
		}
	case *parser.ArrayLiteral:
		for _, el := range x.Elements {
			results = append(results, checkStrIndexInExpr(el, sem, asciiVars, scopeTypes, funcName, inLoop, file)...)
		}
	}
	return results
}

// ---------------------------------------------------------------------------
// 關係運算子（< <= > >=）的字串運算元校驗
// ---------------------------------------------------------------------------

// strOrderingOps 是 nolang「對字串沒有定義」的關係運算子。== / != 刻意不在此列：
// 它們由 runtime 的 @str_eq 實作真正的字串相等比較，多字元字串完全合法。
var strOrderingOps = map[string]bool{"<": true, "<=": true, ">": true, ">=": true}

// strOrderingRuneCount 回報字串字面量的碼點數。AST 的字面量在不同階段可能帶引號
// （'a' / "a"），統一先去掉引號再數。
func strOrderingRuneCount(v string) int {
	return len([]rune(strings.Trim(v, "'\"")))
}

// strOrderingBadOperand 回報運算元是否為關係運算子無法處理的字串。
//
// 合法（回 false）：
//   - 單字元字串字面量 'a'：隱式 char（碼點），hir2mir 會折成整數比較。
//   - char 字面量 "a"：本身就是碼點整數。
//   - 數值型別（i64 / f64 / byte / …）。
//   - 型別推斷不出來的運算元：保守放行（維持既有行為，由 LLVM 端把關）。
//
// 非法（回 true）：型別為 str / txt 的運算元 —— 多字元字面量、str 變數、回傳 str
// 的呼叫。nolang 沒有字串字典序比較，codegen 的 str 分支只有 @str_eq（相等），
// 關係運算子會退化成「恆假」。與其執行期靜默給錯答案，這裡在編譯期拒絕。
func strOrderingBadOperand(e parser.Expression, funcTypes, varTypes map[string]string, selfType string) bool {
	switch x := e.(type) {
	case nil:
		return false
	case *parser.GroupedExpression:
		return strOrderingBadOperand(x.Expression, funcTypes, varTypes, selfType)
	case *parser.StringLiteral:
		return strOrderingRuneCount(x.Value) != 1
	case *parser.CharLiteral:
		return false
	}
	return isStrLikeType(inferExprType(e, varTypes, funcTypes, selfType))
}

// strOrderingMessage 是關係運算子遇到多字元字串時回報的訊息。
const strOrderingMessage = "relational operator on a multi-character string: nolang has no lexicographic " +
	"string comparison, so the result would always be false. Compare single-character strings " +
	"('a', implicitly a char), chars (\"a\") or numbers; use == / != for whole strings."

// walkStrOrderingExpr 遞迴掃描表達式：對 < <= > >= 的可疑字串運算元回報錯誤，並在
// 遇到 if / 閉包時下潛其區塊。file 為當前節點所屬來源檔（節點級，避開合併模式下
// std 與使用者程式碼行號重疊）。
func walkStrOrderingExpr(sem *parser.SemanticContext, e parser.Expression, funcTypes, varTypes map[string]string, selfType, file string, results *[]ValidateResult) {
	if e == nil {
		return
	}
	switch x := e.(type) {
	case *parser.InfixExpression:
		if strOrderingOps[x.Operator] &&
			(strOrderingBadOperand(x.Left, funcTypes, varTypes, selfType) ||
				strOrderingBadOperand(x.Right, funcTypes, varTypes, selfType)) {
			*results = append(*results, ValidateResult{
				TraceID: "go7p9knv",
				Line:    x.Token.Line,
				Column:  x.Token.Column,
				File:    file,
				Message: strOrderingMessage,
			})
		}
		walkStrOrderingExpr(sem, x.Left, funcTypes, varTypes, selfType, file, results)
		walkStrOrderingExpr(sem, x.Right, funcTypes, varTypes, selfType, file, results)
	case *parser.PrefixExpression:
		walkStrOrderingExpr(sem, x.Right, funcTypes, varTypes, selfType, file, results)
	case *parser.GroupedExpression:
		walkStrOrderingExpr(sem, x.Expression, funcTypes, varTypes, selfType, file, results)
	case *parser.DotExpression:
		walkStrOrderingExpr(sem, x.Receiver, funcTypes, varTypes, selfType, file, results)
	case *parser.IndexExpression:
		walkStrOrderingExpr(sem, x.Left, funcTypes, varTypes, selfType, file, results)
		walkStrOrderingExpr(sem, x.Index, funcTypes, varTypes, selfType, file, results)
	case *parser.SliceExpression:
		walkStrOrderingExpr(sem, x.Left, funcTypes, varTypes, selfType, file, results)
		if x.Range != nil {
			walkStrOrderingExpr(sem, x.Range.Start, funcTypes, varTypes, selfType, file, results)
			walkStrOrderingExpr(sem, x.Range.End, funcTypes, varTypes, selfType, file, results)
		}
	case *parser.AssignExpression:
		walkStrOrderingExpr(sem, x.Left, funcTypes, varTypes, selfType, file, results)
		walkStrOrderingExpr(sem, x.Value, funcTypes, varTypes, selfType, file, results)
	case *parser.CallExpression:
		walkStrOrderingExpr(sem, x.Function, funcTypes, varTypes, selfType, file, results)
		for _, a := range x.Arguments {
			walkStrOrderingExpr(sem, a, funcTypes, varTypes, selfType, file, results)
		}
	case *parser.ConditionalExpression:
		walkStrOrderingExpr(sem, x.Condition, funcTypes, varTypes, selfType, file, results)
		walkStrOrderingExpr(sem, x.Consequence, funcTypes, varTypes, selfType, file, results)
		walkStrOrderingExpr(sem, x.Alternative, funcTypes, varTypes, selfType, file, results)
	case *parser.CastExpression:
		walkStrOrderingExpr(sem, x.Expr, funcTypes, varTypes, selfType, file, results)
	case *parser.ArrayLiteral:
		walkStrOrderingExpr(sem, x.Size, funcTypes, varTypes, selfType, file, results)
		for _, el := range x.Elements {
			walkStrOrderingExpr(sem, el, funcTypes, varTypes, selfType, file, results)
		}
	case *parser.SliceLiteral:
		for _, el := range x.Elements {
			walkStrOrderingExpr(sem, el, funcTypes, varTypes, selfType, file, results)
		}
	case *parser.MapLiteral:
		for _, p := range x.Pairs {
			walkStrOrderingExpr(sem, p.Key, funcTypes, varTypes, selfType, file, results)
			walkStrOrderingExpr(sem, p.Value, funcTypes, varTypes, selfType, file, results)
		}
	case *parser.StructLiteral:
		for _, f := range x.Fields {
			walkStrOrderingExpr(sem, f.Value, funcTypes, varTypes, selfType, file, results)
		}
	case *parser.SurfaceMatch:
		// S1：糖形態 match。對應 IfExpression 分支：只走各臂 Condition /
		// MultiValuePatterns / Body（糖形態下 MultiValuePatterns 與 Condition 是
		// 不同節點，需各自走；不校 Matched / DotValBody——dot-val 臂即為一條 IsDotVal
		// 臂，Body 已在本迴圈內）。
		mt := ""
		if id, ok := x.Matched.(*parser.Identifier); ok {
			mt = varTypes[id.Value]
		}
		for i := range x.Arms {
			arm := &x.Arms[i]
			for _, b := range matchArmBindings(x, &x.Arms[i], mt) {
				if b.Name != "" {
					varTypes[b.Name] = b.Type
				}
			}
			if arm.Condition != nil {
				walkStrOrderingExpr(sem, arm.Condition, funcTypes, varTypes, selfType, file, results)
			}
			for _, vp := range arm.MultiValuePatterns {
				if vp != nil {
					walkStrOrderingExpr(sem, vp, funcTypes, varTypes, selfType, file, results)
				}
			}
			if arm.Body != nil {
				walkStrOrderingBlock(sem, arm.Body, funcTypes, varTypes, selfType, file, results)
			}
		}
	case *parser.IfExpression:
		// 只走 Condition（match 臂的 desugar 結果已在其中），不走 EqualityPattern /
		// ValuePatterns / RawCond —— 它們與 Condition 共用同一批子運算式，會重複回報。
		walkStrOrderingExpr(sem, x.Condition, funcTypes, varTypes, selfType, file, results)
		walkStrOrderingBlock(sem, x.Consequence, funcTypes, varTypes, selfType, file, results)
		walkStrOrderingBlock(sem, x.Alternative, funcTypes, varTypes, selfType, file, results)
	case *parser.FunctionLiteral:
		// 閉包體是獨立作用域：參數 + 自身 let 各自登記。
		local := make(map[string]string)
		for _, p := range x.Parameters {
			if p.Type != nil {
				local[p.Name] = typeNodeString(p.Type)
			}
		}
		for _, p := range x.Results {
			if p.Type != nil {
				local[p.Name] = typeNodeString(p.Type)
			}
		}
		if x.Body != nil {
			for _, b := range x.Body.Statements {
				walkStrOrderingStmt(sem, b, funcTypes, local, selfType, file, results)
			}
		}
	}
}

// walkStrOrderingBlock 掃描一個區塊（可能為 nil）。
func walkStrOrderingBlock(sem *parser.SemanticContext, b *parser.BlockStatement, funcTypes, varTypes map[string]string, selfType, file string, results *[]ValidateResult) {
	if b == nil {
		return
	}
	for _, stmt := range b.Statements {
		walkStrOrderingStmt(sem, stmt, funcTypes, varTypes, selfType, file, results)
	}
}

// walkStrOrderingStmt 依序掃描語句，並把 let 綁定的型別登記進 varTypes（顯式標註
// 優先，其次由右值推斷），使後續語句裡的 `s < t` 能判定 s 是否為 str。
func walkStrOrderingStmt(sem *parser.SemanticContext, stmt parser.Statement, funcTypes, varTypes map[string]string, selfType, file string, results *[]ValidateResult) {
	if stmt == nil {
		return
	}
	switch s := stmt.(type) {
	case *parser.ExpressionStatement:
		walkStrOrderingExpr(sem, s.Expression, funcTypes, varTypes, selfType, file, results)
	case *parser.LetStatement:
		// 編譯器合成語句（match 臂 `it` 綁定、`?=` 傳播賦值）不是使用者寫的，跳過。
		if s.IsSynthetic || s.IsPropagation {
			return
		}
		walkStrOrderingExpr(sem, s.Value, funcTypes, varTypes, selfType, file, results)
		if s.Name != nil {
			t := typeNodeString(s.Type)
			if t == "" {
				t = inferExprType(s.Value, varTypes, funcTypes, selfType)
			}
			if t != "" {
				varTypes[s.Name.Value] = t
			}
		}
	case *parser.MultiAssignStatement:
		for _, tgt := range s.Targets {
			walkStrOrderingExpr(sem, tgt, funcTypes, varTypes, selfType, file, results)
		}
		walkStrOrderingExpr(sem, s.Value, funcTypes, varTypes, selfType, file, results)
	case *parser.UnwrapAssignStatement:
		walkStrOrderingExpr(sem, s.Target, funcTypes, varTypes, selfType, file, results)
		walkStrOrderingExpr(sem, s.Value, funcTypes, varTypes, selfType, file, results)
	case *parser.ReturnStatement:
		walkStrOrderingExpr(sem, s.ReturnValue, funcTypes, varTypes, selfType, file, results)
	case *parser.FunctionDefinition:
		// 跳過單態化副本（名稱含 `__`）與泛型模板：型別參數未特化，推斷不可靠。
		if strings.Contains(s.Name, "__") || len(s.GenericParams) > 0 || strings.HasPrefix(s.Name, "[") {
			return
		}
		fnFile := sem.SourceFileOf(s)
		if fnFile == "" {
			fnFile = file
		}
		local := make(map[string]string)
		for _, p := range s.Parameters {
			if p.Type != nil {
				local[p.Name] = typeNodeString(p.Type)
			}
		}
		for _, p := range s.Results {
			if p.Type != nil {
				local[p.Name] = typeNodeString(p.Type)
			}
		}
		bodySelf := selfType
		if len(s.Results) > 0 && s.Results[0].Name == "self" {
			bodySelf = typeNodeString(s.Results[0].Type)
		}
		if s.Body != nil {
			for _, b := range s.Body.Statements {
				walkStrOrderingStmt(sem, b, funcTypes, local, bodySelf, fnFile, results)
			}
		}
	case *parser.BlockStatement:
		walkStrOrderingBlock(sem, s, funcTypes, varTypes, selfType, file, results)
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		for _, b := range blockMatchChildStatements(s) {
			walkStrOrderingStmt(sem, b, funcTypes, varTypes, selfType, file, results)
		}
	case *parser.ForStatement:
		walkStrOrderingStmt(sem, s.Init, funcTypes, varTypes, selfType, file, results)
		walkStrOrderingExpr(sem, s.Condition, funcTypes, varTypes, selfType, file, results)
		walkStrOrderingExpr(sem, s.CountExpr, funcTypes, varTypes, selfType, file, results)
		walkStrOrderingStmt(sem, s.Update, funcTypes, varTypes, selfType, file, results)
		if s.IterRange != nil {
			walkStrOrderingExpr(sem, s.IterRange.RangeExpr, funcTypes, varTypes, selfType, file, results)
			if r := s.IterRange.Range; r != nil {
				walkStrOrderingExpr(sem, r.Start, funcTypes, varTypes, selfType, file, results)
				walkStrOrderingExpr(sem, r.End, funcTypes, varTypes, selfType, file, results)
			}
			// `for ch <- s` 的迭代變數是 char（見 iterElemType）。
			if et := iterElemType(s.IterRange, varTypes, selfType); et != "" {
				varTypes[s.IterRange.Variable] = et
			}
		}
		walkStrOrderingBlock(sem, s.Body, funcTypes, varTypes, selfType, file, results)
	}
}

// collectStrOrderingFuncTypes 收集「回傳型別」表（使用者函式 + extern 宣告 +
// 常用 stdlib 方法），供 inferExprType 判定呼叫結果是否為 str。
func collectStrOrderingFuncTypes(program *parser.Program) map[string]string {
	funcTypes := make(map[string]string)
	for _, stmt := range program.Statements {
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			if rs := declaredResults(fd); len(rs) > 0 && rs[0].Type != nil {
				funcTypes[fd.Name] = rs[0].Type.String()
			}
		}
		if es, ok := stmt.(*parser.ExternStatement); ok {
			if len(es.Results) > 0 && es.Results[0].Type != nil {
				funcTypes[es.Name.Value] = es.Results[0].Type.String()
			}
		}
	}
	// std 方法定義在 src/std/*.no，校驗階段尚未合併，回傳型別先預填。
	for k, v := range map[string]string{
		"str.index":       "i64",
		"str.slice":       "str",
		"str.contains":    "bool",
		"str.starts-with": "bool",
		"str.ends-with":   "bool",
		"str.to-upper":    "str",
		"str.to-lower":    "str",
		"str.trim":        "str",
		"str.repeat":      "str",
		"str.copy":        "str",
	} {
		if _, exists := funcTypes[k]; !exists {
			funcTypes[k] = v
		}
	}
	return funcTypes
}

// ValidateStrOrdering 檢查關係運算子（< <= > >=）的字串運算元。
//
// nolang 沒有字串的字典序比較：str 在 codegen 走的是 @str_eq（只做相等），關係
// 運算子會退化成「恆假」。規則：
//   - 單字元字串字面量 'a' → 合法，隱式視為 char（碼點）。
//   - 單字元字串字面量與 char（"a"）混合比較 → 合法，同樣按 char。
//   - 數值型別 → 合法。
//   - 其他 str / txt（多字元字面量、str 變數、回傳 str 的呼叫）→ 報錯。
func ValidateStrOrdering(program *parser.Program) []ValidateResult {
	if program == nil {
		return nil
	}
	return runStrOrderingCore(program, collectStrOrderingFuncTypes(program))
}

func ValidateHexCase(program *parser.Program) []ValidateResult {
	var results []ValidateResult
	for _, stmt := range program.Statements {
		results = append(results, checkHexCaseInStmt(program.Sem, stmt, program.Sem.SourceFileOf(stmt))...)
	}
	return results
}

// checkHexCaseInStmt 遞迴走訪語句。file 為外層頂層語句的來源檔（合併模式只有頂層語句
// 被 SetSourceFile 標記），供診斷歸屬使用。
func checkHexCaseInStmt(sem *parser.SemanticContext, stmt parser.Statement, file string) []ValidateResult {
	var results []ValidateResult
	if f := sem.SourceFileOf(stmt); f != "" {
		file = f
	}
	switch s := stmt.(type) {
	case *parser.ExpressionStatement:
		if s.Expression != nil {
			results = append(results, checkHexCaseInExpr(s.Expression, file)...)
		}
	case *parser.LetStatement:
		if s.Value != nil {
			results = append(results, checkHexCaseInExpr(s.Value, file)...)
		}
	case *parser.FunctionDefinition:
		if s.Body != nil {
			for _, bodyStmt := range s.Body.Statements {
				results = append(results, checkHexCaseInStmt(sem, bodyStmt, file)...)
			}
		}
	case *parser.BlockStatement:
		for _, bodyStmt := range s.Statements {
			results = append(results, checkHexCaseInStmt(sem, bodyStmt, file)...)
		}
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		for _, bodyStmt := range blockMatchChildStatements(s) {
			results = append(results, checkHexCaseInStmt(sem, bodyStmt, file)...)
		}
	case *parser.ReturnStatement:
		if s.ReturnValue != nil {
			results = append(results, checkHexCaseInExpr(s.ReturnValue, file)...)
		}
	case *parser.ForStatement:
		if s.Init != nil {
			results = append(results, checkHexCaseInStmt(sem, s.Init, file)...)
		}
		if s.Condition != nil {
			results = append(results, checkHexCaseInExpr(s.Condition, file)...)
		}
		if s.Update != nil {
			results = append(results, checkHexCaseInStmt(sem, s.Update, file)...)
		}
		if s.Body != nil {
			for _, bodyStmt := range s.Body.Statements {
				results = append(results, checkHexCaseInStmt(sem, bodyStmt, file)...)
			}
		}
	}
	return results
}
func hasUpperHex(literal string) bool {
	if len(literal) >= 2 && literal[0] == '0' && literal[1] == 'X' {
		return true
	}
	if len(literal) >= 2 && literal[0] == '0' && literal[1] == 'x' {
		for _, c := range literal[2:] {
			if c >= 'A' && c <= 'F' {
				return true
			}
		}
	}
	if len(literal) == 3 && literal[0] == 'x' {
		for _, c := range literal[1:] {
			if c >= 'A' && c <= 'F' {
				return true
			}
		}
	}
	return false
}
func checkHexCaseInExpr(expr parser.Expression, file string) []ValidateResult {
	var results []ValidateResult
	switch e := expr.(type) {
	case *parser.IntegerLiteral:
		if hasUpperHex(e.Token.Literal) {
			results = append(results, ValidateResult{
				TraceID: "lkiy53ow",
				File:    file,
				Line:    e.Token.Line,
				Column:  e.Token.Column,
				Message: i18n.T("lkiy53ow", "hex literal '%s' uses uppercase; format will convert to lowercase (e.g. 0xff)", e.Token.Literal),
			})
		}
	case *parser.InfixExpression:
		results = append(results, checkHexCaseInExpr(e.Left, file)...)
		results = append(results, checkHexCaseInExpr(e.Right, file)...)
	case *parser.PrefixExpression:
		results = append(results, checkHexCaseInExpr(e.Right, file)...)
	case *parser.GroupedExpression:
		results = append(results, checkHexCaseInExpr(e.Expression, file)...)
	case *parser.CallExpression:
		for _, arg := range e.Arguments {
			results = append(results, checkHexCaseInExpr(arg, file)...)
		}
	case *parser.DotExpression:
		results = append(results, checkHexCaseInExpr(e.Receiver, file)...)
	case *parser.IndexExpression:
		results = append(results, checkHexCaseInExpr(e.Left, file)...)
		results = append(results, checkHexCaseInExpr(e.Index, file)...)
	case *parser.AssignExpression:
		results = append(results, checkHexCaseInExpr(e.Value, file)...)
	case *parser.ConditionalExpression:
		results = append(results, checkHexCaseInExpr(e.Condition, file)...)
		results = append(results, checkHexCaseInExpr(e.Consequence, file)...)
		results = append(results, checkHexCaseInExpr(e.Alternative, file)...)
	case *parser.ArrayLiteral:
		for _, elem := range e.Elements {
			results = append(results, checkHexCaseInExpr(elem, file)...)
		}
	case *parser.SliceLiteral:
		for _, elem := range e.Elements {
			results = append(results, checkHexCaseInExpr(elem, file)...)
		}
	case *parser.StructLiteral:
		for _, field := range e.Fields {
			if field.Value != nil {
				results = append(results, checkHexCaseInExpr(field.Value, file)...)
			}
		}
	case *parser.MapLiteral:
		for _, pair := range e.Pairs {
			results = append(results, checkHexCaseInExpr(pair.Key, file)...)
			results = append(results, checkHexCaseInExpr(pair.Value, file)...)
		}
	case *parser.CastExpression:
		results = append(results, checkHexCaseInExpr(e.Expr, file)...)
	}
	return results
}
func ValidatePrintFormat(program *parser.Program) []ValidateResult {
	validationMu.Lock()
	defer validationMu.Unlock()
	var results []ValidateResult

	// 收集 struct 欄位型別資訊，用於解析結構欄位存取
	structFields := collectStructFields(program)

	// 構建函數返回類型映射，供 inferExprType 推導用戶定義函數呼叫的返回類型
	validationFuncTypes = make(map[string]string)
	for _, stmt := range program.Statements {
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			// declaredResults drops the implicit `self` receiver of methods, so
			// rs[0] is the real return type (absent for void methods).
			if rs := declaredResults(fd); len(rs) > 0 && rs[0].Type != nil {
				validationFuncTypes[fd.Name] = rs[0].Type.String()
			}
		}
		if es, ok := stmt.(*parser.ExternStatement); ok {
			if len(es.Results) > 0 && es.Results[0].Type != nil {
				validationFuncTypes[es.Name.Value] = es.Results[0].Type.String()
			}
		}
	}
	// 預填 stdlib 方法回傳型別（定義在 src/std/*.no，在 vet 階段尚未合併）
	// 覆蓋 str、slice/array 的常用方法，避免 inferExprType 回傳空字串
	stdlibMethodTypes := map[string]string{
		"str.len":          "i64",
		"str.len-bytes":    "i64",
		"str.index":        "i64",
		"str.index-from":   "i64",
		"str.slice":        "str",
		"str.contains":     "bool",
		"str.starts-with":  "bool",
		"str.ends-with":    "bool",
		"str.to-upper":     "str",
		"str.to-lower":     "str",
		"str.trim":         "str",
		"str.trim-left":    "str",
		"str.trim-right":   "str",
		"str.repeat":       "str",
		"str.copy":         "str",
		"str.to-i64":       "i64",
		"str.to-bool":      "bool",
		"str.to-f64":       "f64",
		"str.split":        "[][]byte",
		"str.replace":      "str",
		"str.to-hex":       "str",
		"str.to-hex-lower": "str",
	}
	for k, v := range stdlibMethodTypes {
		if _, exists := validationFuncTypes[k]; !exists {
			validationFuncTypes[k] = v
		}
	}

	// 走訪頂層敘述，追蹤變數作用域
	// 頂層變數共用同一作用域（模組級），故使用單一 varTypes map
	varTypes := make(map[string]string)
	// transpiler 會把頂層 MultiAssignStatement（`a, b = f()`）改寫成巢狀呼叫語法
	// （`f(a, b)`），改寫後 merged program 頂層不再存在 MultiAssignStatement 節點，
	// 下面 checkPrintFormatInStmt 的 MultiAssign 分支不會觸發，導致目标變數名（a/b）
	// 未註冊，format string 裡引用它們時被誤報為 undefined variable。transpiler 在
	// 改寫前已把這些目標登記進 Sem.DeclaredVars，故在此以未知型別（空字串）預填——
	// 與 ValidateUndefinedVars/CollectDefinedVars 同一口徑；型別未知時
	// validatePrintFormatCall 會跳過型別相容性檢查。
	if program.Sem != nil {
		for name := range program.Sem.DeclaredVars {
			if _, exists := varTypes[name]; !exists {
				varTypes[name] = ""
			}
		}
	}
	for _, stmt := range program.Statements {
		results = append(results, checkPrintFormatInStmt(stmt, varTypes, structFields)...)
	}
	return results
}

// eprintOptionArgTraceID marks an option-typed argument passed to eprint.
// eprint has no runtime printer for a tagged option; without this checker
// rule vet is green and the failure only appears in MIR codegen as an
// internal type name, which is exactly the "checker green hides backend
// red" class of bug this diagnostic exists to close.
const eprintOptionArgTraceID = "p7optarg"

// stdCallResultType returns the single result type of a std call from the
// baked signature table. Used by source-level guards that need a type even
// when no merged program's funcTypes map is available (standalone `no vet`).
func stdCallResultType(fn parser.Expression) string {
	var key string
	switch f := fn.(type) {
	case *parser.Identifier:
		key = f.Value
	case *parser.DotExpression:
		if recv, ok := f.Receiver.(*parser.Identifier); ok {
			key = recv.Value + "." + f.Property
		}
	}
	if key == "" {
		return ""
	}
	for _, table := range []map[string]StdSigEntry{stdSigsCache, embeddedStdFuncSigs} {
		if entry, ok := table[key]; ok && len(entry.Results) == 1 {
			return entry.Results[0]
		}
	}
	return ""
}

// prettyMissingTraceID marks a printed value whose type has no .pretty()
// implementation. Checking here keeps the source line/column of the argument.
const prettyMissingTraceID = "p7prettymiss"

// hasStdPrettyType reports whether a source-level type name has a std .pretty()
// method. Option payloads are accepted: MIR owns option rendering. Unknown
// user-defined types must provide their own .pretty() method.
// hasPrettyForType reports whether either a std implementation or a
// user-defined `<Type>.pretty()` method exists. validationFuncTypes is
// populated for the current ValidatePrintFormat pass, so this avoids
// flagging a user struct that already implements its own literal rendering.
func hasPrettyForType(t string) bool {
	if hasStdPrettyType(t) {
		return true
	}
	if t == "" {
		return true
	}
	_, ok := validationFuncTypes[t+".pretty"]
	return ok
}

func hasStdPrettyType(t string) bool {
	if t == "" || strings.HasPrefix(t, "?") {
		return true
	}
	switch t {
	case "str", "txt", "char", "byte", "bool",
		"i8", "i16", "i32", "i64", "i128",
		"u8", "u16", "u32", "u64", "u128",
		"int", "f32", "f64", "float", "double",
		"bigint", "uuid", "ip-addr", "url-info", "str-map",
		"json", "yaml", "toml":
		return true
	}
	if strings.HasPrefix(t, "[]") || strings.HasPrefix(t, "[") {
		return true
	}
	return false
}

func isPrintFormatCall(fnName string) bool {
	switch fnName {
	case "print", "eprint", "format", "printf", "eprintf", "sprintf",
		"fmt.print", "fmt.eprint", "fmt.format",
		"fmt.printf", "fmt.eprintf", "fmt.sprintf":
		return true
	}
	return false
}
func checkPrintFormatInStmt(stmt parser.Statement, varTypes map[string]string, structFields map[string]map[string]string) []ValidateResult {
	if stmt == nil {
		return nil
	}
	switch s := stmt.(type) {
	case *parser.ExpressionStatement:
		if s.Expression != nil {
			return checkPrintFormatInExpr(s.Expression, varTypes, structFields)
		}
	case *parser.LetStatement:
		var results []ValidateResult
		if s.Value != nil {
			results = append(results, checkPrintFormatInExpr(s.Value, varTypes, structFields)...)
			// 註冊變數：始終註冊變數名稱，即使型別無法推導。
			// 型別未知時設為空字串 ""，validatePrintFormatCall 會跳過型別相容性檢查。
			// 這避免了對已賦值變數誤報 "undefined variable"。
			if s.Name != nil {
				if s.Type != nil && s.Type.String() != "" {
					varTypes[s.Name.Value] = s.Type.String()
				} else if existing, exists := varTypes[s.Name.Value]; !exists || existing == "" {
					// 尚未註冊，或被 ValidatePrintFormat 以未知型別（空字串）預填
					// （見 Sem.DeclaredVars 預填）：此時依 right-hand value 推導真實型別。
					varTypes[s.Name.Value] = inferExprType(s.Value, varTypes, validationFuncTypes, "")
				}
			}
			return results
		}
		// 僅型別宣告（無 = value）
		if s.Name != nil && s.Type != nil {
			varTypes[s.Name.Value] = s.Type.String()
		}
	case *parser.MultiAssignStatement:
		if s.Value != nil {
			var results []ValidateResult
			results = append(results, checkPrintFormatInExpr(s.Value, varTypes, structFields)...)
			// 註冊所有賦值目標變數名稱
			for _, target := range s.Targets {
				if ident, ok := target.(*parser.Identifier); ok {
					if _, exists := varTypes[ident.Value]; !exists {
						varTypes[ident.Value] = ""
					}
				}
			}
			return results
		}
	case *parser.FunctionDefinition:
		// 為函數體建立本地作用域，包含參數與結果參數
		localTypes := make(map[string]string)
		for k, v := range varTypes {
			localTypes[k] = v
		}
		for _, p := range s.Parameters {
			if p.Type != nil {
				localTypes[p.Name] = p.Type.String()
			}
		}
		for _, r := range s.Results {
			if r.Name != "" && r.Type != nil {
				localTypes[r.Name] = r.Type.String()
			}
		}
		if s.Body != nil {
			var results []ValidateResult
			for _, bs := range s.Body.Statements {
				results = append(results, checkPrintFormatInStmt(bs, localTypes, structFields)...)
			}
			return results
		}
	case *parser.BlockStatement:
		var results []ValidateResult
		for _, bs := range s.Statements {
			results = append(results, checkPrintFormatInStmt(bs, varTypes, structFields)...)
		}
		return results
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		var results []ValidateResult
		for _, bs := range blockMatchChildStatements(s) {
			results = append(results, checkPrintFormatInStmt(bs, varTypes, structFields)...)
		}
		return results
	case *parser.ForStatement:
		var results []ValidateResult
		// 註冊迴圈迭代變數（如 i <- [0..n): 中的 i）
		if s.IterRange != nil && s.IterRange.Variable != "" {
			if _, exists := varTypes[s.IterRange.Variable]; !exists {
				varTypes[s.IterRange.Variable] = "i64"
			}
		}
		// 註冊計次迴圈變數（{ } * N 語法）
		if s.CountExpr != nil {
			results = append(results, checkPrintFormatInExpr(s.CountExpr, varTypes, structFields)...)
		}
		if s.Init != nil {
			results = append(results, checkPrintFormatInStmt(s.Init, varTypes, structFields)...)
		}
		if s.Condition != nil {
			results = append(results, checkPrintFormatInExpr(s.Condition, varTypes, structFields)...)
		}
		if s.Update != nil {
			results = append(results, checkPrintFormatInStmt(s.Update, varTypes, structFields)...)
		}
		if s.Body != nil {
			for _, bs := range s.Body.Statements {
				results = append(results, checkPrintFormatInStmt(bs, varTypes, structFields)...)
			}
		}
		return results
	case *parser.ReturnStatement:
		if s.ReturnValue != nil {
			return checkPrintFormatInExpr(s.ReturnValue, varTypes, structFields)
		}
	}
	return nil
}
func checkPrintFormatInExpr(expr parser.Expression, varTypes map[string]string, structFields map[string]map[string]string) []ValidateResult {
	if expr == nil {
		return nil
	}
	var results []ValidateResult
	switch e := expr.(type) {
	case *parser.CallExpression:
		// 識別 print/printf/eprint/eprintf/sprintf 呼叫
		if ident, ok := e.Function.(*parser.Identifier); ok {
			if isPrintFormatCall(ident.Value) && len(e.Arguments) > 0 {
				results = append(results, validatePrintFormatCall(e, varTypes, structFields)...)
				for i, arg := range e.Arguments {
					argType := inferExprType(arg, varTypes, validationFuncTypes, "")
					if argType == "" || hasPrettyForType(argType) {
						continue
					}
					pos := arg.Pos()
					results = append(results, ValidateResult{
						TraceID: prettyMissingTraceID,
						Line:    pos.Line,
						Column:  pos.Column,
						Message: fmt.Sprintf("print argument %d of type '%s' has no .pretty() method", i+1, argType),
					})
				}
			}
			// print has an option-aware runtime helper; eprint does NOT — its
			// backend path accepts only scalars/str/txt. Catch a bare option
			// here so vet/CI fail at the argument, not later inside codegen.
			if ident.Value == "eprint" {
				for i, arg := range e.Arguments {
					argType := inferExprType(arg, varTypes, validationFuncTypes, "")
					if argType == "" {
						// A direct std call (e.g. os.arg(1)) has no entry in
						// validationFuncTypes during a standalone vet run;
						// consult the baked std signature table instead.
						if call, ok := arg.(*parser.CallExpression); ok {
							argType = stdCallResultType(call.Function)
						}
					}
					// 型別是結構（src/ty），不是字串：走 Kind 判定，別再掃
					// 前綴「?」—— 那正是 verify-ty 門禁要清掉的寫法。
					// 與 declaredIsOption 同義：别名（`blk ?i64`）也要靠
					// Canonical 才問得出 Option。
					argTy := thirPool.Parse(argType)
					if argTy == nil || (argTy.Kind != ty.Option && argTy.Canonical().Kind != ty.Option) {
						continue
					}
					pos := arg.Pos()
					results = append(results, ValidateResult{
						TraceID: eprintOptionArgTraceID,
						Line:    pos.Line,
						Column:  pos.Column,
						Message: fmt.Sprintf("eprint argument %d has option type '%s'; unwrap it before printing", i+1, argType),
					})
				}
			}
		}
		// 遞迴檢查引數中的巢狀呼叫
		for _, arg := range e.Arguments {
			results = append(results, checkPrintFormatInExpr(arg, varTypes, structFields)...)
		}
	case *parser.InfixExpression:
		if e.Left != nil {
			results = append(results, checkPrintFormatInExpr(e.Left, varTypes, structFields)...)
		}
		if e.Right != nil {
			results = append(results, checkPrintFormatInExpr(e.Right, varTypes, structFields)...)
		}
	case *parser.PrefixExpression:
		if e.Right != nil {
			results = append(results, checkPrintFormatInExpr(e.Right, varTypes, structFields)...)
		}
	case *parser.GroupedExpression:
		if e.Expression != nil {
			results = append(results, checkPrintFormatInExpr(e.Expression, varTypes, structFields)...)
		}
	case *parser.SurfaceMatch:
		// S1：糖形態 match。對應 IfExpression 分支：只走各臂 Condition /
		// MultiValuePatterns / Body（不校 Matched）。
		mt := ""
		if id, ok := e.Matched.(*parser.Identifier); ok {
			mt = varTypes[id.Value]
		}
		for i := range e.Arms {
			arm := &e.Arms[i]
			for _, b := range matchArmBindings(e, &e.Arms[i], mt) {
				if b.Name != "" {
					varTypes[b.Name] = b.Type
				}
			}
			if arm.Condition != nil {
				results = append(results, checkPrintFormatInExpr(arm.Condition, varTypes, structFields)...)
			}
			for _, vp := range arm.MultiValuePatterns {
				if vp != nil {
					results = append(results, checkPrintFormatInExpr(vp, varTypes, structFields)...)
				}
			}
			if arm.Body != nil {
				for _, is := range arm.Body.Statements {
					results = append(results, checkPrintFormatInStmt(is, varTypes, structFields)...)
				}
			}
		}
	case *parser.IfExpression:
		if e.Condition != nil {
			results = append(results, checkPrintFormatInExpr(e.Condition, varTypes, structFields)...)
		}
		if e.Consequence != nil {
			for _, is := range e.Consequence.Statements {
				results = append(results, checkPrintFormatInStmt(is, varTypes, structFields)...)
			}
		}
		if e.Alternative != nil {
			for _, is := range e.Alternative.Statements {
				results = append(results, checkPrintFormatInStmt(is, varTypes, structFields)...)
			}
		}
	case *parser.IndexExpression:
		if e.Left != nil {
			results = append(results, checkPrintFormatInExpr(e.Left, varTypes, structFields)...)
		}
		if e.Index != nil {
			results = append(results, checkPrintFormatInExpr(e.Index, varTypes, structFields)...)
		}
	case *parser.AssignExpression:
		if e.Value != nil {
			results = append(results, checkPrintFormatInExpr(e.Value, varTypes, structFields)...)
		}
	case *parser.ConditionalExpression:
		if e.Condition != nil {
			results = append(results, checkPrintFormatInExpr(e.Condition, varTypes, structFields)...)
		}
		if e.Consequence != nil {
			results = append(results, checkPrintFormatInExpr(e.Consequence, varTypes, structFields)...)
		}
		if e.Alternative != nil {
			results = append(results, checkPrintFormatInExpr(e.Alternative, varTypes, structFields)...)
		}
	case *parser.ArrayLiteral:
		for _, elem := range e.Elements {
			results = append(results, checkPrintFormatInExpr(elem, varTypes, structFields)...)
		}
	case *parser.SliceLiteral:
		for _, elem := range e.Elements {
			results = append(results, checkPrintFormatInExpr(elem, varTypes, structFields)...)
		}
	case *parser.StructLiteral:
		for _, f := range e.Fields {
			if f.Value != nil {
				results = append(results, checkPrintFormatInExpr(f.Value, varTypes, structFields)...)
			}
		}
	case *parser.FunctionLiteral:
		if e.Body != nil {
			for _, is := range e.Body.Statements {
				results = append(results, checkPrintFormatInStmt(is, varTypes, structFields)...)
			}
		}
	}
	return results
}
func validatePrintFormatCall(e *parser.CallExpression, varTypes map[string]string, structFields map[string]map[string]string) []ValidateResult {
	strLit, ok := e.Arguments[0].(*parser.StringLiteral)
	if !ok {
		// 第一個引數不是字串字面量：無法在編譯期檢查，跳過
		return nil
	}
	// 只對含 '{' 的格式字串進行具名格式驗證。
	// 不含 '{' 的字串視為 C-style 格式（如 printf('%d', x)），不做驗證。
	if !strings.Contains(strLit.Value, "{") {
		return nil
	}
	segments, err := parser.ParseFormatString(strLit.Value)
	if err != nil {
		return []ValidateResult{{
			TraceID: "dpcwdbng",
			Line:    strLit.Token.Line,
			Column:  strLit.Token.Column,
			Message: i18n.T("dpcwdbng", "format string error: %v", err),
		}}
	}
	var results []ValidateResult
	for _, seg := range segments {
		if seg.Field == nil {
			continue
		}
		field := seg.Field
		// Expression fields (e.g. {hash[i] & 255:02x}) skip variable
		// scope/type validation here — the expression is validated when
		// parsed by the code generator.
		if field.IsExpr {
			continue
		}
		// 1. 檢查變數是否在作用域內
		// 支援點表達式欄位名（如 content.len）：先查全名，再查基礎變數名
		varType, inScope := varTypes[field.Name]
		if !inScope {
			if dotIdx := strings.Index(field.Name, "."); dotIdx > 0 {
				baseName := field.Name[:dotIdx]
				varType, inScope = varTypes[baseName]
			}
		}
		if !inScope {
			results = append(results, ValidateResult{
				TraceID: "mzwb28br",
				Line:    strLit.Token.Line,
				Column:  strLit.Token.Column,
				Message: i18n.T("mzwb28br", "undefined variable '%s' in format string", field.Name),
			})
			continue
		}
		// 型別未知（推導失敗）：跳過型別相容性檢查，由 LLVM 端驗證
		if varType == "" {
			continue
		}
		// 2. 規格已由 ParseFormatString 解析；若 Parsed 為 nil 表示無規格
		if field.Parsed == nil {
			continue
		}
		// 3. 檢查規格類型字元與變數型別相容性
		// 回傳 (id, msg)：三種規格字元各自有不同的措辭，因此不能共用一個
		// TraceID——TraceID 同時是翻譯索引，一個 ID 對兩種文案會被 en.noml
		// 的生成器拒絕（"maps to two different texts"）。
		if msgID, msg := checkFormatSpecTypeCompat(field.Parsed.Type, varType, field.Spec); msg != "" {
			results = append(results, ValidateResult{
				TraceID: msgID,
				Line:    strLit.Token.Line,
				Column:  strLit.Token.Column,
				Message: msg,
			})
		}
	}
	return results
}

// checkFormatSpecTypeCompat returns the message ID and the (already translated)
// text describing an incompatible format spec, or ("", "") when compatible.
//
// The ID is returned rather than assumed because the three branches below carry
// three different sentences: the ID doubles as the translation index and as the
// TraceID rendered in the "[xxxxxxxx]" slot, so a single shared ID would map one
// key onto three texts and be rejected by the catalog generator.
func checkFormatSpecTypeCompat(typeChar byte, varType, specStr string) (string, string) {
	if typeChar == 0 {
		// 無類型字元：任何變數型別皆可
		return "", ""
	}
	// 看穿 option/nullable 包裝（`?T`）：格式規格套用的是 option 的內層值
	// （runtime 對 option 會自動解包後格式化），因此以內層型別判斷相容性。
	// 例如 `tvx = vx[0]`（vx 為 []f64，索引回傳 ?f64）搭配 `{tvx:.17g}` 的 'g'
	// 規格，其內層 f64 属浮點，應視為相容。
	baseType := ty.StripOptionRaw(varType)
	switch typeChar {
	case 'b', 'c', 'd', 'o', 'p', 'x', 'X':
		// 整數類型（p = 指針地址，亦為整數）
		if !isIntegerTypeStr(baseType) {
			return "f3j66rlp", i18n.T("f3j66rlp", "format spec '%c' requires integer type, got '%s' (spec: %q)", typeChar, varType, specStr)
		}
	case 'e', 'E', 'f', 'F', 'g', 'G', '%':
		// 浮點數類型
		if !isFloatTypeStr(baseType) {
			return "g3dsu5vf", i18n.T("g3dsu5vf", "format spec '%c' requires float type, got '%s' (spec: %q)", typeChar, varType, specStr)
		}
	case 's':
		// 字串或布林值
		if baseType != "str" && baseType != "bool" && !isIntegerTypeStr(baseType) {
			return "v7zs1nru", i18n.T("v7zs1nru", "format spec 's' requires str/bool/integer type, got '%s' (spec: %q)", varType, specStr)
		}
	case 't':
		// 数据类型名：任何类型皆可（编译期输出类型名）
	case 'v':
		// 字面量值：任何类型皆可（按类型自动选择格式）
	}
	return "", ""
}
func isIntegerTypeStr(t string) bool {
	switch t {
	case "i8", "i16", "i32", "i64", "i128", "u8", "u16", "u32", "u64", "u128", "byte", "char":
		return true
	}
	return false
}
func isFloatTypeStr(t string) bool {
	return t == "f32" || t == "f64"
}
func collectModuleNames(program *parser.Program) []string {
	seen := make(map[string]bool)
	var names []string

	for short := range knownStdModules() {
		if !seen[short] {
			seen[short] = true
			names = append(names, short)
		}
	}

	for _, stmt := range program.Statements {
		if use, ok := stmt.(*parser.UseStatement); ok {
			short := moduleShortName(use.Path)
			if !seen[short] {
				seen[short] = true
				names = append(names, short)
			}
		}
		if _, ok := stmt.(*parser.ExportStatement); ok {
			continue
		}
	}

	return names
}

type ModuleExport struct {
	Name  string
	Value string
	Type  string
}

var (
	moduleExportsCacheMu sync.Mutex
	moduleExportsCache   = make(map[string][]ModuleExport)
)

func GetModuleExports(moduleNames []string) []ModuleExport {
	seen := make(map[string]bool)
	var exports []ModuleExport

	for _, m := range moduleNames {
		// Fast path: use cached exports for this module name.
		moduleExportsCacheMu.Lock()
		cached, ok := moduleExportsCache[m]
		moduleExportsCacheMu.Unlock()

		if !ok {
			// Parse the module once and cache its exports.
			cached = parseModuleExports(m)
			moduleExportsCacheMu.Lock()
			moduleExportsCache[m] = cached
			moduleExportsCacheMu.Unlock()
		}

		for _, e := range cached {
			if seen[e.Name] {
				continue
			}
			seen[e.Name] = true
			exports = append(exports, e)
		}
	}

	return exports
}
func parseModuleExports(moduleName string) []ModuleExport {
	// moduleName 可能是 ShortName（"math"）或 FullPath（"crypto/rand"）。
	// 內嵌表以 ShortName 為 key，命中即解析到對應 FullPath 的 .no；
	// 否則僅當 std/<moduleName>.no 確實存在（即 moduleName 本身就是合法 FullPath）才繼續。
	full, ok := knownStdModules()[moduleName]
	if !ok {
		if _, err := nolang.StdFS.ReadFile("std/" + moduleName + ".no"); err != nil {
			return nil
		}
		full = moduleName
	}
	// 預烘焙表優先：validateProgram 每次冷啟動都要取全部 std 模組的導出，而
	// 每個模組的導出都要 lex+parse+lower 一次（實測 119 個模組共 1.4s，是
	// playground 單筆編譯的主要成本之一）。表由 genstdsig 用同一個
	// parseModuleExportsFromSource 產生，值與現算逐字相同；表中沒有此模組時
	// 才落到源碼解析。
	if baked, ok := embeddedStdModuleExports[full]; ok {
		// 回傳副本：呼叫端（含 moduleExportsCache）不共用同一份切片，
		// 與「每次現算都是新切片」的原語義一致。
		out := make([]ModuleExport, len(baked))
		copy(out, baked)
		return out
	}
	embedPath := "std/" + full + ".no"
	if data, err := nolang.StdFS.ReadFile(embedPath); err == nil {
		return parseModuleExportsFromSource(data)
	}
	return nil
}
func parseModuleExportsFromSource(source []byte) []ModuleExport {
	// Route through the cached HIR arena: one lower, zero re-parse, and the
	// arena is reused across every export query for the same module. This is the
	// HIR migration's stage-2 redirect of the module-export collection that
	// ValidateUndefinedVars performs on every build. Falls back to the legacy
	// AST walk if the HIR path cannot produce a result.
	if pkg := stdHirForSource(source); pkg != nil {
		var exports []ModuleExport
		for _, e := range hir.ExportedSymbols(pkg) {
			exports = append(exports, ModuleExport{Name: e.Name, Value: e.Value, Type: e.Type})
		}
		return exports
	}
	return parseModuleExportsFromSourceAST(source)
}

// parseModuleExportsFromSourceAST is the legacy AST-walk implementation of
// parseModuleExportsFromSource, retained as a fallback.
func parseModuleExportsFromSourceAST(source []byte) []ModuleExport {
	l := lexer.New(string(source))
	p := parser.New(l)
	modProg := p.ParseProgram()
	if len(p.Errors()) > 0 {
		return nil
	}

	var exports []ModuleExport
	for _, stmt := range modProg.Statements {
		if ls, ok := stmt.(*parser.LetStatement); ok && ls.Name != nil {
			val := moduleExprValue(ls.Value)
			typeStr := ""
			if ls.Type != nil {
				typeStr = ls.Type.String()
			}
			exports = append(exports, ModuleExport{Name: ls.Name.Value, Value: val, Type: typeStr})
		}
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			// 內建樁函式（#{buildin=...}）僅為宣告，真實實作位於 Go runtime，
			// 不應作為模組匯出符號（否則會改變內建解析路徑）。
			if fd.BuiltinStub {
				continue
			}
			exports = append(exports, ModuleExport{Name: fd.Name, Value: ""})
		}
		if es, ok := stmt.(*parser.ExternStatement); ok && es.Name != nil {
			// Skip private FFI declarations (underscore-prefixed)
			if strings.HasPrefix(es.Name.Value, "_") {
				continue
			}
			exports = append(exports, ModuleExport{Name: es.Name.Value, Value: ""})
		}
		// Collect enum variant names as exported constants so that
		// ValidateUndefinedVars recognizes cross-module enum variants
		// (e.g. file-mode.read-write from fs.no).
		if ed, ok := stmt.(*parser.EnumDefinition); ok {
			for _, v := range ed.Values {
				exports = append(exports, ModuleExport{Name: v.Name, Value: ""})
			}
		}
		if ted, ok := stmt.(*parser.TaggedEnumDefinition); ok {
			for _, v := range ted.Variants {
				exports = append(exports, ModuleExport{Name: v.Name, Value: ""})
			}
		}
	}
	return exports
}
func moduleExprValue(expr parser.Expression) string {
	if expr == nil {
		return ""
	}
	switch e := expr.(type) {
	case *parser.IntegerLiteral:
		// Use the token literal so values that overflow int64 (e.g. 18446744073709551615)
		// display correctly instead of showing the wrapped int64 value (e.g. -1).
		if e.Token.Literal != "" {
			return e.Token.Literal
		}
		return fmt.Sprintf("%d", e.Value)
	case *parser.FloatLiteral:
		if e.Raw != "" {
			return e.Raw
		}
		return fmt.Sprintf("%g", e.Value)
	case *parser.StringLiteral:
		return "\"" + e.Value + "\""
	case *parser.BooleanLiteral:
		if e.Value {
			return "true"
		}
		return "false"
	case *parser.NilLiteral:
		return "nil"
	default:
		return ""
	}
}

// collectModuleExports returns the raw export records (name + constant
// Type/Value) for the given modules so ValidateUndefinedVars can tell a
// constant (bare-callable) apart from a module-scoped function (must be
// referenced as module.fn from another module).
func collectModuleExports(program *parser.Program, moduleNames []string) []ModuleExport {
	return GetModuleExports(moduleNames)
}
func resolveModulePath(moduleName string) string {
	// 1. Consult knownStdModules lookup table.
	//    Match by ShortName / FullPath, resolve via FullPath.
	//    - "math"   → FullPath: "math"      → std/math.no
	//    - "net"    → FullPath: "net/net"   → std/net/net.no
	//    - "client" → FullPath: "net/client"→ std/net/client.no
	//    - "hmac"   → FullPath: "crypto/hmac" → std/crypto/hmac.no
	// 1. Consult knownStdModules lookup table.
	//    Match by ShortName / FullPath, resolve via FullPath.
	if full, ok := knownStdModules()[moduleName]; ok {
		if stdFile := pkg.GetStdSourceFile(full); stdFile != "" {
			if _, err := os.Stat(stdFile); err == nil {
				return stdFile
			}
		}
	} else if stdFile := pkg.GetStdSourceFile(moduleName); stdFile != "" {
		if _, err := os.Stat(stdFile); err == nil {
			return stdFile
		}
	}

	// 2. Try direct path via GetStdSourceDir (respects NOLANG_STD_SRC env var)
	stdFile := pkg.GetStdSourceFile(moduleName)
	if _, err := os.Stat(stdFile); err == nil {
		return stdFile
	}

	// 3. Fallback: try relative to CWD
	candidates := []string{
		"std/" + moduleName + ".no",
		"src/std/" + moduleName + ".no",
	}

	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}

	return ""
}
func ResolveStdModulePath(moduleName string) string {
	return resolveModulePath(moduleName)
}

// cloneScope copies a scope's defined-name set so a nested block can add local
// declarations without leaking them into the enclosing scope.
func cloneScope(m map[string]bool) map[string]bool {
	c := make(map[string]bool, len(m))
	for k, v := range m {
		c[k] = v
	}
	return c
}

// syntheticCapturePrelude 辨认「透明合成块」：这类 BlockStatement 是 lowering
// 把一个**外层作用域**的单一语句降糖成多语句容器的产物（capture chain 的
// `x ?T = nil` 预宣告 + 嵌套 match；block-match 的 `__bm_N ?i64 = nil` 同样形态）。
// 它们在语义上等价于原来那条语句，块首预宣告的目标本就属于外层作用域，不能
// 像用户手写的 `{ ... }` 那样建立词法边界。否则块后对目标的引用（`x = o + 1`
// 之后的 `print(x)`）会被误报 4bek3xc6。
//
// 判据刻意收窄到块首第一条语句：IsSynthetic 的可空型别预宣告（?T = nil）。
// 用户手写的 `x ?T = nil` 没有 IsSynthetic，不会命中；普通合成块（如 `it =
// matched`）的值不是 NilLiteral，也不会命中。这样既盖住 capture chain 与
// block-match 两条降糖路径，又不放过 defect 174 那种「真正只在嵌套块声明」。
func syntheticCapturePrelude(bs *parser.BlockStatement) string {
	if bs == nil || len(bs.Statements) == 0 {
		return ""
	}
	ls, ok := bs.Statements[0].(*parser.LetStatement)
	if !ok || !ls.IsSynthetic || ls.Name == nil || ls.Name.Value == "" {
		return ""
	}
	if _, ok := ls.Type.(*parser.NullableType); !ok {
		return ""
	}
	if _, ok := ls.Value.(*parser.NilLiteral); !ok {
		return ""
	}
	return ls.Name.Value
}

func checkUndefinedVarsInStmt(stmt parser.Statement, definedVars, funcNames map[string]bool, curModule string) []ValidateResult {
	var results []ValidateResult
	switch s := stmt.(type) {
	case *parser.ExpressionStatement:
		if s.Expression != nil {
			results = append(results, checkUndefinedVarsInExpr(s.Expression, definedVars, funcNames, false, curModule)...)
		}
	case *parser.LetStatement:
		// Name is a definition — register it so it can be referenced later
		if s.Value != nil {
			results = append(results, checkUndefinedVarsInExpr(s.Value, definedVars, funcNames, false, curModule)...)
		}
		if s.Name != nil {
			definedVars[s.Name.Value] = true
		}
	case *parser.MultiAssignStatement:
		// Register all left-side variables as defined
		for _, target := range s.Targets {
			if ident, ok := target.(*parser.Identifier); ok {
				definedVars[ident.Value] = true
			}
		}
		if s.Value != nil {
			results = append(results, checkUndefinedVarsInExpr(s.Value, definedVars, funcNames, false, curModule)...)
		}
	case *parser.UnwrapAssignStatement:
		// `v ?= expr` declares the unwrapped target `v` and references expr.
		// Old path relied on lowerUnwrapAssign expanding this into a LetStatement;
		// S3 keeps the sugar node, so we must register the target here (sugar-aware).
		if s.Value != nil {
			results = append(results, checkUndefinedVarsInExpr(s.Value, definedVars, funcNames, false, curModule)...)
		}
		if s.Name != nil {
			definedVars[s.Name.Value] = true
		}
		// Field/index targets (`a[i] ?= v`) assign to an existing var; the base is
		// referenced (not defined), so check it as an expression.
		if s.Target != nil {
			results = append(results, checkUndefinedVarsInExpr(s.Target, definedVars, funcNames, false, curModule)...)
		}
	case *parser.FunctionDefinition:
		// Parameters, generic params, and result params are local to the
		// function. A nested block's declarations must not leak out of the
		// function, and the function's params must not leak to module scope.
		localDefs := cloneScope(definedVars)
		for _, p := range s.Parameters {
			localDefs[p.Name] = true
		}
		for _, gp := range s.GenericParams {
			localDefs[gp.Value] = true
		}
		for _, r := range s.Results {
			if r.Name != "" {
				localDefs[r.Name] = true
			}
		}
		if s.Body != nil {
			for _, bodyStmt := range s.Body.Statements {
				results = append(results, checkUndefinedVarsInStmt(bodyStmt, localDefs, funcNames, curModule)...)
			}
		}
	case *parser.BlockStatement:
		// 透明合成块（capture chain / block-match 降糖容器）的块首预宣告目标
		// 属于外层作用域，先提升到 definedVars，使块后语句看得见。判据收窄到
		// IsSynthetic 的可空 `?T = nil` 预宣告，用户手写块不受影响（见
		// syntheticCapturePrelude 注释）。
		if lifted := syntheticCapturePrelude(s); lifted != "" {
			definedVars[lifted] = true
		}
		// A block introduces a new lexical scope: variables assigned only in
		// this block are not visible after it closes.
		localDefs := cloneScope(definedVars)
		for _, bodyStmt := range s.Statements {
			results = append(results, checkUndefinedVarsInStmt(bodyStmt, localDefs, funcNames, curModule)...)
		}
	case *parser.BlockMatchStatement:
		// The body runs in its own lexical scope, but `?=` targets are always
		// written (zero on failure) and are documented to survive the block, so
		// after the block-match they become visible in the enclosing scope.
		localDefs := cloneScope(definedVars)
		if s.Body != nil {
			for _, bodyStmt := range s.Body.Statements {
				results = append(results, checkUndefinedVarsInStmt(bodyStmt, localDefs, funcNames, curModule)...)
			}
		}
		if s.Match != nil {
			results = append(results, checkUndefinedVarsInExpr(s.Match, localDefs, funcNames, false, curModule)...)
		}
		unwrapped := make(map[string]bool)
		if s.Body != nil {
			collectUnwrapTargetNames(reflect.ValueOf(s.Body), unwrapped)
		}
		if s.Match != nil {
			collectUnwrapTargetNames(reflect.ValueOf(s.Match), unwrapped)
		}
		for name := range unwrapped {
			definedVars[name] = true
		}
	case *parser.ForStatement:
		localDefs := make(map[string]bool)
		for k, v := range definedVars {
			localDefs[k] = v
		}
		if s.IterRange != nil && s.IterRange.Variable != "" {
			localDefs[s.IterRange.Variable] = true
		}
		// Labeled-conditional wrapper: `#2 val: { ... }` is encoded by
		// parseLabeledStatement as ForStatement{Condition: *IfExpression,
		// Body: Consequence, IsCondWrapper: true}. Skip the synthetic
		// Condition check and let the Body be processed instead.
		// 直接讀取 IsCondWrapper 欄位（parser 在合成位置顯式設置），
		// 避免依賴 `s.Body == ifExpr.Consequence` 指標相等啟發式。
		if s.IsCondWrapper {
			if ifExpr, ok := s.Condition.(*parser.IfExpression); ok && ifExpr.Condition != nil {
				if id, ok := ifExpr.Condition.(*parser.Identifier); ok {
					localDefs[id.Value] = true
				}
			}
		} else {
			if s.Init != nil {
				results = append(results, checkUndefinedVarsInStmt(s.Init, localDefs, funcNames, curModule)...)
			}
			if s.Condition != nil {
				results = append(results, checkUndefinedVarsInExpr(s.Condition, localDefs, funcNames, false, curModule)...)
			}
			if s.Update != nil {
				results = append(results, checkUndefinedVarsInStmt(s.Update, localDefs, funcNames, curModule)...)
			}
		}
		if s.Body != nil {
			for _, bodyStmt := range s.Body.Statements {
				results = append(results, checkUndefinedVarsInStmt(bodyStmt, localDefs, funcNames, curModule)...)
			}
		}
	case *parser.ReturnStatement:
		if s.ReturnValue != nil {
			results = append(results, checkUndefinedVarsInExpr(s.ReturnValue, definedVars, funcNames, false, curModule)...)
		}
	case *parser.ExternStatement:
		if s.Name != nil {
			definedVars[s.Name.Value] = true
			funcNames[s.Name.Value] = true
		}
	}
	return results
}
func checkUndefinedVarsInExpr(expr parser.Expression, definedVars, funcNames map[string]bool, isFuncCallArg bool, curModule string) []ValidateResult {
	var results []ValidateResult
	if expr == nil {
		return nil
	}
	switch e := expr.(type) {
	case *parser.Identifier:
		// Skip function call names (checked via builtin + funcNames)
		if !definedVars[e.Value] {
			// Check if it's a known function or builtin
			if funcNames[e.Value] {
				return nil
			}
			// Module-prefixed names (e.g. "math.gcd"): check the last
			// segment — LetStatement function assignments like
			// `gcd = (a int, b int) (r int) { ... }` are collected by
			// CollectDefinedVars under the bare name ("gcd"), but
			// ResolveModuleCalls rewrites call sites to "math.gcd".
			if idx := strings.LastIndex(e.Value, "."); idx > 0 {
				shortName := e.Value[idx+1:]
				if definedVars[shortName] || funcNames[shortName] {
					return nil
				}
				// For method calls with module prefix (e.g.
				// "sqlite.db-sqlite.query"), also try the last two
				// segments ("db-sqlite.query") as the method name,
				// since methods are registered as "Type.method".
				if idx2 := strings.LastIndex(e.Value[:idx], "."); idx2 >= 0 {
					twoSeg := e.Value[idx2+1:]
					if definedVars[twoSeg] || funcNames[twoSeg] {
						return nil
					}
				}
				// If the first segment is a known imported module name
				// (e.g. "sqlite" in "sqlite._sqlite3-open"), skip the
				// check. vet cannot resolve internal symbols (FFI
				// functions, constants) from externally imported modules
				// that are filtered by lib.no export declarations.
				firstSeg := e.Value[:idx]
				if idx2 := strings.Index(firstSeg, "."); idx2 > 0 {
					firstSeg = firstSeg[:idx2]
				}
				if definedVars[firstSeg] {
					return nil
				}
			}
			if bm := builtin.FindBuiltinMethod(e.Value); bm != nil && stdFuncModule(e.Value) == "" {
				// A bare builtin is a legitimate global (print/format/with-cap*) or
				// an internal forward helper with no std-module owner. But a name
				// the signature table records as module.fn (async.cancelled,
				// math.max, ...) is NOT globally callable — it must be qualified.
				return nil
			}
			// Skip private FFI functions (underscore-prefixed like
			// _sqlite3-open) and ALL-CAPS constants (like SQLITE-OK,
			// MYSQL-RECV-BUF) that are defined in externally imported
			// modules but filtered out by lib.no. These symbols are
			// used inside method bodies that get merged into the
			// program, but their definitions don't survive the
			// lib.no export filtering applied during module merging.
			if strings.HasPrefix(e.Value, "_") || isAllCapsConst(e.Value) {
				return nil
			}
			// Option constructors: val, err, ok are not real functions
			// nil/it are option-pattern keywords and match-binding variables
			if e.Value == "val" || e.Value == "err" || e.Value == "ok" ||
				e.Value == "nil" || e.Value == "it" {
				return nil
			}
			// S1：糖形態 match 的**裸型別臂**（`i64 ->` / `point ->`）在語法期只是
			// 一個 Identifier 條件——parser/expr.go:1161-1180 對這種形态不做型別臂
			// 标记（IsTypeArm 只在 1152-1158 的「v T ->」帶綁定形态設置），型別臂的
			// 認定延後到 lowering 的 buildTypeMatchDesugar（lowering.go:2335-2336 按
			// Identifier 條件取型別名）。翻轉前這些識別字在降糖後消失（型別臂變成
			// IsTypeMatch 的 if 鏈、Condition 為 nil），校驗器看不見；翻轉後
			// SurfaceMatch 活到校驗期，臂條件被當成值表達式走訪 ⇒ 每個裸型別臂都
			// 報「'i32' is not defined」（4bek3xc6）。型別名不是值，一律放行：
			//   - 内建型別名（i64/f64/str/bool/char/…）；char 不在 isBuiltinType
			//     裡但確實是型別（checker.go:93 CharLiteral → "char"）。
			//   - struct 名（CollectDefinedVars 刻意不把型別名當變數收集，見
			//     2093-2097 的註解；union 別名則已由 CollectDefinedVars:1856-1858
			//     收進 definedVars，無需在此重複）。
			// 為什麽 i64 在翻轉後「僥倖」通過、i32 卻暴露：std 有點號導出
			// （如 X.i64）会把短名註冊進 definedVars（1926-1938），i32 沒有這條
			// 導出路線，于是同形态兩樣結果。放行型別名讓兩者一致。
			if isBuiltinType(e.Value) || e.Value == "char" || validationStructNames[e.Value] {
				return nil
			}
			// Self-module bare call: a std module calling its OWN function
			// (e.g. math.no calling f64-to-i64, net.no calling net-recv) is
			// legal — the module-qualification rule only constrains CROSS-module
			// calls. curModule is the owning module of the statement being
			// checked (empty for user code / standalone validation, so the strict
			// cross-module rule is fully preserved there).
			if owner := stdFuncModule(e.Value); owner != "" && owner == curModule {
				return nil
			}
			// Special hint for 'self' (.) used outside struct methods
			if e.Value == "self" {
				results = append(results, ValidateResult{
					TraceID: "iyn3rgtm",
					Line:    e.Token.Line,
					Column:  e.Token.Column,
					Message: i18n.T("iyn3rgtm", "'self' (.) can only be used inside struct methods; if you meant the match value, use 'it'"),
				})
			} else {
				msg := fmt.Sprintf("'%s' is not defined", e.Value)
				var fixes []parser.DiagnosticFix
				if mod := stdFuncModule(e.Value); mod != "" {
					// global.no rule: cross-module calls must carry the module
					// prefix. Suggest the qualified form.
					msg = fmt.Sprintf("'%s' is not defined; call it as '%s.%s' (cross-module calls must be module-qualified)", e.Value, mod, e.Value)
					qualified := mod + "." + e.Value
					fixes = []parser.DiagnosticFix{fixSnippetSpan(qualified, "cross-module calls must be module-qualified",
						e.Token.Line, e.Token.Column, e.Token.Line, e.Token.Column+len(e.Value))}
				} else if validationDeclaredLocals[e.Value] {
					// The name is declared somewhere in the program (e.g. only
					// inside a nested block or another function), so it is not
					// visible at this point. Tell the user how to declare it in
					// the enclosing scope instead of leaving a dangling slot.
					msg = fmt.Sprintf("'%s' is not defined in this scope; it is only declared in a nested scope — declare it in the enclosing scope first (e.g. `%s i64` or `%s i64 = 0`)", e.Value, e.Value, e.Value)
				}
				results = append(results, ValidateResult{
					TraceID: "4bek3xc6",
					Line:    e.Token.Line,
					Column:  e.Token.Column,
					Message: msg,
					Fixes:   fixes,
				})
			}
		}
	case *parser.CallExpression:
		// Function name: check as call target, not variable reference
		if e.Function != nil {
			// Don't pass isFuncCallArg=true for the function — the function name
			// is checked by the Identifier case's builtin/funcName check
			results = append(results, checkUndefinedVarsInExpr(e.Function, definedVars, funcNames, false, curModule)...)
		}
		for _, arg := range e.Arguments {
			results = append(results, checkUndefinedVarsInExpr(arg, definedVars, funcNames, true, curModule)...)
		}
	case *parser.DotExpression:
		// Receiver is a module/struct/type name, Property is a method/field name.
		// Neither is a plain variable reference — skip entirely.
	case *parser.InfixExpression:
		if e.Left != nil {
			results = append(results, checkUndefinedVarsInExpr(e.Left, definedVars, funcNames, false, curModule)...)
		}
		if e.Right != nil {
			results = append(results, checkUndefinedVarsInExpr(e.Right, definedVars, funcNames, false, curModule)...)
		}
	case *parser.PrefixExpression:
		if e.Right != nil {
			results = append(results, checkUndefinedVarsInExpr(e.Right, definedVars, funcNames, false, curModule)...)
		}
	case *parser.GroupedExpression:
		if e.Expression != nil {
			results = append(results, checkUndefinedVarsInExpr(e.Expression, definedVars, funcNames, false, curModule)...)
		}
	case *parser.SurfaceMatch:
		// S1：糖形態 match。對應 IfExpression 分支：只走各臂 Condition /
		// MultiValuePatterns / Body（不校 Matched）。每臂有獨立作用域：
		// 臂內綁定與臂內 `x = ...` 宣告都不得外洩到其他臂或外層。
		for i := range e.Arms {
			arm := &e.Arms[i]
			armScope := cloneScope(definedVars)
			for _, b := range matchArmBindings(e, &e.Arms[i], "") {
				if b.Name != "" {
					armScope[b.Name] = true
				}
			}
			if arm.Condition != nil {
				results = append(results, checkUndefinedVarsInExpr(arm.Condition, armScope, funcNames, false, curModule)...)
			}
			for _, vp := range arm.MultiValuePatterns {
				if vp != nil {
					results = append(results, checkUndefinedVarsInExpr(vp, armScope, funcNames, false, curModule)...)
				}
			}
			if arm.Body != nil {
				for _, innerStmt := range arm.Body.Statements {
					results = append(results, checkUndefinedVarsInStmt(innerStmt, armScope, funcNames, curModule)...)
				}
			}
		}
	case *parser.IfExpression:
		if e.Condition != nil {
			results = append(results, checkUndefinedVarsInExpr(e.Condition, definedVars, funcNames, false, curModule)...)
		}
		if e.Consequence != nil {
			consScope := cloneScope(definedVars)
			for _, innerStmt := range e.Consequence.Statements {
				results = append(results, checkUndefinedVarsInStmt(innerStmt, consScope, funcNames, curModule)...)
			}
		}
		if e.Alternative != nil {
			altScope := cloneScope(definedVars)
			for _, innerStmt := range e.Alternative.Statements {
				results = append(results, checkUndefinedVarsInStmt(innerStmt, altScope, funcNames, curModule)...)
			}
		}
	case *parser.IndexExpression:
		if e.Left != nil {
			results = append(results, checkUndefinedVarsInExpr(e.Left, definedVars, funcNames, false, curModule)...)
		}
		if e.Index != nil {
			results = append(results, checkUndefinedVarsInExpr(e.Index, definedVars, funcNames, false, curModule)...)
		}
	case *parser.SliceExpression:
		if e.Left != nil {
			results = append(results, checkUndefinedVarsInExpr(e.Left, definedVars, funcNames, false, curModule)...)
		}
		if e.Range != nil {
			if e.Range.Start != nil {
				results = append(results, checkUndefinedVarsInExpr(e.Range.Start, definedVars, funcNames, false, curModule)...)
			}
			if e.Range.End != nil {
				results = append(results, checkUndefinedVarsInExpr(e.Range.End, definedVars, funcNames, false, curModule)...)
			}
		}
	case *parser.AssignExpression:
		// Check that the left side's receiver (for DotExpression like s.x = 7)
		// is a defined variable (instance), not a struct type name.
		// e.g. `s { x i64 }` defines type `s`; `s.x = 7` is illegal because
		// `s` is a type, not an instance. Use `s0 = s {}` first, then `s0.x = 7`.
		// Note: built-in type names like `i8`, `u32`, `f64`, `byte` etc. are
		// NOT in validationStructNames, so `i8.MIN = -128` is not flagged here.
		if dot, ok := e.Left.(*parser.DotExpression); ok {
			if recv, ok := dot.Receiver.(*parser.Identifier); ok {
				if recv.Value == "self" {
					// `self` is valid in struct method bodies — skip
				} else if validationStructNames[recv.Value] {
					// Receiver is a struct type name, not an instance.
					results = append(results, ValidateResult{
						TraceID: "fxdzclp6",
						Line:    recv.Token.Line,
						Column:  recv.Token.Column,
						Message: i18n.T("fxdzclp6", "cannot assign field '%s' on struct type '%s': instantiate first (e.g. `%s0 = %s {}`)", dot.Property, recv.Value, recv.Value, recv.Value),
					})
				}
			}
		}
		if e.Value != nil {
			results = append(results, checkUndefinedVarsInExpr(e.Value, definedVars, funcNames, false, curModule)...)
		}
	case *parser.ConditionalExpression:
		if e.Condition != nil {
			results = append(results, checkUndefinedVarsInExpr(e.Condition, definedVars, funcNames, false, curModule)...)
		}
		if e.Consequence != nil {
			results = append(results, checkUndefinedVarsInExpr(e.Consequence, definedVars, funcNames, false, curModule)...)
		}
		if e.Alternative != nil {
			results = append(results, checkUndefinedVarsInExpr(e.Alternative, definedVars, funcNames, false, curModule)...)
		}
	case *parser.ArrayLiteral:
		for _, elem := range e.Elements {
			results = append(results, checkUndefinedVarsInExpr(elem, definedVars, funcNames, false, curModule)...)
		}
	case *parser.SliceLiteral:
		for _, elem := range e.Elements {
			results = append(results, checkUndefinedVarsInExpr(elem, definedVars, funcNames, false, curModule)...)
		}
	case *parser.StructLiteral:
		for _, f := range e.Fields {
			if f.Value != nil {
				results = append(results, checkUndefinedVarsInExpr(f.Value, definedVars, funcNames, false, curModule)...)
			}
		}
	case *parser.FunctionLiteral:
		if e.Body != nil {
			fnScope := cloneScope(definedVars)
			for _, p := range e.Parameters {
				fnScope[p.Name] = true
			}
			for _, gp := range e.GenericParams {
				fnScope[gp.Value] = true
			}
			for _, r := range e.Results {
				if r.Name != "" {
					fnScope[r.Name] = true
				}
			}
			for _, innerStmt := range e.Body.Statements {
				results = append(results, checkUndefinedVarsInStmt(innerStmt, fnScope, funcNames, curModule)...)
			}
		}
	}
	return results
}

// checkBareExprStatement rejects expression statements that have no observable
// effect — a function/builtin used as a bare value without being called, or a
// literal used as a statement. For example `print 'hi'` parses as two
// statements: the bare identifier `print` then the bare string literal `'hi'`;
// both are meaningless on their own and previously leaked broken IR to the
// backend. A bare *variable* (e.g. `x`) is left to other checks.
func checkBareExprStatement(expr parser.Expression, funcNames map[string]bool) *ValidateResult {
	switch e := expr.(type) {
	case *parser.Identifier:
		if funcNames[e.Value] || builtin.FindBuiltinMethod(e.Value) != nil {
			return &ValidateResult{
				TraceID: "k9179drd",
				Line:    e.Token.Line,
				Column:  e.Token.Column,
				Message: i18n.T("k9179drd", "'%s' is a function and must be called; did you mean %s(...)?", e.Value, e.Value),
			}
		}
		return nil
	case *parser.StringLiteral, *parser.IntegerLiteral, *parser.FloatLiteral,
		*parser.CharLiteral, *parser.BooleanLiteral, *parser.NilLiteral:
		pos := expr.Pos()
		return &ValidateResult{
			TraceID: "yf6kxdmz",
			Line:    pos.Line,
			Column:  pos.Column,
			Message: i18n.T("yf6kxdmz", "a statement cannot be just a literal value; call a function or assign it to a variable"),
		}
	}
	return nil
}

// isSignedIntType 判斷內部型別字串是否為有符號整數（i8/i16/i32/i64/i128）。
func isSignedIntType(t string) bool {
	switch t {
	case "i8", "i16", "i32", "i64", "i128":
		return true
	}
	return false
}

// overflowModeFromSem 讀取節點的 #{overflow=wrap|clamp0} 註解，回傳處理模式。
// "" = 未標註（預設有符號相減回傳 option<int>）；"wrap" 靜默回繞；"clamp0" 溢出歸零。
// sem 為 nil 時安全回傳 ""。
func overflowModeFromSem(sem *parser.SemanticContext, n parser.Node) string {
	if sem == nil || n == nil {
		return ""
	}
	for _, e := range sem.AnnotationsOf(n) {
		if e.Key != "overflow" || e.Value == nil {
			continue
		}
		switch v := e.Value.(type) {
		case *parser.AnnotationIdentValue:
			if v.Value == "wrap" || v.Value == "clamp0" {
				return v.Value
			}
		case *parser.AnnotationStringValue:
			if v.Value == "wrap" || v.Value == "clamp0" {
				return v.Value
			}
		}
	}
	return ""
}

// typeNamesEquivalent 判斷兩個型別名是否指涉同一個型別，容許「裸名 ↔ 模組限定名」
// 的拼寫差異（如 `frame` 與 `http2.frame`）。
//
// 模組合併後，struct/enum 型別會同時以裸名與 module.name 兩種鍵註冊
// （見 build/module_prefix.go 的 typeOwner 與 build/llvm 的雙鍵註冊），
// 因此兩種拼寫在語意上等價。但 AST 改寫 pass 可能只改寫其中一側
// （例如把區域變數的型別註解寫成 http2.frame，卻沒改寫同一函式方法的結果型別
// ?frame），導致純字串比較誤報。
//
// 只比較「整串」的裸名/限定名對應，不做子字串比對：
//
//	frame          vs http2.frame   → true
//	server.conn    vs tls.conn      → false（兩個都是限定名，後綴雖同但不互為前綴）
//	?T             vs ?U             → 遞迴比較內層
//
// isViewBorrow reports whether assigning a value of type src to a variable of
// type dst is a VIEW BINDING: `v &T = x` (or `v ?&T = x`) where x is a T.
//
// A view BORROWS its source instead of copying it, so `T -> &T` is legal even
// though the type strings differ — this is exactly the rule that makes
// `json.get = (key str) (child ?&json) { child = self ... }` compile.
func isViewBorrow(dst, src string) bool {
	if !ty.IsViewRaw(dst) && !strings.HasPrefix(dst, "?&") {
		return false
	}
	inner := ty.StripViewRaw(ty.StripOptionRaw(dst))
	return typeNamesEquivalent(src, inner)
}

// ValidateViewTypes enforces the rules of the VIEW type (`&T`):
//
//  1. `&T` may only appear in the RESULT list of a METHOD. A borrow has no
//     lifetime of its own; the only place the language can attach one is the
//     method receiver (`self`), so a view in a parameter, in a plain
//     function's result, or in a local declaration is rejected.
//  2. The borrowed type must be the receiver's own type — `json.get` may
//     return `?&json`, never `?&something-else`.
//
// Rule 3 ("only bind to self") is enforced at MIR lowering time, where the
// binding's source expression is actually known.
func ValidateViewTypes(program *parser.Program) []ValidateResult {
	var results []ValidateResult
	if program == nil {
		return results
	}
	// viewInner returns the view type string ("&T") when t is a view or an
	// option of one, and "" otherwise.
	viewInner := func(t parser.Type) string {
		if t == nil {
			return ""
		}
		raw := ty.StripOptionRaw(t.String())
		if !ty.IsViewRaw(raw) {
			return ""
		}
		return raw
	}
	add := func(pos lexer.Position, msg string) {
		results = append(results, ValidateResult{
			TraceID: "51fnpxze",
			Line:    pos.Line,
			Column:  pos.Column,
			Message: msg,
		})
	}
	// `&T` is a LIFETIME binding to a method's receiver, not a type: it says
	// "this value borrows from `self`". A struct field has no receiver, so a
	// field can never borrow — `holder { p &point }` is rejected. (An earlier
	// iteration modelled `&T` as a pointer and allowed it in struct fields;
	// that is wrong and was removed.)
	for _, stmt := range program.Statements {
		sd, ok := stmt.(*parser.StructDefinition)
		if !ok {
			continue
		}
		for _, f := range sd.Fields {
			raw := viewInner(f.Type)
			if raw == "" {
				continue
			}
			add(f.Pos(), "view type "+raw+" is not allowed as a struct field: "+
				"a view borrows its lifetime from a method receiver (`self`), and a "+
				"field has no receiver to borrow from")
		}
	}
	for _, stmt := range program.Statements {
		fd, ok := stmt.(*parser.FunctionDefinition)
		if !ok {
			continue
		}
		for _, p := range fd.Parameters {
			if raw := viewInner(p.Type); raw != "" {
				p := p.Pos()
				add(p, "view type "+raw+" is only allowed in a method's result list (a borrow has no lifetime outside a receiver)")
			}
		}
		recvType := ""
		if fd.IsMethodDef && len(fd.Results) > 0 && fd.Results[0].Name == "self" && fd.Results[0].Type != nil {
			recvType = fd.Results[0].Type.String()
		}
		for _, r := range fd.Results {
			if r.Name == "self" {
				continue
			}
			raw := viewInner(r.Type)
			if raw == "" {
				continue
			}
			if !fd.IsMethodDef {
				p := r.Pos()
				add(p, "view type "+raw+" is only allowed in a method's result list (a borrow has no lifetime outside a receiver)")
				continue
			}
			if ty.StripViewRaw(raw) != recvType {
				p := r.Pos()
				add(p, "view result "+raw+" must borrow the receiver type ("+recvType+")")
			}
		}
	}
	return results
}

// ValidateFieldTags enforces the rules of the field-level semantic tag
// annotations. Today the only such annotation is `#{inline}`, which opts a
// STRUCT-typed field out of the default pointer layout and back into the
// by-value layout:
//
//	holder {
//	    #{inline=true} p pt   ; stored as %pt, inside the host
//	    q pt                  ; default: stored as %pt*, on the heap
//	}
//
// Three spellings are accepted:
//
//	#{inline}        the shorthand for `#{inline=true}`
//	#{inline=true}   by-value layout: the field's bytes live inside the host
//	#{inline=false}  pointer layout: the slot holds a `%T*`, the pointee is
//	                 heap-allocated and owned by the field
//
// `#{inline=false}` is NOT a synonym for "no annotation". Both values OVERRIDE
// the module-wide default that `NOLANG_FIELD_PTR` selects, so `#{inline=false}`
// makes a field a pointer even when the rest of the program stores struct
// fields by value — which is also how a recursive type is written
// (`node { next node #{inline=false} }`) without flipping the global switch.
//
// The explicit forms are preferred precisely because they say which layout is
// meant; `#{inline=false}` exists so a reader never has to work out whether a
// missing annotation was deliberate.
//
// Rules:
//
//  1. `#{inline}` must sit on a field whose declared type can actually be a
//     struct. On a scalar / str / vec / array / slice / map / option / pointer
//     it is a no-op that reads as if it did something; the language rejects it
//     rather than hiding the ambiguity. This holds for `=false` too: a scalar
//     field is ALWAYS stored inline, so `#{inline=false}` on one asserts the
//     opposite of what the compiler does.
//  2. The value must be a boolean. `#{inline=foo}` is rejected rather than
//     silently read as true.
//  3. Inline fields must not form a cycle. An inlined struct is stored INSIDE
//     its host, so `a { #{inline} b b }` together with `b { #{inline} a a }`
//     has no finite size. Direct self-reference is the degenerate case.
//
// A struct-typed field WITHOUT the annotation is always valid: that is the
// default pointer layout, which is what makes recursive types possible.
func ValidateFieldTags(program *parser.Program) []ValidateResult {
	var results []ValidateResult
	if program == nil {
		return results
	}
	add := func(pos lexer.Position, msg string) {
		results = append(results, ValidateResult{
			TraceID: "2r4io7fc",
			Line:    pos.Line,
			Column:  pos.Column,
			Message: msg,
		})
	}

	var structs []*parser.StructDefinition
	known := map[string]bool{}
	for _, stmt := range program.Statements {
		if sd, ok := stmt.(*parser.StructDefinition); ok {
			known[sd.Name] = true
			structs = append(structs, sd)
		}
	}

	// inlineEdges[a] lists the struct types `a` embeds BY VALUE: its inline
	// fields, plus fixed-size arrays of a struct (which also store the element
	// inline). Slices, maps, options and pointers embed only a handle.
	inlineEdges := map[string][]string{}
	for _, sd := range structs {
		for _, f := range sd.Fields {
			if f == nil {
				continue
			}
			present, value, ok := inlineAnnotationOf(program, f)
			if !present {
				continue
			}
			if !ok {
				add(f.Pos(), "#{inline} takes a boolean: write `#{inline=true}` (or the "+
					"shorthand `#{inline}`) for the by-value layout, or `#{inline=false}` "+
					"for the default pointer layout; got a non-boolean value")
				continue
			}
			raw := structFieldTypeString(f)
			if raw == "" {
				continue
			}
			if !canBeStructType(raw) {
				add(f.Pos(), "#{inline} is only meaningful on a struct-typed field, but "+
					sd.Name+"."+f.Name+" is declared "+raw+"; scalars, str/vec, arrays, "+
					"slices, maps, options and pointers are always stored inline")
				continue
			}
			// Only `=true` embeds by value. `=false` is a pointer, so it adds
			// no embedding edge and can never close a cycle — that is what
			// makes `node { next node #{inline=false} }` legal.
			if value {
				inlineEdges[sd.Name] = append(inlineEdges[sd.Name], raw)
			}
		}
	}

	// Enum definitions carry `#{inline}` too (the enum-level annotation above
	// the whole enum). Nothing embeds by value there, but the value must still
	// be a boolean, otherwise `#{inline=foo}` would silently mean "true".
	for _, stmt := range program.Statements {
		var entries []*parser.AnnotationEntry
		switch d := stmt.(type) {
		case *parser.TaggedEnumDefinition:
			entries = annotationEntriesOf(program, d)
		case *parser.EnumDefinition:
			entries = annotationEntriesOf(program, d)
		default:
			continue
		}
		if _, _, ok := parser.InlineAnnotationValue(entries); !ok {
			add(stmt.Pos(), "#{inline} takes a boolean: write `#{inline=true}` (or the "+
				"shorthand `#{inline}`), or `#{inline=false}`; got a non-boolean value")
		}
	}

	// Cycle detection over the by-value embedding graph. A type that is not a
	// struct declared in this program (an alias, or a qualified std struct) is
	// not resolved here and simply ends the walk.
	const (
		unvisited = 0
		onStack   = 1
		done      = 2
	)
	state := map[string]int{}
	var cyclePath []string
	var walk func(name string, path []string) bool
	walk = func(name string, path []string) bool {
		state[name] = onStack
		path = append(path, name)
		for _, next := range inlineEdges[name] {
			if !known[next] {
				continue
			}
			switch state[next] {
			case onStack:
				cyclePath = append(path, next)
				return true
			case unvisited:
				if walk(next, path) {
					return true
				}
			}
		}
		state[name] = done
		return false
	}
	for _, sd := range structs {
		if state[sd.Name] != unvisited {
			continue
		}
		if walk(sd.Name, nil) {
			add(sd.Pos(), "inline fields form a cycle: "+strings.Join(cyclePath, " -> ")+
				" — an inlined struct is stored inside its host, so the size would be "+
				"infinite; write #{inline=false} on one of these fields (or drop the "+
				"annotation) to break the cycle")
			break
		}
	}
	return results
}

// annotationEntriesOf returns the `#{...}` entries attached to a node.
// Both tables are consulted: ResolveProgram copies RawAnnotations into
// Annotations, and the single-file / dependency-vet paths never run it.
func annotationEntriesOf(program *parser.Program, n parser.Node) []*parser.AnnotationEntry {
	if program == nil || program.Sem == nil || n == nil {
		return nil
	}
	entries := program.Sem.AnnotationsOf(n)
	if len(entries) == 0 {
		entries = program.Sem.RawAnnotationsOf(n)
	}
	return entries
}

// inlineAnnotationOf reads the `#{inline}` annotation off a struct field.
// present=false means no annotation; ok=false means it carried a non-boolean
// value. See parser.InlineAnnotationValue for the accepted spellings.
func inlineAnnotationOf(program *parser.Program, f *parser.StructField) (present, value, ok bool) {
	return parser.InlineAnnotationValue(annotationEntriesOf(program, f))
}

// canBeStructType reports whether a declared field type could name a struct.
// It is a blacklist on purpose: anything it does not positively rule out (a
// user struct name, a type alias, a module-qualified name) is left for the
// layout pass to resolve, so an alias to a struct is not misreported here.
func canBeStructType(raw string) bool {
	if raw == "" {
		return false
	}
	switch raw {
	case "i8", "i16", "i32", "i64", "i128", "u8", "u16", "u32", "u64", "u128",
		"f32", "f64", "bool", "byte", "char", "int", "str", "vec", "txt", "no":
		return false
	}
	switch raw[0] {
	case '[', '*', '&', '?', '%':
		// [N]T and [K]V (fixed array / map), []T (slice), *T, &T (view),
		// ?T (option) and %T all embed a handle, not the value.
		return false
	}
	return true
}

func typeNamesEquivalent(a, b string) bool {
	if a == b {
		return true
	}
	if a == "" || b == "" {
		return false
	}
	// 指標/可空/view 前綴需一致，再比較其餘部分。
	for _, prefix := range []string{"?", "*", "%", "&"} {
		pa := strings.HasPrefix(a, prefix)
		pb := strings.HasPrefix(b, prefix)
		if pa != pb {
			return false
		}
		if pa {
			return typeNamesEquivalent(strings.TrimPrefix(a, prefix), strings.TrimPrefix(b, prefix))
		}
	}
	return strings.HasSuffix(a, "."+b) || strings.HasSuffix(b, "."+a)
}

// optionTypesCompatible 判斷兩個 option 型別（?T / ?U）是否可互相賦值：
// 內部型別相同（容許模組限定名差異）或皆為整數型別（允許窄化）。
func optionTypesCompatible(inferred, existing string) bool {
	if !ty.IsOptionRaw(inferred) || !ty.IsOptionRaw(existing) {
		return false
	}
	it := inferred[1:]
	et := existing[1:]
	if typeNamesEquivalent(it, et) {
		return true
	}
	if _, _, ok1 := intTypeRange(it); ok1 {
		if _, _, ok2 := intTypeRange(et); ok2 {
			return true
		}
	}
	return false
}

// valuePromotesToOption 判斷「值型別 src 賦值給 option 目標 dst」是否屬於語言
// 允許的**隱式提升**。
//
// 語義定案：`T -> ?T` 永不失敗（把值包成 ok），所以任何位置都可以直接寫；
// 反向 `?T -> T` 才是必須顯式解包的方向（見 optionImplicitUnwrapRejected）。
// 這條規則在一般宣告/重綁路徑早已生效（`x ?i64 = 5`、`x = n`），但集合字面量
// 的**逐元素**檢查另有一套比較，漏了它 => `[4]?i64 = [1, nil, 3, nil]` 報
// 「cannot assign i64 value to ?i64 element」（trace os0j8ix4）。
func valuePromotesToOption(dst, src string) bool {
	if !ty.IsOptionRaw(dst) || src == "" || ty.IsOptionRaw(src) || ty.IsViewRaw(src) {
		return false
	}
	inner := ty.StripOptionRaw(dst)
	if typeNamesEquivalent(inner, src) {
		return true
	}
	// 整數之間沿用「宣告型別權威」的既有口徑（允許窄化，見 intConvMethodName）。
	_, _, ok1 := intTypeRange(inner)
	_, _, ok2 := intTypeRange(src)
	return ok1 && ok2
}

// optionUnwrapRejectedBeyondConcrete 補上 15w45dqk 對「自訂 struct 等非 concrete
// 型別」的覆蓋。`isConcreteType` 只認內建標量、別名與註冊 struct 欄位，自訂 struct
// 名（如 `node`、`big`）回 false，讓 `?node → node` 這類明確解包被整條判定跳過。
// 本函式只在 option 來源**不是運算符重載呼叫**時放行該判定：
// `a._add(b)` 的簽名雖是 `?T`，但語言約定運算符重載把 `?` 剝掉、結果是 plain T，
// 這條豁免原本由 isConcreteType 的 false 意外提供，收緊時必須保留（見
// operator_overload_test.go）。
func optionUnwrapRejectedBeyondConcrete(targetType, valueType string, value parser.Expression) bool {
	if !optionImplicitUnwrapRejected(targetType, valueType) {
		return false
	}
	if call, ok := value.(*parser.CallExpression); ok && call != nil {
		if dot, ok := call.Function.(*parser.DotExpression); ok && dot != nil &&
			parser.IsOperatorOverloadName(dot.Property) {
			return false
		}
		if id, ok := call.Function.(*parser.Identifier); ok && id != nil &&
			parser.IsOperatorOverloadName(id.Value) {
			return false
		}
	}
	return true
}

// optionImplicitUnwrapRejected 報告 `target = value` 是否是一次**非法的隱式解包**
// —— 目標是 plain `T`，值卻是 `?T`。
//
// 為什麼需要這條獨立判斷：`isArgTypeCompatible`（funcargs.go:1054）有一條
// `?T → T` 豁免，其註解自述前提是「在 ok 分支中，?T 變數已確認為有值」。但該函式
// 是通用助手，被賦值路徑一併調用，於是前提不成立的地方也被放行了。
//
// 賦值路徑上前提**不成立**：`y i64 = x`（x 是 ?i64）只是把 option **拷貝**過去，
// 失敗分支（nil / err）被靜默丟棄 —— 這不是解包。語言對同一情形在**呼叫引數**上
// 早已明令禁止：`funcargs.go:1753` 的 Phase-2 規則寫著「Implicit unwrap of option
// arguments is not allowed」（trace `fxxoptarg`），且同一段註解指出 match 臂內的
// `it` 綁定會解析成 plain T，因此**根本不會**走到該分支 —— 也就是說 1054 那條豁免
// 宣稱要服務的「ok 分支」情境，實際由 `it` 承擔，豁免本身沒有存在必要。
//
// 本函式讓賦值路徑與引數路徑口徑一致（`?T = ?T` 是拷貝，不算解包，仍放行）。
func optionImplicitUnwrapRejected(targetType, valueType string) bool {
	return ty.IsOptionRaw(valueType) && !ty.IsOptionRaw(targetType)
}

// optionUnwrapRecipe 統一產出「怎麼解包一個 option」的建議文字。
//
// 🔴 2026-10-14：原本四處 hint 都推薦 `k = expr: { ok -> it, -> 0 }`；逗號分隔臂
// 是**解析錯誤**（`expected variable name after ',', got RARROW(->)`），match 臂
// 必須**換行**分隔（`->` 是短路管線，見 parser/stmt.go）。
//
// 2026-11-08：`: { … }` 的附加已放寬到任意表達式主語（`k = a % b: { … }`），
// 且 `expr: { … }` 的優先級高於 `=`；option 算術主語會歸一化成合成 `?T`
// 暫存，`ok -> it` 拿到 payload。故文案不再說「只認裸識別字」，並把
// 表達式主語的一段式列為可行修法。
func optionUnwrapRecipe(name string) string {
	return i18n.T("2qdpadhy", "Use the two-step unwrap: first `%s = <expr>` (inferred as ?T), then `v = %s: {` with `ok -> it` and `-> <default>` on separate lines; or use a match statement `%s: { ok -> { ... } -> { ... } }`, or propagate with `%s ?= <expr>`, or discard explicitly with `_ = <expr>` (a call, index or arithmetic expression; `_ = <variable>` was removed — a local is released at scope exit). Note that match arms must be separated by newlines (the comma form is a parse error); you may also write the match directly on the expression as `%s = <expr>: {` followed by newline-separated `ok -> it` and `-> <default>` arms — `: { ... }` binds tighter than `=`. If that trailing block is not a match block, `%s` is still an unwrapped ?T.",
		name, name, name, name, name, name)
}

// optionUnwrapAssignHint 為 optionImplicitUnwrapRejected 命中的診斷補上可行修法，
// 避免使用者只看到「cannot assign ?i64 value to i64 variable」而不知從何下手。
//
// 🔴 2026-10-14：尾句原本推薦「用显式型别 `x i64 = a OP b` 搭配 `#{overflow=wrap`」
// 把結果拉回 plain —— 那正是 D1 嚴格模式要禁止的隱含解包，已刪除。`#{overflow=...}`
// 註解只改變「失敗時怎麼取值」，結果仍是 `?T`。
func optionUnwrapAssignHint(valueType string) string {
	inner := ty.StripOptionRaw(valueType)
	return i18n.T("ldfvpa0x", "; an option cannot be unwrapped implicitly (this is only a copy, so the failure branch is discarded). %s If you meant wraparound or clamping, `#{overflow=wrap` only changes the value taken on overflow; the result is still `?%s` and still has to be unwrapped.",
		optionUnwrapRecipe("k"), inner)
}

// isContainerLenOwner reports whether a value of type t owns a read-only `len`
// (and `cap` / `len-bytes`) field that must never be written directly: strings,
// arrays, slices and vec. Everything else — including a user struct that happens
// to declare a real `len` field (e.g. `bag { items []i64; len i64 }`) or the
// builtin `txt` — is a normal assignable field and must stay legal.
func isContainerLenOwner(t string) bool {
	switch {
	case t == "str":
		return true
	case strings.HasPrefix(t, "["):
		return true
	case t == "vec" || t == "%vec":
		return true
	}
	return false
}

// checkReadOnlyLenAssign rejects writing the read-only length field of a
// container (`x.len = n`, `x.cap = n`, `x.len-bytes = n`).
//
// ⚠️ INTENTIONALLY NOT CALLED (2026-09-21). See the call-site note in
// validateStmtTypes: writing `.len` on a container **struct field** (including
// nested ones like `b.arr[1].len = 2`) is a supported grow/shrink operation —
// codegen allocates the buffer when data == null, and
// tests/len-assign-grow.no covers it. Wiring this in would reject those
// and break that test. Plain container variables are already rejected by the
// transpiler's own guard ("cannot modify read-only field 'len' of ...").
//
// Original rationale (kept for context): the transpiler's guard only fires for
// bare identifiers present in arraySizes / sliceSizes / stringSizes, so nested
// paths slipped through and were miscompiled into a null-pointer store. That
// hole was since fixed on the CODEGEN side (allocation on null), not by
// rejecting the write — so this type-inference based check is redundant.
func checkReadOnlyLenAssign(a *parser.AssignExpression, varTypes, funcTypes map[string]string, selfType string) *ValidateResult {
	if a == nil || a.Left == nil {
		return nil
	}
	dot, ok := a.Left.(*parser.DotExpression)
	if !ok {
		return nil
	}
	switch dot.Property {
	case "len", "cap", "len-bytes":
	default:
		return nil
	}
	rt := inferExprType(dot.Receiver, varTypes, funcTypes, selfType)
	if !isContainerLenOwner(rt) {
		return nil
	}
	pos := a.Left.Pos()
	return &ValidateResult{
		TraceID: "87zc5awf",
		Line:    pos.Line,
		Column:  pos.Column,
		Message: i18n.T("87zc5awf", "cannot modify read-only field '%s' of %s; the length is derived from the buffer — use truncate(n) instead", dot.Property, rt),
	}
}

// validateStmtTypes 是對外入口：把呼叫方的頂層 varTypes 包成 scopeTable。
// scopeTable.flat 直接引用傳入的 map，因此頂層 let 的 Bind 仍寫回呼叫方，
// 與重構前「同一份 map 遞迴傳遞」的語意一致。
func validateStmtTypes(stmt parser.Statement, funcNames map[string]bool, funcTypes map[string]string, selfType string, varTypes map[string]string, isBlockValue bool, sem *parser.SemanticContext, overflowMode string, view *THIRView) []ValidateResult {
	return validateStmtTypesIn(stmt, funcNames, funcTypes, selfType, newScopeTable(varTypes), isBlockValue, sem, overflowMode, view)
}

// validateStmtTypesIn 是主链实现。st 承载词法帧；varTypes 是 st.Flat() 的稳定
// 视图，供既有唯读 helper 零改动消费。所有写入必须走 st.Bind/Unbind。
func validateStmtTypesIn(stmt parser.Statement, funcNames map[string]bool, funcTypes map[string]string, selfType string, st *scopeTable, isBlockValue bool, sem *parser.SemanticContext, overflowMode string, view *THIRView) []ValidateResult {
	varTypes := st.Flat()
	var results []ValidateResult

	switch s := stmt.(type) {
	case *parser.FunctionDefinition:
		// 進入函式體，開一層函式幀。外層（頂層）仍可見：flat 保留了頂層綁定，
		// Resolve 能查到 `ARR[0]` 的宣告型別（保住 dfe9be7d 想修的 index 推斷）。
		// 與舊版「整份複製頂層」的差別：頂層同名不再被複製進函式幀，
		// 因此 BoundHere 能正確分辨「本幀宣告」與「外層同名」，let 可遮蔽頂層。
		st.Push()
		defer st.Pop()
		// 參數與結果參數加入函式幀（結果參數亦在此幀，位於最內、優先）。
		for _, p := range s.Parameters {
			if p.Type != nil {
				st.Bind(p.Name, declTypeOfRaw(view, p, p.Type.String()))
			}
		}
		for _, p := range s.Results {
			if p.Type != nil {
				st.Bind(p.Name, declTypeOfRaw(view, p, p.Type.String()))
			}
		}
		// 進入方法體時，更新 selfType
		methodSelfType := selfType
		if len(s.Results) > 0 && s.Results[0].Name == "self" {
			methodSelfType = declTypeOfRaw(view, s.Results[0], s.Results[0].Type.String())
		}
		// 建立局部 funcNames 副本，排除當前函式的參數和輸出參數名，
		// 避免與全域函式同名時（如 io.out）對輸出參數賦值被誤報為
		// "cannot reassign function name"。
		localFuncNames := make(map[string]bool, len(funcNames))
		for k, v := range funcNames {
			localFuncNames[k] = v
		}
		for _, p := range s.Parameters {
			delete(localFuncNames, p.Name)
		}
		for _, p := range s.Results {
			delete(localFuncNames, p.Name)
		}
		if s.Body != nil {
			// 函數級溢出處理模式：#{overflow=...} 註解優先，否則繼承外層模式。
			fdMode := overflowModeFromSem(sem, s)
			if fdMode == "" {
				fdMode = overflowMode
			}
			for i, bStmt := range s.Body.Statements {
				errs := validateStmtTypesIn(bStmt, localFuncNames, funcTypes, methodSelfType, st, i == len(s.Body.Statements)-1, sem, fdMode, view)
				results = append(results, errs...)
			}
		}

	case *parser.LetStatement:
		// Skip compiler-injected synthetic let statements (e.g. match arm `it` bindings)
		if s.IsSynthetic {
			// Still record its declared type so later synthetic references can resolve it
			if s.Type != nil && s.Type.String() != "" {
				st.Bind(s.Name.Value, declTypeOfRaw(view, s, s.Type.String()))
			} else if s.Name != nil && s.Name.Value == "it" {
				// Untyped shared `it` binding（ok/wildcard 臂在 parse 期無法確定
				// matched 型別時不帶 Type 標注）。清掉前一個 arm 的 typed binding
				// 殘留在 varTypes["it"] 的型別（如 err 臂的 "err"），否則本臂的
				// `v = it` 會把 v 推斷成 "err"，後續 `x ?= ...` + `x = v` 誤報
				// "cannot assign err value to ?i64 variable"（trace 15w45dqk）。
				st.Unbind("it")
			}
			break
		}
		// `_ = expr` 是顯式丟棄：`_` 不是變數，既不登記型別、也不做型別相容檢查。
		// 少了這一條，`_` 會被寫進 varTypes，之後每一條 `_ = …` 都拿第一次的型別
		// 去比對，於是 `_ = f()`（?uninit-struct）之後的 `_ = g()`（?[]i64）會誤報
		// 15w45dqk「cannot assign ?[]i64 value to ?uninit-struct variable '_'」。
		// 三條 option 消費路徑之一就是 `_ = expr`，它必須永遠可用、不受前文型別干擾。
		if s.Name != nil && s.Name.Value == "_" {
			break
		}
		// Compiler-generated `result = __unwrap_N` propagation assignment
		// (lowering's `?=` / safe-index error paths). It copies the whole
		// option value into an option-typed result parameter to forward a
		// nil/err outcome; at runtime every option is `{i64 tag, i64 data}`,
		// so the copy is representation-compatible even when the inner types
		// differ (`size ?= fstat-size(.fd)` in a function returning `?[]byte`).
		// Type compatibility here is guaranteed by lowering, so skip the check.
		if s.IsPropagation {
			break
		}
		// 宣告局部變數後，從 funcNames 中移除該名稱，
		// 使後續 AssignExpression 對同名局部變數賦值不會誤報。
		// funcNames 在 FunctionDefinition 分支中已是 localFuncNames 副本，
		// 修改不影響全域 funcNames。
		// 注意：不在 LetStatement 中檢查 funcNames，因為在函式體內
		// 聲明與全域函式同名的局部變數（如 sha3-224 中的 out）是合法的遮蔽。
		delete(funcNames, s.Name.Value)

		// 檢查 nil 賦值到非可空變數
		if _, isNil := s.Value.(*parser.NilLiteral); isNil {
			// 有顯式型別註記
			if s.Type != nil && s.Type.String() != "" && s.Type.String() != s.Name.Value {
				_, isOption := s.Type.(*parser.NullableType)
				if !isOption {
					results = append(results, ValidateResult{
						TraceID: "aih7e3j0",
						Line:    s.Token.Line,
						Column:  s.Token.Column,
						Message: i18n.T("aih7e3j0", "cannot assign nil to non-option variable '%s'", s.Name.Value),
					})
				}
				// 記錄型別
				st.Bind(s.Name.Value, declTypeOfRaw(view, s, s.Type.String()))
				break
			}
			// 無顯式型別，檢查是否已有型別
			if existingType, exists := varTypes[s.Name.Value]; exists {
				if existingType != "" && !ty.IsOptionRaw(existingType) {
					results = append(results, ValidateResult{
						TraceID: "p2epl19k",
						Line:    s.Token.Line,
						Column:  s.Token.Column,
						Message: i18n.T("p2epl19k", "cannot assign nil to non-option variable '%s'", s.Name.Value),
					})
				}
				break
			}
			// 新變數從 nil 推斷不出型別
			results = append(results, ValidateResult{
				TraceID: "170bewkb",
				Line:    s.Token.Line,
				Column:  s.Token.Column,
				Message: i18n.T("170bewkb", "cannot infer type from nil for variable '%s'", s.Name.Value),
			})
			break
		}

		// 記錄型別
		// parser 會為推斷型別的 let 合成 `type: i64, inferred: true` 標注；那種
		// 標注只是 parser 的猜測（如 `cnt = ARR[0]` 猜 plain i64），不得在
		// checker 的推斷／升格之前先行登記，否則 option 捕獲會被提前釘成
		// plain、 upgrading 分支雙雙看不見它。只有使用者親手寫的標注才登記。
		if s.Type != nil && s.Type.String() != "" && s.Type.String() != s.Name.Value && !isInferredType(s.Type) {
			// declare 語意：只看「目前幀」是否已宣告。頂層同名（在外層幀）不算，
			// 因此函式內 `h0 u64` 能遮蔽頂層 `h0 u32`；結果參數在同一幀已 Bind，
			// 仍被攔住不覆寫。
			if !st.BoundHere(s.Name.Value) {
				st.Bind(s.Name.Value, declTypeOfRaw(view, s, s.Type.String()))
			}
		}
		if s.Value != nil {
			// val(x) 作為構造器已廢棄：應改用 ok(x) 或隱式賦值 val = n
			if call, ok := s.Value.(*parser.CallExpression); ok {
				if cid, ok2 := call.Function.(*parser.Identifier); ok2 {
					if cid.Value == "val" {
						callPos := call.Pos()
						results = append(results, ValidateResult{
							TraceID: "irjygycv",
							Line:    callPos.Line,
							Column:  callPos.Column,
							Message: i18n.T("irjygycv", "val() constructor is deprecated; use ok(x) for explicit construction or `name = expr` for implicit assignment"),
						})
					}
				}
			}
			// 型別推斷
			inferredType := inferExprType(s.Value, varTypes, funcTypes, selfType)
			// 值 match 臂型別一致性（2026-11-20 規定）：基型不一致的臂（如 i64 vs
			// str）在此報錯。inferExprType 沒有錯誤通道，統一衝突只能回 ""，
			// 故在這裡重算一次（冪等：臂內 it 綁定重複登記無副作用）。
			if sm, isSM := s.Value.(*parser.SurfaceMatch); isSM {
				if _, ta, tb, conflict := surfaceMatchValueType(sm, varTypes, funcTypes, selfType); conflict {
					pos := sm.Matched.Pos()
					results = append(results, ValidateResult{
						TraceID: "kv3rm9ws",
						Line:    pos.Line,
						Column:  pos.Column,
						Message: i18n.T("kv3rm9ws", "match arms have inconsistent value types: %s vs %s; all arms must unify to one type — t|t = t, t|?t = ?t, t|no = t (return/break/continue/_ arms produce no value), t|nil = ?t", ta, tb),
					})
				}
			}
			// D1 嚴格模式：本行帶著使用者親手寫下的 plain 整數標註、右值本質是 option
			// 算術時升格為 `?T`，交由下方 15w45dqk 拒絕（明文標註不是把 option 拉回
			// plain 的開關，而是靜默丟掉 err 分支的隱含解包）。
			//
			// 只在 hasRealTypeAnnotation 為真時開火：無標註的新綁定由 lowering
			// inferOptionArith 就地合成 `?T`（本就是 option，合法）。「先 plain 宣告、
			// 之後重指派」與結果參數重綁定**同樣是硬錯誤**，但由緊接在後的
			// 「已存在 plain 變數」分支處理（那裡才看得到 varTypes 的現值），
			// 見 2026-11-08 收緊說明。
			if s.Name != nil && hasRealTypeAnnotation(s) {
				if up := upgradeOptionArithTargetType(true, s.Value, declTypeOfRaw(view, s, s.Type.String()), varTypes, selfType); up != "" {
					inferredType = up
				} else if up := optionResultOfCallTarget(s.Value, varTypes, selfType); up != "" {
					// 目標是 plain 才算靜默解包開關：`?T` / `&T` 目標本來就是
					// option / 借用，由 optionTypesCompatible 與 isViewBorrow 管。
					// （`k i64 = a + b` 與 `b i64 = s.byte(0)` 在這裡匯合到同一條
					// 15w45dqk：明文標註不是把 option 拉回 plain 的開關。）
					tt := declTypeOfRaw(view, s, s.Type.String())
					if !ty.IsOptionRaw(tt) && !ty.IsViewRaw(tt) {
						inferredType = up
					}
				} else if up := optionIndexCaptureType(s.Value, varTypes, funcTypes, selfType); up != "" {
					// `k i64 = ARR[i]`：safe-index 捕獲在 lowering 已合成 `?T`，
					// 明文標註不是把 option 拉回 plain 的開關，一樣交 15w45dqk 拒絕。
					// 目標已是 `?T` 時升格不改變任何語意（`k ?i64 = ARR[i]` 照舊合法）。
					tt := declTypeOfRaw(view, s, s.Type.String())
					if !ty.IsOptionRaw(tt) && !ty.IsViewRaw(tt) {
						inferredType = up
					}
				}
			}
			// 「已存在的 plain 變數」收到 option 右值 —— 一律是硬錯誤（2026-11-08 收緊）。
			//
			// 覆蓋三種同源形狀，全部走下方既有的 15w45dqk 判定（訊息／trace／severity
			// 沿用同一條管道）：
			//  1. 本行明文 plain 標註 + option 算術／option 呼叫 → 上面的
			//     upgradeOptionArithTargetType / optionResultOfCallTarget 分支；
			//  2. 標註寫在**前一行**（`x i64 = 0; x = a + b`）、結果參數重綁定
			//     （`f = () (r i64) { #{overflow=wrap} r = a + b }`）—— 右值本質仍是
			//     `?T`，只是 `#{overflow=...}` 註解讓 MIR 先前把它降成 plain（靜默丟掉
			//     err 分支）；
			//  3. `x = os.arg(i + 1)` 等可靜態判定回傳 option 的呼叫。
			//
			// 🔴 不再豁免「plain 宣告在別行」：那是 lowering 的 captureTargetAllowsOption
			// 以「已存在變數不改型別」否決 option 合成的結果，屬於**實作品面**的妥協，
			// 不是語言語意；使用者要求此形狀必須強制報錯，改用兩段式 match 或 `?=`。
			//
			// 邊界：目標本來就是 `?T`／`&T` 者由 optionTypesCompatible / isViewBorrow 管；
			// 新綁定（不在 varTypes）由 lowering 合成 `?T`，是合法列；純字面算術由
			// isPureLiteralArith 排除（comptime 折成 plain）；右值型別解析不出時
			// ovfOptionArithPayloadType 回 ""，向寬鬆方向失敗（寧可漏報，不可誤報）。
			if s.Name != nil {
				if existing, exists := varTypes[s.Name.Value]; exists && isConcreteType(existing) && !ty.IsOptionRaw(existing) && !ty.IsViewRaw(existing) {
					optRHS := optionResultOfCallTarget(s.Value, varTypes, selfType)
					// 純字面算術（comptime 常數）與非 option 呼叫都不升格：前者根本
					// 沒有 tag 可丟，硬報會讓 --fix=unwrap 造出非法的 `?=`。
					if optRHS == "" && !isPureLiteralArith(s.Value) {
						if p := ovfOptionArithPayloadType(s.Value, varTypes, selfType); p != "" {
							optRHS = "?" + p
						} else if idxOpt := optionIndexCaptureType(s.Value, varTypes, funcTypes, selfType); idxOpt != "" {
							optRHS = idxOpt
						}
					}
					// inferExprType 對 `p = p + 1` 只回 "i64"（它看不到 overflow option），
					// 故必須覆寫；已推出 ?T 者保留原值，讓既有判定直接開火。
					if optRHS != "" && !ty.IsOptionRaw(inferredType) {
						inferredType = optRHS
					}
				}
			}
			// `err` 是變體標記，不是真型別：match 的 `err ->` 臂會為隱式綁定 `it`
			// 合成一條 `let it t=err`。err 載荷是 `option { ..., err(e X) }`
			// 宣告的那個型別——歷史上是 str（統一佈局後標量 option 也真的存得下
			// 整條訊息），現在是 std 的結構化錯誤 err.err。
			// 把它正規化成該載荷型別，否則 `msg = it` 會誤報
			// 「cannot assign err value to str variable」(trace 15w45dqk)，
			// 而且首次指派時變數會被推斷成根本不存在的型別 "err"。
			if inferredType == "err" {
				inferredType = errVariantPayloadType
			}
			// 有符號整數相減溢位：未標註 #{overflow} 時預設回傳 option<int>
			// （溢出 err，永不 panic）；標註 wrap/clamp0 時回傳 int。
			// i128 因 %option 無法容納，維持回傳 i128（codegen 退化為回繞）。
			if inferredType != "" {
				if inf, ok := s.Value.(*parser.InfixExpression); ok && inf.Operator == "-" &&
					isSignedIntType(inferredType) && inferredType != "i128" {
					effMode := overflowModeFromSem(sem, s)
					if effMode == "" {
						effMode = overflowMode
					}
					// 預設有符號相減維持 plain int（2's 補數回繞）；option<int> 回傳路徑暫停用（codegen 已改為 plain sub）。

				}
			}
			if inferredType == "" {
				// Type inference failed. Check if the RHS is a LHS-inferred
				// builtin (with-len, with-cap, with-len-cap) whose result
				// type depends on the assignment LHS. Without an explicit
				// type annotation, the type cannot be determined and
				// defaults to []i64 (8 bytes/element), which is almost
				// never the intended type. Report an error so the user
				// adds a type annotation (e.g. `buf []byte = with-len(n)`).
				if fnName := isLHSInferredBuiltinCall(s.Value); fnName != "" {
					// Only report if the variable has no real type annotation
					// and no existing type from a prior declaration (e.g.
					// function parameter or output parameter).
					_, hasExistingType := varTypes[s.Name.Value]
					if !hasRealTypeAnnotation(s) && !hasExistingType {
						valPos := s.Value.Pos()
						results = append(results, ValidateResult{
							TraceID: "nnqq67ko",
							Line:    valPos.Line,
							Column:  valPos.Column,
							Message: i18n.T("nnqq67ko", "cannot infer type for '%s': %s() requires an explicit type annotation on the left side (e.g. `name []byte = %s(n)`)", s.Name.Value, fnName, fnName),
						})
					}
				}
			}
			// 首次賦值：無標註的 option 算術／option 呼叫／safe-index 右值在 lowering
			// 會就地合成 `?T`，但 inferExprType 只看得見 `T`（module 限定呼叫甚至
			// 直接回 ""，不做正向查表）。若此處記成 `T` 或乾脆不記，之後
			// `plain = k` 會被當成 plain→plain 放行 —— option 的 tag 被靜默丟掉
			// 卻不報錯。補上升格，讓既有的 15w45dqk 在取用點開火。
			//
			// 2026-11-20：升格本來夾在 `if inferredType != ""` 之內，於是
			// `c = fs.read-str(path)` 這種 inferExprType 回 "" 的綁定連型別都登不上，
			// 隨後的 `src = c` 完全看不見 option。改為只要「本行是新綁定」就升格，
			// 與「已存在 plain 變數」的升格（上方 10928 區塊）同源。
			if s.Name != nil {
				// 與顯式註解的 declare 判定（10843 行 st.BoundHere）保持一致：
				// 只看「目前幀」是否綁定過。用 Flat 的 exists 會把頂層同名
				// 誤當成既有綁定，導致函式內遮蔽變數的 option 升格被跳過。
				if !st.BoundHere(s.Name.Value) {
					if !ty.IsOptionRaw(inferredType) && !isPureLiteralArith(s.Value) {
						if optRHS := optionResultOfCallTarget(s.Value, varTypes, selfType); optRHS != "" {
							inferredType = optRHS
						} else if p := ovfOptionArithPayloadType(s.Value, varTypes, selfType); p != "" {
							inferredType = "?" + p
						} else if idxOpt := optionIndexCaptureType(s.Value, varTypes, funcTypes, selfType); idxOpt != "" {
							inferredType = idxOpt
						}
					}
				}
			}
			// Bare `ok(...)` / `err(...)` builds an option value; a non-option
			// target must reject it. This check sits OUTSIDE the
			// `inferredType != ""` gate below on purpose: the constructors are in
			// none of inferExprType's tables, so inferredType is "", and the whole
			// 15w45dqk block would be skipped. MIR would then write {tag, data}
			// into the plain slot -- `x i64 = ok(42)` yields 42 and
			// `x i64 = err('m', code.io)` yields the numeric code, silently.
			if s.Name != nil && s.Value != nil {
				if existingType, exists := varTypes[s.Name.Value]; exists &&
					(st.BoundHere(s.Name.Value) || st.AtTopFrame()) && plainScalarTarget(existingType) {
					if payload, isCtor := bareOptionCtorPayload(s.Value, varTypes, funcTypes, selfType); isCtor {
						valPos := s.Value.Pos()
						msg := fmt.Sprintf("cannot assign ?%s value to %s variable '%s'", payload, existingType, s.Name.Value)
						msg += optionUnwrapAssignHint("?" + payload)
						results = append(results, ValidateResult{
							TraceID: "15w45dqk",
							Line:    valPos.Line,
							Column:  valPos.Column,
							Message: msg,
						})
					}
				}
			}
			if inferredType != "" {
				// 「已宣告」看目前幀：外層（頂層）同名不算，函式內 let 可遮蔽。
				// 用 Flat 的 exists 會把頂層 `b = g[..]` 當成函式內 `b = a` 的
				// 再指派，誤報 15w45dqk；與顯式註解的 BoundHere 判定一致。
				// 但頂層本身沒有外層（AtTopFrame），那裡的同名就是再指派，
				// 必須照常開火，否則頂層重新賦值完全逃過檢查。
				if existingType, exists := varTypes[s.Name.Value]; exists && (st.BoundHere(s.Name.Value) || st.AtTopFrame()) {
					// 變數已有型別，檢查是否相容
					// 集合字面量 (ArrayLiteral/SliceLiteral) 可初始化陣列變數，跳過型別不匹配檢查
					_, isSlice := s.Value.(*parser.SliceLiteral)
					_, isArrayLit := s.Value.(*parser.ArrayLiteral)
					isArrayAssign := (isSlice || isArrayLit) && ty.IsContainerRaw(existingType)
					// Per-element type checking for array/slice literals:
					// Instead of only skipping the overall type check, verify each
					// element is compatible with the declared element type.
					if isArrayAssign {
						elemType := extractArrayElemType(existingType)
						if elemType != "" {
							var elements []parser.Expression
							if isSlice {
								elements = s.Value.(*parser.SliceLiteral).Elements
							} else {
								elements = s.Value.(*parser.ArrayLiteral).Elements
							}
							for _, elem := range elements {
								elemInferred := inferExprType(elem, varTypes, funcTypes, selfType)
								if elemInferred != "" && elemInferred != elemType &&
									!isArgTypeCompatible(elemType, elemInferred, elem) &&
									!valuePromotesToOption(elemType, elemInferred) {
									results = append(results, ValidateResult{
										TraceID: "os0j8ix4",
										Line:    s.Token.Line,
										Column:  s.Token.Column,
										Message: i18n.T("os0j8ix4", "cannot assign %s value to %s element in array '%s'", elemInferred, elemType, s.Name.Value),
										Fixes:   narrowingFixes(elemInferred, elemType),
									})
								}
							}
						}
					}
					// Option 建構子：err(x) / ok(x) / nil 可指派給 ?T 變數
					// 注意：val(x) 已廢棄作為構造器，應改用 ok(x)；隱式賦值請用 val = n
					isOptionCtor := false
					if _, isNil := s.Value.(*parser.NilLiteral); isNil {
						if ty.IsOptionRaw(existingType) {
							isOptionCtor = true
						}
					}
					if call, ok := s.Value.(*parser.CallExpression); ok {
						if cid, ok2 := call.Function.(*parser.Identifier); ok2 {
							if cid.Value == "err" || cid.Value == "ok" {
								if ty.IsOptionRaw(existingType) {
									isOptionCtor = true
								}
							}
							if cid.Value == "val" {
								// val(x) 作為構造器已廢棄：應改用 ok(x) 或隱式賦值 val = n
								callPos := call.Pos()
								results = append(results, ValidateResult{
									TraceID: "f0p0dfha",
									Line:    callPos.Line,
									Column:  callPos.Column,
									Message: i18n.T("f0p0dfha", "val() constructor is deprecated; use ok(x) for explicit construction or `name = expr` for implicit assignment"),
								})
								isOptionCtor = true
							}
						}
					}
					// 隱式值賦值：val = n 可直接賦值給 ?T 變數（tag 自動設為 0）
					if ty.IsOptionRaw(existingType) && !isOptionCtor {
						// 檢查推斷型別是否與 Option 內部型別相符
						innerType := existingType[1:]
						if inferredType == innerType || isArgTypeCompatible(innerType, inferredType, s.Value) {
							isOptionCtor = true
						} else if _, _, ok1 := intTypeRange(innerType); ok1 {
							if _, _, ok2 := intTypeRange(inferredType); ok2 {
								// 整數型別之間的隱式賦值給 Option 變數允許窄化：
								// generator 在 copyToData 中將所有整數存為 i64（8 位元組），
								// 不區分 i8/u8/i16 等寬度；窄化安全性由程式碼邏輯（如範圍檢查）保證。
								isOptionCtor = true
							}
						}
					}
					// 自訂 struct 名（如 `node`）不在 isConcreteType 的內建/別名表裡，
					// 但 `?node → node` 仍是明確的隱式解包，必須同樣被 15w45dqk 拒絕。
					// optionImplicitUnwrapRejected 自身已精確判定「值是 option、目標
					// 是 plain」，可獨立作為放行條件，不必等 isConcreteType 認得該型別。
					// 泛型模板裡「來源或目標型別含型別參數」時，特化前無法判定相容性
					// （`(v t) (k i64) { k = v + v }` 是合法的：t 可能就是 i64）。
					// 向寬鬆方向失敗，交給特化後的 `__` 實例處理。
					if inferredType != "" && !typeMentionsGenericParam(inferredType) && !typeMentionsGenericParam(existingType) &&
						!typeNamesEquivalent(inferredType, existingType) &&
						(isConcreteType(existingType) || optionUnwrapRejectedBeyondConcrete(existingType, inferredType, s.Value)) &&
						!isArrayAssign && !isOptionCtor &&
						// 隱式解包禁令：isArgTypeCompatible 的 `?T → T` 豁免會把這類賦值
						// 放行，故此處把它強制翻回「不相容」（見 optionImplicitUnwrapRejected）。
						(!isArgTypeCompatible(existingType, inferredType, s.Value) || optionImplicitUnwrapRejected(existingType, inferredType)) &&
						!optionTypesCompatible(inferredType, existingType) &&
						!isViewBorrow(existingType, inferredType) &&
						// 整數值（i64/byte/u*/i*）指派給 char 變數：char 即 Unicode 碼點，按值放行
						!intToCharAssignOK(existingType, inferredType) &&
						// 整數字面量指派給已宣告型別的變數：常數轉換（如 -1 → byte == 255），不報窄化
						!isIntLiteralNarrowingToDeclared(s.Value, existingType) &&
						// 值 match 臂裡的整數字面量同理：`res u8 = arr[i]: { ok -> it  -> 0 }`
						// 的 `-> 0` 是常數轉換，不是執行期 i64→u8 窄化。
						!isMatchArmLiteralToDeclared(s.Value, existingType, varTypes, funcTypes, selfType) &&
						// 浮點字面量指派給 f32/f64 變數：常量轉換（如 `v f32 = 4.0`），不視為執行期 f64→f32 丢精度
						!isFloatLiteralToDeclared(s.Value, existingType) &&
						// 目標型別已寫明且存在約定型別轉換方法（`i64.to-i32`、使用者自訂的
						// `u16.to-i64` …）⇒ 轉換是使用者顯式要求的，放行窄化。
						// 只有本判定點放行：實參 / 欄位·索引賦值 / 多返回值賦值不查，
						// 因為 MIR 不會在那些位置插入轉換（見 mir.intConvCallee）。
						(IntConvMethodName(inferredType, existingType, funcNames) == "" ||
							optionImplicitUnwrapRejected(existingType, inferredType)) {
						valPos := s.Value.Pos()
						msg := fmt.Sprintf("cannot assign %s value to %s variable '%s'", inferredType, existingType, s.Name.Value)
						if optionImplicitUnwrapRejected(existingType, inferredType) {
							msg += optionUnwrapAssignHint(inferredType)
						}
						results = append(results, ValidateResult{
							TraceID: "15w45dqk",
							Line:    valPos.Line,
							Column:  valPos.Column,
							Message: msg,
							Fixes:   narrowingFixes(inferredType, existingType),
						})
					}
					// B4: char 是 Unicode 碼點，合法視窗為 [0, 0x10FFFF]。
					// intToCharAssignOK 放行「整數值 → char」是針對執行期值；
					// 但寫死超出範圍的字面量（如 1114112）必須單獨拒絕。
					if existingType == "char" && charLiteralOutOfRange(s.Value) {
						valPos := s.Value.Pos()
						results = append(results, ValidateResult{
							TraceID: "crange01",
							Line:    valPos.Line,
							Column:  valPos.Column,
							Message: i18n.T("crange01", "cannot assign integer literal to char variable '%s': value out of Unicode code point range (0..0x10FFFF)", s.Name.Value),
						})
					}
				} else {
					// 首次賦值，記錄推斷型別（option 來源的升格見上方）。
					st.Bind(s.Name.Value, inferredType)
				}
			}
		}

	case *parser.ExpressionStatement:
		// Reject bare expression statements with no effect (e.g. `print 'hi'`
		// parses as the bare identifier `print` then the bare literal `'hi'`).
		// A bare expression that is the LAST statement of its block is the
		// block's value (e.g. `r = if 1 { 'hello' }`), so it is allowed.
		if !isBlockValue {
			if res := checkBareExprStatement(s.Expression, funcNames); res != nil {
				results = append(results, *res)
				break
			}
		}
		// val(x) 作為構造器已廢棄：檢查語句表達式中的 val() 呼叫
		if call, ok := s.Expression.(*parser.CallExpression); ok {
			if cid, ok2 := call.Function.(*parser.Identifier); ok2 && cid.Value == "val" {
				callPos := call.Pos()
				results = append(results, ValidateResult{
					TraceID: "7c5fbvp4",
					Line:    callPos.Line,
					Column:  callPos.Column,
					Message: i18n.T("7c5fbvp4", "val() constructor is deprecated; use ok(x) for explicit construction or `name = expr` for implicit assignment"),
				})
			}
		}
		// 處理 if 表示式
		if ifExpr, ok := s.Expression.(*parser.IfExpression); ok {
			// 注意：不在 if 條件中檢查 val() 構造器。
			// match 脫糖後 if 條件可能含 `matched == val(v)`，此處 val 可能是
			// 用戶自定義枚舉的 variant，不能簡單當作廢棄的 Option 構造器報錯。
			if ifExpr.Consequence != nil {
				for i, bStmt := range ifExpr.Consequence.Statements {
					errs := validateStmtTypesIn(bStmt, funcNames, funcTypes, selfType, st, i == len(ifExpr.Consequence.Statements)-1, sem, overflowMode, view)
					results = append(results, errs...)
				}
			}
			if ifExpr.Alternative != nil {
				for i, bStmt := range ifExpr.Alternative.Statements {
					errs := validateStmtTypesIn(bStmt, funcNames, funcTypes, selfType, st, i == len(ifExpr.Alternative.Statements)-1, sem, overflowMode, view)
					results = append(results, errs...)
				}
			}
			break
		}
		// S1：糖形態 match 是 SurfaceMatch；逐臂體做型別校驗（臂條件不檢查 val() 構造器，同 if 分支）。
		if sm, ok := s.Expression.(*parser.SurfaceMatch); ok {
			mt := ""
			if id, ok := sm.Matched.(*parser.Identifier); ok {
				mt = varTypes[id.Value]
			}
			// D9 place-match：subject 是索引／欄位時，臂內的 `it = v` 是對
			// plain 槽位的寫回（parser/lowering.go rewriteItPlaceWritesStmts）。
			// v 若本質是 option 算術（D6：+ - * / % 的結果恆 ?T，
			// #{overflow=wrap} 只改溢位取值、不改結果型別），寫回只取 payload，
			// 溢位 err 被靜默丟掉：實測 `it = a + 1`（a = i64::MAX，無注解）
			// 得到 2's 補數回繞而非 err。要求作者改用 `a[i] ?= v` + 塊 match
			// 顯式消費 option。
			switch sm.Matched.(type) {
			case *parser.IndexExpression, *parser.DotExpression:
				for _, arm := range sm.Arms {
					if arm.Body == nil {
						continue
					}
					for _, bStmt := range arm.Body.Statements {
						let, ok := bStmt.(*parser.LetStatement)
						if !ok || let.Name == nil || let.Name.Value != "it" ||
							let.Value == nil || isPureLiteralArith(let.Value) {
							continue
						}
						if p, bad := placeWriteMayDropOverflow(let.Value, varTypes, selfType); bad {
							pos := let.Value.Pos()
							results = append(results, ValidateResult{
								TraceID: "itovf9a1",
								Line:    pos.Line,
								Column:  pos.Column,
								Message: fmt.Sprintf("place-match write `it = ...` discards the overflow err of ?%s; use `a[i] ?= <expr>` inside a block match to handle it explicitly", p) + optionUnwrapAssignHint("?"+p),
							})
						}
					}
				}
			}
			for _, arm := range sm.Arms {
				for _, b := range matchArmBindings(sm, &arm, mt) {
					if b.Name != "" {
						st.Bind(b.Name, b.Type)
					}
				}
				if arm.Body != nil {
					for i, bStmt := range arm.Body.Statements {
						errs := validateStmtTypesIn(bStmt, funcNames, funcTypes, selfType, st, i == len(arm.Body.Statements)-1, sem, overflowMode, view)
						results = append(results, errs...)
					}
				}
			}
			break
		}
		if assign, ok := s.Expression.(*parser.AssignExpression); ok {
			// 唯讀容器欄位寫入：`X.len = n` / `X.cap = n` / `X.len-bytes = n`。
			//
			// ⚠️ 實際契約（2026-09-21 實測確認，別再照舊註解去「補洞」）：
			//   - **純變數**容器（`s = 'abc'; s.len = 2`）→ **拒絕**。由 transpiler 那層
			//     的表（arraySizes / sliceSizes / stringSizes）攔下，錯誤訊息
			//     "cannot modify read-only field 'len' of string 's'"。
			//   - **結構體欄位**容器（`b.s.len = 3`，含巢狀 `b.arr[1].len = 2`）
			//     → **放行，而且是刻意支援的功能**：寫入時若 data == null 會先分配
			//     緩衝區（codegen 的 ensureContainerStorageForLen），所以「從零值增長」
			//     是合法的，`tests/len-assign-grow.no` 五個案例全靠這個行為。
			//     早年 `p.nodes[i].str-val.len = 1` 對 null 做 GEP + store 會 SIGSEGV，
			//     那個洞已經由上面的分配邏輯補掉（不是靠拒絕）。
			//
			// 結論：這裡**不要**接 checkReadOnlyLenAssign —— 那會把欄位寫入也擋掉，
			// 直接打破 len-assign-grow.no。該函式刻意保持不被呼叫。
			if ident, ok := assign.Left.(*parser.Identifier); ok {
				// 檢查是否對函式名稱賦值
				if funcNames[ident.Value] {
					results = append(results, ValidateResult{
						TraceID: "2ls7kxqp",
						Line:    ident.Token.Line,
						Column:  ident.Token.Column,
						Message: i18n.T("2ls7kxqp", "cannot reassign function name '%s'", ident.Value),
					})
				}
				// 檢查 nil 賦值到非可空變數
				isNilAssign := false
				if _, isNil := assign.Value.(*parser.NilLiteral); isNil {
					isNilAssign = true
					if existingType, exists := varTypes[ident.Value]; exists {
						if !ty.IsOptionRaw(existingType) {
							results = append(results, ValidateResult{
								TraceID: "b6fjj9ka",
								Line:    ident.Token.Line,
								Column:  ident.Token.Column,
								Message: i18n.T("b6fjj9ka", "cannot assign nil to non-option variable '%s'", ident.Value),
							})
						}
					}
				}
				// 型別不匹配檢查
				if !isNilAssign {
					if existingType, exists := varTypes[ident.Value]; exists {
						valType := inferExprType(assign.Value, varTypes, funcTypes, selfType)
						// Same rule as the LetStatement case above: a bare
						// `ok(...)` / `err(...)` builds an option, and a plain
						// target must reject it. Kept outside the `valType != ""`
						// gate because constructors infer to "".
						if plainScalarTarget(existingType) {
							if payload, isCtor := bareOptionCtorPayload(assign.Value, varTypes, funcTypes, selfType); isCtor {
								valPos := assign.Value.Pos()
								msg := fmt.Sprintf("cannot assign ?%s value to %s variable '%s'", payload, existingType, ident.Value)
								msg += optionUnwrapAssignHint("?" + payload)
								results = append(results, ValidateResult{
									TraceID: "15w45dqk",
									Line:    valPos.Line,
									Column:  valPos.Column,
									Message: msg,
								})
							}
						}
						// D1 嚴格模式的升格點只在 LetStatement 那邊（同一行明文標註）。
						// 這邊刻意不再呼叫 upgradeOptionArithTargetType：ExpressionStatement
						// 的 AssignExpression 只由 parser/expr.go 為 `a.b = v` / `a[i] = v`
						// 產生（裸識別符 `x = v` 一律解析成 LetStatement），LHS 永遠不是
						// Identifier，上面 `assign.Left.(*parser.Identifier)` 的分支理論上
						// 走不到；既有的 lowering desugar 產物（UnwrapAssignStatement 的
						// ok 臂、#{index-out} 的 match 臂）右值也都是 `it`／字面量，不是
						// option 算術。留下來只會是一條永不執行、卻會在未來 parser 改動時
						// 誤開火的死規則。
						//
						// place-match 臂內 `it = <option 算術>` 的門禁在 SurfaceMatch
						// 分支（itovf9a1），那裡才看得見使用者寫的糖形態。
						//
						// 有符號整數相減溢位：未標註時預設回傳 option<int>。
						subDefaultOpt := false
						if valType != "" {
							if inf, ok := assign.Value.(*parser.InfixExpression); ok && inf.Operator == "-" &&
								isSignedIntType(valType) && valType != "i128" {
								effMode := overflowModeFromSem(sem, s)
								if effMode == "" {
									effMode = overflowMode
								}
								// 預設有符號相減維持 plain int（2's 補數回繞）；option<int> 回傳路徑暫停用。

							}
						}
						// Option 建構子：err(x) / ok(x) 可指派給任何 ?T 變數
						// 注意：val(x) 已廢棄作為構造器，應改用 ok(x)
						isOptionCtor := false
						if call, ok := assign.Value.(*parser.CallExpression); ok {
							if cid, ok2 := call.Function.(*parser.Identifier); ok2 {
								if cid.Value == "err" || cid.Value == "ok" {
									if ty.IsOptionRaw(existingType) {
										isOptionCtor = true
									}
								}
								if cid.Value == "val" {
									callPos := call.Pos()
									results = append(results, ValidateResult{
										TraceID: "96o13ee6",
										Line:    callPos.Line,
										Column:  callPos.Column,
										Message: i18n.T("96o13ee6", "val() constructor is deprecated; use ok(x) for explicit construction or `name = expr` for implicit assignment"),
									})
									isOptionCtor = true
								}
							}
						}
						// 泛型模板：型別參數參與時無法在特化前判定（同 LetStatement 口徑）。
						if valType != "" && !typeMentionsGenericParam(valType) && !typeMentionsGenericParam(existingType) &&
							!typeNamesEquivalent(valType, existingType) && isConcreteType(existingType) && !isOptionCtor &&
							// 隱式解包禁令：覆寫 isArgTypeCompatible 的 `?T → T` 豁免。
							(!isArgTypeCompatible(existingType, valType, assign.Value) || optionImplicitUnwrapRejected(existingType, valType)) &&
							!optionTypesCompatible(valType, existingType) &&
							// 整數字面量指派給已宣告型別的變數：常數轉換（如 -1 → byte == 255），不報窄化
							!isIntLiteralNarrowingToDeclared(assign.Value, existingType) &&
							// 值 match 臂裡的整數字面量同理（與 LetStatement 路徑同口徑）。
							!isMatchArmLiteralToDeclared(assign.Value, existingType, varTypes, funcTypes, selfType) {
							// Check if this is an array/slice literal assignment to a typed array variable
							_, isSlice := assign.Value.(*parser.SliceLiteral)
							_, isArrayLit := assign.Value.(*parser.ArrayLiteral)
							isArrayAssign := (isSlice || isArrayLit) && ty.IsContainerRaw(existingType)
							if isArrayAssign {
								elemType := extractArrayElemType(existingType)
								if elemType != "" {
									var elements []parser.Expression
									if isSlice {
										elements = assign.Value.(*parser.SliceLiteral).Elements
									} else {
										elements = assign.Value.(*parser.ArrayLiteral).Elements
									}
									for _, elem := range elements {
										elemInferred := inferExprType(elem, varTypes, funcTypes, selfType)
										if elemInferred != "" && elemInferred != elemType &&
											!isArgTypeCompatible(elemType, elemInferred, elem) {
											results = append(results, ValidateResult{
												TraceID: "3b9bxfnt",
												Line:    assign.Token.Line,
												Column:  assign.Token.Column,
												Message: i18n.T("3b9bxfnt", "cannot assign %s value to %s element in array '%s'", elemInferred, elemType, ident.Value),
												Fixes:   narrowingFixes(elemInferred, elemType),
											})
										}
									}
								}
							} else {
								msg := fmt.Sprintf("cannot assign %s value to %s variable '%s'", valType, existingType, ident.Value)
								if subDefaultOpt && !ty.IsOptionRaw(existingType) {
									msg = fmt.Sprintf("signed subtraction may overflow: result is option<%s> but '%s' is declared %s. Add `#{overflow=wrap}` or `#{overflow=clamp0}` (e.g. above this statement), or declare '%s' as ?%s", ty.StripOptionRaw(valType), ident.Value, existingType, ident.Value, ty.StripOptionRaw(valType))
								} else if optionImplicitUnwrapRejected(existingType, valType) {
									msg += optionUnwrapAssignHint(valType)
								}
								results = append(results, ValidateResult{
									TraceID: "1mf3x79l",
									Line:    assign.Token.Line,
									Column:  assign.Token.Column,
									Message: msg,
									Fixes:   narrowingFixes(valType, existingType),
								})
							}
						}
					} else if !exists {
						// 首次賦值，記錄推斷型別
						valType := inferExprType(assign.Value, varTypes, funcTypes, selfType)
						// 有符號整數相減溢位：未標註時預設回傳 option<int>。
						if valType != "" {
							if inf, ok := assign.Value.(*parser.InfixExpression); ok && inf.Operator == "-" &&
								isSignedIntType(valType) && valType != "i128" {
								effMode := overflowModeFromSem(sem, s)
								if effMode == "" {
									effMode = overflowMode
								}
								// 預設有符號相減維持 plain int（2's 補數回繞）；option<int> 回傳路徑暫停用。

							}
						}
						if valType != "" {
							st.Bind(ident.Value, valType)
						}
					}
				}
			} else {
				// 欄位 LHS（`b.n = b.n + 1`）：AssignExpression 過去只對
				// Identifier LHS 做型別比對，這裡是 option→plain 門禁最後一塊
				// 空白。option 右值直接寫進 plain 欄位，tag（nil / err）同樣被
				// 靜默丟掉，與 LetStatement 的「已存在 plain 變數」完全同源，
				// 必須報 15w45dqk（使用者 2026-11-09 點名）。
				//
				// 🔴 刻意不含 *IndexExpression：emitIndexStore 的 optionPayloadOf
				// 是 codegen 既有設計（`px [4]byte; v ?i64 = 200; px[0] = v`，
				// 見 build/option_store_scalar_test.go），索引寫入另由
				// nolang-index-write 管。把它一併拒絕會推翻既有語意。
				if _, isField := assign.Left.(*parser.DotExpression); isField {
					targetType := inferExprType(assign.Left, varTypes, funcTypes, selfType)
					if targetType == "" {
						// 單檔 vet 下 funcTypes 為空、std 尚未合併，struct 欄位
						// 型別常常推不出來 ⇒ 過去整條 D1 被靜默跳過。補查兩張
						// 內嵌欄位表（本 program + std），仍推不出才放行。
						targetType = inferFieldTargetTypeFromTables(assign.Left, varTypes, selfType)
					}
					// 型別推不出、目標本來就是 ?T / 借用 ⇒ 向寬鬆方向放行，
					// 不猜、不誤報（與 10116 的邊界同口徑）。
					if targetType != "" && isConcreteType(targetType) &&
						!ty.IsOptionRaw(targetType) && !ty.IsViewRaw(targetType) {
						valType := inferExprType(assign.Value, varTypes, funcTypes, selfType)
						// A bare ok(...)/err(...) infers to "", so the
						// optionImplicitUnwrapRejected gate below would skip it and
						// `p.x = ok(5)` would store the payload with the tag dropped.
						// Promote the constructor to ?T and let the existing gate fire.
						if !ty.IsOptionRaw(valType) {
							if payload, isCtor := bareOptionCtorPayload(assign.Value, varTypes, funcTypes, selfType); isCtor {
								valType = "?" + payload
							}
						}
						// inferExprType 只看得見 T，看不到 overflow option 算術／
						// option 呼叫合成的 tag；補上升格讓既有判定開火。
						// 呼叫結果一律問單一 resolver（不再各自拼 std 鍵），
						// 與 3604icnf 的實參判定同源。
						if !ty.IsOptionRaw(valType) && !isPureLiteralArith(assign.Value) {
							if optRHS := bareOptionArgType(assign.Value, nil, varTypes, nil, selfType, targetType); optRHS != "" {
								valType = optRHS
							} else if p := ovfOptionArithPayloadType(assign.Value, varTypes, selfType); p != "" {
								valType = "?" + p
							}
						}
						// 泛型模板：型別參數參與時無法判定（同識別符賦值口徑）。
						if valType != "" && !typeMentionsGenericParam(valType) && !typeMentionsGenericParam(targetType) && optionImplicitUnwrapRejected(targetType, valType) {
							valPos := assign.Value.Pos()
							msg := fmt.Sprintf("cannot assign %s value to %s field target", valType, targetType)
							msg += optionUnwrapAssignHint(valType)
							results = append(results, ValidateResult{
								TraceID: "15w45dqk",
								Line:    valPos.Line,
								Column:  valPos.Column,
								Message: msg,
							})
						}
					}
				}
			}
		}

	case *parser.ForStatement:
		// 迴圈迭代變數必須進作用域表：`i <- [a..b]` 的 i 沒有 LetStatement，
		// 下方 D6/D1 統一 option 規則（ovfOptionArithOperandType → varTypes）
		// 查不到它 ⇒ 涉及迴圈變數的整數算術整體逃出規則：帶
		// `#{overflow=...}` 的 plain 綁定靜默失去溢出保護，且頂層的
		// `k = sum + i` + `k: { ok -> it -> 0 }` 會因 k 被推成 plain 而靜默走
		// fallback 臂（實測累加恆為 0 而非 10 —— 靜默錯誤值）。型別口徑與
		// checkPrintFormatInStmt 的 ForStatement 分支及 parser 的 iterVarType
		// 一致：range → i64、字串 → char；切片 / 通道來源保守不登記（維持
		// 既有行為，寧可漏報不可誤報）。
		//
		// 綁定以「記錄舊值 + 走訪後還原」實現，**不 Push 新幀**：函式幀的
		// BoundHere 語意（結果參數等「本幀已宣告」判定）依賴迴圈體與函式共用
		// 同一幀的既有行為，Push 會讓深層巢狀的 `val = err(...)` 之類賦值走進
		// 不同的判定分支（src/std/str.no 實測 15w45dqk 誤報）。同名順序復用
		// （先 `i <- [0..3)` 再 `i <- c`）也因此自然正確：第二個迴圈按自己的
		// 迭代型別覆寫，走訪完還原舊值。
		bindLoop := s.IterRange != nil && s.IterRange.Variable != "" && s.IterRange.Variable != "_" &&
			(s.IterRange.RangeStr != "" || s.IterRange.Range != nil)
		loopVar := ""
		prevType := ""
		hadPrev := false
		if bindLoop {
			loopVar = s.IterRange.Variable
			// 舊值必須在 Bind **之前**捕獲：走訪完 Body 後 flat 裡已是本次的
			// 綁定，那時再 Resolve 只會取到自己的值、把綁定永久泄漏到後續
			// 語句（實測 _rsa-bn-div-mod 的 `i` 泄漏後，564 行
			// `i = bits - 1` 的 plain 目標 Suddenly 可知，D1 誤報）。
			prevType, hadPrev = st.Resolve(loopVar)
			if s.IterRange.RangeStr != "" {
				st.Bind(loopVar, "char")
			} else {
				st.Bind(loopVar, "i64")
			}
		}
		if s.Body != nil {
			for i, bStmt := range s.Body.Statements {
				errs := validateStmtTypesIn(bStmt, funcNames, funcTypes, selfType, st, i == len(s.Body.Statements)-1, sem, overflowMode, view)
				results = append(results, errs...)
			}
		}
		if bindLoop {
			if hadPrev {
				st.Bind(loopVar, prevType)
			} else {
				st.Unbind(loopVar)
			}
		}

	case *parser.BlockStatement:
		for i, bStmt := range s.Statements {
			errs := validateStmtTypesIn(bStmt, funcNames, funcTypes, selfType, st, i == len(s.Statements)-1, sem, overflowMode, view)
			results = append(results, errs...)
		}

	case *parser.BlockMatchStatement:
		// `{ body }: { arms }`：合成 subject 是 `?i64`（見 parser/block_match.go
		// 的 `let __bm_N ?i64 = nil`）。先登記型別，臂綁定才知道 err 臂的 `it`
		// 是 err 載荷、catch-all 臂是 ?i64；展開後的 CPS 節點不經 checker，
		// 這裡是唯一替合成 subject 建立靜態型別的地方。
		if s.Subject != "" {
			st.Bind(s.Subject, blockMatchSubjectType)
		}
		// 主體是純陳述、沒有 block-tail value（使用者定案 2），所以每條都
		// 以 isBlockValue=false 走訪。展開後這些陳述與臂體共用同一函式作用域，
		// 不另開 scope，故直接沿用 varTypes。
		if s.Body != nil {
			for _, bStmt := range s.Body.Statements {
				errs := validateStmtTypesIn(bStmt, funcNames, funcTypes, selfType, st, false, sem, overflowMode, view)
				results = append(results, errs...)
			}
		}
		// 臂體：用「帶主體」的淺拷貝跑標準 SurfaceMatch 綁定 / 型別檢查，
		// 與上面 ExpressionStatement 的 SurfaceMatch 分支同口徑（不檢查臂
		// 條件裡的 val() 構造器）。原糖 Match 保持 Matched == nil 給 no fmt。
		if sm := blockMatchSubjectMatch(s); sm != nil {
			mt := varTypes[s.Subject]
			savedIt, hadIt := varTypes["it"]
			for i := range sm.Arms {
				arm := &sm.Arms[i]
				for _, b := range matchArmBindings(sm, arm, mt) {
					if b.Name != "" {
						st.Bind(b.Name, b.Type)
					}
				}
				if arm.Body != nil {
					for j, bStmt := range arm.Body.Statements {
						errs := validateStmtTypesIn(bStmt, funcNames, funcTypes, selfType, st, j == len(arm.Body.Statements)-1, sem, overflowMode, view)
						results = append(results, errs...)
					}
				}
			}
			// flat varTypes 的 `it` 會被 catch-all 臂寫成 ?i64 並一路洩漏到
			// 同函式後面的陳述（見 checker/sugar_walk.go 的註解）。塊 match
			// 不該把合成 subject 的型別外洩，用完還原。
			if hadIt {
				st.Bind("it", savedIt)
			} else {
				st.Unbind("it")
			}
		}

	case *parser.MultiAssignStatement:
		// Type-check multi-return assignment: fields[n], pos = parse-field(s, pos)
		// For each Identifier target, infer the type from the call's return types
		// and check compatibility with any existing type.
		if s.Value != nil {
			// Determine the return types of the call expression
			var returnTypes []string
			if callExpr, ok := s.Value.(*parser.CallExpression); ok {
				fnName := ""
				if ident, ok := callExpr.Function.(*parser.Identifier); ok {
					fnName = ident.Value
				} else if dot, ok := callExpr.Function.(*parser.DotExpression); ok {
					fnName = dot.Property
					// Try full method name (e.g., str.to-upper)
					if recv, ok := dot.Receiver.(*parser.Identifier); ok {
						fnName = recv.Value + "." + fnName
					}
				}
				if fnName != "" {
					// Look up function return types from funcTypes (only first return type is stored)
					// For multi-return, we need to look at the program's function definitions.
					// Since funcTypes only stores the first return type, we infer each target
					// from the call's return type signature.
					if rt, ok := funcTypes[fnName]; ok && len(s.Targets) == 1 {
						returnTypes = []string{rt}
					}
				}
			}
			// For each target, check type compatibility
			for i, target := range s.Targets {
				if ident, ok := target.(*parser.Identifier); ok {
					// Only check if we know the return type for this position
					if i < len(returnTypes) {
						inferredType := returnTypes[i]
						if existingType, exists := varTypes[ident.Value]; exists {
							if inferredType != "" && existingType != "" &&
								inferredType != existingType &&
								isConcreteType(existingType) &&
								// 隱式解包禁令：覆寫 isArgTypeCompatible 的 `?T → T` 豁免。
								(!isArgTypeCompatible(existingType, inferredType, nil) || optionImplicitUnwrapRejected(existingType, inferredType)) {
								msg := fmt.Sprintf("cannot assign %s value to %s variable '%s'", inferredType, existingType, ident.Value)
								if optionImplicitUnwrapRejected(existingType, inferredType) {
									msg += optionUnwrapAssignHint(inferredType)
								}
								results = append(results, ValidateResult{
									TraceID: "35gh0yw4",
									Line:    s.Token.Line,
									Column:  s.Token.Column,
									Message: msg,
								})
							}
						} else {
							// First assignment: record the inferred type
							if inferredType != "" {
								st.Bind(ident.Value, inferredType)
							}
						}
					}
				}
				// IndexExpression targets (e.g., fields[n]) are assignments to
				// existing array elements — no new variable definition or type check needed.
			}
		}

	}

	return results
}
func moduleShortName(path string) string {
	if idx := strings.LastIndex(path, "/"); idx >= 0 {
		return path[idx+1:]
	}
	return path
}

var (
	// Cache for CollectStdModuleSignatures: parsing all std modules is
	// expensive (~0.5s). VetFile is called once per .no file, so without
	// caching a full std vet spends ~95% of its time re-parsing modules.
	stdSigsOnce sync.Once
	// Merged std signature tables: each entry carries both PARAMETER and RESULT
	// types, keyed exactly like the old result-only tables
	// (func: "module.fn" / bare "fn"; method: "module.struct.method").
	stdSigsCache       map[string]StdSigEntry // 模塊函數簽名（鍵：module.fn 或裸名 fn）
	stdMethodSigsCache map[string]StdSigEntry // 結構體方法簽名（鍵：module.struct.method）
	// Derived RESULT-only maps returned by the public accessors so the
	// results consumers (parser/lsp/transpiler) need no change; the entry
	// tables above stay the single source of truth for both params and results.
	stdFuncResultsCache   map[string][]string
	stdMethodResultsCache map[string][]string
	stdFieldsCache        map[string]map[string]string
	stdAliasesCache       map[string]string   // 單具體型別別名快取（如 "fd" → "i64"）
	stdStructModCache     map[string]string   // struct name → module short name（如 "conn" → "tls"）
	stdEnumVariantsCache  map[string][]string // enum type name → variant names (如 "file-mode" → ["read","write","append","read-write"])
	// stdProgramsCache 緩存 CollectStdModuleSignatures PASS1 已解析的 std 模組
	// Program，按「內容哈希」(cache.ContentKey) 索引。no vet src/std 的第二遍
	// 可直接復用，跳過磁盤文件的重新 parse；內容與 embed 不一致時自然不命中，
	// 安全回退到正常 parse。僅在 NOLANG_REUSE_STD_AST 開關開啟時由 build 端查詢。
	stdProgramsCache map[string]*parser.Program
)

// stdHirCache caches the immutable HIR arena of each std module, keyed by
// content hash. Signature collection (collectStdSigsFromFS PASS 1) and export
// collection (parseModuleExportsFromSource) both route through it, so a module
// is parsed and lowered to HIR exactly once per process instead of being
// re-parsed on every build. It is the HIR twin of stdProgramsCache (which keeps
// the AST); see the HIR migration plan (stage 2: signature/export extraction
// consumes HIR, AST path retained as the proven oracle + equivalence oracle).
var (
	stdHirCacheMu sync.Mutex
	stdHirCache   map[string]*hir.Package
)

func stdHirStore(ck string, pkg *hir.Package) {
	stdHirCacheMu.Lock()
	if stdHirCache == nil {
		stdHirCache = make(map[string]*hir.Package)
	}
	stdHirCache[ck] = pkg
	stdHirCacheMu.Unlock()
}

// stdHirForSource parses and lowers source into its HIR arena, caching the
// result by content hash. A nil return means the source failed to parse.
func stdHirForSource(source []byte) *hir.Package {
	ck := cache.ContentKey(string(source))
	stdHirCacheMu.Lock()
	if p, ok := stdHirCache[ck]; ok {
		stdHirCacheMu.Unlock()
		return p
	}
	stdHirCacheMu.Unlock()

	l := lexer.New(string(source))
	p := parser.New(l)
	prog := p.ParseProgram()
	if len(p.Errors()) > 0 {
		return nil
	}
	// 移除標準庫內建樁函式（#{buildin=...}）：其真實實作位於 Go runtime，
	// 不應作為模組匯出符號（否則會改變內建解析路徑）。
	kept := prog.Statements[:0]
	for _, stmt := range prog.Statements {
		if fd, ok := stmt.(*parser.FunctionDefinition); ok && fd.BuiltinStub {
			continue
		}
		kept = append(kept, stmt)
	}
	prog.Statements = kept
	pkg := parser.ASTToHIR(prog)
	stdHirStore(ck, pkg)
	return pkg
}

type StdModuleInfo struct {
	ShortName string // last path segment of FullPath, e.g. "rand", "math"
	FullPath  string // relative to std/, e.g. "crypto/rand", "net/net", "math"
}

func debugCountHashFns(stage string, merged *parser.Program) {
	_ = stage
	_ = merged
}

// listStdModules enumerates every std module under "std/" of the given fs.FS.
// It is the FS-parameterized core of knownStdModules: the runtime uses
// nolang.StdFS (embedded), while the signature-table generator uses an
// os.DirFS over src/ on disk. Both yield identical module lists because the
// embed source and the disk source are the same files.
func ListStdModules(fsys fs.FS) []StdModuleInfo {
	var infos []StdModuleInfo
	seen := make(map[string]bool)

	var walkDir func(dir string)
	walkDir = func(dir string) {
		entries, err := fs.ReadDir(fsys, dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			path := dir + "/" + e.Name()
			if e.IsDir() {
				walkDir(path)
			} else if strings.HasSuffix(e.Name(), ".no") {
				rel := strings.TrimPrefix(path, "std/")
				fullPath := strings.TrimSuffix(rel, ".no")
				if !seen[fullPath] {
					seen[fullPath] = true
					shortName := fullPath
					if idx := strings.LastIndex(fullPath, "/"); idx >= 0 {
						shortName = fullPath[idx+1:]
					}
					infos = append(infos, StdModuleInfo{
						ShortName: shortName,
						FullPath:  fullPath,
					})
				}
			}
		}
	}
	walkDir("std")
	return infos
}

// knownStdModules 回傳內嵌 std 模組的 KV 表（ShortName -> FullPath）。
// 只判斷 StdSigKey 是否為空：空 = 非 make 途徑（直接 go build / go test），
// 直接報錯並要求 `make no`；非空 = 透過 make 建構，直接回傳烤進二進位的
// embeddedStdModules（make 建構保證 stdsig_gen.go 與 src/std 一致）。
func knownStdModules() map[string]string {
	if StdSigKey == "" {
		fmt.Fprintln(os.Stderr, "[no] ERROR: 標準庫簽名 key 未注入（StdSigKey 為空）。")
		fmt.Fprintln(os.Stderr, "[no]   這個二進位不是透過 `make` 建構的——直接 `go build` / `go test`")
		fmt.Fprintln(os.Stderr, "[no]   會跳過簽名表產生與 key 注入。修正：執行 `make no`。")
		os.Exit(1)
	}
	return embeddedStdModules
}

// GetStdModules 回傳內嵌 std 模組的 KV 表（ShortName -> FullPath）。
func GetStdModules() map[string]string {
	return knownStdModules()
}

type JsModuleInfo struct {
	ShortName string // 檔名去掉 .no 與目錄前綴，如 "console-log"
	FullPath  string // 相對於 js/，如 "console-log"
}

var (
	knownJsModulesOnce sync.Once
	knownJsModulesList []JsModuleInfo
)

func knownJsModules() []JsModuleInfo {
	knownJsModulesOnce.Do(func() {
		var infos []JsModuleInfo
		seen := make(map[string]bool)

		var walkDir func(dir string)
		walkDir = func(dir string) {
			entries, err := nolang.JsFS.ReadDir(dir)
			if err != nil {
				return
			}
			for _, e := range entries {
				path := dir + "/" + e.Name()
				if e.IsDir() {
					walkDir(path)
				} else if strings.HasSuffix(e.Name(), ".no") {
					rel := strings.TrimPrefix(path, "js/")
					fullPath := strings.TrimSuffix(rel, ".no")
					if !seen[fullPath] {
						seen[fullPath] = true
						shortName := fullPath
						if idx := strings.LastIndex(fullPath, "/"); idx >= 0 {
							shortName = fullPath[idx+1:]
						}
						infos = append(infos, JsModuleInfo{
							ShortName: shortName,
							FullPath:  fullPath,
						})
					}
				}
			}
		}
		walkDir("js")
		knownJsModulesList = infos
	})
	return knownJsModulesList
}
func GetJsModules() []JsModuleInfo {
	return knownJsModules()
}

//go:generate go run ./genstdsig

func setStdSigCaches(funcSigs map[string]StdSigEntry, methodSigs map[string]StdSigEntry, structFields map[string]map[string]string, aliases map[string]string, structMod map[string]string, enumVariants map[string][]string) {
	stdSigsCache = funcSigs
	stdMethodSigsCache = methodSigs
	// Derive the RESULT-only maps the public accessors return; every merged
	// entry carries its Results slice, so this is a cheap shallow copy.
	stdFuncResultsCache = make(map[string][]string, len(funcSigs))
	for k, e := range funcSigs {
		stdFuncResultsCache[k] = e.Results
	}
	stdMethodResultsCache = make(map[string][]string, len(methodSigs))
	for k, e := range methodSigs {
		stdMethodResultsCache[k] = e.Results
	}
	stdFieldsCache = structFields
	stdAliasesCache = aliases
	stdStructModCache = structMod
	stdEnumVariantsCache = enumVariants
}

func CollectStdModuleSignatures() (map[string][]string, map[string]map[string]string) {
	stdSigsOnce.Do(func() {
		// ---- embedded signature table (compiled-in Go literals) ----
		// Preferred path: stdsig_gen.go bakes the signature tables into
		// the binary as Go source literals, so PASS1 is skipped on EVERY build.
		//
		// StdSigKey is injected at build time via -X (Makefile LD_FLAGS_WITH_SIG)
		// by the independent genstdsig tool, which hashes the CURRENT src/std
		// tree from scratch. The ONLY runtime check is whether StdSigKey is
		// empty: empty means this binary was NOT built via `make` (e.g.
		// `go test` or `cd src && go build`), so we hard-fail and require
		// `make no`. A non-empty StdSigKey means the binary was built via
		// `make` (which runs `make gen` first), so the baked tables are present
		// and fresh and are used directly — there is no stale-table comparison
		// and no FS-walk fallback.
		if StdSigKey == "" {
			fmt.Fprintln(os.Stderr, "[no] ERROR: 標準庫簽名 key 未注入（StdSigKey 為空）。")
			fmt.Fprintln(os.Stderr, "[no]   這個二進位不是透過 `make` 建構的——直接 `go build` / `go test`")
			fmt.Fprintln(os.Stderr, "[no]   會跳過簽名表產生與 key 注入，編譯器無法驗證內嵌簽名表。")
			fmt.Fprintln(os.Stderr, "[no]   修正：執行 `make no`（它會先 `make gen` 再建構並注入 key）。")
			os.Exit(1)
		}
		setStdSigCaches(embeddedStdFuncSigs, embeddedStdMethodSigs, embeddedStdStructFields, embeddedStdAliases, embeddedStdStructMod, embeddedStdEnumVariants)
	})
	return stdFuncResultsCache, stdFieldsCache
}

// CollectStdSigsFromFS is the exported, FS-parameterized entry point used by
// the signature-table generator (genstdsig) to collect the five signature
// tables from the on-disk src/ tree at `no` build time.
func CollectStdSigsFromFS(fsys fs.FS) (map[string]StdSigEntry, map[string]StdSigEntry, map[string]map[string]string, map[string]string, map[string]string, map[string][]string, error) {
	return collectStdSigsFromFS(fsys)
}

// collectStdSigsFromFS parses every std module under fsys and collects the
// signature tables (func + method entry maps carrying both PARAMETER and RESULT
// types, plus struct fields, type aliases, struct→module map) needed by the
// parser's type inference. It is the FS-parameterized core of
// CollectStdModuleSignatures: the runtime passes nolang.StdFS, the generator
// passes an os.DirFS over src/ on disk.
// Returns (funcSigs, methodSigs, structFields, aliases, structMod, enumVariants,
// error), where funcSigs/methodSigs are merged entry maps (Params + Results).
func collectStdSigsFromFS(fsys fs.FS) (map[string]StdSigEntry, map[string]StdSigEntry, map[string]map[string]string, map[string]string, map[string]string, map[string][]string, error) {
	// PASS 1: 解析所有模組並暫存，同時統計裸 struct 名的跨模組定義數。
	// 多模組同名結構體（如 server-conn 定義於 server/tls/sse/ws）的裸名
	// 有歧義：函數簽名快照若記錄裸名（?server-conn），解析期 it 綁定會
	// 標注錯誤型別，合併後 codegen 解析到錯誤模組的結構體。
	type parsedMod struct {
		info   StdModuleInfo
		prog   *parser.Program
		hirPkg *hir.Package
	}
	var mods []parsedMod
	// 並行解析：各模組的 lex+parse 相互獨立，僅共用有鎖的 token LRU。
	// 結果按模組原順序寫回，保持 last-wins 合併語義不變。
	known := ListStdModules(fsys)
	parsed := make([]*parser.Program, len(known))
	parsedCK := make([]string, len(known))
	hirPkgs := make([]*hir.Package, len(known))
	{
		var wg sync.WaitGroup
		sem := make(chan struct{}, runtime.GOMAXPROCS(0))
		for i, info := range known {
			wg.Add(1)
			go func(i int, info StdModuleInfo) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				embedPath := "std/" + info.FullPath + ".no"
				source, err := fs.ReadFile(fsys, embedPath)
				if err != nil {
					return
				}
				l := lexer.NewCached(embedPath, string(source))
				p := parser.New(l)
				prog := p.ParseProgram()
				if len(p.Errors()) > 0 {
					return
				}
				parsed[i] = prog
				parsedCK[i] = cache.ContentKey(string(source))
				// Build and cache the HIR arena for this module so export
				// collection (parseModuleExportsFromSource) and signature
				// collection (PASS 2 below) reuse it instead of re-parsing.
				// This is the entry point of the HIR pipeline: every std
				// module is lowered exactly once per process.
				hp := parser.ASTToHIR(prog)
				hirPkgs[i] = hp
				stdHirStore(parsedCK[i], hp)
			}(i, info)
		}
		wg.Wait()
	}
	stdProgramsCache = make(map[string]*parser.Program)
	for i, info := range known {
		prog := parsed[i]
		if prog == nil {
			continue
		}
		stdProgramsCache[parsedCK[i]] = prog
		mods = append(mods, parsedMod{info, prog, hirPkgs[i]})
	}

	// PASS 2: 收集簽名/欄位/別名 —— 直接走 HIR。每個模組的 HIR arena 已在
	// PASS 1 生成並緩存，hir.CollectModuleSignatures 只遍歷已構建的 HIR 切片，
	// 不再 lex/parse 任何源碼。其產出與上方 AST 遍歷 byte 級一致
	// （見 hir/golden_test.go 的 TestSignatureTablesMatchChecker）。
	modulePkgs := make([]hir.ModulePackage, 0, len(mods))
	for _, m := range mods {
		if m.hirPkg == nil {
			// Fall back to lowering on demand; should not happen because PASS 1
			// always builds the arena, but keeps the function total-safe.
			m.hirPkg = parser.ASTToHIR(m.prog)
		}
		modulePkgs = append(modulePkgs, hir.ModulePackage{Short: m.info.ShortName, Pkg: m.hirPkg})
	}
	st := hir.CollectModuleSignatures(modulePkgs)

	// Merge each key's RESULT and PARAMETER types into one entry map. The two
	// hir tables share keys exactly, so every func/method key gets a single
	// StdSigEntry carrying both halves.
	funcSigs := make(map[string]StdSigEntry, len(st.Funcs))
	for k, results := range st.Funcs {
		e := StdSigEntry{Results: results}
		if params, ok := st.FuncParams[k]; ok {
			e.Params = params
		}
		funcSigs[k] = e
	}
	methodSigs := make(map[string]StdSigEntry, len(st.Methods))
	for k, results := range st.Methods {
		e := StdSigEntry{Results: results}
		if params, ok := st.MethodParams[k]; ok {
			e.Params = params
		}
		methodSigs[k] = e
	}
	return funcSigs, methodSigs, st.Structs, st.Aliases, st.StructMod, st.Enums, nil
}
func CollectStdConcreteAliases() map[string]string {
	CollectStdModuleSignatures() // 觸發 sync.Once 填充快取
	return stdAliasesCache
}

// stdUnionAliasesCache 是 std 模組的 union 型別別名表（如 "string" → str|txt、
// "num" → int|float）。單檔校驗看不到其他模組的 TypeAlias 語句，導致
// 「跨模組函數的 union 形參」在 vet/run 階段被 6fgg3htw 誤報；此表以 sync.Once
// 懶解析全部 std 模組補齊（僅收集 TypeAlias，不觸發完整簽名管線）。
// 與 stdAliasesCache 一樣使用裸名（不帶模組前綴）。
var (
	stdUnionAliasesOnce  sync.Once
	stdUnionAliasesCache map[string]*parser.TypeAlias
	// stdUnionAliasModCache 記錄每個 union 別名（裸名）的定義模組 ShortName
	// （如 "num" → "num"、"int" → "int"、"float" → "float"），供 build 端
	// 按需載入掃描：別名形參/聯盟成員 references 必須拉起定義模組，否則
	// monomorphizeUnions 的 FlattenUnion 看不到未載入模組的 TypeAlias，
	// 成員展開不完整（如 num 缺 float 成員，math.max(1.0, 2.0) 報 unknown callee）。
	stdUnionAliasModCache map[string]string
)

// StdUnionAliasModules 回傳 std union 別名裸名 → 定義模組 ShortName 的查表。
func StdUnionAliasModules() map[string]string {
	CollectStdUnionAliases()
	return stdUnionAliasModCache
}

func CollectStdUnionAliases() map[string]*parser.TypeAlias {
	stdUnionAliasesOnce.Do(func() {
		out, outMod := scanStdUnionAliases(unionAliasScanTargets())
		// 自癒：預烘焙索引若與實際 std 不一致（src/std 改過但沒 `make gen`，
		// 或表被烤壞），退回全量掃描。寧可慢，也不要靜默丟掉別名——缺一條
		// union 別名會讓跨模組 union 形參在 vet 階段被誤報 6fgg3htw。
		if want := embeddedStdUnionAliasMods; len(want) > 0 && !unionAliasesMatch(outMod, want) {
			out, outMod = scanStdUnionAliases(knownStdModules())
		}
		stdUnionAliasesCache = out
		stdUnionAliasModCache = outMod
	})
	return stdUnionAliasesCache
}

// unionAliasScanTargets 回傳 CollectStdUnionAliases 要解析的模組集合
// （ShortName → FullPath）。有預烘焙索引時只給那幾個模組，否則全量。
func unionAliasScanTargets() map[string]string {
	if len(embeddedStdUnionAliasMods) == 0 {
		return knownStdModules()
	}
	known := knownStdModules()
	out := make(map[string]string, len(embeddedStdUnionAliasMods))
	for short := range embeddedStdUnionAliasMods {
		if full, ok := known[short]; ok {
			out[short] = full
		}
	}
	return out
}

// unionAliasesMatch 檢查掃描結果是否與預烘焙索引一致（模組 → 別名集合）。
// 兩個方向都要對上：表裡的每個別名都由該模組宣告，且沒有多出來的別名。
func unionAliasesMatch(foundMod map[string]string, want map[string][]string) bool {
	total := 0
	for short, names := range want {
		for _, name := range names {
			total++
			if foundMod[name] != short {
				return false
			}
		}
	}
	return total == len(foundMod)
}

// scanStdUnionAliases 解析 targets 裡的每個模組，收集頂層 union TypeAlias。
func scanStdUnionAliases(targets map[string]string) (map[string]*parser.TypeAlias, map[string]string) {
	out := make(map[string]*parser.TypeAlias)
	outMod := make(map[string]string)
	for short, full := range targets {
		source, err := fs.ReadFile(nolang.StdFS, "std/"+full+".no")
		if err != nil {
			continue
		}
		l := lexer.NewCached("std/"+full+".no", string(source))
		prog := parser.New(l).ParseProgram()
		for _, stmt := range prog.Statements {
			if ta, ok := stmt.(*parser.TypeAlias); ok && ta.IsUnion() {
				if _, exists := out[ta.Name]; !exists {
					out[ta.Name] = ta
					outMod[ta.Name] = short
				}
			}
		}
	}
	return out, outMod
}
func CollectStdStructModules() map[string]string {
	CollectStdModuleSignatures() // 觸發 sync.Once 填充快取
	return stdStructModCache
}

// CollectStdMethodSigs 返回結構體方法簽名表（鍵：module.struct.method）。
// 與 CollectStdModuleSignatures（模組函數簽名）分離存放，避免同名衝突。
func CollectStdMethodSigs() map[string][]string {
	CollectStdModuleSignatures() // 觸發 sync.Once 填充快取
	return stdMethodResultsCache
}

// CollectStdEnumVariants 返回 std 模組中所有枚舉型別的變體名列表。
// 鍵為枚舉型別名（如 "file-mode"），值為變體名列表（如 ["read","write","append","read-write"]）。
// 供 parser 的 match desugar 使用，使跨模組枚舉 match 能正確識別型別。
func CollectStdEnumVariants() map[string][]string {
	CollectStdModuleSignatures() // 觸發 sync.Once 填充快取
	return stdEnumVariantsCache
}

// ── Cross-module qualification enforcement (global.no contract) ──────────
//
// global.no documents the rule: only print / eprint / format / with-cap /
// with-len / with-len-cap / exit may be called bare; every other std function must
// carry its module prefix from another module (async.cancelled, math.max, ...).
// stdFuncModule / isTrulyGlobalStdFunc classify a bare name from the generated
// module-function signature table (stdSigsCache, keyed "module.fn").
var (
	stdFuncOwnerOnce sync.Once
	stdFuncOwnerMap  map[string]string // bare fn -> owning module (non-global only)
	stdGlobalFuncMap map[string]bool   // bare fn declared as "global.fn"
)

func buildStdFuncOwner() {
	CollectStdModuleSignatures() // warm stdSigsCache
	modules := make(map[string]bool)
	for short := range knownStdModules() {
		modules[short] = true
	}
	owner := make(map[string]string)
	globals := make(map[string]bool)
	firstOwner := make(map[string]string) // fn -> first module seen
	multiOwner := make(map[string]bool)   // fn -> seen from 2+ distinct modules
	for key := range stdSigsCache {
		idx := strings.Index(key, ".")
		if idx <= 0 {
			continue // bare key (no module prefix) — not a module-qualified entry
		}
		mod := key[:idx]
		fn := key[idx+1:]
		if strings.Contains(fn, ".") {
			continue // struct method recorded in the func table; not a plain fn
		}
		if mod == "global" {
			globals[fn] = true
			continue
		}
		if modules[mod] {
			if prev, exists := firstOwner[fn]; exists {
				if prev != mod {
					multiOwner[fn] = true
				}
			} else {
				firstOwner[fn] = mod
			}
		}
	}
	// Gate only UNIQUE-owner names: a name defined by 2+ std modules (e.g.
	// now-ms / now-ns / sleep-us live in both os.no and time.no) has no
	// canonical prefix, so forcing one module's form would be wrong. Such names
	// stay bare-permissive, mirroring the build's prefixCollidingFunctions.
	for fn, mod := range firstOwner {
		if !multiOwner[fn] {
			owner[fn] = mod
		}
	}
	// No blanket grandfather: strict enforcement is unconditional. std's own
	// implementation-layer bare calls are permitted per-statement by the
	// module-aware self-module carve-out in checkUndefinedVarsInExpr (a module
	// calling its OWN functions bare is legal); genuine cross-module bare calls
	// must carry the module prefix (or use method form).
	stdFuncOwnerMap = owner
	stdGlobalFuncMap = globals
}

// stdFuncModule returns the std module that owns a bare function name when that
// name must be module-qualified from other modules, or "" when the name is
// truly-global, a union/typed-method short form, or not a known std-module
// function (unknown names stay bare-permissive to avoid over-flagging).
func stdFuncModule(fn string) string {
	stdFuncOwnerOnce.Do(buildStdFuncOwner)
	return stdFuncOwnerMap[fn]
}

// isTrulyGlobalStdFunc reports whether the bare name is one of the global.no
// functions declared as "global.fn" (callable without a module prefix).
func isTrulyGlobalStdFunc(fn string) bool {
	stdFuncOwnerOnce.Do(buildStdFuncOwner)
	return stdGlobalFuncMap[fn]
}

// StdProgramForContent 返回與內容哈希相對應、在 CollectStdModuleSignatures
// PASS1 已解析的 std 模組 Program；未命中（非 std 模組或內容與 embed 不一致）
// 返回 nil。僅在 NOLANG_REUSE_STD_AST 開關開啟時由 build 端查詢，用於
// no vet src/std 跳過磁盤文件重新 parse。
func StdProgramForContent(contentKey string) *parser.Program {
	return stdProgramsCache[contentKey]
}
func extractBaseTypeName(t parser.Type) string {
	if t == nil {
		return ""
	}
	switch tt := t.(type) {
	case *parser.NamedType:
		return tt.Value
	case *parser.NullableType:
		return extractBaseTypeName(tt.Type)
	case *parser.ViewType:
		return extractBaseTypeName(tt.Type)
	case *parser.PointerType:
		return extractBaseTypeName(tt.Type)
	case *parser.ArrayType:
		return extractBaseTypeName(tt.Elem)
	case *parser.SliceType:
		return extractBaseTypeName(tt.Elem)
	}
	return ""
}
func isInferredType(t parser.Type) bool {
	if t == nil {
		return false
	}
	switch tt := t.(type) {
	case *parser.NamedType:
		return tt.IsInferred
	case *parser.NullableType:
		return tt.IsInferred || isInferredType(tt.Type)
	case *parser.PointerType:
		return isInferredType(tt.Type)
	case *parser.ArrayType:
		return tt.IsInferred || isInferredType(tt.Elem)
	case *parser.SliceType:
		return tt.IsInferred || isInferredType(tt.Elem)
	case *parser.MapType:
		return tt.IsInferred
	case *parser.ViewType:
		return tt.IsInferred
	}
	return false
}

// lhsInferredBuiltins lists builtin functions whose result type is inferred
// from the assignment LHS (e.g. `buf []byte = with-len(n)`).
// When the LHS has no type annotation, these functions cannot determine the
// element type and default to i64 (8 bytes), which is almost never what the
// user wants. The checker must report an error in this case.
var lhsInferredBuiltins = map[string]bool{
	"with-len":     true,
	"with-cap":     true,
	"with-len-cap": true,
	"with-bound":   true,
}

// isLHSInferredBuiltinCall checks whether expr is a call to a builtin
// whose type is inferred from the assignment LHS (with-len, with-cap,
// with-len-cap, with-bound, chan.try-recv, chan.recv-timeout). Returns the
// function name if true, "" otherwise.
func isLHSInferredBuiltinCall(expr parser.Expression) string {
	call, ok := expr.(*parser.CallExpression)
	if !ok {
		return ""
	}
	switch fn := call.Function.(type) {
	case *parser.Identifier:
		if lhsInferredBuiltins[fn.Value] {
			return fn.Value
		}
	case *parser.DotExpression:
		// chan.try-recv() / chan.recv-timeout(ms) return ?T whose element type
		// comes from the assignment LHS, same contract as with-cap.
		if fn.Property == "try-recv" || fn.Property == "recv-timeout" {
			return fn.Property
		}
	}
	return ""
}

// hasRealTypeAnnotation reports whether a LetStatement has an explicit,
// user-written type annotation (not a parser-inferred placeholder).
func hasRealTypeAnnotation(s *parser.LetStatement) bool {
	return s.Type != nil && s.Type.String() != "" &&
		s.Type.String() != s.Name.Value && !isInferredType(s.Type)
}

// ValidateLHSInferredBuiltins checks all statements (including function bodies)
// for with-len/with-cap/with-len-cap calls without an explicit type annotation
// on the assignment LHS. This is used as a post-merge validation pass to catch
// cases that single-file ValidateTypes/ValidateFuncArgs would miss — i.e. when
// the offending code lives in an imported module file.
//
// The function recurses into:
//   - FunctionDefinition bodies (including method bodies)
//   - BlockStatement sub-blocks
//   - IfExpression branches
//
// 旧版入口（view=nil）；THIR 侧变体见 ValidateLHSInferredBuiltinsTHIR。
func ValidateLHSInferredBuiltins(program *parser.Program) []ValidateResult {
	return runLHSInferredCore(program, nil)
}

// runLHSInferredCore 是 ValidateLHSInferredBuiltins / THIR 两变体共享的走查
// 主体。**硬闸备忘**：本检查的判定面是「LHS 有没有真实宣告型别」——varTypes
// 的存在性与 hasRealTypeAnnotation（AST 糖面事实：用户手写的注解、非解析器
// 推断占位）都必须保留 AST 口径；若把「副表有型别」也算作 has-type，
// 推断出的 `?T` 等会吞掉诊断——那是行为变更，影子期禁。因此 view 只作用于
// 登记值（declTypeOf，值等价；当前 map 值仅存在性被查询，属死数据），
// 登记 gate 与 hasRealTypeAnnotation 不动。
func runLHSInferredCore(program *parser.Program, view *THIRView) []ValidateResult {
	var results []ValidateResult
	varTypes := make(map[string]string)
	for _, stmt := range program.Statements {
		results = append(results, checkLHSInferredInStmt(stmt, varTypes, view)...)
	}
	return results
}

// checkLHSInferredInStmt recursively walks a statement and checks for
// LHS-inferred builtin calls (with-len, with-cap, with-len-cap) without
// an explicit type annotation.
func checkLHSInferredInStmt(stmt parser.Statement, varTypes map[string]string, view *THIRView) []ValidateResult {
	if stmt == nil {
		return nil
	}
	var results []ValidateResult
	switch s := stmt.(type) {
	case *parser.FunctionDefinition:
		// Build local var types from parameters and result params
		localTypes := make(map[string]string)
		for k, v := range varTypes {
			localTypes[k] = v
		}
		for _, p := range s.Parameters {
			if p.Type != nil {
				localTypes[p.Name] = declTypeOfRaw(view, p, p.Type.String())
			}
		}
		for _, r := range s.Results {
			if r.Name != "" && r.Type != nil {
				localTypes[r.Name] = declTypeOfRaw(view, r, r.Type.String())
			}
		}
		if s.Body != nil {
			for _, bs := range s.Body.Statements {
				results = append(results, checkLHSInferredInStmt(bs, localTypes, view)...)
			}
		}
	case *parser.BlockStatement:
		for _, bs := range s.Statements {
			results = append(results, checkLHSInferredInStmt(bs, varTypes, view)...)
		}
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		for _, bs := range blockMatchChildStatements(s) {
			results = append(results, checkLHSInferredInStmt(bs, varTypes, view)...)
		}
	case *parser.LetStatement:
		if s.IsSynthetic {
			break
		}
		// Record explicit type annotation
		if s.Type != nil && s.Type.String() != "" && s.Type.String() != s.Name.Value {
			if _, exists := varTypes[s.Name.Value]; !exists {
				varTypes[s.Name.Value] = declTypeOfRaw(view, s, s.Type.String())
			}
		}
		if s.Value != nil {
			if fnName := isLHSInferredBuiltinCall(s.Value); fnName != "" {
				_, hasExistingType := varTypes[s.Name.Value]
				if !hasRealTypeAnnotation(s) && !hasExistingType {
					valPos := s.Value.Pos()
					results = append(results, ValidateResult{
						TraceID: "p56zjfhi",
						Line:    valPos.Line,
						Column:  valPos.Column,
						Message: i18n.T("p56zjfhi", "cannot infer type for '%s': %s() requires an explicit type annotation on the left side (e.g. `name []byte = %s(n)`)", s.Name.Value, fnName, fnName),
					})
				}
			}
		}
	}
	return results
}

func isBuiltinType(name string) bool {
	switch name {
	case "i8", "i16", "i32", "i64", "i128",
		"u8", "u16", "u32", "u64", "u128",
		"f32", "f64",
		"byte", "bool", "str", "txt":
		return true
	}
	return false
}
func ValidateCrossModuleTypeRefs(program *parser.Program) []ValidateResult {
	var results []ValidateResult

	// 1. Build the struct-name → module-short-name map from std modules.
	structMod := CollectStdStructModules()
	if len(structMod) == 0 {
		return results
	}

	// 2. Collect locally defined type names (structs + type aliases), **per module**.
	//
	// merged 模式（no vet 主檔）下 std 依賴檔的結構體定義帶模組前綴
	// （`err.err`、`io.reader`、`bigint.bigint`），而同一檔內的函式簽名仍寫
	// 裸名（`new = (…) (e err)`）。若只看全域裸名集合，「err」不在其中，於是
	// std/err.no 自己噴「type 'err' not found; did you mean 'err.err'?」——實測
	// `no vet test-std/src/err.no` 必現 3 條假 ERROR，且 File 指向 src/std/err.no。
	// 故按「定義所屬模組」分組：只有同模組的定義才算本地型別（跨模組引用才報）。
	localByModule := make(map[string]map[string]bool)
	moduleKey := func(file string) string {
		if file == "" {
			return ""
		}
		q := filepath.ToSlash(file)
		if isStdPath(q) {
			// std/<rest>.no 作為模組鍵：子目錄（crypto/rand）不會與頂層撞名。
			return strings.TrimSuffix(stdRelPath(q), ".no")
		}
		return filepath.Dir(q)
	}
	addLocal := func(module, name string) {
		m := localByModule[module]
		if m == nil {
			m = make(map[string]bool)
			localByModule[module] = m
		}
		m[name] = true
		// 模組前綴形（`err.err`）同時把短名登記為該模組的本地型別。
		if i := strings.LastIndex(name, "."); i >= 0 {
			m[name[i+1:]] = true
		}
	}
	for _, stmt := range program.Statements {
		file := ""
		if program.Sem != nil {
			file = program.Sem.SourceFileOf(stmt)
		}
		mod := moduleKey(file)
		switch s := stmt.(type) {
		case *parser.StructDefinition:
			addLocal(mod, s.Name)
		case *parser.TypeAlias:
			addLocal(mod, s.Name)
		}
	}
	// Also include std concrete aliases (e.g. "fd") — these are intentionally
	// shared without module prefix.
	for k := range CollectStdConcreteAliases() {
		addLocal("", k)
	}

	// 3. Helper: check a single Type and emit a result if it's a cross-module
	//    struct used without prefix.
	//
	// owner 是承载该类型引用语句（结构体定义 / let / 函数签名 / extern）。
	// 诊断的 File 必须来自 owner 的 SourceFile——多模组合并程式（no vet 主档）
	// 下 finalizeLintResults 不做行号回退归因，File 为空会被 flattenLints 误贴
	// 到 CLI 目标档名（串档假 ERROR）。填入自身 SourceFile 后，依赖档的跨模块诊断
	// 才能被正确归属、并在 std 目标的 merged 过滤中按归属档甄别。
	checkType := func(t parser.Type, fallbackLine, fallbackCol int, owner parser.Statement) {
		baseName := extractBaseTypeName(t)
		if baseName == "" {
			return
		}
		// Already has a module prefix (contains a dot) — correct.
		if strings.Contains(baseName, ".") {
			return
		}
		// Builtin primitive type — no prefix needed.
		if isBuiltinType(baseName) {
			return
		}
		// Locally defined type (same module) — no prefix needed.
		ownerFile := ""
		if program.Sem != nil && owner != nil {
			ownerFile = program.Sem.SourceFileOf(owner)
		}
		if localByModule[moduleKey(ownerFile)][baseName] || localByModule[""][baseName] {
			return
		}
		// Check if this type is a struct from another std module.
		modName, isCrossModule := structMod[baseName]
		if !isCrossModule {
			return
		}
		// Report error: should use module.type
		line := fallbackLine
		col := fallbackCol
		if t != nil {
			pos := t.Pos()
			if pos.Line > 0 {
				line = pos.Line
				col = pos.Column
			}
		}
		file := ""
		if program.Sem != nil && owner != nil {
			file = program.Sem.SourceFileOf(owner)
		}
		results = append(results, ValidateResult{
			TraceID: "ol0l3ova",
			File:    file,
			Line:    line,
			Column:  col,
			Message: i18n.T("ol0l3ova", "type '%s' not found; did you mean '%s.%s'?", baseName, modName, baseName),
		})
	}

	// 4. Walk all top-level statements.
	for _, stmt := range program.Statements {
		switch s := stmt.(type) {
		case *parser.StructDefinition:
			for _, f := range s.Fields {
				if f.Type != nil {
					checkType(f.Type, f.Token.Line, f.Token.Column, s)
				}
			}
		case *parser.LetStatement:
			if s.Type != nil && !isInferredType(s.Type) {
				checkType(s.Type, s.Token.Line, s.Token.Column, s)
			}
		case *parser.FunctionDefinition:
			// 方法定義的合成 receiver `self` 由 parser/decl.go 在解析
			// `t.method = …` 時注入到 **Results 的最前面**（而非 Parameters），
			// 其型別即接收者名稱（如 `json.parse` 的 `json`）。它並非使用者
			// 撰寫的型別標註，套用跨模組前綴檢查會產生誤報：例如 JS 平台宣告
			// `json.parse = …` / `timer.x = …`，其 receiver 名稱 `json` /
			// `timer` 恰好與 std 模組中的 struct 同名，於是噴出
			// "type 'json' not found; did you mean 'json.json'?"——但這裡的
			// `json` 是 JS 全域命名空間而非型別。故跳過 Results[0] 的合成
			// receiver，只檢查使用者實際撰寫的參數 / 回傳型別。
			resStart := 0
			if s.IsMethodDef && len(s.Results) > 0 {
				resStart = 1
			}
			// 既有行為：方法定義的輸入參數從首個起全檢（receiver 不在
			// Parameters 中），此處保留 paramStart 以不變動既有輸入檢查語意。
			paramStart := 0
			if s.IsMethodDef && len(s.Parameters) > 0 {
				paramStart = 1
			}
			for _, p := range s.Parameters[paramStart:] {
				if p.Type != nil {
					checkType(p.Type, p.Token.Line, p.Token.Column, s)
				}
			}
			for _, r := range s.Results[resStart:] {
				if r.Type != nil {
					checkType(r.Type, r.Token.Line, r.Token.Column, s)
				}
			}
			// Also check local variable declarations inside function bodies.
			// Skip inferred types — they are auto-derived by the compiler
			// from function calls, not written by the user, so flagging them
			// for missing module prefix would be a false positive.
			if s.Body != nil {
				for _, bodyStmt := range s.Body.Statements {
					if ls, ok := bodyStmt.(*parser.LetStatement); ok && ls.Type != nil && !isInferredType(ls.Type) {
						checkType(ls.Type, ls.Token.Line, ls.Token.Column, ls)
					}
				}
			}
		case *parser.ExternStatement:
			for _, p := range s.Parameters {
				if p.Type != nil {
					checkType(p.Type, p.Token.Line, p.Token.Column, s)
				}
			}
			for _, r := range s.Results {
				if r.Type != nil {
					checkType(r.Type, r.Token.Line, r.Token.Column, s)
				}
			}
		}
	}

	return results
}
func GetStdModuleShortNames() []string {
	infos := knownStdModules()
	names := make([]string, 0, len(infos))
	for short := range infos {
		names = append(names, short)
	}
	sort.Strings(names)
	return names
}
func GetStdModuleFullPaths() []string {
	infos := knownStdModules()
	paths := make([]string, 0, len(infos))
	for _, full := range infos {
		paths = append(paths, full)
	}
	sort.Strings(paths)
	return paths
}
func resolveModuleCalls(program *parser.Program, importedModules []string, prefixedFns map[string]bool) {
	if len(importedModules) == 0 {
		return
	}
	modSet := make(map[string]bool)
	for _, m := range importedModules {
		modSet[m] = true
	}
	// Collect simple (non-dotted) function names — these are module-level
	// functions like `degrees` (from math.no). Method definitions like
	// `str.starts-with` or `path.exists` have dots and are NOT module functions.
	// The value records the SET OF OWNING MODULES ("" = the main program) that
	// define each bare name: `module.fn()` may only be flattened to the bare
	// `fn()` when `fn` actually belongs to `module`. Without the owner check a
	// qualified std call like `fs.is-file()` was hijacked by any same-named
	// user function `is-file` from an unrelated module — std `#{buildin}` stubs
	// are never merged into the program (transpiler skips BuiltinStub), so `fs`
	// owns no definition here and only the user's bare `is-file` exists. When
	// that user function's body itself calls `fs.is-file()`, the flattening made
	// it call ITSELF: infinite recursion → stack-overflow SIGSEGV at runtime.
	// Keeping the DotExpression lets codegen route the call to the builtin.
	moduleFns := make(map[string]map[string]bool)
	addModFn := func(name, owner string) {
		if moduleFns[name] == nil {
			moduleFns[name] = map[string]bool{}
		}
		moduleFns[name][owner] = true
	}
	// Collect top-level constant names (LetStatement) — these are module-level
	// constants like `BASE64-STD` (from encoding/base64.no), used to rewrite
	// module.CONST dotted accesses to bare constant references.
	moduleConsts := make(map[string]bool)
	for _, stmt := range program.Statements {
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			if !fd.IsMethodDef {
				addModFn(fd.Name, program.Sem.ModuleOwnerOf(stmt))
			}
		}
		if ls, ok := stmt.(*parser.LetStatement); ok && ls.Name != nil {
			// 僅收集符合大寫常數命名規範的名稱（如 SEP、DOT、BASE64-STD、FNV-OFFSET）。
			// 小寫變數（如 len、i、result、path）不應視為模組常量，否則會造成
			// `path.len`（path 為函數參數）被錯誤改寫為 `len`（Identifier），
			// 導致 cookie.no 的 parse-response 在與其他模組連結時 IR 出現 `%len undefined`。
			// 函數定義（FunctionLiteral 值）另由 moduleFns 收集，不受此篩選影響。
			if isConstantName(ls.Name.Value) {
				moduleConsts[ls.Name.Value] = true
			}
			// Also collect functions defined as LetStatement with FunctionLiteral
			// value (e.g. `list-dir = (dirpath str) (entries []str) { ... }`).
			// Without this, module.fn() calls to these functions are not rewritten
			// to fn(), causing varLLVMType to fail type inference for the result
			// (it doesn't handle DotExpression function calls for module-prefixed
			// names, so variables assigned from them default to i64).
			if _, isFn := ls.Value.(*parser.FunctionLiteral); isFn {
				if !strings.Contains(ls.Name.Value, ".") {
					addModFn(ls.Name.Value, program.Sem.ModuleOwnerOf(stmt))
				}
			}
		}
	}
	for _, stmt := range program.Statements {
		resolveModuleCallsInStmt(stmt, program.Sem, modSet, moduleFns, moduleConsts, prefixedFns)
	}
}
func extractModulePathAndFunc(dot *parser.DotExpression) (path, fnName string) {
	fnName = dot.Property
	var segments []string
	cur := dot.Receiver
	for {
		if d, ok := cur.(*parser.DotExpression); ok {
			segments = append([]string{d.Property}, segments...)
			cur = d.Receiver
		} else if ident, ok := cur.(*parser.Identifier); ok {
			segments = append([]string{ident.Value}, segments...)
			break
		} else {
			return "", ""
		}
	}
	path = strings.Join(segments, "/")
	return path, fnName
}
func resolveModuleCallsInStmt(stmt parser.Statement, sem *parser.SemanticContext, modSet map[string]bool, moduleFns map[string]map[string]bool, moduleConsts map[string]bool, prefixedFns map[string]bool) {
	switch s := stmt.(type) {
	case *parser.ExpressionStatement:
		if s.Expression != nil {
			s.Expression = resolveModuleCallsInExpr(s.Expression, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
	case *parser.LetStatement:
		if s.Value != nil {
			s.Value = resolveModuleCallsInExpr(s.Value, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
	case *parser.MultiAssignStatement:
		if s.Value != nil {
			s.Value = resolveModuleCallsInExpr(s.Value, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
	case *parser.FunctionDefinition:
		if s.Body != nil {
			for _, bodyStmt := range s.Body.Statements {
				resolveModuleCallsInStmt(bodyStmt, sem, modSet, moduleFns, moduleConsts, prefixedFns)
			}
		}
	case *parser.BlockStatement:
		for _, bodyStmt := range s.Statements {
			resolveModuleCallsInStmt(bodyStmt, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		for _, bodyStmt := range blockMatchChildStatements(s) {
			resolveModuleCallsInStmt(bodyStmt, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
	case *parser.ForStatement:
		if s.Condition != nil {
			s.Condition = resolveModuleCallsInExpr(s.Condition, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
		if s.Init != nil {
			resolveModuleCallsInStmt(s.Init, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
		if s.Update != nil {
			resolveModuleCallsInStmt(s.Update, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
		if s.Body != nil {
			for _, bodyStmt := range s.Body.Statements {
				resolveModuleCallsInStmt(bodyStmt, sem, modSet, moduleFns, moduleConsts, prefixedFns)
			}
		}
	}
}
func resolveModuleCallsInExpr(expr parser.Expression, sem *parser.SemanticContext, modSet map[string]bool, moduleFns map[string]map[string]bool, moduleConsts map[string]bool, prefixedFns map[string]bool) parser.Expression {
	if expr == nil {
		return nil
	}
	switch e := expr.(type) {
	case *parser.CallExpression:
		// For curried calls (e.g. `mod.fn(args)(out1, out2)`), the outer
		// CallExpression's Function is itself a CallExpression. Recurse into
		// it first so the inner module-qualified name gets resolved.
		if _, isCall := e.Function.(*parser.CallExpression); isCall {
			e.Function = resolveModuleCallsInExpr(e.Function, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
		// Check if this is a module.fn() call (single or multi-level).
		// Only rewrite when the function property is a known module-level function
		// and the receiver chain matches a known module ShortName.
		if dot, ok := e.Function.(*parser.DotExpression); ok {
			modPath, fnName := extractModulePathAndFunc(dot)
			if modPath != "" && modSet[modPath] {
				// 模組短名：多層路徑（crypto/sha256）取最後一段
				short := modPath
				if idx := strings.LastIndex(short, "/"); idx >= 0 {
					short = short[idx+1:]
				}
				if full := short + "." + fnName; prefixedFns[full] {
					// 衝突函數已改名為 module.fn：改寫為扁平帶點 Identifier
					// （與方法呼叫同通道），保持與定義名精確對齊。
					e.Function = &parser.Identifier{
						Token: lexer.Token{Type: lexer.IDENT, Literal: full},
						Value: full,
					}
					// 留一筆「這是模組限定自由函式呼叫」。它與攤平後的方法呼叫
					// 形狀完全相同（Arguments[0] 是普通實參，不是接收者），
					// 兩者共用同一個「帶點 Identifier」命名空間；記錄下來才能
					// 區分，否則模組自由函式的首實參會被誤算成「被改寫」。
					if sem != nil {
						sem.SetCallee(e, parser.CalleeModuleFn)
					}
				} else if owners := moduleFns[fnName]; owners[short] {
					// We are in this branch because fnName is a real top-level
					// module function OWNED BY THIS MODULE (the module `short`
					// appears in its owner set). For a
					// module.fn() call the module function is the correct target
					// even when fnName also names a builtin method — e.g.
					// math.degrees is the std function (def @degrees), NOT the
					// f64 value method. Rewriting to the bare name lets the call
					// resolve to the (unprefixed) definition. The previous
					// builtin-method short-circuit here wrongly kept
					// math.degrees as a DotExpression, which codegen emitted as
					// @math.degrees while the def was @degrees → undefined symbol.
					// Before rewriting module.fn() → fn(), still check if the
					// module also defines a std struct method named
					// module.module.fn (e.g. json.json.parse); if so keep the
					// DotExpression so codegen routes it to module.module.fn.
					stdMethodKey := short + "." + short + "." + fnName
					methodSigs := CollectStdMethodSigs()
					if _, isStdMethod := methodSigs[stdMethodKey]; isStdMethod {
						// Keep as module.fn() DotExpression — codegen will
						// resolve it to module.module.fn via the std struct
						// method dispatch path.
					} else {
						// Rewrite to direct function call
						e.Function = &parser.Identifier{
							Token: lexer.Token{Type: lexer.IDENT, Literal: fnName},
							Value: fnName,
						}
						// 留一筆「這是由 module.fn 攤平而來的呼叫」。攤平後
						// 形狀與使用者手寫的裸名呼叫完全相同（io.err 與
						// 使用者的 err 都落成 Identifier{"err"}），只有這一
						// 筆記錄能區分兩者。全域可呼叫別名
						// （std/global.no 的 `@ std/err.new err`）只認裸名，
						// 沒有這筆記錄時 `n = io.err('E')` 會被降級成別名
						// 目標，test-std/src/io.no 因型別不符而編不過。
						if sem != nil {
							sem.SetCallee(e, parser.CalleeModuleFn)
						}
					}
				}
			}
		}
		// Recurse into arguments
		for i, arg := range e.Arguments {
			e.Arguments[i] = resolveModuleCallsInExpr(arg, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
		return e

	case *parser.DotExpression:
		// 處理 module.CONST 常量存取（非呼叫），如 base64.BASE64-STD → BASE64-STD。
		// 僅當 receiver 鏈比對到已知模組 ShortName（modSet）且 property 為已知模組常量時改寫。
		// struct 欄位存取（f.read、p.path）的 receiver 變數名不在 modSet，不受影響。
		modPath, propName := extractModulePathAndFunc(e)
		if modPath != "" && modSet[modPath] && moduleConsts[propName] {
			return &parser.Identifier{
				Token: lexer.Token{Type: lexer.IDENT, Literal: propName},
				Value: propName,
			}
		}
		// 遞迴處理 receiver（鏈式存取如 a.b.c 的 struct 欄位）
		e.Receiver = resolveModuleCallsInExpr(e.Receiver, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		return e

	case *parser.InfixExpression:
		if e.Left != nil {
			e.Left = resolveModuleCallsInExpr(e.Left, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
		if e.Right != nil {
			e.Right = resolveModuleCallsInExpr(e.Right, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
		return e

	case *parser.PrefixExpression:
		if e.Right != nil {
			e.Right = resolveModuleCallsInExpr(e.Right, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
		return e

	case *parser.ConditionalExpression:
		if e.Condition != nil {
			e.Condition = resolveModuleCallsInExpr(e.Condition, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
		if e.Consequence != nil {
			e.Consequence = resolveModuleCallsInExpr(e.Consequence, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
		if e.Alternative != nil {
			e.Alternative = resolveModuleCallsInExpr(e.Alternative, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
		return e

	case *parser.SurfaceMatch:
		// S1：糖形態 match。對應 IfExpression 分支：原地改寫各臂 Condition /
		// MultiValuePatterns / Body（不校 Matched）。
		for i := range e.Arms {
			arm := &e.Arms[i]
			if arm.Condition != nil {
				arm.Condition = resolveModuleCallsInExpr(arm.Condition, sem, modSet, moduleFns, moduleConsts, prefixedFns)
			}
			for j, vp := range arm.MultiValuePatterns {
				if vp != nil {
					arm.MultiValuePatterns[j] = resolveModuleCallsInExpr(vp, sem, modSet, moduleFns, moduleConsts, prefixedFns)
				}
			}
			if arm.Body != nil {
				for _, bodyStmt := range arm.Body.Statements {
					resolveModuleCallsInStmt(bodyStmt, sem, modSet, moduleFns, moduleConsts, prefixedFns)
				}
			}
		}
		return e
	case *parser.IfExpression:
		if e.Condition != nil {
			e.Condition = resolveModuleCallsInExpr(e.Condition, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
		if e.Consequence != nil {
			for _, bodyStmt := range e.Consequence.Statements {
				resolveModuleCallsInStmt(bodyStmt, sem, modSet, moduleFns, moduleConsts, prefixedFns)
			}
		}
		if e.Alternative != nil {
			for _, bodyStmt := range e.Alternative.Statements {
				resolveModuleCallsInStmt(bodyStmt, sem, modSet, moduleFns, moduleConsts, prefixedFns)
			}
		}
		return e

	case *parser.GroupedExpression:
		if e.Expression != nil {
			e.Expression = resolveModuleCallsInExpr(e.Expression, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
		return e

	case *parser.IndexExpression:
		if e.Left != nil {
			e.Left = resolveModuleCallsInExpr(e.Left, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
		if e.Index != nil {
			e.Index = resolveModuleCallsInExpr(e.Index, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
		return e

	case *parser.SliceExpression:
		if e.Left != nil {
			e.Left = resolveModuleCallsInExpr(e.Left, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
		if e.Range != nil {
			if e.Range.Start != nil {
				e.Range.Start = resolveModuleCallsInExpr(e.Range.Start, sem, modSet, moduleFns, moduleConsts, prefixedFns)
			}
			if e.Range.End != nil {
				e.Range.End = resolveModuleCallsInExpr(e.Range.End, sem, modSet, moduleFns, moduleConsts, prefixedFns)
			}
		}
		return e

	case *parser.AssignExpression:
		if e.Left != nil {
			e.Left = resolveModuleCallsInExpr(e.Left, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
		if e.Value != nil {
			e.Value = resolveModuleCallsInExpr(e.Value, sem, modSet, moduleFns, moduleConsts, prefixedFns)
		}
		return e

	default:
		return e
	}
}
func resolveSelfMethodCalls(program *parser.Program) {
	structFields := collectStructFields(program)
	for _, stmt := range program.Statements {
		fd, ok := stmt.(*parser.FunctionDefinition)
		if !ok {
			continue
		}
		// Only method definitions carry a `self` receiver that needs the
		// `self.method(args)` → `Type.method(self, args)` desugaring below.
		if !fd.IsMethodDef {
			continue
		}
		// Derive the receiver type.
		//
		//   • Explicit-self methods declare `self` as their first parameter:
		//       txt.to-hex = (self txt, ...) (...)  → selfType = "txt"
		//   • Implicit-self methods omit the parameter but encode the receiver
		//     type in the method-name prefix (Type.method = ()):
		//       txt.from-hex = () (...)  → selfType = "txt"
		//       mypkg.mystruct.do = () (...)  → selfType = "mypkg.mystruct"
		//
		// Historically only the explicit-self form was handled, so every
		// `Type.method = ()` method (the dominant std style) left its bare
		// `.method()` calls as `DotExpression{self, prop}`. Codegen dispatches
		// those correctly *only* when the call is a direct CallExpression; when
		// a bare `.method()` is nested (e.g. the LHS of a binary op, or after
		// the method is inlined into a non-method function) the dispatch is
		// lost and codegen emits a malformed `call void @self.method()` with an
		// empty receiver — producing invalid IR such as `sdiv i64 , 2`.
		// Desugaring here converts them to explicit `Type.method(self, args)`
		// calls, which survive inlining and every expression context uniformly.
		var selfType string
		if len(fd.Results) > 0 && fd.Results[0].Name == "self" && fd.Results[0].Type != nil {
			selfType = fd.Results[0].Type.String()
		} else if parts := strings.Split(fd.Name, "."); len(parts) >= 2 {
			// Receiver type is every segment except the final method name.
			selfType = strings.Join(parts[:len(parts)-1], ".")
		}
		if selfType == "" {
			continue
		}
		if fd.Body != nil {
			for _, bodyStmt := range fd.Body.Statements {
				resolveSelfInStmt(bodyStmt, selfType, structFields)
			}
		}
	}
}

// dbgShadowSkip 開啟時把「因為接收者是局部綁定而跳過的靜態形態改寫」印到
// stderr。僅供落地前的語料掃描使用。
var dbgShadowSkip = os.Getenv("NOLANG_DBG_SHADOW") != ""

// localScope 是 resolveMethodCalls 走訪時可見的區域綁定堆疊。它存在只為了一個
// 判斷：靜態形態改寫 `Type.method(recv, …)` 不得在 `Type` 其實是**同名局部
// 變數**時觸發。
//
// 這不是理論問題。`doc = it`（局部變數名與 std 結構 `noml.doc` 撞名）之後的
// `doc.get-str('b')` 曾被改寫成 `noml.doc.get-str('b')`——靜態形態的契約是
// 「接收者由呼叫方自己寫在實參首位」，於是接收者被整條丟掉，MIR 只能依
// synthRecv 的既有語意給缺失的 `self` 補一個零值常量：這次呼叫讀到一份剛配置
// 的空 pool，`get-str` 靜默回 nil，而走到 `strs []str` 的取值路徑就是 SIGSEGV
// （test-std/src/noml.no t-parse-obj 的原始病徵；一度被誤判為 []str 的 codegen 缺陷）。
// 把該處的局部變數改名後 346 條斷言全綠，才把責任定位到這裡而不是 MIR。
//
// 詞法作用域優先於型別名：局部綁定存在時，接收者是值，不是型別引用。
type localScope struct {
	frames []map[string]bool
}

func (s *localScope) push() {
	if s == nil {
		return
	}
	s.frames = append(s.frames, make(map[string]bool, 4))
}

func (s *localScope) pop() {
	if s == nil || len(s.frames) == 0 {
		return
	}
	s.frames = s.frames[:len(s.frames)-1]
}

func (s *localScope) bind(name string) {
	if s == nil || name == "" || len(s.frames) == 0 {
		return
	}
	s.frames[len(s.frames)-1][name] = true
}

// bound 回報 name 在當前位置是否解析到一個局部綁定。nil 作用域（只出現在
// resolveMethodCallsInExpr 的直接單元測試裡）等於「一無所知」，保持舊行為。
func (s *localScope) bound(name string) bool {
	if s == nil || name == "" {
		return false
	}
	for i := len(s.frames) - 1; i >= 0; i-- {
		if s.frames[i][name] {
			return true
		}
	}
	return false
}

func resolveMethodCalls(program *parser.Program, typeOwner map[string]string) {
	if len(typeOwner) == 0 {
		return
	}
	// Collect all defined method names (with dots) so we only rewrite calls
	// that actually target a known method.  This avoids rewriting field-access
	// patterns that happen to share a name with a type.
	definedMethods := make(map[string]bool)
	for _, stmt := range program.Statements {
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			if fd.IsMethodDef {
				definedMethods[fd.Name] = true
			}
		}
	}
	sc := &localScope{}
	for _, stmt := range program.Statements {
		resolveMethodCallsInStmt(stmt, program.Sem, typeOwner, definedMethods, sc)
	}
}
func resolveMethodCallsInStmt(stmt parser.Statement, sem *parser.SemanticContext, typeOwner map[string]string, definedMethods map[string]bool, sc *localScope) {
	if stmt == nil {
		return
	}
	switch s := stmt.(type) {
	case *parser.ExpressionStatement:
		if s.Expression != nil {
			s.Expression = resolveMethodCallsInExpr(s.Expression, sem, typeOwner, definedMethods, sc)
		}
	case *parser.LetStatement:
		if s.Value != nil {
			s.Value = resolveMethodCallsInExpr(s.Value, sem, typeOwner, definedMethods, sc)
		}
		// 綁定在右式之後才生效（`doc = doc.make()` 的右式仍看到舊作用域）。
		// match 臂的 `it` / `ok(v)` 綁定也是合成 LetStatement（IsArmBinding），
		// 因此這裡一併覆蓋，不必另外走臂。
		if s.Name != nil {
			sc.bind(s.Name.Value)
		}
	case *parser.MultiAssignStatement:
		if s.Value != nil {
			s.Value = resolveMethodCallsInExpr(s.Value, sem, typeOwner, definedMethods, sc)
		}
		for _, t := range s.Targets {
			if id, ok := t.(*parser.Identifier); ok {
				sc.bind(id.Value)
			}
		}
	case *parser.FunctionDefinition:
		// 每個函式一份新作用域：參數與結果參數名可以與型別同名（std 大量
		// 使用 `pool` / `doc` / `file` 這類名字），不得被當成型別引用。
		sc.push()
		defer sc.pop()
		for _, p := range s.Parameters {
			if p != nil {
				sc.bind(p.Name)
			}
		}
		for _, p := range s.Results {
			if p != nil {
				sc.bind(p.Name)
			}
		}
		if s.Body != nil {
			for _, bodyStmt := range s.Body.Statements {
				resolveMethodCallsInStmt(bodyStmt, sem, typeOwner, definedMethods, sc)
			}
		}
	case *parser.BlockStatement:
		sc.push()
		defer sc.pop()
		for _, bodyStmt := range s.Statements {
			resolveMethodCallsInStmt(bodyStmt, sem, typeOwner, definedMethods, sc)
		}
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		for _, bodyStmt := range blockMatchChildStatements(s) {
			resolveMethodCallsInStmt(bodyStmt, sem, typeOwner, definedMethods, sc)
		}
	case *parser.ForStatement:
		// 迭代變數是普通局部綁定（`doc <- docs:` 之後 doc 就是元素值）。
		sc.push()
		defer sc.pop()
		if s.IterRange != nil {
			sc.bind(s.IterRange.Variable)
		}
		if s.Condition != nil {
			s.Condition = resolveMethodCallsInExpr(s.Condition, sem, typeOwner, definedMethods, sc)
		}
		if s.Init != nil {
			resolveMethodCallsInStmt(s.Init, sem, typeOwner, definedMethods, sc)
		}
		if s.Update != nil {
			resolveMethodCallsInStmt(s.Update, sem, typeOwner, definedMethods, sc)
		}
		if s.Body != nil {
			for _, bodyStmt := range s.Body.Statements {
				resolveMethodCallsInStmt(bodyStmt, sem, typeOwner, definedMethods, sc)
			}
		}
	case *parser.ReturnStatement:
		if s.ReturnValue != nil {
			s.ReturnValue = resolveMethodCallsInExpr(s.ReturnValue, sem, typeOwner, definedMethods, sc)
		}
	}
}

// staticMethodTarget 回報 `typeName.method` 是否是一個可改寫的靜態形態方法
// 呼叫，命中時回傳完整限定名 `module.typeName.method`。
//
// 「靜態形態」指源碼把接收者自己寫在實參首位（`Type.method(recv, …)`），因此
// 改寫只補被呼叫者、不動實參。呼叫方必須先排除「typeName 其實是局部變數」
// 的情形（見 localScope）。
func staticMethodTarget(typeName, method string, typeOwner map[string]string, definedMethods map[string]bool) (string, bool) {
	for k, v := range typeOwner {
		if v != typeName {
			continue
		}
		fullName := k + "." + method
		if definedMethods[fullName] {
			return fullName, true
		}
	}
	return "", false
}

func resolveMethodCallsInExpr(expr parser.Expression, sem *parser.SemanticContext, typeOwner map[string]string, definedMethods map[string]bool, sc *localScope) parser.Expression {
	if expr == nil {
		return nil
	}
	switch e := expr.(type) {
	case *parser.CallExpression:
		// Rewrite Type.method(args) → module.Type.method(args) when Type is
		// a known user-defined struct type (in typeOwner) and the method
		// exists (module.Type.method is in definedMethods).
		// typeOwner 的 key 為 "module.name"，value 為 bareName。遍歷查找
		// value == typeName 的所有鍵，對每個候選 "module.name" 檢查方法是否存在。
		if dot, ok := e.Function.(*parser.DotExpression); ok {
			if recv, ok := dot.Receiver.(*parser.Identifier); ok {
				typeName := recv.Value
				if !strings.Contains(typeName, ".") {
					fullName, isStatic := staticMethodTarget(typeName, dot.Property, typeOwner, definedMethods)
					// 局部綁定優先於型別名。`doc = it` 之後的 `doc.get-str('b')` 是
					// 普通方法呼叫：接收者必須留在 AST 上（DotExpression）交給 MIR
					// 當 self。這裡若照靜態形態改寫，接收者會被整條丟掉（該形態要求
					// 呼叫方自己把它寫在實參首位），MIR 只好給缺失的 self 補零值
					// 常量。詳見 localScope 的註釋與 test-std/src/noml.no t-parse-obj。
					if isStatic && sc.bound(typeName) && dbgShadowSkip {
						fmt.Fprintf(os.Stderr, "[shadow-skip] %s.%s (would flatten to %s)\n",
							typeName, dot.Property, fullName)
					}
					if isStatic && !sc.bound(typeName) {
						e.Function = &parser.Identifier{
							Token: lexer.Token{Type: lexer.IDENT, Literal: fullName},
							Value: fullName,
						}
						// 這也是**方法呼叫**：源碼寫 `Type.method(recv, …)` 時，
						// 接收者是使用者自己寫在實參表首位的，改寫只是把被呼叫
						// 者補成完整限定名，實參不動 ⇒ Arguments[0] 仍是接收者，
						// 與攤平形態語意相同（故同樣記 CalleeMethod）。
						if sem != nil {
							sem.SetCallee(e, parser.CalleeMethod)
						}
					}
				}
			}
		}
		// Recurse into arguments and nested calls
		if innerCall, ok := e.Function.(*parser.CallExpression); ok {
			e.Function = resolveMethodCallsInExpr(innerCall, sem, typeOwner, definedMethods, sc)
		}
		for i, arg := range e.Arguments {
			e.Arguments[i] = resolveMethodCallsInExpr(arg, sem, typeOwner, definedMethods, sc)
		}
		return e
	case *parser.DotExpression:
		e.Receiver = resolveMethodCallsInExpr(e.Receiver, sem, typeOwner, definedMethods, sc)
		return e
	case *parser.InfixExpression:
		if e.Left != nil {
			e.Left = resolveMethodCallsInExpr(e.Left, sem, typeOwner, definedMethods, sc)
		}
		if e.Right != nil {
			e.Right = resolveMethodCallsInExpr(e.Right, sem, typeOwner, definedMethods, sc)
		}
		return e
	case *parser.PrefixExpression:
		if e.Right != nil {
			e.Right = resolveMethodCallsInExpr(e.Right, sem, typeOwner, definedMethods, sc)
		}
		return e
	case *parser.IndexExpression:
		if e.Left != nil {
			e.Left = resolveMethodCallsInExpr(e.Left, sem, typeOwner, definedMethods, sc)
		}
		if e.Index != nil {
			e.Index = resolveMethodCallsInExpr(e.Index, sem, typeOwner, definedMethods, sc)
		}
		return e
	case *parser.SurfaceMatch:
		// S1：糖形態 match。對應 IfExpression 分支：原地改寫各臂 Condition /
		// MultiValuePatterns / Body（不校 Matched）。
		for i := range e.Arms {
			arm := &e.Arms[i]
			if arm.Condition != nil {
				arm.Condition = resolveMethodCallsInExpr(arm.Condition, sem, typeOwner, definedMethods, sc)
			}
			for j, vp := range arm.MultiValuePatterns {
				if vp != nil {
					arm.MultiValuePatterns[j] = resolveMethodCallsInExpr(vp, sem, typeOwner, definedMethods, sc)
				}
			}
			if arm.Body != nil {
				for _, bs := range arm.Body.Statements {
					resolveMethodCallsInStmt(bs, sem, typeOwner, definedMethods, sc)
				}
			}
		}
		return e
	case *parser.IfExpression:
		if e.Condition != nil {
			e.Condition = resolveMethodCallsInExpr(e.Condition, sem, typeOwner, definedMethods, sc)
		}
		if e.Consequence != nil {
			for _, bs := range e.Consequence.Statements {
				resolveMethodCallsInStmt(bs, sem, typeOwner, definedMethods, sc)
			}
		}
		if e.Alternative != nil {
			for _, bs := range e.Alternative.Statements {
				resolveMethodCallsInStmt(bs, sem, typeOwner, definedMethods, sc)
			}
		}
		return e
	case *parser.ConditionalExpression:
		if e.Condition != nil {
			e.Condition = resolveMethodCallsInExpr(e.Condition, sem, typeOwner, definedMethods, sc)
		}
		if e.Consequence != nil {
			e.Consequence = resolveMethodCallsInExpr(e.Consequence, sem, typeOwner, definedMethods, sc)
		}
		if e.Alternative != nil {
			e.Alternative = resolveMethodCallsInExpr(e.Alternative, sem, typeOwner, definedMethods, sc)
		}
		return e
	}
	return expr
}
func structFieldTypeString(f *parser.StructField) string {
	if f.Type == nil {
		return ""
	}
	typeStr := f.Type.String()
	// If f.Type is already an ArrayType or SliceType, its String() already
	// includes the [N] or [] prefix. Only apply the prefix for legacy fields
	// where Type is a plain named type with separate ArraySize/IsSlice flags.
	switch f.Type.(type) {
	case *parser.ArrayType, *parser.SliceType:
		return typeStr
	}
	if f.ArraySize > 0 {
		return fmt.Sprintf("[%d]%s", f.ArraySize, typeStr)
	}
	if f.IsSlice {
		return "[]" + typeStr
	}
	return typeStr
}
func collectStructFields(program *parser.Program) map[string]map[string]string {
	result := make(map[string]map[string]string)
	for _, stmt := range program.Statements {
		sd, ok := stmt.(*parser.StructDefinition)
		if !ok {
			continue
		}
		fields := make(map[string]string)
		for _, f := range sd.Fields {
			if typeStr := structFieldTypeString(f); typeStr != "" {
				fields[f.Name] = typeStr
			}
		}
		result[sd.Name] = fields
	}
	return result
}
func collectConcreteTypeAliases(program *parser.Program) map[string]string {
	result := make(map[string]string)
	for _, stmt := range program.Statements {
		ta, ok := stmt.(*parser.TypeAlias)
		if !ok {
			continue
		}
		// Skip union aliases (ta.Union != nil) and function-type aliases
		// (ta.Type is *parser.FunctionType, handled separately as fnTypeAliases).
		if ta.Type == nil || ta.Union != nil {
			continue
		}
		if _, ok := ta.Type.(*parser.FunctionType); ok {
			continue
		}
		result[ta.Name] = ta.Type.String()
	}
	return result
}
func resolveSelfInStmt(stmt parser.Statement, selfType string, structFields map[string]map[string]string) {
	switch s := stmt.(type) {
	case *parser.ExpressionStatement:
		if s.Expression != nil {
			resolveSelfInExpr(s.Expression, selfType, structFields)
		}
	case *parser.LetStatement:
		if s.Value != nil {
			resolveSelfInExpr(s.Value, selfType, structFields)
		}
	case *parser.MultiAssignStatement:
		if s.Value != nil {
			resolveSelfInExpr(s.Value, selfType, structFields)
		}
	case *parser.FunctionDefinition:
		if s.Body != nil {
			for _, bodyStmt := range s.Body.Statements {
				resolveSelfInStmt(bodyStmt, selfType, structFields)
			}
		}
	case *parser.BlockStatement:
		for _, bodyStmt := range s.Statements {
			resolveSelfInStmt(bodyStmt, selfType, structFields)
		}
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		for _, bodyStmt := range blockMatchChildStatements(s) {
			resolveSelfInStmt(bodyStmt, selfType, structFields)
		}
	case *parser.ForStatement:
		if s.Condition != nil {
			resolveSelfInExpr(s.Condition, selfType, structFields)
		}
		if s.Body != nil {
			for _, bodyStmt := range s.Body.Statements {
				resolveSelfInStmt(bodyStmt, selfType, structFields)
			}
		}
	case *parser.ReturnStatement:
		if s.ReturnValue != nil {
			resolveSelfInExpr(s.ReturnValue, selfType, structFields)
		}
	}
}
func resolveSelfInExpr(expr parser.Expression, selfType string, structFields map[string]map[string]string) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *parser.CallExpression:
		if dot, ok := e.Function.(*parser.DotExpression); ok {
			// Case 1: self.method(args) → StructType.method(self, args)
			if recv, ok := dot.Receiver.(*parser.Identifier); ok && recv.Value == "self" {
				// Don't rewrite builtin methods on builtin types (e.g. []byte.len,
				// []i64.len, str.len). Builtins are handled by the codegen via
				// DotExpression dispatch + ForwardFunc. Rewriting them to
				// Type.method(self, ...) would create undefined function calls
				// (e.g. _LB__RB_byte.len) or bypass the inline field-access path.
				isBuiltinMethodOnBuiltinType := false
				if strings.HasPrefix(selfType, "[]") {
					if builtin.FindBuiltinMethod("vec."+dot.Property) != nil ||
						builtin.FindBuiltinMethod(dot.Property) != nil ||
						builtin.FindBuiltinMethod(selfType+"."+dot.Property) != nil {
						isBuiltinMethodOnBuiltinType = true
					}
				} else if ty.IsContainerRaw(selfType) {
					if builtin.FindBuiltinMethod("arr."+dot.Property) != nil ||
						builtin.FindBuiltinMethod(selfType+"."+dot.Property) != nil {
						isBuiltinMethodOnBuiltinType = true
					}
				} else if selfType == "str" || selfType == "byte" || selfType == "char" || selfType == "bool" ||
					selfType == "i64" || selfType == "u64" || selfType == "i32" || selfType == "u32" ||
					selfType == "i16" || selfType == "u16" || selfType == "i8" || selfType == "u8" ||
					selfType == "f64" || selfType == "f32" {
					if builtin.FindBuiltinMethod(selfType+"."+dot.Property) != nil ||
						builtin.FindBuiltinMethod(dot.Property) != nil {
						isBuiltinMethodOnBuiltinType = true
					}
				}
				if !isBuiltinMethodOnBuiltinType {
					concreteName := selfType + "." + dot.Property
					e.Function = &parser.Identifier{
						Token: lexer.Token{Type: lexer.IDENT, Literal: concreteName},
						Value: concreteName,
					}
					receiverArg := &parser.Identifier{
						Token: recv.Token,
						Value: "self",
					}
					e.Arguments = append([]parser.Expression{receiverArg}, e.Arguments...)
				}
			}
			// Case 2: .field.method(args) → FieldType.method(.field, args)
			// where .field is self.field (DotExpression with Receiver=Identifier{"self"})
			if innerDot, ok := dot.Receiver.(*parser.DotExpression); ok {
				if innerRecv, ok := innerDot.Receiver.(*parser.Identifier); ok && innerRecv.Value == "self" {
					fieldName := innerDot.Property
					if fields, ok := structFields[selfType]; ok {
						if fieldType, ok := fields[fieldName]; ok {
							// Don't rewrite builtin methods on slice/array types
							// (e.g. []byte.push, []i64.len, [N]byte.zero).
							// Builtins are handled by the codegen via DotExpression
							// dispatch + ForwardFunc. Rewriting them to
							// []T.method(field, ...) would create undefined function calls.
							isBuiltinMethod := false
							if strings.HasPrefix(fieldType, "[]") {
								if builtin.FindBuiltinMethod("vec."+dot.Property) != nil ||
									builtin.FindBuiltinMethod(dot.Property) != nil ||
									builtin.FindBuiltinMethod(fieldType+"."+dot.Property) != nil {
									isBuiltinMethod = true
								}
							} else if ty.IsContainerRaw(fieldType) {
								if builtin.FindBuiltinMethod("arr."+dot.Property) != nil ||
									builtin.FindBuiltinMethod(fieldType+"."+dot.Property) != nil {
									isBuiltinMethod = true
								}
							}
							if !isBuiltinMethod {
								concreteName := fieldType + "." + dot.Property
								e.Function = &parser.Identifier{
									Token: lexer.Token{Type: lexer.IDENT, Literal: concreteName},
									Value: concreteName,
								}
								// receiver arg: .field (= self.field)
								receiverArg := &parser.DotExpression{
									Token:    innerDot.Token,
									Property: fieldName,
									Receiver: &parser.Identifier{
										Token: lexer.Token{Type: lexer.IDENT, Literal: "self"},
										Value: "self",
									},
								}
								e.Arguments = append([]parser.Expression{receiverArg}, e.Arguments...)
							}
						}
					}
				}
			}
			// Case 3: .field[i].method(args) → ElementType.method(.field[i], args)
			// where .field is self.field and field is an array type [N]T
			if idxExpr, ok := dot.Receiver.(*parser.IndexExpression); ok {
				if innerDot, ok := idxExpr.Left.(*parser.DotExpression); ok {
					if innerRecv, ok := innerDot.Receiver.(*parser.Identifier); ok && innerRecv.Value == "self" {
						fieldName := innerDot.Property
						if fields, ok := structFields[selfType]; ok {
							if fieldType, ok := fields[fieldName]; ok {
								// fieldType 形如 "[N]T" — 提取元素型別 T
								closingIdx := strings.LastIndex(fieldType, "]")
								if closingIdx >= 0 && closingIdx+1 < len(fieldType) {
									elemType := fieldType[closingIdx+1:]
									concreteName := elemType + "." + dot.Property
									e.Function = &parser.Identifier{
										Token: lexer.Token{Type: lexer.IDENT, Literal: concreteName},
										Value: concreteName,
									}
									// receiver arg: .field[i] (= self.field[i])
									receiverArg := &parser.IndexExpression{
										Token: idxExpr.Token,
										Left: &parser.DotExpression{
											Token:    innerDot.Token,
											Property: fieldName,
											Receiver: &parser.Identifier{
												Token: lexer.Token{Type: lexer.IDENT, Literal: "self"},
												Value: "self",
											},
										},
										Index: idxExpr.Index,
									}
									e.Arguments = append([]parser.Expression{receiverArg}, e.Arguments...)
								}
							}
						}
					}
				}
			}
		}
		if innerCall, ok := e.Function.(*parser.CallExpression); ok {
			resolveSelfInExpr(innerCall, selfType, structFields)
		}
		for _, arg := range e.Arguments {
			resolveSelfInExpr(arg, selfType, structFields)
		}
	case *parser.InfixExpression:
		resolveSelfInExpr(e.Left, selfType, structFields)
		resolveSelfInExpr(e.Right, selfType, structFields)
	case *parser.PrefixExpression:
		resolveSelfInExpr(e.Right, selfType, structFields)
	case *parser.SurfaceMatch:
		// S1：糖形態 match。對應 IfExpression 分支：只走各臂 Body（不校 Condition /
		// Matched，與降糖 IfExpression 只走 Consequence/Alternative 一致）。
		for i := range e.Arms {
			arm := &e.Arms[i]
			if arm.Body != nil {
				for _, s := range arm.Body.Statements {
					resolveSelfInStmt(s, selfType, structFields)
				}
			}
		}
	case *parser.IfExpression:
		if e.Consequence != nil {
			for _, s := range e.Consequence.Statements {
				resolveSelfInStmt(s, selfType, structFields)
			}
		}
		if e.Alternative != nil {
			for _, s := range e.Alternative.Statements {
				resolveSelfInStmt(s, selfType, structFields)
			}
		}
	case *parser.GroupedExpression:
		resolveSelfInExpr(e.Expression, selfType, structFields)
	case *parser.ConditionalExpression:
		resolveSelfInExpr(e.Condition, selfType, structFields)
		resolveSelfInExpr(e.Consequence, selfType, structFields)
		resolveSelfInExpr(e.Alternative, selfType, structFields)
	}
}
func isConstantExpr(expr parser.Expression) bool {
	switch expr.(type) {
	case *parser.IntegerLiteral:
		return true
	case *parser.FloatLiteral:
		return true
	case *parser.StringLiteral:
		return true
	}
	return false
}
func isConstantName(name string) bool {
	if name == "" {
		return false
	}
	if name[0] < 'A' || name[0] > 'Z' {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' {
			return false
		}
	}
	return true
}
func matchesTargetPlatform(platformKeys []string, goos, goarch string) bool {
	if len(platformKeys) == 0 {
		return true
	}
	if goos == "" || goarch == "" {
		return true // 未設定目標平台，接受所有（向後相容）
	}
	targetKey := pkg.PlatformKeyFor(goos, goarch)
	if targetKey == "" {
		return true // 不支援的平台，接受所有
	}
	for _, pk := range platformKeys {
		if pk == targetKey {
			return true
		}
	}
	return false
}
func resolveModuleConstants(program *parser.Program, constants map[string]parser.Expression) {
	if len(constants) == 0 {
		return
	}
	for _, stmt := range program.Statements {
		resolveModuleConstantsInStmt(stmt, constants, nil)
	}
}
func resolveModuleConstantsInStmt(stmt parser.Statement, constants map[string]parser.Expression, locals map[string]bool) {
	switch s := stmt.(type) {
	case *parser.ExpressionStatement:
		if s.Expression != nil {
			s.Expression = resolveModuleConstantsInExpr(s.Expression, constants, locals)
		}
	case *parser.LetStatement:
		if s.Value != nil {
			s.Value = resolveModuleConstantsInExpr(s.Value, constants, locals)
		}
	case *parser.MultiAssignStatement:
		if s.Value != nil {
			s.Value = resolveModuleConstantsInExpr(s.Value, constants, locals)
		}
	case *parser.FunctionDefinition:
		if s.Body != nil {
			funcLocals := make(map[string]bool)
			if locals != nil {
				for k, v := range locals {
					funcLocals[k] = v
				}
			}
			for _, p := range s.Parameters {
				funcLocals[p.Name] = true
			}
			for _, r := range s.Results {
				if r.Name != "" {
					funcLocals[r.Name] = true
				}
			}
			collectLocalNames(s.Body, funcLocals)
			for _, bodyStmt := range s.Body.Statements {
				resolveModuleConstantsInStmt(bodyStmt, constants, funcLocals)
			}
		}
	case *parser.BlockStatement:
		for _, bodyStmt := range s.Statements {
			resolveModuleConstantsInStmt(bodyStmt, constants, locals)
		}
	case *parser.BlockMatchStatement:
		// 塊 match 的主體 / 臂體與一般區塊同口徑下鑽。
		for _, bodyStmt := range blockMatchChildStatements(s) {
			resolveModuleConstantsInStmt(bodyStmt, constants, locals)
		}
	case *parser.ForStatement:
		if s.Condition != nil {
			s.Condition = resolveModuleConstantsInExpr(s.Condition, constants, locals)
		}
		if s.Init != nil {
			resolveModuleConstantsInStmt(s.Init, constants, locals)
		}
		if s.Update != nil {
			resolveModuleConstantsInStmt(s.Update, constants, locals)
		}
		if s.Body != nil {
			for _, bodyStmt := range s.Body.Statements {
				resolveModuleConstantsInStmt(bodyStmt, constants, locals)
			}
		}
	case *parser.ReturnStatement:
		if s.ReturnValue != nil {
			s.ReturnValue = resolveModuleConstantsInExpr(s.ReturnValue, constants, locals)
		}
	}
}
func collectLocalNames(block *parser.BlockStatement, locals map[string]bool) {
	if block == nil {
		return
	}
	for _, stmt := range block.Statements {
		if ls, ok := stmt.(*parser.LetStatement); ok && ls.Name != nil {
			locals[ls.Name.Value] = true
		}
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			if fd.Body != nil {
				for _, p := range fd.Parameters {
					locals[p.Name] = true
				}
				for _, r := range fd.Results {
					if r.Name != "" {
						locals[r.Name] = true
					}
				}
				collectLocalNames(fd.Body, locals)
			}
		}
		if fs, ok := stmt.(*parser.ForStatement); ok {
			if fs.Init != nil {
				if ls, ok := fs.Init.(*parser.LetStatement); ok && ls.Name != nil {
					locals[ls.Name.Value] = true
				}
			}
			if fs.Body != nil {
				if fs.IterRange != nil && fs.IterRange.Variable != "" {
					locals[fs.IterRange.Variable] = true
				}
				collectLocalNames(fs.Body, locals)
			}
		}
		if bs, ok := stmt.(*parser.BlockStatement); ok {
			collectLocalNames(bs, locals)
		}
	}
}
func resolveModuleConstantsInExpr(expr parser.Expression, constants map[string]parser.Expression, locals map[string]bool) parser.Expression {
	if expr == nil {
		return nil
	}
	switch e := expr.(type) {
	case *parser.Identifier:
		// Skip option type variant names (ok/nil/err) — these are built-in
		// keywords used in match patterns and must never be replaced by
		// module constants, even if a module happens to define a top-level
		// or local variable with the same name.
		if e.Value == "ok" || e.Value == "nil" || e.Value == "err" {
			return e
		}
		// Skip local variables — they shadow module constants
		if locals != nil && locals[e.Value] {
			return e
		}
		if lit, ok := constants[e.Value]; ok {
			return lit
		}
		return e
	case *parser.CallExpression:
		e.Function = resolveModuleConstantsInExpr(e.Function, constants, locals)
		for i, arg := range e.Arguments {
			e.Arguments[i] = resolveModuleConstantsInExpr(arg, constants, locals)
		}
		return e
	case *parser.InfixExpression:
		if e.Left != nil {
			e.Left = resolveModuleConstantsInExpr(e.Left, constants, locals)
		}
		if e.Right != nil {
			e.Right = resolveModuleConstantsInExpr(e.Right, constants, locals)
		}
		return e
	case *parser.PrefixExpression:
		if e.Right != nil {
			e.Right = resolveModuleConstantsInExpr(e.Right, constants, locals)
		}
		return e
	case *parser.ConditionalExpression:
		if e.Condition != nil {
			e.Condition = resolveModuleConstantsInExpr(e.Condition, constants, locals)
		}
		if e.Consequence != nil {
			e.Consequence = resolveModuleConstantsInExpr(e.Consequence, constants, locals)
		}
		if e.Alternative != nil {
			e.Alternative = resolveModuleConstantsInExpr(e.Alternative, constants, locals)
		}
		return e
	case *parser.SurfaceMatch:
		// S1：糖形態 match。對應 IfExpression 分支：原地改寫各臂 Condition /
		// MultiValuePatterns / Body（不校 Matched）。
		for i := range e.Arms {
			arm := &e.Arms[i]
			if arm.Condition != nil {
				arm.Condition = resolveModuleConstantsInExpr(arm.Condition, constants, locals)
			}
			for j, vp := range arm.MultiValuePatterns {
				if vp != nil {
					arm.MultiValuePatterns[j] = resolveModuleConstantsInExpr(vp, constants, locals)
				}
			}
			if arm.Body != nil {
				for _, bodyStmt := range arm.Body.Statements {
					resolveModuleConstantsInStmt(bodyStmt, constants, locals)
				}
			}
		}
		return e
	case *parser.IfExpression:
		if e.Condition != nil {
			e.Condition = resolveModuleConstantsInExpr(e.Condition, constants, locals)
		}
		if e.Consequence != nil {
			for _, bodyStmt := range e.Consequence.Statements {
				resolveModuleConstantsInStmt(bodyStmt, constants, locals)
			}
		}
		if e.Alternative != nil {
			for _, bodyStmt := range e.Alternative.Statements {
				resolveModuleConstantsInStmt(bodyStmt, constants, locals)
			}
		}
		return e
	case *parser.GroupedExpression:
		if e.Expression != nil {
			e.Expression = resolveModuleConstantsInExpr(e.Expression, constants, locals)
		}
		return e
	case *parser.IndexExpression:
		if e.Left != nil {
			e.Left = resolveModuleConstantsInExpr(e.Left, constants, locals)
		}
		if e.Index != nil {
			e.Index = resolveModuleConstantsInExpr(e.Index, constants, locals)
		}
		return e
	case *parser.SliceExpression:
		if e.Left != nil {
			e.Left = resolveModuleConstantsInExpr(e.Left, constants, locals)
		}
		if e.Range != nil {
			if e.Range.Start != nil {
				e.Range.Start = resolveModuleConstantsInExpr(e.Range.Start, constants, locals)
			}
			if e.Range.End != nil {
				e.Range.End = resolveModuleConstantsInExpr(e.Range.End, constants, locals)
			}
		}
		return e
	case *parser.AssignExpression:
		if e.Left != nil {
			e.Left = resolveModuleConstantsInExpr(e.Left, constants, locals)
		}
		if e.Value != nil {
			e.Value = resolveModuleConstantsInExpr(e.Value, constants, locals)
		}
		return e
	default:
		return e
	}
}
func funcSigFromDef(fd *parser.FunctionDefinition) *funcSig {
	params := make([]paramInfo, len(fd.Parameters))
	for i, p := range fd.Parameters {
		t := ""
		if p != nil && p.Type != nil {
			t = p.Type.String()
		}
		params[i] = paramInfo{Name: p.Name, Type: t}
	}
	// Method definitions have self as the first output parameter (Results[0]).
	// Exclude it from ResultTypes so return-count validation (lookupReturnCount)
	// sees the real number of return values, not including the implicit self.
	resultParams := fd.Results
	if fd.IsMethodDef && len(resultParams) > 0 && resultParams[0].Name == "self" {
		resultParams = resultParams[1:]
	}
	results := make([]paramInfo, len(resultParams))
	for i, r := range resultParams {
		t := ""
		if r != nil && r.Type != nil {
			t = r.Type.String()
		}
		results[i] = paramInfo{Name: r.Name, Type: t}
	}
	return &funcSig{ParamTypes: params, ResultTypes: results, IsMethod: fd.IsMethodDef, Variadic: fd.IsVariadic, TrackCaller: fd.TrackCaller}
}
func funcSigFirstReturnType(sig *funcSig) string {
	if sig == nil || len(sig.ResultTypes) == 0 {
		return ""
	}
	return sig.ResultTypes[0].Type
}

type funcSig struct {
	ParamTypes []paramInfo
	// IsMethod marks a callee declared as a method (`T.name = (...)`, i.e. the
	// AST's IsMethodDef / HIR's FlagMethod). The arity checks subtract one for
	// the implicit `self` receiver — but ONLY for methods. A plain function may
	// perfectly well have a first parameter named `self` (the `pr { ... }` /
	// `co { ... }` closure lift names its captured receiver exactly that), and
	// subtracting there would declare the callee zero-arity and reject the one
	// real argument (`uea62he5`).
	IsMethod bool
	// Variadic marks a `f (a ..T)` callee: its LAST parameter is a spread that
	// absorbs any number of trailing arguments, so the parameter count puts no
	// upper bound on the argument count and the arguments past the spread are
	// checked against the spread's ELEMENT type. Set from FunctionDefinition
	// (funcSigFromDef), not inferred from the `[]T` spelling — a plain slice
	// parameter is written the same way and must keep the strict count.
	Variadic    bool
	ResultTypes []paramInfo
	// TrackCaller marks a `#{track-caller}` callee: its LAST parameter is the
	// caller-location slot, which the caller may omit and the MIR lowerer fills
	// in. It is the ONLY sanctioned arity relaxation now that parameter default
	// values are gone. Set from FunctionDefinition.TrackCaller (AST path) and
	// from hir.FlagTrackCaller (HIR path); both derive from the same annotation,
	// so the shadow double-run sees identical signatures.
	TrackCaller bool
}

// genericParamSetOf 返回函式的型別參數集合（nil 表示不是泛型模板）。
//
// 兩條來源：
//   - fd.GenericParams：顯式 `#{generic=[K,V]}` 或 parser 的 detectImplicitGeneric
//     從參數型別（`xs []t`）推出來的隱式參數；
//   - 方法名以 '[' 開頭的形式（`[]t.pop`、`[n]t.count`）：`]` 之後、「.」之前的
//     那一段就是元素型別，通常是單字母型別參數。
//
// 只收單字母名：`[]i64.push` 這種具體型別的 `i64` 不是參數，收進來會讓
// `i64` 被判成「未知」，反而放過真正的錯誤。
func genericParamSetOf(fd *parser.FunctionDefinition) map[string]bool {
	m := make(map[string]bool, 2)
	for _, gp := range fd.GenericParams {
		if gp != nil && gp.Value != "" {
			m[gp.Value] = true
		}
	}
	if len(m) == 0 && strings.HasPrefix(fd.Name, "[") {
		if j := strings.IndexByte(fd.Name, ']'); j > 0 {
			rest := fd.Name[j+1:]
			if k := strings.IndexByte(rest, '.'); k > 0 {
				rest = rest[:k]
			}
			if len(rest) == 1 {
				m[rest] = true
			}
		}
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

var validationStructFields map[string]map[string]string

// validationGenericParams 是「當前正在檢查的函式」的型別參數名集合（如 `t`、
// `K`、`V`）。由 runTypesCore 在進入每個函式前設定，非泛型函式設 nil。
//
// 用途只有一個：泛型模板函式體現在也照常接受型別檢查（見 runTypesCore 的
// 說明），而檢查器在特化前無法知道 `t` 與 `i64` 是否相容。凡是「來源或目標
// 型別裡出現了型別參數」的相容性判定，一律向寬鬆方向失敗 —— 否則
// `(v t) (k i64) { k = v + v }` 這種完全合法的泛型寫法會被誤報成
// 「cannot assign t value to i64 variable」。
//
// 受 validationMu 保護（與 validationStructFields 同一個臨界區）。
var validationGenericParams map[string]bool

// typeMentionsGenericParam 報告型別串 t 是否含當前函式的型別參數。
//
// 逐段切出「連續 ASCII 字母」的 token 再比對：型別可能寫成 `[]t`、`?t`、
// `[n]t`、`map[K]V`，也有 `mod.t` 這種模組限定拼法（那段 `t` 若真是模組名
// 就會誤判，但型別參數名是單字母、模組名不會 —— 這是可接受的極小代價）。
func typeMentionsGenericParam(t string) bool {
	if len(validationGenericParams) == 0 || t == "" {
		return false
	}
	start := -1
	for i := 0; i <= len(t); i++ {
		isAlpha := i < len(t) && ((t[i] >= 'a' && t[i] <= 'z') || (t[i] >= 'A' && t[i] <= 'Z'))
		if isAlpha {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			if validationGenericParams[t[start:i]] {
				return true
			}
			start = -1
		}
	}
	return false
}

// validationMu protects validationStructFields, validationConcreteTypeAliases,
// validationFuncTypes, and validationStructNames from concurrent writes during
// parallel vet/build (e.g. LSP server processes multiple documents concurrently).
// Without the mutex, parallel goroutines racing on the map writes cause
// "concurrent map writes" fatal panics.
var validationMu sync.Mutex

func isValidationIntType(t string) bool {
	switch t {
	case "i8", "i16", "i32", "i64", "i128", "u8", "u16", "u32", "u64", "u128":
		return true
	}
	return false
}

type paramInfo struct {
	Name string
	Type string
}

func intTypeBits(t string) int {
	switch t {
	case "i8", "u8", "byte":
		return 8
	case "i16", "u16":
		return 16
	case "i32", "u32":
		return 32
	case "i64", "u64":
		return 64
	case "i128", "u128":
		return 128
	}
	return 0
}
func findPackageRootFromFile(filePath string) string {
	dir := filepath.Dir(filePath)
	for {
		cfgFile := filepath.Join(dir, pkg.PackageManifestName)
		if _, err := os.Stat(cfgFile); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// multiOptionResultTraceID is the stable diagnostic id of
// ValidateMultiOptionResults.
//
// It is a hardcoded literal rather than "5aalfwdd": PLACEHOLDER is rewritten
// by scripts/stamp_traceid.sh for the files listed in Makefile's
// TRACE_ID_FILES, so a validator that later moves to a new file would silently
// keep the literal. A hardcoded id is stable wherever the code lives.
const multiOptionResultTraceID = "moptres1"

// ValidateMultiOptionResults enforces that a function declares AT MOST ONE
// option (`?T`) result parameter.
//
// `?T` is nolang's error channel and it is a SINGLE channel: `?=` in the body
// returns early and deposits the failure into that one result. With two option
// results the compiler can only fill the first, so the caller receives a
// half-populated tuple with no way to tell which value carries the error.
// Measured on the pre-rule compiler:
//
//	pair = () (a ?i64, b ?i64) {
//	    a = ok(1)
//	    v ?= boom()          ; boom() returns err('boom')
//	    a = v
//	    b = ok(2)
//	}
//	x, y = pair()            ; -> x = err('boom'), y = nil   (b never assigned)
//
// Independent values stay expressible: declare them as plain types and keep
// the single `?T` as the error channel (docs/docs/lang/syntax.md, 多返回值模式).
//
// Scope: FunctionDefinition and ExternStatement. A FunctionLiteral cannot
// declare a result list — `f = (x i64) (r i64) { ... }` is normalised into a
// FunctionDefinition, and a literal in argument position is a parse error — so
// there is no third shape to cover. `parser.FunctionType` (a first-class
// function signature) is deliberately out of scope: a multi-result function
// type does not parse at any declaration site today (`cb ()() (a ?i64, b ?i64)`
// is read as a call expression), and the corpus contains no function type with
// a result list at all. If that becomes expressible, extend this walk rather
// than leaving the hole.
func ValidateMultiOptionResults(program *parser.Program) []ValidateResult {
	if program == nil {
		return nil
	}
	var results []ValidateResult
	// Generated clones (monomorphised instances, union variants) copy the
	// template's token positions, so a position-keyed dedupe collapses them
	// onto the single diagnostic the author can act on. A name-keyed skip
	// ("name contains __") would instead exempt a USER function that happens
	// to carry a double underscore.
	seen := make(map[string]bool)
	add := func(file string, tok lexer.Token, name string, optNames []string) {
		key := fmt.Sprintf("%s\x00%d\x00%d", file, tok.Line, tok.Column)
		if seen[key] {
			return
		}
		seen[key] = true
		quoted := make([]string, len(optNames))
		for i, n := range optNames {
			quoted[i] = "'" + n + "'"
		}
		results = append(results, ValidateResult{
			TraceID: "moptres1",
			File:    file,
			Line:    tok.Line,
			Column:  tok.Column,
			Message: fmt.Sprintf("function '%s' declares %d option (?T) results (%s); "+
				"only one result may be ?T — the option result is the error channel, "+
				"so `?=` can only report into one of them",
				name, len(optNames), strings.Join(quoted, ", ")),
		})
	}
	check := func(file string, tok lexer.Token, name string, rs []*parser.Parameter) {
		var optNames []string
		for _, r := range rs {
			if r == nil || r.Type == nil {
				continue
			}
			if isOptionResultType(r.Type) {
				optNames = append(optNames, r.Name)
			}
		}
		if len(optNames) > 1 {
			add(file, tok, name, optNames)
		}
	}
	for _, stmt := range program.Statements {
		switch s := stmt.(type) {
		case *parser.FunctionDefinition:
			// declaredResults drops a method's implicit `self` receiver: it is
			// an out-param the caller aliases to its receiver, not a value the
			// call produces, so it must not count towards the option budget.
			check(program.Sem.SourceFileOf(s), s.Token, s.Name, declaredResults(s))
		case *parser.ExternStatement:
			name := ""
			if s.Name != nil {
				name = s.Name.Value
			}
			check(program.Sem.SourceFileOf(s), s.Token, name, s.Results)
		}
	}
	return results
}

// isOptionResultType reports whether t denotes an option type (`?T`).
//
// The type assertion is the precise test; the string fallback covers a spelling
// that wraps a NullableType in another Type node. An alias to an option is not
// detected, which is deliberate: `maybe = ?i64` is not expressible in the
// corpus and resolving aliases here would duplicate ValidateUnionTypes' job.
func isOptionResultType(t parser.Type) bool {
	if t == nil {
		return false
	}
	if _, ok := t.(*parser.NullableType); ok {
		return true
	}
	return ty.IsOptionRaw(t.String())
}
