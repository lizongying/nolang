package builtin

import "github.com/lizongying/nolang/parser"

// atomic — LLVM IR sequential-consistency atomic primitives.
//
// An atomic word is represented by a stable i64 address (ptrtoint-encoded
// pointer to an 8-byte i64 slot). Scalar addresses pass across `th` OS thread
// spawn boundaries verbatim, while the owning `[]i64` slice held alongside in
// atomic.word keeps the backing buffer alive for the whole group. This needs
// neither `&x` syntax nor manual malloc/free.
func init() {
	sliceI64 := &parser.SliceType{Elem: parser.TypeI64}
	add := func(name, forward, doc string, params, ret []parser.Type) {
		BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
			ReceiverType: ReceiverGlobal,
			MethodName:   name,
			Params:       params,
			Return:       ret,
			Doc:          doc,
			ForwardFunc:  forward,
		})
	}

	// _addr: ptrtoint address of a[i] in a []i64 backing buffer.
	add("_atomic-addr", "atomic-addr", "internal: address of a[i] as an i64",
		[]parser.Type{sliceI64, parser.TypeI64}, []parser.Type{parser.TypeI64})

	ptr := []parser.Type{parser.TypeI64}
	ptrVal := []parser.Type{parser.TypeI64, parser.TypeI64}
	add("_atomic-load", "atomic-load", "internal: sequential-consistency atomic load", ptr, []parser.Type{parser.TypeI64})
	add("_atomic-store", "atomic-store", "internal: sequential-consistency atomic store", ptrVal, nil)
	add("_atomic-swap", "atomic-swap", "internal: atomic exchange, returning the old value", ptrVal, []parser.Type{parser.TypeI64})
	add("_atomic-cas", "atomic-cas", "internal: atomic compare-and-exchange, returning success",
		[]parser.Type{parser.TypeI64, parser.TypeI64, parser.TypeI64}, []parser.Type{parser.TypeBool})
	add("_atomic-add", "atomic-add", "internal: atomic add, returning the old value", ptrVal, []parser.Type{parser.TypeI64})
	add("_atomic-sub", "atomic-sub", "internal: atomic subtract, returning the old value", ptrVal, []parser.Type{parser.TypeI64})
	add("_atomic-and", "atomic-and", "internal: atomic bitwise and, returning the old value", ptrVal, []parser.Type{parser.TypeI64})
	add("_atomic-or", "atomic-or", "internal: atomic bitwise or, returning the old value", ptrVal, []parser.Type{parser.TypeI64})
	add("_atomic-xor", "atomic-xor", "internal: atomic bitwise xor, returning the old value", ptrVal, []parser.Type{parser.TypeI64})
	add("atomic.fence", "atomic-fence", "Sequential-consistency memory fence", nil, nil)
}
