package mir

import (
	"os"
	"strings"
	"testing"
)

// TestBufioReaderOwnedVecLeafIsDropped pins the owned-vec-leaf tier opt-in for
// bufio.reader.buf. reader.init deep-copies the caller-supplied buffer into the
// struct (`r.buf = buf`); the field is a %vec outside ownedVecLeafTiers, so
// without the borrow-read tier the struct is classified owned=false, gets no
// destructor, and the deep copy leaks (measured 4112 B/call with a 4096-byte
// buffer; LSan stack in _nolang_main, reproduced by nodb/tmp/lbr1.no).
//
// Opting into ownedVecBorrowReadTiers (not ownedVecLeafTiers) keeps field READS
// as cheap retain/release — fill()/read-line() read .buf on every iteration —
// while making the drop walk free the field. The assertion walks the same
// predicate codegen uses: the field must be in StructOwnedLeafFieldIdxs, which
// drives both emitStructDropHelper (free) and emitLeafFieldsCloneR (clone).
// The tier is gated by NOLANG_FIX_BUFIO_READER_OWNED=0 for A/B; this test runs
// with the fix enabled.
const bufioReaderOwnedVecSrc = `
bufio_reader {
    fd i64
    buf []byte
    pos i64
    avail i64
}
mk = () (r bufio_reader) {
    b = with-len(4096)
    r.buf = b
    r.fd = 0
    r.pos = 0
    r.avail = 0
}
main = () {
    r = mk()
    print(r.buf.len())
}
`

func TestBufioReaderOwnedVecLeafIsDropped(t *testing.T) {
	if os.Getenv("NOLANG_FIX_BUFIO_READER_OWNED") == "0" {
		t.Skip("fix disabled by NOLANG_FIX_BUFIO_READER_OWNED=0")
	}
	m := lowerForTest(t, bufioReaderOwnedVecSrc)
	key := m.StructKeyOf("bufio_reader")
	if key == "" {
		t.Fatal("struct bufio_reader not found")
	}
	idx, ok := m.FieldIndex(key, "buf")
	if !ok {
		t.Fatal("field buf not found on bufio.reader")
	}
	if !m.StructFieldIsOwnedLeaf(key, idx) {
		t.Fatalf("bufio.reader.buf is not an owned leaf; the deep copy made at init will leak")
	}
	// The same predicate drives emitStructDropHelper (free) and
	// emitLeafFieldsCloneR (clone); opting the field in is what makes the
	// struct own its buffer and get a destructor at all.
	if !m.StructHasOwnedLeafFields(key) {
		t.Fatal("bufio.reader classified as owning no heap; no destructor will be emitted")
	}
}

// TestOwnedVecLeafFieldStorePreservesCap pins the bufio correctness fix: an
// owned %vec leaf stored into a struct field must use the CAPACITY-preserving
// clone (vec_bufclone), not the value-list clone (vecDeepClone). reader.init
// receives `with-cap(64)` at len 0; vecDeepClone clamps cap to len and returns
// {0,0,0}, so reader.fill's `fs.read(fd, buf, buf.cap)` became a 0-byte read
// and bufio.no dropped from 9/9 to 4/9 (fill false, wrong read-byte/read-line).
// The store path is shared with cloneIfBorrowedParamSlice, so both agree now.
func TestOwnedVecLeafFieldStorePreservesCap(t *testing.T) {
	if os.Getenv("NOLANG_FIX_BUFIO_READER_OWNED") == "0" {
		t.Skip("fix disabled by NOLANG_FIX_BUFIO_READER_OWNED=0")
	}
	const src = `
bufio_reader {
    fd i64
    buf []byte
    pos i64
    avail i64
}
reader-init = (fd i64, buf []byte) (r bufio_reader) {
    r.fd = fd
    r.buf = buf
}
main = () {
    b []byte = []
    r = reader-init(0, b)
    print(r.buf.len())
}
`
	m := lowerForTest(t, src)
	ir, err := m.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v", err)
	}
	body := irFunc(ir, "reader_init")
	if body == "" {
		t.Fatalf("reader_init function missing from IR")
	}
	if !strings.Contains(body, "@__nolang_vec_bufclone_") {
		t.Fatalf("owned %%vec leaf field store did not use cap-preserving bufclone:\n%s", body)
	}
	if strings.Contains(body, "@__nolang_vec_clone_") {
		t.Fatalf("owned %%vec leaf field store used value-list clone (clamps cap to len):\n%s", body)
	}
}
