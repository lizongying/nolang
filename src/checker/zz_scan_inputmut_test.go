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

// TestScanInputMutOnce 是一次性扫描工具：统计 std 源文件里写入输入参数的真实命中。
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
