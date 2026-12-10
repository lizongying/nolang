package fmt

import (
	"strings"
	"testing"
)

// ProcessSpawnStatement 曾不在 attachedAnnotations 的白名单里：`#{timeout = 50}`
// 独立行注解被 parser 附加到 `pr` 语句后，formatter 查不到它，于是每次 no fmt
// 都把 timeout 注解静默删掉 —— 语义直接从「50ms 后 cancelled」变成「永不超时」。
// 这条回归同时钉住独立行与尾随两种写法，以及二次格式化幂等。
func TestFormatPreservesTimeoutAnnotationOnProcessSpawn(t *testing.T) {
	cases := map[string]string{
		"standalone": "g = () {\n" +
			"    awy {\n" +
			"        #{timeout = 50}\n" +
			"        pr work(1)\n" +
			"    }\n" +
			"}\n",
		"trailing": "g = () {\n" +
			"    awy {\n" +
			"        pr work(1) #{timeout = 50}\n" +
			"    }\n" +
			"}\n",
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			first := FormatFile(src)
			if want := "#{timeout=50}"; !strings.Contains(first, want) {
				t.Fatalf("timeout annotation was dropped:\n--- in ---\n%s\n--- out ---\n%s", src, first)
			}
			second := FormatFile(first)
			if second != first {
				t.Fatalf("format is not idempotent:\n--- first ---\n%s\n--- second ---\n%s", first, second)
			}
		})
	}
}
