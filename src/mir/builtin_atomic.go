package mir

import "fmt"

// emitBuiltinAtomic lowers the `atomic.*` builtins to LLVM sequential-
// consistency atomic instructions. All atomics operate on one i64 word whose
// address is carried as a ptrtoint-encoded i64, so it survives `th` spawn
// boundaries verbatim while the owning slice keeps the storage alive.
//
// This is the native LLVM path (no libatomic / C builtin symbols), so it works
// identically on macOS, Linux and Windows without extra link libraries.
func (c *codegen) emitBuiltinAtomic(inst *Inst, op string) error {
	if op == "atomic-fence" {
		c.sb.WriteString("  fence seq_cst\n")
		return nil
	}
	if op == "atomic-store" {
		if len(inst.Args) < 2 {
			return c.failAbort(inst, codegenTraceID, "atomic.store: needs (address, value)")
		}
		ptr := c.atomicPtrFromAddr(inst.Args[0])
		v := c.atomicI64Arg(inst.Args[1])
		c.sb.WriteString(fmt.Sprintf("  store atomic i64 %s, i64* %s seq_cst, align 8\n", v, ptr))
		return nil
	}

	if inst.Dst <= NoVal {
		return c.failAbort(inst, codegenTraceID, "atomic.%s: no result slot", op)
	}
	dstLT, _ := c.ptype(inst.Dst)
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return c.failAbort(inst, codegenTraceID, "atomic.%s: no result storage", op)
	}

	if op == "atomic-addr" {
		if len(inst.Args) < 2 {
			return c.failAbort(inst, codegenTraceID, "atomic.addr: needs (slice, index)")
		}
		ptr, err := c.atomicWordPtr(inst.Args[0], inst.Args[1])
		if err != nil {
			return c.failAbort(inst, codegenTraceID, "atomic.addr: %s", err)
		}
		addr := c.treg("at.addr")
		c.sb.WriteString(fmt.Sprintf("  %s = ptrtoint i64* %s to i64\n", addr, ptr))
		return c.storeAtomicResult(inst, op, dstLT, dstSlot, "i64", addr)
	}

	minArgs := 1
	if op != "atomic-load" {
		minArgs = 2
	}
	if op == "atomic-cas" {
		minArgs = 3
	}
	if len(inst.Args) < minArgs {
		return c.failAbort(inst, codegenTraceID, "atomic.%s: too few arguments", op)
	}
	ptr := c.atomicPtrFromAddr(inst.Args[0])

	var res, resLT string
	switch op {
	case "atomic-load":
		r := c.treg("at.ld")
		c.sb.WriteString(fmt.Sprintf("  %s = load atomic i64, i64* %s seq_cst, align 8\n", r, ptr))
		res, resLT = r, "i64"
	case "atomic-cas":
		expected := c.atomicI64Arg(inst.Args[1])
		desired := c.atomicI64Arg(inst.Args[2])
		r := c.treg("at.cas")
		c.sb.WriteString(fmt.Sprintf("  %s = cmpxchg i64* %s, i64 %s, i64 %s seq_cst seq_cst\n", r, ptr, expected, desired))
		ok := c.treg("at.ok")
		c.sb.WriteString(fmt.Sprintf("  %s = extractvalue { i64, i1 } %s, 1\n", ok, r))
		res, resLT = ok, "i1"
	default:
		rmw := ""
		switch op {
		case "atomic-swap":
			rmw = "xchg"
		case "atomic-add":
			rmw = "add"
		case "atomic-sub":
			rmw = "sub"
		case "atomic-and":
			rmw = "and"
		case "atomic-or":
			rmw = "or"
		case "atomic-xor":
			rmw = "xor"
		default:
			return c.failAbort(inst, codegenTraceID, "atomic: unknown op %q", op)
		}
		v := c.atomicI64Arg(inst.Args[1])
		r := c.treg("at.rmw")
		c.sb.WriteString(fmt.Sprintf("  %s = atomicrmw %s i64* %s, i64 %s seq_cst\n", r, rmw, ptr, v))
		res, resLT = r, "i64"
	}
	return c.storeAtomicResult(inst, op, dstLT, dstSlot, resLT, res)
}

func (c *codegen) storeAtomicResult(inst *Inst, op, dstLT, dstSlot, resLT, res string) error {
	v := c.coerce(resLT, res, dstLT)
	if v == "" {
		return c.failAbort(inst, codegenTraceID, "atomic.%s: cannot store %s into %s", op, resLT, dstLT)
	}
	c.sb.WriteString(fmt.Sprintf("  store %s %s, %s* %s\n", dstLT, v, dstLT, dstSlot))
	return nil
}

// atomicPtrFromAddr materializes an i64* from a ptrtoint-encoded i64 address.
func (c *codegen) atomicPtrFromAddr(v ValueID) string {
	p := c.atomicI64Arg(v)
	r := c.treg("at.ptr")
	c.sb.WriteString(fmt.Sprintf("  %s = inttoptr i64 %s to i64*\n", r, p))
	return r
}

// atomicWordPtr returns the LLVM i64* address of a[idx] for a []i64 MIR value.
func (c *codegen) atomicWordPtr(a, idx ValueID) (string, error) {
	dp := c.dataPtrOf(a)
	if dp == "" {
		return "", fmt.Errorf("cannot take data pointer of slice argument")
	}
	bc := c.treg("at.bc")
	c.sb.WriteString(fmt.Sprintf("  %s = bitcast i8* %s to i64*\n", bc, dp))
	lt, reg := c.loadVal(idx)
	i64 := c.coerce(lt, reg, "i64")
	if i64 == "" {
		return "", fmt.Errorf("index lowered to %s, want i64", lt)
	}
	if i64 == "0" {
		return bc, nil
	}
	g := c.treg("at.gep")
	c.sb.WriteString(fmt.Sprintf("  %s = getelementptr inbounds i64, i64* %s, i64 %s\n", g, bc, i64))
	return g, nil
}

// atomicI64Arg loads one scalar argument and coerces it to i64.
func (c *codegen) atomicI64Arg(v ValueID) string {
	lt, reg := c.loadVal(v)
	return c.coerce(lt, reg, "i64")
}
