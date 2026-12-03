package checker

// unknown_field_test.go — 「接收者型別已知是 struct，卻沒有這個成員」的
// checker 側回歸測試（見 unknown_field.go 開頭的動機）。
//
// 這條檢查的全部價值在於**不誤報**：它是新加的硬錯誤，一旦對合法寫法開火，
// 整個 std / tests 語料會一起紅。所以這裡的負例（方法、內建方法、型別不明、
// 空欄位集）比正例更重要。

import (
	"strings"
	"testing"
)

// TestUnknownFieldReported 正例：`box` 只有 xs，`b.nope` 必須報，
// 且文案同時點名型別與成員名（使用者要能一眼看出打錯哪個字）。
func TestUnknownFieldReported(t *testing.T) {
	src := `box {
    xs []i64
}

probe = () {
    b box = box{}
    io.outln(b.nope)
}`
	prog := parseProg(t, src)
	res := ValidateUnknownFields(prog)
	if len(res) != 1 {
		t.Fatalf("expected exactly 1 report, got %d: %+v", len(res), res)
	}
	r := res[0]
	if !strings.Contains(r.Message, "nope") || !strings.Contains(r.Message, "box") {
		t.Errorf("message must name both the struct and the member, got %q", r.Message)
	}
	if r.Line != 7 {
		t.Errorf("line = %d, want 7 (the `b.nope` read)", r.Line)
	}
}

// TestUnknownFieldAllowsRealMembers 負例：真欄位 / 真方法 / 內建方法名
// 一個都不能報 —— 這是誤報的主要來源。
func TestUnknownFieldAllowsRealMembers(t *testing.T) {
	src := `box {
    xs []i64
}

box.get = () (r i64) {
    r = .xs.len()
}

probe = () {
    b box = box{}
    b.xs = with-len(0)
    n = b.get()
    io.outln(n)
    io.outln(b.xs.len())
    io.outln('done')
}`
	prog := parseProg(t, src)
	if res := ValidateUnknownFields(prog); len(res) != 0 {
		t.Fatalf("real members must not be reported, got %+v", res)
	}
}

// TestUnknownFieldSkipsUnknownReceiver 負例：接收者型別推不出來就放行。
// `make()` 的回傳型別在此檔案裡查不到（沒有 funcTypes 傳入），`x.foo` 只能沉默；
// 這也是「寧可漏報」那條口徑的具體體現。
func TestUnknownFieldSkipsUnknownReceiver(t *testing.T) {
	src := `probe = () {
    x = unknown-call()
    io.outln(x.whatever)
}`
	prog := parseProg(t, src)
	if res := ValidateUnknownFields(prog); len(res) != 0 {
		t.Fatalf("unknown receiver type must be skipped, got %+v", res)
	}
}

// TestUnknownFieldSkipsEmptyFieldSet 負例：欄位集為空的 struct 不判定。
// `collectStructFields` 對「無法字串化的欄位」會跳過，空 map 分不清
// 「這個 struct 真的沒有欄位」與「欄位全沒登記」，拿它判定只會製造噪音。
func TestUnknownFieldSkipsEmptyFieldSet(t *testing.T) {
	src := `empty-struct {
}

probe = () {
    e empty-struct = empty-struct{}
    io.outln(e.anything)
}`
	prog := parseProg(t, src)
	if res := ValidateUnknownFields(prog); len(res) != 0 {
		t.Fatalf("empty field set must be skipped, got %+v", res)
	}
}

// TestUnknownFieldCoversParameters 正例：參數（而不只是區域 let）也要能被判定。
// 參數型別走 declTypeOfRaw 登記，漏了這條就只剩「區域變數」一種形態可查，
// 而 std 裡絕大多數的成員存取都掛在參數上。
func TestUnknownFieldCoversParameters(t *testing.T) {
	src := `box {
    xs []i64
}

probe = (b box) {
    io.outln(b.nope)
}`
	prog := parseProg(t, src)
	res := ValidateUnknownFields(prog)
	if len(res) != 1 {
		t.Fatalf("expected 1 report through the parameter, got %d: %+v", len(res), res)
	}
}

// TestUnknownMethodCallReported 正例：**方法呼叫位置的 callee 也要判定**。
// `b.nope()` 打錯方法名以前完全不查（怕與欄位讀取混淆），代價是同一個錯誤
// 靜默到 MIR 才以 bug #85 / str-len missing receiver 之類的面具炸開。
func TestUnknownMethodCallReported(t *testing.T) {
	src := `box {
    xs []i64
}

box.get = () (r i64) {
    r = .xs.len()
}

probe = () {
    b box = box{}
    io.outln(b.nope())
}`
	prog := parseProg(t, src)
	res := ValidateUnknownFields(prog)
	if len(res) != 1 {
		t.Fatalf("expected exactly 1 report for the wrong method name, got %d: %+v", len(res), res)
	}
	r := res[0]
	if !strings.Contains(r.Message, "nope") || !strings.Contains(r.Message, "box") {
		t.Errorf("message must name both the struct and the method, got %q", r.Message)
	}
	if r.Line != 11 {
		t.Errorf("line = %d, want 11 (the `b.nope()` call)", r.Line)
	}
}

// TestUnknownMethodCallAllowsRealAndBuiltinMethods 負例：這一條的價值全在此。
// 方法呼叫位置一旦開火，合法的三類寫法都必須放行：
//   - 真方法（`b.get()`，同一檔案宣告）
//   - 限定名形式的內建方法（`s.eq(x, n)` / `s.clear()`，BuiltinMethodList 裡
//     記的是 `str.eq` / `str.clear`，成員名只有 `eq` / `clear`）
//   - `.zero()`（沒有 BuiltinMethod 條目，codegen 直接發 memset 到接收者）
//
// TestTopLevelLetTypesSnapshotScope 钉住 checkDot 顶层补断快照的边界：
// 只收「呼叫回傳」的頂層 let（原始缺陷 `d = noml.new()` 的形态），刻意不收
// struct 字面量（`n = annotated{}`）——合併語料常見同名變數先標註再改指派，
// 收字面量會與「每句空作用域」語義衝突而誤報（tests/field.no）。
func TestTopLevelLetTypesSnapshotScope(t *testing.T) {
	src := `box {
    xs []i64
}

; 跨模組呼叫走 embeddedStdFuncSigs（noml.new → doc），是原始缺陷的形態。
d = noml.new()
; struct 字面量刻意不收（合併語料同名變數反覆改指派會誤報）。
n box = box{}
x = box{}
`
	snap := collectTopLevelLetTypes(parseProg(t, src))
	if got := snap["d"]; got != "doc" {
		t.Errorf("std call-return let d must be snapshotted as doc, got %q", got)
	}
	for _, name := range []string{"n", "x"} {
		if got, ok := snap[name]; ok {
			t.Errorf("struct-literal let %s must NOT be snapshotted, got %q", name, got)
		}
	}
}

func TestUnknownMethodCallAllowsRealAndBuiltinMethods(t *testing.T) {
	src := `box {
    xs []i64
}

box.get = () (r i64) {
    r = .xs.len()
}

probe = () {
    b box = box{}
    b.zero()
    n = b.get()
    s = 'abc'
    ok = s.eq('abc', 3)
    s.clear()
    io.outln(n)
    io.outln(ok)
}`
	prog := parseProg(t, src)
	if res := ValidateUnknownFields(prog); len(res) != 0 {
		t.Fatalf("real methods / qualified builtin names / .zero() must not be reported, got %+v", res)
	}
}
