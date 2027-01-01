package mir

import (
	"fmt"
	"strings"

	"github.com/lizongying/nolang/ty"
)

// cabiCallbackThunkKey identifies a generated C ABI thunk by target function
// and callback signature, so several call sites sharing one callback reuse a
// single wrapper symbol.
type cabiCallbackThunkKey struct {
	funcID int
	sigRaw string
}

// emitCFuncThunk returns an LLVM `i64` operand for a C ABI function-pointer
// argument of a `#{c}` extern call (pointer-sized integer, matching the extern
// declaration's `i64` C ABI parameter). `argID` is the argument ValueID produced
// by OpFuncRef (its Name is the raw HIR name of a Nolang function), or a zero
// constant for NULL.
func (c *codegen) emitCFuncThunk(externName, raw string, argID ValueID) (string, error) {
	sigRaw, signalSafe, ok := cFuncSigOf(raw)
	if !ok {
		return "", fmt.Errorf("extern %s: invalid C callback type %q", externName, raw)
	}
	av := c.mod.Value(argID)
	if av == nil {
		return "", fmt.Errorf("extern %s: callback argument has no MIR value", externName)
	}
	if av.Name == "" {
		if defIID, ok := c.defInst[argID]; ok {
			if def := c.mod.Inst(defIID); def != nil && def.Op == OpConst && def.Int == 0 && def.Flt == 0 {
				return "i64 0", nil
			}
		}
		return "", fmt.Errorf("extern %s: C callback must be a named, non-capturing function (or null)", externName)
	}
	if _, ok := c.mod.FuncByName[av.Name]; !ok {
		return "", fmt.Errorf("extern %s: C callback %q must be a named function", externName, av.Name)
	}
	fid, found := c.mod.FuncByName[av.Name]
	if !found {
		return "", fmt.Errorf("extern %s: callback function %q was not lowered", externName, av.Name)
	}
	target := c.mod.Func(fid)
	if target == nil || target.IsExtern || target.Variadic {
		return "", fmt.Errorf("extern %s: callback %q must be a Nolang function definition", externName, av.Name)
	}
	key := cabiCallbackThunkKey{funcID: int(fid), sigRaw: raw}
	if sym, exists := c.cabiThunks[key]; exists {
		return "i64 ptrtoint (i8* @" + sym + " to i64)", nil
	}

	st := ty.Parse(sigRaw)
	if st == nil || st.Kind != ty.Func {
		return "", fmt.Errorf("extern %s: cannot parse C callback signature %q", externName, sigRaw)
	}

	// Split target MIR parameters into in-params and out-params (results).
	isResult := make(map[ValueID]bool, len(target.ResultParams))
	for _, rp := range target.ResultParams {
		isResult[rp] = true
	}
	var inParams, outParams []ValueID
	for _, p := range target.Params {
		if isResult[p] {
			outParams = append(outParams, p)
		} else {
			inParams = append(inParams, p)
		}
	}
	if len(inParams) != len(st.Params) || len(outParams) != len(st.Results) {
		return "", fmt.Errorf("extern %s: callback %q signature mismatch: C expects %d params / %d results, Nolang has %d / %d",
			externName, av.Name, len(st.Params), len(st.Results), len(inParams), len(outParams))
	}
	if signalSafe {
		if len(st.Results) != 0 {
			return "", fmt.Errorf("extern %s: signal-safe callback %q must return void", externName, av.Name)
		}
		for _, p := range st.Params {
			info, valid := ffiTypeInfo(p.Raw())
			if !valid || (info.Norm != "i32" && info.Norm != "i64") {
				return "", fmt.Errorf("extern %s: signal-safe callback %q only accepts i32/i64 params", externName, av.Name)
			}
		}
		if err := c.validateSignalSafeBody(target); err != nil {
			return "", fmt.Errorf("extern %s: %w", externName, err)
		}
	}

	// c.ptype consults c.cf first; thunks are emitted into extraGlobals outside
	// any function body, so clear c.cf to force the module-value fallback.
	savedCF := c.cf
	c.cf = NoFunc
	defer func() { c.cf = savedCF }()

	c.cabiThunkSeq++
	sym := fmt.Sprintf("__cabi_thunk.%s.%d", sanitize(target.Name), c.cabiThunkSeq)
	c.cabiThunks[key] = sym

	cParamLLVM := make([]string, 0, len(st.Params))
	for _, p := range st.Params {
		info, valid := ffiTypeInfo(p.Raw())
		if !valid {
			return "", fmt.Errorf("extern %s: unsupported C callback param type %q", externName, p.Raw())
		}
		if info.Norm == "str" && signalSafe {
			return "", fmt.Errorf("extern %s: signal-safe callback cannot take str params", externName)
		}
		cParamLLVM = append(cParamLLVM, info.LLVM)
	}
	retLLVM := "void"
	if len(st.Results) > 0 {
		info, valid := ffiTypeInfo(st.Results[0].Raw())
		if !valid || info.Norm == "str" {
			return "", fmt.Errorf("extern %s: callback %q has unsupported C result type %q", externName, av.Name, st.Results[0].Raw())
		}
		retLLVM = info.LLVM
	}

	var b strings.Builder
	// Helpers such as c.coerce and emitBorrowSafeZero emit into c.sb; point it
	// at the thunk buffer while building this wrapper.
	outerSB := c.sb
	c.sb = &b
	defer func() { c.sb = outerSB }()
	fmt.Fprintf(&b, "define %s @%s(%s) {\n", retLLVM, sym, cabiArgList(cParamLLVM))
	b.WriteString("entry:\n")
	// A C callback may run on a thread the Nolang scheduler never created.
	// Initialize this thread's TLS state before touching any runtime helper.
	if c.usesThreads && !signalSafe {
		b.WriteString("\tstore i1 true, i1* @nolang_in_th_thread\n")
		b.WriteString("\tcall %sched* @nolang_sched_current()\n")
	}

	var callArgs []string
	var toFree []string
	for i, p := range st.Params {
		cRaw := p.Raw()
		info, _ := ffiTypeInfo(cRaw)
		nlt, _ := c.ptype(inParams[i])
		cLT := info.LLVM
		arg := fmt.Sprintf("%%cb.a%d", i)
		val, err := c.cabiCToNolang(&b, arg, cLT, info.Norm, nlt, &toFree, "cb")
		if err != nil {
			return "", fmt.Errorf("extern %s: callback %q param %d: %w", externName, av.Name, i, err)
		}
		callArgs = append(callArgs, nlt+" "+val)
	}

	var resSlots []string
	for _, rp := range outParams {
		nlt, _ := c.ptype(rp)
		if nlt == "" || nlt == "void" {
			nlt = "i64"
		}
		c.loadSeq++
		slot := fmt.Sprintf("%%cb.res.%d", c.loadSeq)
		fmt.Fprintf(&b, "  %s = alloca %s\n", slot, nlt)
		c.emitBorrowSafeZero(nlt, slot)
		callArgs = append(callArgs, nlt+"* "+slot)
		resSlots = append(resSlots, slot)
	}

	targetSym := ""
	if cid, ok := c.fname[fid]; ok {
		targetSym = "@" + cid
	} else {
		targetSym = "@" + sanitize(target.Name)
	}
	// Nolang functions always return void and write results into out-pointers.
	fmt.Fprintf(&b, "  call void %s(%s)\n", targetSym, strings.Join(callArgs, ", "))

	for _, fr := range toFree {
		fmt.Fprintf(&b, "  call void @str_free(%%str-long %s)\n", fr)
	}
	if c.usesThreads && !signalSafe {
		b.WriteString("\tstore i1 false, i1* @nolang_in_th_thread\n")
	}

	if retLLVM == "void" {
		b.WriteString("\tret void\n}\n\n")
	} else {
		nlt, _ := c.ptype(outParams[0])
		c.loadSeq++
		lv := fmt.Sprintf("%%cb.rv.%d", c.loadSeq)
		fmt.Fprintf(&b, "  %s = load %s, %s* %s\n", lv, nlt, nlt, resSlots[0])
		info, _ := ffiTypeInfo(st.Results[0].Raw())
		cv := c.cabiNolangToC(&b, lv, nlt, info.Norm, info.LLVM, "cb")
		fmt.Fprintf(&b, "  ret %s %s\n}\n\n", retLLVM, cv)
	}
	c.extraGlobals = append(c.extraGlobals, b.String())
	return "i64 ptrtoint (i8* @" + sym + " to i64)", nil
}

func cabiArgList(types []string) string {
	parts := make([]string, len(types))
	for i, t := range types {
		parts[i] = t + " %cb.a" + fmt.Sprintf("%d", i)
	}
	return strings.Join(parts, ", ")
}

// cabiCToNolang converts one C ABI callback argument into the Nolang storage
// form expected by the target function's parameter.
func (c *codegen) cabiCToNolang(b *strings.Builder, val, cLT, cNorm, nlt string, toFree *[]string, tag string) (string, error) {
	c.loadSeq++
	reg := fmt.Sprintf("%%%s.c2n.%d", tag, c.loadSeq)
	switch {
	case cNorm == "str":
		if !strings.HasPrefix(nlt, "%str-long") {
			return "", fmt.Errorf("C str cannot convert to %s", nlt)
		}
		fmt.Fprintf(b, "  %s = call %%str-long @str_from_cstr(%s %s)\n", reg, cLT, val)
		*toFree = append(*toFree, reg)
		return reg, nil
	case nlt == "i64":
		switch cNorm {
		case "i64":
			return val, nil
		case "i32":
			fmt.Fprintf(b, "  %s = sext i32 %s to i64\n", reg, val)
			return reg, nil
		case "bool":
			fmt.Fprintf(b, "  %s = zext i32 %s to i64\n", reg, val)
			return reg, nil
		case "ptr", "pptr", "ppptr":
			fmt.Fprintf(b, "  %s = ptrtoint %s %s to i64\n", reg, cLT, val)
			return reg, nil
		}
	case nlt == "i1":
		if cNorm == "bool" || cNorm == "i32" || cNorm == "i64" {
			fmt.Fprintf(b, "  %s = icmp ne %s %s, 0\n", reg, cLT, val)
			return reg, nil
		}
	case nlt == "float":
		if cNorm == "f32" {
			return val, nil
		}
		if cNorm == "f64" {
			fmt.Fprintf(b, "  %s = fptrunc double %s to float\n", reg, val)
			return reg, nil
		}
	case nlt == "double":
		if cNorm == "f64" {
			return val, nil
		}
		if cNorm == "f32" {
			fmt.Fprintf(b, "  %s = fpext float %s to double\n", reg, val)
			return reg, nil
		}
	}
	return "", fmt.Errorf("cannot convert C %s (%s) to Nolang %s", cNorm, cLT, nlt)
}

// cabiNolangToC converts one callback result from Nolang storage to C ABI.
func (c *codegen) cabiNolangToC(b *strings.Builder, val, nlt, cNorm, cLT, tag string) string {
	c.loadSeq++
	reg := fmt.Sprintf("%%%s.n2c.%d", tag, c.loadSeq)
	switch cNorm {
	case "i64":
		return c.coerce(nlt, val, "i64")
	case "i32":
		wide := c.coerce(nlt, val, "i64")
		fmt.Fprintf(b, "  %s = trunc i64 %s to i32\n", reg, wide)
		return reg
	case "bool":
		wide := c.coerce(nlt, val, "i64")
		fmt.Fprintf(b, "  %s = icmp ne i64 %s, 0\n", reg+"b", wide)
		fmt.Fprintf(b, "  %s = zext i1 %sb to i32\n", reg, reg+"b")
		return reg
	case "float":
		if nlt == "double" {
			fmt.Fprintf(b, "  %s = fptrunc double %s to float\n", reg, val)
			return reg
		}
		return val
	case "double":
		if nlt == "float" {
			fmt.Fprintf(b, "  %s = fpext float %s to double\n", reg, val)
			return reg
		}
		return c.coerce(nlt, val, "double")
	case "ptr", "pptr", "ppptr":
		wide := c.coerce(nlt, val, "i64")
		fmt.Fprintf(b, "  %s = inttoptr i64 %s to %s\n", reg, wide, cLT)
		return reg
	}
	return val
}

// validateSignalSafeBody enforces the async-signal-safe contract on a
// signal-safe callback: only pure integer/memory/atomic instructions and calls
// to other provably signal-safe Nolang functions (e.g. std/atomic.store, whose
// body is a field read plus one atomic builtin), no allocations, no TLS or
// scheduler interaction.
func (c *codegen) validateSignalSafeBody(f *Function) error {
	return c.validateSignalSafeFunc(f, map[FuncID]bool{})
}

func (c *codegen) validateSignalSafeFunc(f *Function, active map[FuncID]bool) error {
	if active[f.ID] {
		return fmt.Errorf("signal-safe callback graph contains recursion at %q", f.Name)
	}
	active[f.ID] = true
	defer delete(active, f.ID)

	allowedBuiltins := map[string]bool{
		"atomic-addr": true, "atomic-load": true, "atomic-store": true,
		"atomic-swap": true, "atomic-cas": true, "atomic-add": true,
		"atomic-sub": true, "atomic-and": true, "atomic-or": true,
		"atomic-xor": true, "atomic-fence": true,
	}
	for _, bid := range f.Blocks {
		blk := c.mod.Block(bid)
		if blk == nil {
			continue
		}
		for _, iid := range blk.Insts {
			inst := c.mod.Inst(iid)
			if inst == nil {
				continue
			}
			switch inst.Op {
			case OpConst, OpMove, OpStore, OpCast, OpReturn, OpBr, OpCondBr, OpSwitch, OpPhi,
				OpGetField, OpSetField, OpIndex, OpIndexStore,
				OpAdd, OpSub, OpMul, OpDiv, OpMod, OpUDiv, OpUMod, OpNeg, OpNot,
				OpBitAnd, OpBitOr, OpXor, OpShl, OpShr,
				OpEq, OpNe, OpLt, OpLe, OpGt, OpGe, OpULt, OpULe, OpUGt, OpUGe:
				continue
			case OpCall:
				if bm, _, ok := lookupBuiltin(inst.Sym); ok && allowedBuiltins[bm.ForwardFunc] {
					continue
				}
				// Indirect calls and externs are never provably signal-safe.
				if inst.Callee != NoVal {
					return fmt.Errorf("signal-safe callback %q contains indirect call", f.Name)
				}
				if fid, ok := c.mod.FuncByName[inst.Sym]; ok {
					if callee := c.mod.Func(fid); callee != nil && !callee.IsExtern && !callee.IsCoro && !callee.Variadic {
						if err := c.validateSignalSafeFunc(callee, active); err != nil {
							return fmt.Errorf("signal-safe callback %q -> %q: %w", f.Name, callee.Name, err)
						}
						continue
					}
				}
				return fmt.Errorf("signal-safe callback %q contains disallowed call %q", f.Name, inst.Sym)
			default:
				return fmt.Errorf("signal-safe callback %q contains disallowed operation %s", f.Name, inst.Op)
			}
		}
	}
	return nil
}
