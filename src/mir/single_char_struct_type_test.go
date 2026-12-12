package mir

import (
	"regexp"
	"strings"
	"testing"
)

// 单字符 struct 名（`p`）在 LLVM 里的拼写是 `%p` —— 长度 2。旧判据
// `len(lt) > 2 && lt[0] == '%'` 因此把每一个单字符具名类型都拒了：
//   - 作参数 -> `unsupported param type %p in func f`
//   - 作结果 / 调用返回值 -> `unsupported value type %p in func main`
//
// 修这一行会让「结果位置的单字母」撞上隐式泛型模板（见 build 侧的
// dropShadowedImplicitGenerics），所以两侧必须一起修；本测试钉住 codegen 这一侧：
// `%p` 必须被当成受支持的具名类型，并且真的出现在类型定义与函数签名里。
func TestSupportedLLVMAcceptsSingleCharStructName(t *testing.T) {
	for _, lt := range []string{"%p", "%s", "%vec", "%str-long", "[2 x i64]"} {
		if !supportedLLVM(lt) {
			t.Errorf("supportedLLVM(%q) = false; a single-letter user type is spelled `%%p`, "+
				"which is a legal named LLVM type and must pass the gate", lt)
		}
	}
	// 反向保障：空串、裸 `%`、非具名形态仍必须被拒（判据不是「什么都放行」）。
	// 注意 `%*` / `%%` 这类两字符拼写按新判据**会**通过 —— 但 sanitize() 把非
	// [a-zA-Z0-9_] 一律映射成 `_`，codegen 永远不会产出它们，故不在此断言。
	for _, lt := range []string{"", "%", "x", "i64*"} {
		if supportedLLVM(lt) {
			t.Errorf("supportedLLVM(%q) = true; a bare `%%` prefix is not a named type", lt)
		}
	}
}

const singleCharStructSrc = `
p {
    x i64
}

take = (a p) (out i64) {
    out = a.x
}

mk = (n i64) (out p) {
    out = p { x: n }
}

v p = mk(3)
print(take(v))
`

func TestSingleCharStructFlowsThroughParamsAndResults(t *testing.T) {
	mod := lowerForTest(t, singleCharStructSrc)
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed for a single-letter struct type (param + result): %v", err)
	}
	if !regexp.MustCompile(`%p = type \{`).MatchString(ir) {
		t.Errorf("expected a named LLVM type `%%p = type { ... }` for the struct declared as `p`\n%s", ir)
	}
	for _, fn := range []string{"take", "mk"} {
		if !regexp.MustCompile(`define void @` + fn + `\(`).MatchString(ir) {
			t.Errorf("function %q was not emitted (its signature carries %%p)\n%s", fn, ir)
		}
	}
	if strings.Contains(ir, "unsupported value type") || strings.Contains(ir, "unsupported param type") {
		t.Errorf("codegen still reported an unsupported type\n%s", ir)
	}
}
