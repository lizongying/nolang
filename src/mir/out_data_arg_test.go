package mir

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/builtin"
)

// R19 hardening: only a C callee that WRITES into a StrDataArg buffer may be
// marked OutDataArg. read() must be (otherwise a copy-path slice loses the
// write); write() must not be. Any future OutDataArg must also be a StrDataArg,
// because the marshaller only has a data pointer for those positions.
func TestOutDataArgMarksOnlyCalleeWrites(t *testing.T) {
	read := builtin.FindBuiltinMethod("read")
	write := builtin.FindBuiltinMethod("write")
	if read == nil || read.CLibCall == nil {
		t.Fatal("read CLibCall missing")
	}
	if write == nil || write.CLibCall == nil {
		t.Fatal("write CLibCall missing")
	}
	if !read.CLibCall.StrDataArg[1] || !read.CLibCall.OutDataArg[1] {
		t.Fatalf("read buf must be both StrDataArg and OutDataArg: %+v", read.CLibCall)
	}
	if !write.CLibCall.StrDataArg[1] || write.CLibCall.OutDataArg[1] {
		t.Fatalf("write buf must be StrDataArg but not OutDataArg: %+v", write.CLibCall)
	}
	for _, m := range builtin.BuiltinMethodList {
		if m.CLibCall == nil {
			continue
		}
		for i := range m.CLibCall.OutDataArg {
			if !m.CLibCall.StrDataArg[i] {
				t.Errorf("%s: OutDataArg[%d] has no StrDataArg backing", m.MethodName, i)
			}
		}
	}
}

// The alias array is a memory slot, not a raw SSA register: producers store
// the source+offset base, redefinitions clear it, and unindexed values emit
// nothing (so ordinary CLibCall arguments keep their normal code path).
func TestAliasSlotsSetClearAndIndex(t *testing.T) {
	c := &codegen{
		sb:            &strings.Builder{},
		aliasSlotIdx:  map[ValueID]int{},
		aliasSlotsPtr: "%alias.1",
	}
	c.addAliasSlot(ValueID(11))
	c.addAliasSlot(ValueID(12))
	c.addAliasSlot(ValueID(11))
	if len(c.aliasSlotIdx) != 2 || c.aliasSlotIdx[ValueID(11)] != 0 || c.aliasSlotIdx[ValueID(12)] != 1 {
		t.Fatalf("alias index = %v", c.aliasSlotIdx)
	}

	c.setAlias(ValueID(11), "%src.7")
	if got := c.sb.String(); !strings.Contains(got, "store i8* %src.7, i8**") {
		t.Fatalf("setAlias did not emit a store: %q", got)
	}
	c.sb.Reset()
	c.setAlias(ValueID(11), "")
	if got := c.sb.String(); !strings.Contains(got, "store i8* null, i8**") {
		t.Fatalf("clear did not emit a null store: %q", got)
	}
	c.sb.Reset()
	c.setAlias(ValueID(99), "%src.9")
	if got := c.sb.String(); got != "" {
		t.Fatalf("unindexed value emitted IR: %q", got)
	}
}
