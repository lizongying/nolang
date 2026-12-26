package checker

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

func parseContractProgram(t *testing.T, src string) *parser.Program {
	t.Helper()
	prog := parser.New(lexer.New(src)).ParseProgram()
	if prog == nil {
		t.Fatalf("parser returned nil program")
	}
	if len(prog.Errors) > 0 {
		t.Fatalf("parse errors: %v", prog.Errors)
	}
	return prog
}

func validateContractSrc(t *testing.T, src string) []ValidateResult {
	t.Helper()
	return ValidateContracts(parseContractProgram(t, src))
}

func requireContractNoErrors(t *testing.T, src string) {
	t.Helper()
	if errs := validateContractSrc(t, src); len(errs) > 0 {
		t.Fatalf("expected no contract errors, got %d: %+v", len(errs), errs)
	}
}

func requireContractError(t *testing.T, src string, traceID string) ValidateResult {
	t.Helper()
	errs := validateContractSrc(t, src)
	if len(errs) == 0 {
		t.Fatalf("expected contract error %s, got none", traceID)
	}
	for _, e := range errs {
		if e.TraceID == traceID {
			return e
		}
	}
	t.Fatalf("expected trace %s, got %+v", traceID, errs)
	return ValidateResult{}
}

func TestContractProvableViaPrecondition(t *testing.T) {
	requireContractNoErrors(t, `
valid-limit = (src str, max-len u32) (ok bool) {
    ok = src.len-bytes() <= max-len
}

#{in='src.len-bytes() <= max-len'}
#{out='r.len-bytes() <= max-len'}
truncate = (src str, max-len u32) (r str) {
    r = src
}
`)
}

func TestContractProvableViaPredicateInline(t *testing.T) {
	requireContractNoErrors(t, `
valid-limit = (src str, max-len u32) (ok bool) {
    ok = src.len-bytes() <= max-len
}

#{in='src.len-bytes() <= max-len'}
#{out='valid-limit(r, max-len)'}
truncate = (src str, max-len u32) (r str) {
    r = src
}
`)
}

func TestContractProvableViaBranch(t *testing.T) {
	requireContractNoErrors(t, `
#{in='n >= 0'}
#{out='r >= 0'}
abs = (n i64) (r i64) {
    n >= 0 -> {
        r = n
    } -> {
        r = 0
    }
}
`)
}

func TestContractProvableUpperBoundFromType(t *testing.T) {
	// u32 參數值域 [0, 2^32-1]：max-len <= 4294967295 恆成立。
	requireContractNoErrors(t, `
#{out='max-len <= 4294967295'}
bound = (max-len u32) (ok bool) {
    ok = max-len >= 0
}
`)
}

func TestContractUnprovable(t *testing.T) {
	requireContractError(t, `
#{out='r.len-bytes() <= max-len'}
bad = (src str, max-len u32) (r str) {
    r = src
}
`, ContractUnprovedTraceID)
}

func TestContractResultUninitializedPathUnprovable(t *testing.T) {
	requireContractError(t, `
#{in='x >= 0'}
#{out='r >= 0'}
maybe = (x i64) (r i64) {
    x > 0 -> {
        r = x
    }
}
`, ContractUnprovedTraceID)
}

func TestContractUnprovableFromArithmeticOpaque(t *testing.T) {
	// 語言級加法是 option 語義，不能當作數學加法推理。
	requireContractError(t, `
#{in='x >= 0'}
#{out='r >= x'}
addone = (x i64) (r i64) {
    r = x + 1
}
`, ContractUnprovedTraceID)
}

func TestContractParseError(t *testing.T) {
	requireContractError(t, `
#{out='(r >= 0'}
f = (x i64) (r i64) {
    r = x
}
`, ContractParseTraceID)
}

func TestContractOutNotBoolean(t *testing.T) {
	requireContractError(t, `
#{out='r'}
f = (x i64) (r i64) {
    r = x
}
`, ContractTypeTraceID)
}

func TestContractInNotBoolean(t *testing.T) {
	requireContractError(t, `
#{in='x'}
f = (x i64) (r i64) {
    r = x
}
`, ContractTypeTraceID)
}

func TestContractUnsupportedConstruct(t *testing.T) {
	requireContractError(t, `
#{out='r >= 0'}
f = (x i64) (r i64) {
    r = x > 0 ? 1 : 0
}
`, ContractUnsupportedTraceID)
}

func TestContractWrongPosition(t *testing.T) {
	err := requireContractError(t, `
#{in='x >= 0'}
f = (x i64) (r i64) {
    #{out='r >= 0'}
    r = x
}
`, ContractAnnotationTraceID)
	if err.Message == "" {
		t.Fatalf("expected non-empty message")
	}
}

func TestContractNonStringAnnotation(t *testing.T) {
	requireContractError(t, `
#{out=123}
f = (x i64) (r i64) {
    r = x
}
`, ContractAnnotationTraceID)
}

func TestContractMethodSelf(t *testing.T) {
	requireContractNoErrors(t, `
box {
    n i64
}

#{in='self.n >= 0'}
#{out='r >= 0'}
box.get = () (r i64) {
    r = self.n
}
`)
}

func TestContractMessageContainsFunctionName(t *testing.T) {
	err := requireContractError(t, `
#{out='r >= 0'}
f = (x i64) (r i64) {
    r = x
}
`, ContractUnprovedTraceID)
	if !strings.Contains(err.Message, "f") {
		t.Fatalf("expected message to mention function name, got %q", err.Message)
	}
}

func TestContractOnlyInSkipsProof(t *testing.T) {
	// 只有 in 時不做證明義務，僅解析與型別檢查。
	requireContractNoErrors(t, `
#{in='x >= 0'}
f = (x i64) (r i64) {
    r = x
}
`)
}

func TestContractU64NotBoundedAboveByInt64Max(t *testing.T) {
	// u64 值域 [0, 2^64-1] 超過 int64：不能把 MaxInt64 當成 u64 上界公理。
	requireContractError(t, `
#{out='x <= 9223372036854775807'}
f = (x u64) (r bool) {
    r = true
}
`, ContractUnprovedTraceID)
}

func TestContractU64LowerBoundIsZero(t *testing.T) {
	requireContractNoErrors(t, `
#{out='x >= 0'}
f = (x u64) (r bool) {
    r = true
}
`)
}

func TestContractIfGroupProvable(t *testing.T) {
	requireContractNoErrors(t, `
#{in='x >= 0'}
#{out='r >= 0'}
pick = (x i64) (r i64) {
    {
        x > 0 -> {
            r = x
        }

        -> {
            r = 0
        }
    }
}
`)
}

func TestContractIfGroupUnprovable(t *testing.T) {
	requireContractError(t, `
#{out='r > 0'}
pick = (x i64) (r i64) {
    {
        x > 0 -> {
            r = x
        }

        -> {
            r = 0
        }
    }
}
`, ContractUnprovedTraceID)
}

func TestContractMatchUnsupported(t *testing.T) {
	requireContractError(t, `
#{out='r >= 0'}
f = (x i64) (r i64) {
    r = x
    y: {
        ok -> { r = 1 }
        nil -> { r = 2 }
    }
}
`, ContractUnsupportedTraceID)
}
