package checker

import (
	"testing"

	"github.com/lizongying/nolang/parser"
)

// TestAnnotationPinsUnionResult 釘住「把聯集別名結果釘成具體型別的標註不是冗餘」。
//
// 形態來源是 test-std/src/float.no 與 num.no：`inf f64 = one.div(zero)`
// 的右值宣告回傳型別是聯集 `float`，而 inferExprType 會按接收者把它升級成
// `f64`，於是「標註 == 推斷」成立、tcpoxtfd 報冗餘、`no fmt` 刪掉標註；之後
// codegen 的聯集分派拿不到接收者型別，退回不存在的具體名 `f64.is-inf`
// （unknown callee [m1rcg000]），`sign(nan)` 更落到整數分支比較 double 的位元
// 模式而得 1。標註在這裡是單態化釘，不是重複型別。
func TestAnnotationPinsUnionResult(t *testing.T) {
	if StdSigKey == "" {
		t.Skip("no injected StdSigKey: std tables unavailable (use make test)")
	}
	varTypes := map[string]string{"one": "f64", "nz": "f64"}

	if !annotationPinsUnionResult(testCallMethod("one", "div"), varTypes, "f64") {
		t.Fatal(`one.div(zero) 聲明回傳 float，標註 f64 必須視為單態化釘（不可報冗餘）`)
	}
	if annotationPinsUnionResult(testCallMethod("one", "div"), varTypes, "float") {
		t.Fatal(`標註寫成聲明的 float 時沒有釘任何東西，仍應報冗餘`)
	}
	if annotationPinsUnionResult(testCallMethod("nope", "div"), varTypes, "f64") {
		t.Fatal(`接收者型別未知時不得猜（寧可漏報）`)
	}
	if annotationPinsUnionResult(&parser.Identifier{Value: "one"}, varTypes, "f64") {
		t.Fatal(`非呼叫右值不適用本規則`)
	}
	if annotationPinsUnionResult(testCallMethod("one", "div"), varTypes, "") {
		t.Fatal(`無標註時無從判斷`)
	}
}
