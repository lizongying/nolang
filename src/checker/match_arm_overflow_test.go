package checker

import "testing"

// 本檔釘住「`#{overflow = ...}` 管轄的算術 ⇒ 空兜底臂不報」這條口徑，以及它的
// 邊界：注解只管**溢位**，管不到除零；`overflow=error` 恰恰是「會 err」，更不能豁免。
//
// 為什麼要有這組測試：rust2no（Rust→Nolang 轉譯器）把每個 Rust 算術都發成
// `#{overflow=wrap}` + `t = a + b` + `v = t: { ok -> it⏎ -> 0 }` 三件套。若規則把
// 這種形態報成「可能失敗、你該處理」，`no vet --strict` 在轉譯產物上永遠紅，規則
// 就等於廢掉；反之若把注解當萬能豁免，`x / y`（除零）這種真會失敗的臂又會被說成
// 死臂。兩邊都錯，所以口徑必須精確到運算子。

// 抽一句 helper：跑規則並回傳兩種 trace 的條數。
func countArmTraces(t *testing.T, src string) (should, unreach int) {
	t.Helper()
	res := ValidateCatchAllArms(parseProg(t, src))
	return countTrace(res, armShouldTraceID), countTrace(res, armUnreachTraceID)
}

// TestCatchAllArmSilentForWrappedArith：`#{overflow=wrap}` 已把溢位定義成環繞值，
// 主體恆 ok 且是使用者聲明的 —— 既不該報「可能失敗」，也不該報「死臂」。
func TestCatchAllArmSilentForWrappedArith(t *testing.T) {
	for _, mode := range []string{"wrap", "clamp0", "min", "max", "saturate"} {
		src := `f = (x i64, y i64) (res i64) {

    #{overflow=` + mode + `}
    t = x + y
    v = t: {
        ok -> it

        ->
    }
    res = v
}
`
		should, unreach := countArmTraces(t, src)
		if should != 0 || unreach != 0 {
			t.Errorf("overflow=%s: expected no diagnostics, got should=%d unreach=%d", mode, should, unreach)
		}
	}
}

// TestCatchAllArmStillWarnsWithoutAnnotation：同樣的算術，少了注解就必須報 ——
// 否則上面的「靜默」只是把整條規則關掉了。
func TestCatchAllArmStillWarnsWithoutAnnotation(t *testing.T) {
	src := `f = (x i64, y i64) (res i64) {
    t = x + y
    v = t: {
        ok -> it

        ->
    }
    res = v
}
`
	should, unreach := countArmTraces(t, src)
	if should != 1 || unreach != 0 {
		t.Fatalf("expected 1 arm-should / 0 arm-unreach, got %d / %d", should, unreach)
	}
}

// TestCatchAllArmWarnsForWrappedDivision：注解只管溢位。`#{overflow=wrap}` 下的
// `x / y` 仍會因除零失敗 —— 這是最容易被「注解即豁免」寫法吞掉的假陰性。
func TestCatchAllArmWarnsForWrappedDivision(t *testing.T) {
	src := `f = (x i64, y i64) (res i64) {

    #{overflow=wrap}
    t = x / y
    v = t: {
        ok -> it

        ->
    }
    res = v
}
`
	should, unreach := countArmTraces(t, src)
	if should != 1 || unreach != 0 {
		t.Fatalf("wrapped division can still fail: expected 1 arm-should, got %d (unreach=%d)", should, unreach)
	}
}

// TestCatchAllArmSilentForWrappedSafeDivision：除數是安全字面量時，除零已排除，
// 只剩溢位（被注解管住）⇒ 靜默。這條與上一條合起來釘住「只在除數不安全時才報」。
func TestCatchAllArmSilentForWrappedSafeDivision(t *testing.T) {
	src := `f = (x i64) (res i64) {

    #{overflow=wrap}
    t = x / 2
    v = t: {
        ok -> it

        ->
    }
    res = v
}
`
	should, unreach := countArmTraces(t, src)
	if should != 0 || unreach != 0 {
		t.Fatalf("wrapped x / 2 cannot fail: expected no diagnostics, got should=%d unreach=%d", should, unreach)
	}
}

// TestCatchAllArmWarnsForErrorMode：`overflow=error` 是「非有限 → err」的显式
// 语义（浮点用），不但不能豁免，反而正是兜底臂会被执行的情形。
func TestCatchAllArmWarnsForErrorMode(t *testing.T) {
	src := `f = (x f64, y f64) (res f64) {

    #{overflow=error}
    t = x + y
    v = t: {
        ok -> it

        ->
    }
    res = v
}
`
	should, _ := countArmTraces(t, src)
	if should != 1 {
		t.Fatalf("overflow=error must keep the arm-should warning, got %d", should)
	}
}

// TestCatchAllArmSilentForInlineWrappedArith：主體是**內聯**算術時，模式來自
// 「包著 match 的那條陳述」——rootMode 若沒接上，這一類全會被誤報。
func TestCatchAllArmSilentForInlineWrappedArith(t *testing.T) {
	src := `f = (x i64, y i64) (res i64) {

    #{overflow=wrap}
    v = (x + y): {
        ok -> it

        ->
    }
    res = v
}
`
	should, unreach := countArmTraces(t, src)
	if should != 0 || unreach != 0 {
		t.Fatalf("inline wrapped arith should be silent, got should=%d unreach=%d", should, unreach)
	}
}

// TestCatchAllArmProvenByLiteralStillHints：靜態可證明的死臂仍要報 arm-unreach
// （HINT）——「注解靜默」不能順便把這條規則一起關掉。
func TestCatchAllArmProvenByLiteralStillHints(t *testing.T) {
	src := `f = () (res i64) {
    t = 1 + 2
    v = t: {
        ok -> it

        ->
    }
    res = v
}
`
	should, unreach := countArmTraces(t, src)
	if unreach != 1 || should != 0 {
		t.Fatalf("expected 1 arm-unreach, got should=%d unreach=%d", should, unreach)
	}
}
