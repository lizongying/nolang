package checker

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

func parseSelfMutProg(t *testing.T, src string) *parser.Program {
	t.Helper()
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	return prog
}

func selfMutCounts(program *parser.Program) map[string]int {
	out := map[string]int{}
	for _, v := range ValidateSelfMutation(program) {
		out[v.Kind]++
	}
	return out
}

func TestValidateSelfMutation(t *testing.T) {
	const src = `buf {
    data []byte
}
buf.put = (b byte) (self) {
    .data.push(b)
}
buf.read = () (out byte) {
    out = .data[0]
}
buf.fieldWrite = (b byte) {
    .data.push(b)
    .tail = b
}
buf.selfAssign = () {
    self = buf{}
}
buf.mutableCall = (b byte) {
    .put(b)
}
`
	program := parseSelfMutProg(t, src)

	// Explicit (self) must be preserved on the declaration.
	found := false
	for _, st := range program.Statements {
		fd, ok := st.(*parser.FunctionDefinition)
		if ok && fd.Name == "buf.put" {
			found = true
			if !fd.SelfMutable {
				t.Fatal("buf.put: SelfMutable = false, want true")
			}
		}
	}
	if !found {
		t.Fatal("buf.put definition not found")
	}

	counts := selfMutCounts(program)
	t.Logf("violations: %#v", counts)
	if counts["field-write"] != 1 {
		t.Errorf("field-write = %d, want 1", counts["field-write"])
	}
	if counts["self-assign"] != 1 {
		t.Errorf("self-assign = %d, want 1", counts["self-assign"])
	}
	if counts["mutable-call"] != 1 {
		t.Errorf("mutable-call = %d, want 1", counts["mutable-call"])
	}
}

// vet 跑在 resolveSelfMethodCalls 之後的 merged program 上：`.put(b)` 會被
// 去糖成 `buf.put(self, b)`。必須同時認得這個形狀，否則 vet 漏報。
func TestValidateSelfMutationAfterResolveSelfMethodCalls(t *testing.T) {
	const src = `buf {
    data []byte
}
buf.put = (b byte) (self) {
    .data.push(b)
}
buf.add = (b byte) {
    .put(b)
}
`
	program := parseSelfMutProg(t, src)
	ResolveSelfMethodCalls(program)
	counts := selfMutCounts(program)
	if counts["mutable-call"] != 1 {
		t.Errorf("mutable-call after resolve = %d, want 1; all: %#v", counts["mutable-call"], counts)
	}
}

// 不同型別可以有同名方法：hashmap.get 可寫不應讓唯讀的 yaml.get 被
// 經由 yaml.get-str 的 `.get()` 呼叫誤報。
func TestValidateSelfMutationDoesNotConfuseSameNameMethods(t *testing.T) {
	const src = `yaml {
    root i64
}
hashmap {
    n i64
}
hashmap.get = () (self, out i64) {
    .n = 1
    out = .n
}
yaml.get = () (out i64) {
    out = .root
}
yaml.get-str = () (out i64) {
    out = .get()
}
`
	program := parseSelfMutProg(t, src)
	if got := ValidateSelfMutation(program); len(got) != 0 {
		t.Fatalf("same-name method on another receiver type must not be reported, got %+v", got)
	}
}

func TestValidateSelfMutationAllowsReadOnlySelf(t *testing.T) {
	const src = `point {
    x i64
}
point.getx = () (out i64) {
    out = .x
    print(self)
}
`
	program := parseSelfMutProg(t, src)
	if got := ValidateSelfMutation(program); len(got) != 0 {
		t.Fatalf("read-only method must not be reported, got %+v", got)
	}
}
