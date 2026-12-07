package parser

import (
	"reflect"
	"testing"

	"github.com/lizongying/nolang/hir"
	"github.com/lizongying/nolang/lexer"
)

// parseSurface parses src keeping the surface AST (safe-index / unwrap lowering
// skipped), matching the `no fmt` path so AnalyzeInBoundsIndex sees the original
// IndexExpression nodes and their resolved types.
func parseSurface(t *testing.T, src string) *Program {
	t.Helper()
	p := New(lexer.New(src))
	p.SkipLowering = true
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	return prog
}

func TestArrayStaticLen(t *testing.T) {
	cases := []struct {
		lt   string
		want int64
		ok   bool
	}{
		{"[32]byte", 32, true},
		{"[4]i64", 4, true},
		{"?i64", 0, false},   // option scalar
		{"[]byte", 0, false}, // slice: runtime length unknown
		{"[?]byte", 0, false},
		{"[n]i64", 0, false}, // symbolic size
		{"vec[i64]", 0, false},
		{"i64", 0, false},
	}
	for _, c := range cases {
		got, ok := arrayStaticLen(c.lt)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("arrayStaticLen(%q) = (%d,%v), want (%d,%v)", c.lt, got, ok, c.want, c.ok)
		}
	}
}

// TestProvablyInBoundsReads counts how many index reads a program proves
// in-bounds, to pin the conservative rule without depending on node pointers.
func TestProvablyInBoundsReads(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "fixed_array_literal",
			src: `f = () (res i64) {
    a [4]i64 = [1, 2, 3, 4]
    res = a[0]
}`,
			want: 1,
		},
		{
			name: "fixed_array_loop_index",
			src: `f = () (res i64) {
    a [8]i64 = [0, 1, 2, 3, 4, 5, 6, 7]
    i <- [0..8): {
        res = a[i]
    }
}`,
			want: 1,
		},
		{
			name: "slice_not_provable",
			src: `f = (v []i64) (res i64) {
    i <- [0..4): {
        res = v[i]
    }
}`,
			want: 0,
		},
		{
			// 讀寫共用同一個證明：`p-tmp[i]` 的讀取與 `p[i]` 的寫入都可證明，
			// 兩者都在 Accesses 裡。歷史上這裡刻意把寫入目標排除，那個排除就是
			// 「同一條規則對讀免費、對寫收費」的根源。
			name: "write_target_shares_the_read_proof",
			src: `f = () {
    p-tmp [32]byte
    p []byte = with-len(32)
    i <- [0..32): {
        p[i] = p-tmp[i]
    }
}`,
			want: 2,
		},
		{
			name: "literal_out_of_range_not_provable",
			src: `f = () (res i64) {
    a [4]i64 = [1, 2, 3, 4]
    res = a[9]
}`,
			want: 0,
		},
		// ---- 符號上界：`i < v.len()` ----
		{
			// 切片長度靜態未知，但上界就是同一個容器的 len()：命題自證。
			name: "slice_len_upper_bound",
			src: `f = (v []i64) (res i64) {
    i <- [0..v.len()): {
        res = v[i]
    }
}`,
			want: 1,
		},
		{
			// `n = v.len()` 的別名 + 切片長度**靜態已知**：len() 換成常量 8，
			// `[1..8)` 是升序，取值 1..7，可證明。
			name: "len_alias_static_len_upper_bound",
			src: `f = () (res i64) {
    v []i64 = with-len(8)
    n = v.len()
    i <- [1..n): {
        res = v[i]
    }
}`,
			want: 1,
		},
		{
			// 🔴 區間是雙向的：`[1..v.len())` 在空容器上（len == 0）是**降序**，
			// 會以 i == 1 執行一次。運行期長度未知時無法證明 1 <= len，必須放棄。
			name: "positive_lower_bound_with_runtime_len_not_provable",
			src: `f = (v []i64) (res i64) {
    i <- [1..v.len()): {
        res = v[i]
    }
}`,
			want: 0,
		},
		{
			// 同一個別名，但別名被重寫 ⇒ 不再等於 v.len()，保守放棄。
			name: "len_alias_reassigned_not_provable",
			src: `f = (v []i64) (res i64) {
    n = v.len()
    n = 3
    i <- [1..n): {
        res = v[i]
    }
}`,
			want: 0,
		},
		{
			// 迴圈體內 push 會改 len（本分析不區分增減，一律算「可能變短」）。
			name: "len_loop_with_push_not_provable",
			src: `f = (v []i64) (res i64) {
    i <- [0..v.len()): {
        res = v[i]
        v.push(res)
    }
}`,
			want: 0,
		},
		{
			// 🔴 `v = v[0..0]` 是 **LetStatement**（重新綁定），不是 AssignExpression。
			// 漏掉它時這裡會被判成界內，跳過檢查後讀到野值。
			name: "rebind_in_body_not_provable",
			src: `f = (v []i64) (res i64) {
    i <- [0..v.len()): {
        res = v[i]
        v = v[0..0]
    }
}`,
			want: 0,
		},
		{
			// pop 縮短長度。
			name: "pop_in_body_not_provable",
			src: `f = (v []i64) (res i64) {
    i <- [0..v.len()): {
        res = v[i]
        v.pop()
    }
}`,
			want: 0,
		},
		{
			// 以 v 為接收者的方法呼叫（insert / sort / clear…）無法判斷是否動 len。
			name: "method_call_on_base_not_provable",
			src: `f = (v []i64) (res i64) {
    i <- [0..v.len()): {
        res = v[i]
        v.insert(0, 1)
    }
}`,
			want: 0,
		},
		{
			// 把 v 當實參傳出去：callee 可能以可寫借用接收。
			name: "pass_base_as_arg_not_provable",
			src: `f = (v []i64) (res i64) {
    i <- [0..v.len()): {
        res = v[i]
        res = res + g(v)
    }
}
g = (v []i64) (out i64) {
    out = v.len()
}`,
			want: 0,
		},
		{
			// 只讀 v.len() 是安全的：不動 len，證明保留。
			name: "read_len_in_body_keeps_proof",
			src: `f = (v []i64) (res i64) {
    i <- [0..v.len()): {
        res = v[i]
        res = res + v.len()
    }
}`,
			want: 1,
		},
		{
			// 上界取自 v，下標卻落在 w 上：兩者長度無關，不能證明。
			name: "len_upper_bound_other_base_not_provable",
			src: `f = (v []i64, w []i64) (res i64) {
    i <- [0..v.len()): {
        res = w[i]
    }
}`,
			want: 0,
		},
		{
			// 右端閉區間 `[0..v.len()]` 可能取到 i == len，不成立。
			name: "inclusive_right_not_provable",
			src: `f = (v []i64) (res i64) {
    i <- [0..v.len()]: {
        res = v[i]
    }
}`,
			want: 0,
		},
		{
			// 巢狀：內層下界是外層迴圈變數（其下界 >= 0 已在 ctx 裡），
			// 上界仍是同一個容器的 len()。讀寫各一，共 2 次存取。
			name: "nested_lo_from_outer_ctx",
			src: `f = (v []i64) {
    i <- [0..v.len()): {
        j <- [i..v.len()): {
            v[j] = v[i]
        }
    }
}`,
			want: 2,
		},
		{
			// 定長陣列也用 `len()` 寫上界：同樣成立（長度是常量）。
			name: "fixed_array_len_upper_bound",
			src: `f = () (res i64) {
    a [8]i64 = [0, 1, 2, 3, 4, 5, 6, 7]
    i <- [0..a.len()): {
        res = a[i]
    }
}`,
			want: 1,
		},
		// ---- 純條件迴圈 `(j < m) { … }`：讀側的仿射上界 ----
		//
		// 這一組釘住 noleetcode 冒泡的形態。只消掉讀側的兩次界檢查就能讓冒泡
		// 13.4 → 6.7 ms（−50%），所以讀側證明是這個分析的唯一目的；寫側那兩次
		// 一併消掉量測上沒有額外收益，但證明本身照樣生效（見最後一條）。
		{
			// 完整減法鏈：`n = v.len()` / `last = n-1` / `m = last-i`，迴圈頭
			// 給出 `j <= len-2`；`j1 = j+1` 由仿射平移拿到 `<= len-1`。
			name: "while_loop_affine_upper_bound",
			src: `f = (v []i64) (res i64) {
    r = 0
    n = v.len()
    last ?= n - 1
    i = 0
    (i < last) {
        m ?= last - i
        j = 0
        (j < m) {
            a ?= v[j]
            j1 ?= j + 1
            b ?= v[j1]
            r = r + a + b
            j ?= j + 1
        }
        i ?= i + 1
    }
    res = r
}`,
			want: 2,
		},
		{
			// 最簡形態：上界就是 len()，`j < n` ⇒ `j <= len-1`。
			name: "while_loop_direct_len_upper_bound",
			src: `f = (v []i64) (res i64) {
    n = v.len()
    j = 0
    (j < n) {
        res = v[j]
        j ?= j + 1
    }
}`,
			want: 1,
		},
		{
			// 🔴 迴圈體先推進下標再讀：`j < m` 這個事實對推進**之後**的 j 不再
			// 成立，kill 必須把 ctx 裡的 j 撤掉，否則這裡會讀到野值。
			name: "while_loop_read_after_index_advance_not_provable",
			src: `f = (v []i64) (res i64) {
    n = v.len()
    last ?= n - 1
    j = 0
    (j < last) {
        j ?= j + 1
        res = v[j]
    }
}`,
			want: 0,
		},
		{
			// 同上，但推進寫成普通賦值（`j = j + 1`）而不是 `?=`。
			name: "while_loop_read_after_plain_assign_not_provable",
			src: `f = (v []i64) (res i64) {
    n = v.len()
    last ?= n - 1
    j = 0
    (j < last) {
        j = j + 1
        res = v[j]
    }
}`,
			want: 0,
		},
		{
			// 閉區間 `(j <= last)`：語義上其實成立，但 whileCondLT 只認嚴格
			// 小於，這裡記錄「保守不證明」的現狀。
			name: "while_loop_inclusive_cond_not_provable",
			src: `f = (v []i64) (res i64) {
    n = v.len()
    last ?= n - 1
    j = 0
    (j <= last) {
        res = v[j]
        j ?= j + 1
    }
}`,
			want: 0,
		},
		{
			// 🔴 下標初值不非負（來自參數）：`j < len` 擋不住 j == -1 這類
			// 有號負值，computeNonNeg 必須拒收。
			name: "while_loop_param_index_not_provable",
			src: `f = (v []i64, start i64) (res i64) {
    n = v.len()
    j = start
    (j < n) {
        res = v[j]
        j ?= j + 1
    }
}`,
			want: 0,
		},
		{
			// 上界偏移必須 <= -1：`m = last + 2` 允許 j 取到 len，越界。
			name: "while_loop_overshooting_bound_not_provable",
			src: `f = (v []i64) (res i64) {
    n = v.len()
    last ?= n - 1
    m ?= last + 2
    j = 0
    (j < m) {
        res = v[j]
        j ?= j + 1
    }
}`,
			want: 0,
		},
		{
			// 迴圈體 push 會改 len：`j < 舊len` 不再蕴含「在界內」。
			name: "while_loop_body_push_not_provable",
			src: `f = (v []i64) (res i64) {
    n = v.len()
    j = 0
    (j < n) {
        res = v[j]
        v.push(res)
        j ?= j + 1
    }
}`,
			want: 0,
		},
		{
			// 同一個證明對寫側同樣生效（冒泡的 swap 形態）。
			name: "while_loop_write_shares_proof",
			src: `f = (v []i64) {
    n = v.len()
    last ?= n - 1
    j = 0
    (j < last) {
        v[j] ?= 1
        j ?= j + 1
    }
}`,
			want: 1,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			prog := parseSurface(t, c.src)
			got := len(ProvablyInBoundsIndexAccesses(prog))
			if got != c.want {
				t.Errorf("ProvablyInBoundsIndexAccesses = %d, want %d\nsrc:\n%s", got, c.want, c.src)
			}
		})
	}
}

func TestInBoundsProofLivesInSemanticSideTable(t *testing.T) {
	if _, ok := reflect.TypeOf(IndexExpression{}).FieldByName("InBounds"); ok {
		t.Fatal("IndexExpression still carries semantic InBounds state")
	}

	prog := parseSurface(t, `f = () {
    a [3]i64 = [0, 0, 0]
    x = a[1]
}`)
	var idx *IndexExpression
	walkNodes(prog, func(n interface{}) {
		if e, ok := n.(*IndexExpression); ok {
			idx = e
		}
	})
	if idx == nil {
		t.Fatal("fixture did not produce an IndexExpression")
	}
	if !prog.Sem.IndexIsInBounds(idx) {
		t.Fatal("ParseProgram did not publish the in-bounds proof to Program.Sem")
	}

	pkg := ASTToHIR(prog)
	if pkg == nil {
		t.Fatal("ASTToHIR returned nil")
	}
	foundHIRProof := false
	for i := range pkg.Nodes {
		n := &pkg.Nodes[i]
		if n.Kind == hir.KIndex && n.Has(hir.FlagInBounds) {
			foundHIRProof = true
			break
		}
	}
	if !foundHIRProof {
		t.Fatal("ASTToHIR failed to transfer the semantic proof to hir.FlagInBounds")
	}

	// AnalyzeInBoundsIndex returns its proof set but must not write either the
	// syntax AST or the Program.Sem consumer table as a hidden side effect.
	prog.Sem.SetIndexInBounds(idx, false)
	res := AnalyzeInBoundsIndex(prog)
	if !res.Accesses[idx] {
		t.Fatal("AnalyzeInBoundsIndex omitted the provably in-bounds read")
	}
	if prog.Sem.IndexIsInBounds(idx) {
		t.Fatal("AnalyzeInBoundsIndex mutated Program.Sem; callers must publish results explicitly")
	}

	unknown := parseSurface(t, `f = (i i64) {
    a [3]i64 = [0, 0, 0]
    x = a[i]
}`)
	unknownHIR := ASTToHIR(unknown)
	for i := range unknownHIR.Nodes {
		n := &unknownHIR.Nodes[i]
		if n.Kind == hir.KIndex && n.Has(hir.FlagInBounds) {
			t.Fatal("ASTToHIR marked an unproven index read as in-bounds")
		}
	}
}
