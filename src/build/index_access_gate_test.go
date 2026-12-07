//go:build !wasm

package build

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ─────────────────────────────────────────────────────────────────────────────
// 索引存取的成本，只能由「能不能證明」決定，不能由「這是讀還是寫」決定。
//
// 這條規則在文檔裡已經寫死（docs/docs/lang/syntax.md〈下標寫入必須顯式解包〉）：
//
//	編譯器能證明下標不越界時……內部消除檢查、直接賦值，沒有運行開銷。
//
// 但歷史上它只對讀成立：證明（`hir.FlagInBounds`）在降級期被消費成「走哪條降級
// 路徑」，結論沒有傳到 codegen，而寫側三個 `OpIndexStore` 生成點從不讀這個旗標。
// 於是同一條語言規則長出兩條成本曲線：
//
//	讀 `v[i]`       證明成立 → 0 條指令
//	寫 `v[i] = x`   證明成立 → 容量比較 + 擴容塊 + len 延長，永遠
//
// 本檔釘住寫側現在與讀側同款：**同一個證明，兩邊都免費**。
//
// 讀側的「證明成立就沒有界檢查」由 src/mir/index_compare_test.go
// （TestIndexCompareInBoundsFastPath）釘住；「證明不成立時錯誤位置不動」由
// src/build/error_position_gate_test.go 釘住。這裡補的是缺的那一半：寫側。
// ─────────────────────────────────────────────────────────────────────────────

// indexAccessProvenSource 的下標由 bounds 分析器證明在界內：
// `v` 由 `with-len(8)` 綁定（運行期長度恆為 8），`i` 來自字面量區間 `[0..8)`。
// 因此讀與寫都必須是「零檢查」。
const indexAccessProvenSource = `run = () (r ?no) {
    r = nil
    v []i64 = with-len(8)
    i <- [0..8): {
        v[i] ?= i
    }
    s = 0
    i <- [0..8): {
        x ?= v[i]
        s ?= s + x
    }
    print('{s}')
}

run() (_)
`

// indexAccessUnprovenSource 是同一段程式的反面：`v` 由 `with-cap` + `push` 建立，
// 分析器拿不到長度，於是讀與寫都必須保留各自的守衛。它是上面那條斷言的
// **反向對照**——沒有它，門禁只證明「字串裡沒有某個標記」，不能證明那個標記
// 本來會出現。
const indexAccessUnprovenSource = `run = () (r ?no) {
    r = nil
    v []i64 = with-cap(8)
    k <- [0..8): {
        v.push(k)
    }
    i <- [0..8): {
        v[i] ?= i
    }
    s = 0
    i <- [0..8): {
        x ?= v[i]
        s ?= s + x
    }
    print('{s}')
}

run() (_)
`

// emitIR 建構 src 並回傳編譯器發出的 LLVM IR（未經 opt）。
//
// 用「未經 opt」的那份是刻意的：門禁要看的是**編譯器發了什麼**，不是 LLVM 搶救
// 回什麼。若看 opt 後的產物，一個被 LLVM 自己證明掉的守衛會讓門禁誤判為「我們
// 已經不發守衛了」——那正是這個 bug 潛伏這麼久的原因（讀側的檢查一直是 LLVM
// 代勞消掉的，編譯器從來沒少發一條）。
func emitIR(t *testing.T, dir, name, src string) string {
	t.Helper()
	main := filepath.Join(dir, name+".no")
	if err := os.WriteFile(main, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, name+".bin")
	if _, err := BuildFile(main, BuildOptions{CC: "clang", Output: bin, Verbose: true}); err != nil {
		t.Fatalf("BuildFile(%s) failed: %v", name, err)
	}
	raw, err := os.ReadFile(bin + ".ll")
	if err != nil {
		t.Fatalf("reading emitted IR for %s: %v", name, err)
	}
	return string(raw)
}

// functionBody 取出 IR 裡某個函式的函式體（`define ... @name(` 到下一個行首的
// `}`）。門禁必須只看**使用者寫的那個函式**：整份模組還帶著 std 的 push / format
// 之類本來就該有擴容的函式，對全文計數會把那些算進來，門禁就永遠紅。
func functionBody(t *testing.T, ir, name string) string {
	t.Helper()
	head := "@" + name + "("
	start := -1
	for i := 0; i < len(ir); i++ {
		if !strings.HasPrefix(ir[i:], "define ") {
			continue
		}
		end := strings.IndexByte(ir[i:], '\n')
		if end < 0 {
			break
		}
		if strings.Contains(ir[i:i+end], head) {
			start = i
			break
		}
		i += end
	}
	if start < 0 {
		t.Fatalf("no `define ... %s` in the emitted IR — the fixture no longer "+
			"compiles to a function of that name, so this gate cannot see it", head)
	}
	rest := ir[start:]
	if end := strings.Index(rest, "\n}\n"); end >= 0 {
		return rest[:end]
	}
	return rest
}

// TestProvenIndexStoreEmitsNoGrowthApparatus is the write half of the parity rule.
//
// Two markers, both emitted only by the `%vec` element-store guard:
//
//	vfin   — the fast-path range test `idx < len`
//	vbneed — the first instruction of ensureVecBuffer: it computes `idx+1`, the
//	         size the buffer would have to reach before the store can land
//
// On a subscript the analyser PROVED, both must be absent — the store becomes a
// bare `store`, exactly what a proven read becomes. On the same program with the
// proof taken away, both must be present; that is what gives the assertion
// teeth, since otherwise "no marker" would also be satisfied by a probe that no
// longer matches the emitted IR.
//
// Why this is not just an optimisation: a store that pays for a check the read
// beside it does not is the read/write asymmetry itself. Bubble sort (two
// subscript writes per inner iteration) sat at 2.55x cpp while selection sort
// (read-only inner loop, identical subscript density) reached 1.01x. Removing
// the write-side guard is what closed that gap.
func TestProvenIndexStoreEmitsNoGrowthApparatus(t *testing.T) {
	if err := CheckToolchain("clang"); err != nil {
		t.Skipf("no C toolchain: %v", err)
	}
	ws := t.TempDir()
	t.Setenv("NOLANG_AST_CACHE_OFF", "1")
	t.Setenv("NOLANG_MIR_OPT", "")
	t.Setenv("NOLANG_OPT_LEVEL", "")

	proven := functionBody(t, emitIR(t, ws, "proven", indexAccessProvenSource), "run")
	unproven := functionBody(t, emitIR(t, ws, "unproven", indexAccessUnprovenSource), "run")

	markers := []struct {
		name string
		what string
	}{
		{"vfin.", "the store's fast-path range test (`idx < len`)"},
		{"vbneed.", "the vec growth apparatus (capacity test + grow block + len extension)"},
	}

	for _, m := range markers {
		if n := strings.Count(unproven, m.name); n == 0 {
			t.Fatalf("anti-vacuity: the UNPROVEN fixture emitted no %q (%s), so the "+
				"proven-side assertion would pass for the wrong reason — the probe no "+
				"longer matches the emitted IR", m.name, m.what)
		}
		if n := strings.Count(proven, m.name); n != 0 {
			t.Errorf("a PROVEN index store still emits %s (%d x %q). The proof is a "+
				"property of the ACCESS, not of reading: once the subscript is known to "+
				"be inside the current length, the store needs no capacity test, no grow "+
				"block and no len extension — exactly like the proven read next to it.",
				m.what, n, m.name)
		}
	}
}

// TestUnprovenIndexStorePaysNoCapacityPretest pins the OTHER half of the write
// path: what an UNPROVEN store still pays.
//
// The fast path used to test `idx < len && len <= cap`, because `[]t.insert`
// published `.len = cur + 1` BEFORE writing the element, so `len` could exceed
// `cap` while the buffer held only `cap` elements. That spelling is gone
// (src/std/vec.no writes the element first and lets the store grow), and the
// invariant `len <= cap` is now maintained where it belongs — at the `.len`
// assignment, in ensureContainerStorageForLen.
//
// So an unproven store pays exactly ONE range test (`vfin`). The capacity
// pre-test (`vfft`, an `icmp ule` against header field 1) must be absent: it is
// a second load plus two instructions per element write, bought to re-derive an
// invariant the compiler already maintains.
//
// Anti-vacuity: `vfin` must be present, otherwise the fixture stopped emitting
// the fast path altogether and "no vfft" would be true for the wrong reason.
// The semantic half of this rule — that removing the test does not turn an
// out-of-range write into a heap overflow — is pinned by
// tests/mem-safety/vec-insert-capacity.no and by indexGrowthSemanticsSource
// below (its case 4 is a borrowed `str.bytes()` view, which now takes this fast
// path instead of being diverted to the grow block).
func TestUnprovenIndexStorePaysNoCapacityPretest(t *testing.T) {
	if err := CheckToolchain("clang"); err != nil {
		t.Skipf("no C toolchain: %v", err)
	}
	ws := t.TempDir()
	t.Setenv("NOLANG_AST_CACHE_OFF", "1")
	t.Setenv("NOLANG_MIR_OPT", "")
	t.Setenv("NOLANG_OPT_LEVEL", "")

	body := functionBody(t, emitIR(t, ws, "unproven_cap", indexAccessUnprovenSource), "run")
	if n := strings.Count(body, "vfin."); n == 0 {
		t.Fatalf("anti-vacuity: the unproven fixture emitted no `vfin.` — the store "+
			"fast path is gone entirely, so the assertion below would pass for the "+
			"wrong reason (n=%d)", n)
	}
	if n := strings.Count(body, "vfft."); n != 0 {
		t.Errorf("an UNPROVEN index store still emits the `len <= cap` capacity "+
			"pre-test (%d x `vfft.`). `idx < len` already means the element exists: "+
			"`len <= cap` is an invariant of every `.len` assignment "+
			"(ensureContainerStorageForLen), not a per-store test.", n)
	}
}

// indexGrowthSemanticsSource exercises every branch of the subscript-write gate,
// so the gate below fails loudly if a write ever invents a length.
//
//  1. 下標在當前長度內           -> 直接存，長度不變
//  2. 下標等於當前長度（append 位）-> err，len 不變（增長只能 push / with-len）
//  3. 下標遠超長度（1500）       -> err，len 不變（不得靜默跳到 1501）
//  4. 借來的視圖（str.bytes()）寫在自己長度內 -> 不擴容、不改 len、寫回原字串
const indexGrowthSemanticsSource = `mk = (a str) (out str) {
    out = a - 'f'
}

run = () (r ?no) {
    r = nil

    a []i64 = with-len(2)
    a[0] ?= 10
    a[1] ?= 20
    print('1 len={a.len()}')

    appended = false
    {
        a[2] ?= 30
        appended = true
    }: {
        err -> _

        -> _
    }
    print('2 len={a.len()} appended={appended}')

    b []i64 = with-len(1)
    b[0] ?= 1
    jumped = false
    {
        b[1500] ?= 7
        jumped = true
    }: {
        err -> _

        -> _
    }
    print('3 len={b.len()} jumped={jumped}')

    s = mk('abcde')
    v []byte = s.bytes()
    n = v.len()
    v[0] ?= 90
    print('4 len={v.len()} n={n} s={s}')

    print('5 {a.len()}')
}

run() (_)
`

// TestSubscriptWriteNeverInventsALength pins the SEMANTICS of the write gate.
//
// A subscript — read or write — addresses an element that already exists:
// `0 <= i < len`. The store fast path `idx < len` is safe because `len` already
// means "this many elements exist"; nothing grows on a subscript write. Growth
// is explicit (`push` / `with-len` / `.len = n`), so an index AT `len` is an
// error exactly like one past it, and a borrowed view still writes through to
// the storage it aliases without touching its own length.
func TestSubscriptWriteNeverInventsALength(t *testing.T) {
	if err := CheckToolchain("clang"); err != nil {
		t.Skipf("no C toolchain: %v", err)
	}
	ws := t.TempDir()
	t.Setenv("NOLANG_AST_CACHE_OFF", "1")
	t.Setenv("NOLANG_MIR_OPT", "")
	t.Setenv("NOLANG_OPT_LEVEL", "")

	main := filepath.Join(ws, "grow.no")
	if err := os.WriteFile(main, []byte(indexGrowthSemanticsSource), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(ws, "grow.bin")
	if _, err := BuildFile(main, BuildOptions{CC: "clang", Output: bin}); err != nil {
		t.Fatalf("BuildFile failed: %v", err)
	}
	out, err := exec.Command(bin).CombinedOutput()
	if err != nil {
		t.Fatalf("running %s: %v\n%s", bin, err, out)
	}

	// `s.bytes()` is a ZERO-COPY view of the string (cap 0 marks it as borrowed),
	// so writing its first byte must land in the string itself — `s` becomes
	// `Zbcdef` — while the view's own length stays 6.
	const want = `1 len=2
2 len=2 appended=false
3 len=1 jumped=false
4 len=6 n=6 s=Zbcdef
5 2
`
	if got := string(out); got != want {
		t.Fatalf("subscript-write semantics changed.\nwant:\n%s\ngot:\n%s", want, got)
	}
}
