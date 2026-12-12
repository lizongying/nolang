package build

import "testing"

// TestFloatAnnotationInsideGuardArmHeld 釘住兩處修復：
//
//	ramp = (n i64) (r f64) {
//	    s = 0.0
//	    (n) > (0) -> {                 ; ← 語句級 guard（RTStandalone）
//	        i <- [0..n): {
//	            #{overflow=inf}
//	            v = i.to-f64() / 4.0
//	            #{overflow=inf}
//	            s = s + v
//	        }
//	    }
//	    r = s
//	}
//
// 這個形態是 rust2no 為 for-range 發出的空迴圈守衛（Nolang 的 `[a..b)` 對 a>b
// 會反向迭代），所以「guard 臂體」是常態而非邊角。
//
// 修復前兩個獨立缺陷讓它整段失效：
//  1. checker 把臂體站點併進父陳述（guard 本身沒有注解 ⇒ 模式空），臂體裡的
//     `#{overflow=inf}` 等於沒寫 → fltovflw 誤報；
//  2. collectLetsInStmts 不下鑽臂體，`v = i.to-f64() / 4.0` 的型別登記不到，
//     `s + v` 判不出浮點 → fltovfms（說該注解對整數無效）+ 0cccc2ei（注解無效）。
//
// 修復後：一個診斷都不准有。
func TestFloatAnnotationInsideGuardArmHeld(t *testing.T) {
	src := `ramp = (n i64) (r f64) {
    s = 0.0
    (n) > (0) -> {
        i <- [0..n): {

            #{overflow=inf}
            v = i.to-f64() / 4.0

            #{overflow=inf}
            s = s + v
        }
    }
    r = s
}
print(ramp(3).to-str())
`
	got := floatLints(t, writeFloatCase(t, src))
	for _, trace := range []string{"fltovflw", "fltovfms", "0cccc2ei", "ovfhndld", "xmicjezl"} {
		if n := got[trace]; n != 0 {
			t.Fatalf("%s reported %d time(s) inside a guard arm although every float op is annotated: %v", trace, n, got)
		}
	}
}

// TestFloatUnannotatedGuardArmStillReported 是上面那條的反向釘子：撤掉臂體內的
// 注解，fltovflw 必須回來。否則「不報」可能只是因為臂體根本沒被走查（沉默漏洞），
// 而不是注解生效。
func TestFloatUnannotatedGuardArmStillReported(t *testing.T) {
	src := `ramp = (n i64) (r f64) {
    s = 0.0
    (n) > (0) -> {
        s = s + 0.5
    }
    r = s
}
print(ramp(3).to-str())
`
	got := floatLints(t, writeFloatCase(t, src))
	if n := got["fltovflw"]; n == 0 {
		t.Fatalf("expected fltovflw for an un-annotated float op inside a guard arm, got %v", got)
	}
}
