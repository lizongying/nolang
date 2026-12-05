package checker

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// TestScanInputMutOnce 是 env-gated 的全域稽核工具：统计指定根目录里写入输入参数的
// 真实命中，默认跳过。用法：
//
//	SCAN_STD_ROOT=/path/to/no/src/std go test ./checker -run '^TestScanInputMutOnce$' -v
//
// 与 input_param_mut_test.go 的单元回归互补：后者钉住判定边界，后者用于改造前后
// 对整棵源码树做零命中验收。
func TestScanInputMutOnce(t *testing.T) {
	root := os.Getenv("SCAN_STD_ROOT")
	if root == "" {
		t.Skip("set SCAN_STD_ROOT")
	}
	var files []string
	filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(p, ".no") {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	total := 0
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		p := parser.New(lexer.New(string(src)))
		prog := p.ParseProgram()
		if prog == nil {
			continue
		}
		vs := ValidateInputParamMutation(prog)
		if len(vs) == 0 {
			continue
		}
		total += len(vs)
		fmt.Printf("FILE %s  hits=%d\n", strings.TrimPrefix(f, root+"/"), len(vs))
		for _, v := range vs {
			fmt.Printf("  L%d %s: %s %s -> %s\n", v.Line, v.Function, v.Param, v.Kind, v.Detail)
		}
	}
	fmt.Printf("TOTAL_HITS=%d FILES=%d\n", total, len(files))
}
