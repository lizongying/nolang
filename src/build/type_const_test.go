package build

import (
	"strings"
	"testing"
)

// 內建型別常數（`i8.MIN` / `u64.MAX` …）的**宣告側**迴歸。
//
// 背景：`src/std/number.no` 為了讓模組文件把每個寬度的範圍列成成員，逐條寫了
// `i8.MIN = -128` … `u128.MAX = …`。讀取側早就有實作（hir2mir 的
// typeConstantValue / typeConstantText128，`print(i8.MAX)` 印 127），但**寫入側**
// 仍按一般欄位賦值降級成 OpSetField，而 `i8` 是型別名、沒有 slot，codegen 直接
// 中止：
//
//	setfield receiver has no slot in func 1
//
// 這讓整個 std 無法編譯／測試（`no test src/std` 死在 number.no:27）。修復後這些
// 陳述被視為「內建常數的文件級重述」而丟棄，但右值仍必須是編譯期常數——否則
// 丟棄會連帶丟掉副作用。

// TestTypeConstantDeclarationCompiles：宣告本身不得再讓 codegen 中止，且讀取
// 仍取編譯器常數表的值（不是被宣告的陳述）。
func TestTypeConstantDeclarationCompiles(t *testing.T) {
	src := `i8.MIN = -128
i8.MAX = 127

#{overflow=wrap}
i64.MIN = 0 - 9223372036854775807 - 1

#{overflow=wrap}
u64.MAX = 0 - 1

m i64 = i8.MIN
n i64 = i8.MAX
print(m.to-str())
print(n.to-str())
`
	mainPath := writeFloatCase(t, src)
	trans := NewTranspiler(nil)
	trans.sourcePath = mainPath
	ir, err := trans.Compile(src)
	if err != nil {
		t.Fatalf("declaring a built-in type constant must compile, got: %v", err)
	}
	// 讀取走常數表：i8.MIN = -128，i8.MAX = 127。
	if !strings.Contains(ir, "i64 -128") {
		t.Fatalf("expected i8.MIN to resolve to the built-in -128, IR has no `i64 -128`")
	}
	if !strings.Contains(ir, "i64 127") {
		t.Fatalf("expected i8.MAX to resolve to the built-in 127, IR has no `i64 127`")
	}
}

// TestTypeConstantMethodChain：型別常數出現在**接收者**位置時是值，不是型別
// 命名空間。`i8.MAX.to-str()` 必須按值的型別分派（i64.to-str），而不是組成
// `i8.MAX.to-str` → "unknown callee"。
func TestTypeConstantMethodChain(t *testing.T) {
	src := `# std/number
@ number

print(i8.MAX.to-str())
print(i8.MIN.to-str())
print(i32.MAX.to-str())
print(u32.MAX.to-str())
`
	mainPath := writeFloatCase(t, src)
	trans := NewTranspiler(nil)
	trans.sourcePath = mainPath
	ir, err := trans.Compile(src)
	if err != nil {
		t.Fatalf("type-constant receiver method call must compile, got: %v", err)
	}
	if strings.Contains(ir, "i8.MAX.to-str") {
		t.Fatalf("callee stayed `i8.MAX.to-str`; the constant receiver must dispatch on its value type")
	}
}

// TestTypeConstantNonConstantAssignRefused：右值不是編譯期常數時，丟棄該陳述
// 會連副作用一起丟掉（`i8.MIN = bump()` 裡的 print 會靜默消失），所以必須拒絕
// 編譯而不是 exit 0。
func TestTypeConstantNonConstantAssignRefused(t *testing.T) {
	src := `bump = (x i64) (r i64) {
    print('side')
    r = x
}

i8.MIN = bump(3)
print(i8.MIN.to-str())
`
	mainPath := writeFloatCase(t, src)
	trans := NewTranspiler(nil)
	trans.sourcePath = mainPath
	_, err := trans.Compile(src)
	if err == nil {
		t.Fatalf("expected a refusal for a run-time assignment to a built-in type constant, got success")
	}
	if !strings.Contains(err.Error(), "compile-time only") {
		t.Fatalf("refusal must name the reason, got: %v", err)
	}
}

// TestTypeConstantU64MaxExactValue：`u64.MAX` 必須是 64 位全 1 型
// （18446744073709551615），而不是被 int64 夾成 9223372036854775807。
//
// 修復前 typeConstantValue 把 u64.MAX 夾到 int64max，既印錯值，也讓
// `u64.MAX / 2` 走 SDIV（-1/2 = 0 而不是 2^63-1）。現在常數帶 u64 原始型別
// 發出，值是全 1 位型（i64 載體 -1）。
func TestTypeConstantU64MaxExactValue(t *testing.T) {
	src := `# std/number
@ number

print(u64.MAX.to-str())
d u64 = u64.MAX / 2
print(d.to-str())
`
	mainPath := writeFloatCase(t, src)
	trans := NewTranspiler(nil)
	trans.sourcePath = mainPath
	ir, err := trans.Compile(src)
	if err != nil {
		t.Fatalf("u64.MAX must compile, got: %v", err)
	}
	// 全 1 位型：i64 載體 -1（u64.to-str 依無號解讀成 18446744073709551615）。
	if !strings.Contains(ir, "i64 -1") {
		t.Fatalf("u64.MAX must materialise as the all-ones bit pattern (`i64 -1`); IR has no such constant")
	}
	// 無號除法：`u64.MAX / 2` 必須是 udiv。
	if !strings.Contains(ir, "udiv") {
		t.Fatalf("u64.MAX / 2 must lower to unsigned division (udiv); IR has none")
	}
}

// TestTypeConstantU64MaxPrintsUnsigned：運算式結果必須是 18446744073709551615
// 與 9223372036854775807（無號除法），而不是有號解讀。
//
// 以 IR 常量與運算型別作代理斷言：真正的執行期驗證在 std 的 `no test src/std`
// 與 STR 轉換測試裡（u64.to-str 是獨立實作，已在 P28 前就位）。
func TestTypeConstantU64MaxUnsignedDispatch(t *testing.T) {
	src := `# std/number
@ number

print(u64.MAX.to-str())
`
	mainPath := writeFloatCase(t, src)
	trans := NewTranspiler(nil)
	trans.sourcePath = mainPath
	ir, err := trans.Compile(src)
	if err != nil {
		t.Fatalf("u64.MAX.to-str() must compile, got: %v", err)
	}
	if strings.Contains(ir, "i64.MAX.to-str") || strings.Contains(ir, "u64.MAX.to-str") {
		t.Fatalf("type-constant receiver must dispatch on the value type, not stay a namespaced callee")
	}
	// 符號名在 IR 裡是底線形式：u64.to-str → @u64_to_str。
	if !strings.Contains(ir, "@u64_to_str") {
		t.Fatalf("u64.MAX must dispatch to u64.to-str (unsigned printing); IR has no @u64_to_str call")
	}
}

// TestTypeConstantNonConstantAssignReportedByVet：`i8.MIN = bump()` 必須在
// **vet / LSP** 就報 typcasgn——此前只有 build 的 `typeconst` 硬失敗，
// `no vet` 一條都不報（陳述在 MIR 才被丟棄，vet 根本看不到那個失敗）。
func TestTypeConstantNonConstantAssignReportedByVet(t *testing.T) {
	src := `bump = (x i64) (r i64) {
    print('side')
    r = x
}

i8.MIN = bump(3)
print(i8.MIN.to-str())
`
	mainPath := writeFloatCase(t, src)
	got := floatLints(t, mainPath)
	if got["typcasgn"] == 0 {
		t.Fatalf("vet must report typcasgn for a run-time right-hand side; lints=%v", got)
	}
}

// TestTypeConstantConstantAssignSilent：常數右側是文件級重述，vet 必須靜音
// （number.no 的每一條宣告都走這條路徑，報出來就是 30 條假警報）。
func TestTypeConstantConstantAssignSilent(t *testing.T) {
	src := `i8.MIN = -128
i8.MAX = 127

#{overflow=wrap}
i64.MIN = 0 - 9223372036854775807 - 1

#{overflow=wrap}
u64.MAX = 0 - 1
`
	mainPath := writeFloatCase(t, src)
	got := floatLints(t, mainPath)
	if got["typcasgn"] != 0 {
		t.Fatalf("constant right-hand sides must stay silent, got %d typcasgn", got["typcasgn"])
	}
}
