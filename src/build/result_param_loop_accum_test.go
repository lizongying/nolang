//go:build !wasm

package build

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestResultParamLoopAccumulation 釘住「`?=` 寫穿具名結果參數」在循環內真的
// 累加，而不是每輪從初值重算。
//
// 回歸點：`out ?= out + i` 位於 `out ?i64` 結果參數內時，parser 的 `?=` 降糖
// 對「目標已是結果參數」的分支會先發一條**整值**寫穿（`out = __unwrap_N`），
// 再 match nil/err → return。h2m 見到「寫進 shadow 的不是載荷」就撤銷 shadow、
// 把整個 option 寫進 out-param；可是循環體只降級一次，對 `out` 的讀取早已綁定
// 在「就地構造」的載荷槽上 ⇒ 下一輪讀到的還是初值：
//
//	out = 0 ; i <- v: { out ?= out + i }   →  sum([1,2,3,4]) = 4（want 10）
//
// 修法：標量載荷時把解包後的載荷鏡像回那個載荷槽（見 hir2mir 的
// propagationSeedScalarPayload）。
func TestResultParamLoopAccumulation(t *testing.T) {
	if err := CheckToolchain("clang"); err != nil {
		t.Skipf("no C toolchain: %v", err)
	}
	ws := t.TempDir()
	src := `sum = (v []i64) (out ?i64) {
    out = 0
    i <- v: {
        out ?= out + i
    }
}

run = () (out ?i64) {
    v []i64 = with-cap(4)
    v.push(1)
    v.push(2)
    v.push(3)
    v.push(4)
    s ?= sum(v)
    print('sum={s}')
    out = 1
}

RES = run(): {
    ok -> print('done')
    -> print('nil')
}
`
	main := filepath.Join(ws, "main.no")
	if err := os.WriteFile(main, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	bin, err := BuildFile(main, BuildOptions{CC: "clang", Output: filepath.Join(ws, "sum.bin")})
	if err != nil {
		t.Fatalf("BuildFile failed: %v", err)
	}
	out, err := exec.Command(bin).CombinedOutput()
	if err != nil {
		t.Fatalf("running %s: %v\n%s", bin, err, out)
	}
	if !strings.Contains(string(out), "sum=10") {
		t.Fatalf("`out ?= out + i` did not accumulate: want \"sum=10\", got:\n%s", out)
	}
}
