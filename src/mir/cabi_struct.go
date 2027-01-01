package mir

import (
	"fmt"

	"github.com/lizongying/nolang/ty"
)

// cFieldLLVMType maps a `#{cstruct}` field's Nolang spelling to its C ABI LLVM
// storage type. Nolang normally stores i32/u32 in an i64 slot; a C struct field
// must be 4 bytes wide. The same table drives LLVM struct type emission, field
// loads/stores, and compile-time size/offset verification.
func (c *codegen) cFieldLLVMType(raw string) (string, bool) {
	st := c.mod.tyOf(raw)
	if st == nil {
		return "", false
	}
	switch st.Kind {
	case ty.Int:
		switch st.Bits {
		case 8:
			return "i8", true
		case 16:
			return "i16", true
		case 32:
			return "i32", true
		case 64:
			return "i64", true
		}
	case ty.Char:
		return "i32", true
	case ty.Bool:
		return "i8", true
	case ty.Float:
		if st.Bits == 32 {
			return "float", true
		}
		return "double", true
	case ty.Ptr:
		// Opaque C pointer: pointer-sized word on 64-bit targets.
		return "i64", true
	case ty.Array:
		if st.Elem == nil || st.Len < 0 {
			return "", false
		}
		et, ok := c.cFieldLLVMType(st.Elem.Raw())
		if !ok {
			return "", false
		}
		return fmt.Sprintf("[%d x %s]", st.Len, et), true
	case ty.Named:
		if _, ok := c.mod.CStructs[st.Name]; ok {
			return "%" + sanitize(st.Name), true
		}
		if q := c.mod.uniqueQualifiedStruct(st.Name); q != "" {
			if _, ok := c.mod.CStructs[q]; ok {
				return "%" + sanitize(q), true
			}
		}
	}
	return "", false
}

// cStructFieldType returns the declared C field type for a named field of a
// `#{cstruct}`, or "" when the struct is not a cstruct / the lookup fails.
func (c *codegen) cStructFieldType(structKey, field string) (string, bool) {
	idx, ok := c.mod.FieldIndex(structKey, field)
	if !ok {
		return "", false
	}
	f, ok := c.fieldAt(structKey, idx)
	if !ok {
		return "", false
	}
	return c.cFieldLLVMType(f.TypeRaw)
}

// cFieldToNolang widens a loaded C field value into the Nolang storage type
// (i64 / double / i1), honouring the field's signedness for unsigned widths.
func (c *codegen) cFieldToNolang(raw, flt, val, dstLT string) string {
	if flt == dstLT {
		return val
	}
	st := c.mod.tyOf(raw)
	unsigned := st != nil && ((st.Kind == ty.Int && !st.Signed) || st.Kind == ty.Bool || st.Kind == ty.Char)
	if (flt == "float" || flt == "double") && (dstLT == "float" || dstLT == "double") {
		return c.coerceInt(val, flt, dstLT)
	}
	if !unsigned {
		if cv := c.coerce(flt, val, dstLT); cv != "" {
			return cv
		}
	}
	fw, fok := intWidth(flt)
	tw, tok := intWidth(dstLT)
	if !fok || !tok || fw >= tw {
		return c.coerceInt(val, flt, dstLT)
	}
	c.loadSeq++
	r := fmt.Sprintf("%%cfw.%d", c.loadSeq)
	op := "zext"
	if !unsigned && flt != "i8" && flt != "i1" {
		op = "sext"
	}
	fmt.Fprintf(c.sb, "  %s = %s %s %s to %s\n", r, op, flt, val, dstLT)
	return r
}

// cStructLayout computes the C ABI byte layout of a `#{cstruct}` and checks
// the declared `#{cstruct, size=N, align=M}` and field `#{offset=N}` contracts.
func (c *codegen) cStructLayout(key string, seen map[string]bool) (SizeAlign, map[string]int64, error) {
	fields, ok := c.mod.StructFields[key]
	if !ok {
		return SizeAlign{}, nil, fmt.Errorf("cstruct %q has no fields", key)
	}
	if seen == nil {
		seen = map[string]bool{}
	}
	if seen[key] {
		return SizeAlign{}, nil, fmt.Errorf("cstruct %q is recursive", key)
	}
	next := map[string]bool{}
	for k, v := range seen {
		next[k] = v
	}
	next[key] = true

	offsets := map[string]int64{}
	var cur, maxAlign int64 = 0, 1
	for _, f := range fields {
		flt, ok := c.cFieldLLVMType(f.TypeRaw)
		if !ok {
			return SizeAlign{}, nil, fmt.Errorf("cstruct %q field %q: unsupported C field type %q", key, f.Name, f.TypeRaw)
		}
		sa, ok := c.llvmSizeAlign(flt, next)
		if !ok {
			return SizeAlign{}, nil, fmt.Errorf("cstruct %q field %q: cannot resolve size of %s", key, f.Name, flt)
		}
		al := sa.Align
		if al < 1 {
			al = 1
		}
		cur = lasRoundUp(cur, al)
		offsets[f.Name] = cur
		cur += sa.Size
		maxAlign = lasMax(maxAlign, al)
	}
	result := SizeAlign{Size: lasRoundUp(cur, maxAlign), Align: maxAlign}
	if info := c.mod.CStructs[key]; info != nil {
		if info.Size > 0 && result.Size != info.Size {
			return SizeAlign{}, nil, fmt.Errorf("cstruct %q: declared size=%d but C layout is %d bytes", key, info.Size, result.Size)
		}
		if info.Align > 0 && result.Align != info.Align {
			return SizeAlign{}, nil, fmt.Errorf("cstruct %q: declared align=%d but C layout alignment is %d", key, info.Align, result.Align)
		}
		for name, want := range info.Offset {
			got, ok := offsets[name]
			if !ok {
				return SizeAlign{}, nil, fmt.Errorf("cstruct %q: offset assertion for unknown field %q", key, name)
			}
			if got != want {
				return SizeAlign{}, nil, fmt.Errorf("cstruct %q field %q: declared offset=%d but C layout offset is %d", key, name, want, got)
			}
		}
	}
	return result, offsets, nil
}

// verifyCStructLayouts enforces every `#{cstruct}` layout contract once, before
// emitting function bodies. A mismatch is a hard compile error: silently wrong
// offsets corrupting GPU/C memory is worse than a failed build.
func (c *codegen) verifyCStructLayouts() error {
	for key := range c.mod.CStructs {
		if _, _, err := c.cStructLayout(key, nil); err != nil {
			return err
		}
	}
	return nil
}
