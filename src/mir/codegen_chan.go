package mir

import (
	"fmt"
	"regexp"
	"strings"
)

// codegen_chan.go — `chan[T]` 的运行时代码生成。
//
// 句柄是一个不透明的 i8*：指向堆上的控制块 %chancb。元素宽度存在控制块里
// （elemsize），所以 LLVM 侧的 chan 类型与 T 无关，send/recv 一律按字节搬。
//
// 控制块（72 字节）：
//
//	field 0  len       当前排队元素数
//	field 1  cap       当前缓冲容量（with-cap 可增长；with-bound 固定）
//	field 2  head      环形缓冲读游标
//	field 3  elemsize  元素字节宽度
//	field 4  buf       环形缓冲（i8*，cap*elemsize 字节）
//	field 5  closed    关闭标志（1 = 已关闭；close 幂等）
//	field 6  waiters   等待者链（i8*，串 %task 的 field 6 `next`）
//	field 7  lock      每通道自旋锁（i32；仅含 `th` 的模块使用）
//	field 8  bounded   1 = 固定容量背压（满时 send 阻塞）；0 = 按需倍增
//
// 读语义（运行期状态，codegen 折成 ?T 的 tag）：
//
//	0 = ok        取到一个元素
//	1 = closed    已关闭且排空（?T 的 nil）
//	2 = empty     打开但空；未初始化的通道（零值句柄）也折成 2（?T 的 err）
//	3 = timeout   recv-timeout 到时（折成 ?T 的 err，同 2）
//
// 2 在循环接收里永远不会被用户代码「静默」看到：协程在 recv 前有 park 块（见
// CoroParkChan），非协程走 @nolang_chan_recv_block 反复驱动就绪队列。
// 只有显式的 try-recv / recv-timeout 会把「暂时没有数据」折进 err。
// 「暂时没有数据」在循环接收里不再是错误而是等待（见 docs/docs/lang/syntax.md §chan）。
//
// 等待者链是唯一的挂起登记处：park 的协程把自己串进去，send/close 把整条链
// 摘下并逐个入队。唤醒只表示「状态变了」，被唤醒的协程必须重新检查可读性。

// chanControlBlock 字段偏移（字节），供 codegen 与测试共用。
const (
	chanFieldLen      = 0
	chanFieldCap      = 1
	chanFieldHead     = 2
	chanFieldElemSize = 3
	chanFieldBuf      = 4
	chanFieldClosed   = 5
	chanFieldWaiters  = 6
	chanFieldLock     = 7
	chanFieldBounded  = 8
)

// chanCBSize is the malloc size of the control block: eight 8-byte fields
// (including the bounded flag after the 4-byte spinlock) padded to 72 bytes.
const chanCBSize = 72

// deadlockMsg is the diagnostic for "nothing can make progress". It is written
// with a Go-computed length, so the constant's array size and the write count
// cannot drift apart.
const deadlockMsg = "nolang: deadlock: no runnable task and all tasks are blocked"

// boundedSendTimeoutMsg is the diagnostic when a `th` thread (or the main
// thread) stays blocked on a full bounded channel until its deadline expires.
// Unlike a receive, `ch <- v` has no result arm to report cancellation, so a
// silently dropped send would lose data without any sign: fail loudly instead.
const boundedSendTimeoutMsg = "nolang: bounded channel send blocked: no receiver freed a slot before deadline"

// chanStatus* 是 @nolang_chan_recv 的返回码。它们与 ?T 的 tag 取值一致
// （0 ok / 1 nil / 2 err），codegen 因此可以把返回值直接当判别式写入 option，
// 而「未初始化的通道」折进 err（打开但空）—— 单线程顺序模型下两者对使用者
// 是同一件事：没有值可取。
const (
	chanStatusOK      = 0
	chanStatusClosed  = 1
	chanStatusEmpty   = 2
	chanStatusTimeout = 3
)

// chanElemLTOf 返回通道载荷的 LLVM 类型（`chan[i64]` → i64）。
func (c *codegen) chanElemLTOf(v ValueID) string {
	if t := c.mirTypeOfValue(v); t != nil && t.Kind == KindChan && t.Elem != NoType {
		if et := c.mod.Type(t.Elem); et != nil {
			return c.llvmTypeOf(et)
		}
	}
	return "i64"
}

// chanHandle 把 MIR 值和它的 i8* 句柄取出来。
//
// MIR 侧的通道型别是 i64（见 llvmTypeOf 的 KindChan 分支），指針只在调用运行期
// 函数的这一处出现，所以这里做 inttoptr。
func (c *codegen) chanHandle(v ValueID) string {
	_, val := c.loadVal(v)
	c.loadSeq++
	h := fmt.Sprintf("%%chh.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = inttoptr i64 %s to i8*\n", h, val)
	return h
}

// emitChanMake lowers OpChanMake: allocate a control block with the requested
// initial capacity (grown later on demand) and store the handle.
func (c *codegen) emitChanMake(inst *Inst) error {
	_, capV := c.loadVal(inst.Args[0])
	return c.emitChanMakeCap(inst, capV, false)
}

// emitChanMakeCap is the shared body, for the `with-cap(n)` / `with-bound(n)`
// builtins whose size operand has already been peeled out of a possible %option.
// bounded=true freezes the ring capacity and turns a full channel into
// backpressure instead of growth.
func (c *codegen) emitChanMakeCap(inst *Inst, capV string, bounded bool) error {
	slot := c.valSlot[inst.Dst]
	if slot == "" {
		return fmt.Errorf("chan-make: no result slot")
	}
	elemLT := c.chanElemLTOf(inst.Dst)
	elemSize := c.typeSizeOperand(elemLT)
	boundV := "0"
	if bounded {
		boundV = "1"
	}
	c.loadSeq++
	h := fmt.Sprintf("%%chnew.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call i8* @nolang_chan_new(i64 %s, i64 %s, i64 %s)\n", h, elemSize, capV, boundV)
	c.loadSeq++
	hi := fmt.Sprintf("%%chnewi.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = ptrtoint i8* %s to i64\n", hi, h)
	fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", hi, slot)
	return nil
}

// emitChanSend lowers OpChanSend: enqueue a copy of Args[1] into Args[0].
//
// The copy is DEEP, and it is made HERE rather than in the lowerer. A `str` /
// `[]T` descriptor owns its buffer, so the ring cannot just hold a second
// descriptor over the sender's bytes — the sender drops its own value at scope
// exit and the ring would then point at freed memory (measured: `c2 <- 'a'`
// followed by a receive printed the replacement character). Cloning in the
// lowerer instead does not work either: the clone is an ordinary owned local of
// that block, so the scope-exit drop frees the very buffer the ring kept (the
// emitted IR showed `%cl24 = call @str_clone` immediately followed by
// `call void @str_free(... %v17.s)` before the loop even started).
//
// Cloning inside codegen keeps the ownership split clean: the sender owns and
// drops its value, the ring owns an independent copy, and the receiver takes
// that copy over on recv.
func (c *codegen) emitChanSend(inst *Inst) error {
	ch := c.chanHandle(inst.Args[0])
	lt, val := c.loadVal(inst.Args[1])
	if lt == "" || lt == "void" {
		return fmt.Errorf("chan-send: the payload has no value (type %q)", lt)
	}
	c.loadSeq++
	tmp := fmt.Sprintf("%%chsd.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = alloca %s\n", tmp, lt)
	switch {
	case lt == "%str-long":
		c.loadSeq++
		cl := fmt.Sprintf("%%chsc.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = call %%str-long @str_clone(%%str-long %s)\n", cl, val)
		val = cl
	case lt == "%vec":
		// The element type decides how deep the copy must go (a []str needs a
		// per-element @str_clone), so the helper is specialised per element.
		elemT := NoType
		if t := c.mirTypeOfValue(inst.Args[1]); t != nil {
			elemT = t.Elem
		}
		if elemT != NoType {
			if fn := c.vecDeepClone(elemT, 0); fn != "" {
				c.loadSeq++
				cl := fmt.Sprintf("%%chvc.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = call %%vec %s(%%vec %s)\n", cl, fn, val)
				val = cl
			}
		}
	}
	// Scalars, POD structs and enums have no heap to share: the descriptor copy
	// emitted below is the whole transfer.
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", lt, val, lt, tmp)
	c.loadSeq++
	addr := fmt.Sprintf("%%chsa.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to i8*\n", addr, lt, tmp)
	fmt.Fprintf(c.sb, "  call void @nolang_chan_send_block(i8* %s, i8* %s)\n", ch, addr)
	return nil
}

// emitChanRecv lowers OpChanRecv.
//
//	inst.Dst       = the ?T the limb binds (KindOption over the element type)
//	inst.Args[0]   = the channel handle
//	inst.Results[1] (optional) = a bare i64 that receives the raw status
//
// The two results exist because the loop back-edge needs the RAW status
// ("did this round produce a value?") while the body needs the three-state
// option. Folding both into one instruction keeps the element scratch private
// to codegen: the payload is memcpy'd out of the ring into a stack temporary and
// then moved into the option, so a `?str` pays exactly one copy of the
// descriptor and no clone — the ring slot is dead after recv, which makes the
// transfer a move rather than an aliasing bug.
func (c *codegen) emitChanRecv(f *Function, inst *Inst, allocaFor func(ValueID) string) error {
	optSlot := c.valSlot[inst.Dst]
	if optSlot == "" {
		return fmt.Errorf("chan-recv: no result slot")
	}
	// Results[1] is a second result value, so the prologue's Dst sweep does not
	// see it — its slot must be requested explicitly before it is stored into.
	// Without this the store is skipped and the loop back-edge reads undef.
	var statusSlot string
	if len(inst.Results) > 1 && inst.Results[1] > NoVal {
		statusSlot = allocaFor(inst.Results[1])
	}
	payloadLT := c.optPayloadLTOf(inst.Dst)
	if payloadLT == "" {
		return fmt.Errorf("chan-recv: cannot resolve the payload type of the destination option")
	}
	ch := c.chanHandle(inst.Args[0])
	c.loadSeq++
	scratch := fmt.Sprintf("%%chsc.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = alloca %s\n", scratch, payloadLT)
	c.loadSeq++
	scratchI8 := fmt.Sprintf("%%chscp.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to i8*\n", scratchI8, payloadLT, scratch)
	c.loadSeq++
	st := fmt.Sprintf("%%chst.%d", c.loadSeq)
	// WHICH RECEIVE. Inside a coroutine the park block in front of this
	// instruction already proved the channel is readable (or closed / null), so
	// the plain runtime call is enough and it cannot block. Anywhere else there
	// is no frame to park on, so the BLOCKING entry point is used: it retries
	// while driving the ready queue, which is how ordinary code waits for a
	// producer task to hand it a value.
	recvFn := "nolang_chan_recv_block"
	if f.IsCoro && f.Coro != nil {
		recvFn = "nolang_chan_recv"
	}
	fmt.Fprintf(c.sb, "  %s = call i64 @%s(i8* %s, i8* %s)\n", st, recvFn, ch, scratchI8)
	c.emitChanRecvOption(optSlot, payloadLT, scratch, scratchI8, st, statusSlot)
	return nil
}

// emitChanRecvOption folds a runtime receive status into the destination ?T.
// Statuses 0/1/2 are the ?T tags (ok / nil / err); status 3 (timeout from
// recv-timeout) is folded into err, the same "no value available" arm as an
// empty try-recv.
func (c *codegen) emitChanRecvOption(optSlot, payloadLT, scratch, scratchI8, st, statusSlot string) {
	// Zero the payload area first so a `nil` / `err` option never exposes the
	// previous round's bytes, then overwrite the tag. Timeout (3) becomes err (2).
	isTimeout := fmt.Sprintf("%%chto.%d", c.loadSeq)
	c.loadSeq++
	tag := fmt.Sprintf("%%chtag.%d", c.loadSeq)
	c.loadSeq++
	fmt.Fprintf(c.sb, "  %s = icmp eq i64 %s, 3\n", isTimeout, st)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 2, i64 %s\n", tag, isTimeout, st)
	c.optStoreTag(optSlot, payloadLT, 0)
	c.optStoreTagValue(optSlot, payloadLT, tag)

	isok := fmt.Sprintf("%%chok.%d", c.loadSeq)
	c.loadSeq++
	okBlk := fmt.Sprintf("chrok.%d", c.loadSeq)
	c.loadSeq++
	doneBlk := fmt.Sprintf("chrdn.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp eq i64 %s, 0\n", isok, st)
	fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", isok, okBlk, doneBlk)
	fmt.Fprintf(c.sb, "%s:\n", okBlk)
	if c.optionPayloadInline(payloadLT) {
		v := fmt.Sprintf("%%chv.%d", c.loadSeq)
		c.loadSeq++
		fmt.Fprintf(c.sb, "  %s = load %s, %s* %s\n", v, payloadLT, payloadLT, scratch)
		c.optStoreInlinePayload(optSlot, payloadLT, payloadLT, v)
	} else {
		// Payload bigger than the inline slot: box it. NOTE there is deliberately
		// no deep clone here (unlike optStoreBoxedPayload): the bytes in the ring
		// slot are being MOVED out, so the box takes over the references the ring
		// held. Cloning would leak the originals.
		sz := c.typeSizeOperand(payloadLT)
		box := fmt.Sprintf("%%chbox.%d", c.loadSeq)
		c.loadSeq++
		fmt.Fprintf(c.sb, "  %s = call i8* @nolang_rc_alloc(i64 %s)\n", box, sz)
		c.emitMemcpy(box, scratchI8, sz)
		pi := fmt.Sprintf("%%chboxi.%d", c.loadSeq)
		c.loadSeq++
		fmt.Fprintf(c.sb, "  %s = ptrtoint i8* %s to i64\n", pi, box)
		p0 := fmt.Sprintf("%%chbox0.%d", c.loadSeq)
		c.loadSeq++
		fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to i64*\n", p0, c.optPayloadI8(optSlot, payloadLT))
		fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", pi, p0)
	}
	fmt.Fprintf(c.sb, "  br label %%%s\n", doneBlk)
	fmt.Fprintf(c.sb, "%s:\n", doneBlk)

	if statusSlot != "" {
		fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", st, statusSlot)
	}
}

// emitChanAsyncRecv lowers `ch.recv()` into a ?T receive. In a coroutine the
// park block in front of the call already proved the channel readable (or
// closed / null), so the non-blocking @nolang_chan_recv is used; outside a
// coroutine there is no frame to park on and @nolang_chan_recv_block drives
// the local scheduler until a producer sends.
func (c *codegen) emitChanAsyncRecv(f *Function, inst *Inst) error {
	if len(inst.Args) == 0 {
		return fmt.Errorf("chan-recv: missing receiver")
	}
	optSlot := c.valSlot[inst.Dst]
	if optSlot == "" {
		return fmt.Errorf("chan-recv: no result slot")
	}
	payloadLT := c.optPayloadLTOf(inst.Dst)
	if payloadLT == "" {
		return fmt.Errorf("chan-recv: cannot resolve the payload type of the destination option")
	}
	chElemLT := c.chanElemLTOf(inst.Args[0])
	if c.typeSizeOperand(chElemLT) != c.typeSizeOperand(payloadLT) {
		return fmt.Errorf("chan-recv: result payload type %s does not match channel element type %s",
			payloadLT, chElemLT)
	}
	ch := c.chanHandle(inst.Args[0])
	scratch := fmt.Sprintf("%%chsc.%d", c.loadSeq)
	c.loadSeq++
	fmt.Fprintf(c.sb, "  %s = alloca %s\n", scratch, payloadLT)
	scratchI8 := fmt.Sprintf("%%chscp.%d", c.loadSeq)
	c.loadSeq++
	fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to i8*\n", scratchI8, payloadLT, scratch)
	st := fmt.Sprintf("%%chst.%d", c.loadSeq)
	c.loadSeq++
	fn := "nolang_chan_recv_block"
	if f.IsCoro && f.Coro != nil {
		fn = "nolang_chan_recv"
	}
	fmt.Fprintf(c.sb, "  %s = call i64 @%s(i8* %s, i8* %s)\n", st, fn, ch, scratchI8)
	c.emitChanRecvOption(optSlot, payloadLT, scratch, scratchI8, st, "")
	return nil
}

// emitChanAsyncSend lowers `ch.send(v)` into a ?bool send. In a coroutine the
// park block in front of the call already proved the bounded ring has room (or
// the channel is closed), so @nolang_chan_send_async cannot block; outside a
// coroutine @nolang_chan_send_async_block drives the local scheduler until a
// consumer frees a slot. Status 0 = ok (payload true), 1 = nil (closed),
// 2 = err (cancelled / uninitialised channel).
func (c *codegen) emitChanAsyncSend(f *Function, inst *Inst) error {
	if len(inst.Args) < 2 {
		return fmt.Errorf("chan-send: missing receiver or value")
	}
	ch := c.chanHandle(inst.Args[0])
	lt, val := c.loadVal(inst.Args[1])
	if lt == "" || lt == "void" {
		return fmt.Errorf("chan-send: the payload has no value (type %q)", lt)
	}
	c.loadSeq++
	tmp := fmt.Sprintf("%%chsd.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = alloca %s\n", tmp, lt)
	switch {
	case lt == "%str-long":
		c.loadSeq++
		cl := fmt.Sprintf("%%chsc.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = call %%str-long @str_clone(%%str-long %s)\n", cl, val)
		val = cl
	case lt == "%vec":
		elemT := NoType
		if t := c.mirTypeOfValue(inst.Args[1]); t != nil {
			elemT = t.Elem
		}
		if elemT != NoType {
			if fn := c.vecDeepClone(elemT, 0); fn != "" {
				c.loadSeq++
				cl := fmt.Sprintf("%%chvc.%d", c.loadSeq)
				fmt.Fprintf(c.sb, "  %s = call %%vec %s(%%vec %s)\n", cl, fn, val)
				val = cl
			}
		}
	}
	fmt.Fprintf(c.sb, "  store %s %s, %s* %s\n", lt, val, lt, tmp)
	c.loadSeq++
	addr := fmt.Sprintf("%%chsa.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to i8*\n", addr, lt, tmp)
	fn := "nolang_chan_send_async_block"
	if f.IsCoro && f.Coro != nil {
		fn = "nolang_chan_send_async"
	}
	st := fmt.Sprintf("%%chsendst.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call i64 @%s(i8* %s, i8* %s)\n", st, fn, ch, addr)
	optSlot := c.valSlot[inst.Dst]
	if optSlot == "" {
		return nil
	}
	// ?bool uses the scalar i64 payload layout (1 = true, 0 = false).
	c.optStoreTag(optSlot, "i64", 0)
	c.loadSeq++
	isok := fmt.Sprintf("%%chsok.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp eq i64 %s, 0\n", isok, st)
	c.optStoreInlinePayload(optSlot, "i64", "i64", "1")
	c.loadSeq++
	tag := fmt.Sprintf("%%chstag.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 0, i64 %s\n", tag, isok, st)
	c.optStoreTagValue(optSlot, "i64", tag)
	return nil
}

// emitChanTryRecv lowers `ch.try-recv()` / `ch.recv-timeout(ms)` into a single
// non-parking receive that stores a ?T into inst.Dst. The receiver type is on
// inst.Args[0]; the optional timeout argument is on inst.Args[1].
func (c *codegen) emitChanTryRecv(f *Function, inst *Inst, ff string) error {
	if len(inst.Args) == 0 {
		return fmt.Errorf("%s: missing receiver", ff)
	}
	optSlot := c.valSlot[inst.Dst]
	if optSlot == "" {
		return fmt.Errorf("%s: no result slot", ff)
	}
	payloadLT := c.optPayloadLTOf(inst.Dst)
	if payloadLT == "" {
		return fmt.Errorf("%s: cannot resolve the payload type of the destination option", ff)
	}
	// The receive memcpy is driven by the channel's element stride, so a
	// mismatched ?T LHS would either read garbage or overflow the option slot.
	chElemLT := c.chanElemLTOf(inst.Args[0])
	if c.typeSizeOperand(chElemLT) != c.typeSizeOperand(payloadLT) {
		return fmt.Errorf("%s: result payload type %s does not match channel element type %s",
			ff, payloadLT, chElemLT)
	}
	ch := c.chanHandle(inst.Args[0])
	scratch := fmt.Sprintf("%%chsc.%d", c.loadSeq)
	c.loadSeq++
	fmt.Fprintf(c.sb, "  %s = alloca %s\n", scratch, payloadLT)
	scratchI8 := fmt.Sprintf("%%chscp.%d", c.loadSeq)
	c.loadSeq++
	fmt.Fprintf(c.sb, "  %s = bitcast %s* %s to i8*\n", scratchI8, payloadLT, scratch)
	st := fmt.Sprintf("%%chst.%d", c.loadSeq)
	c.loadSeq++
	if ff == "chan-try-recv" {
		fmt.Fprintf(c.sb, "  %s = call i64 @nolang_chan_recv(i8* %s, i8* %s)\n", st, ch, scratchI8)
	} else if f.IsCoro && f.Coro != nil {
		// The park block in front of this call already registered the timer
		// and waited for readable / closed / deadline. A status 2 (empty)
		// here means the park resumed because the deadline expired (or a
		// wake race lost the element), so report timeout (status 3 -> err).
		fmt.Fprintf(c.sb, "  %s = call i64 @nolang_chan_recv_timeout_coro(i8* %s, i8* %s)\n", st, ch, scratchI8)
	} else {
		if len(inst.Args) < 2 {
			return fmt.Errorf("%s: missing timeout argument", ff)
		}
		_, msV := c.loadVal(inst.Args[1])
		fmt.Fprintf(c.sb, "  %s = call i64 @nolang_chan_recv_timeout_block(i8* %s, i8* %s, i64 %s)\n", st, ch, scratchI8, msV)
	}
	c.emitChanRecvOption(optSlot, payloadLT, scratch, scratchI8, st, "")
	return nil
}

// emitChanClose lowers OpChanClose (idempotent).
func (c *codegen) emitChanClose(inst *Inst) error {
	ch := c.chanHandle(inst.Args[0])
	fmt.Fprintf(c.sb, "  call void @nolang_chan_close(i8* %s)\n", ch)
	return nil
}

// emitBuiltinChanMethod lowers the three channel methods registered in
// src/builtin/chan.go. They are ForwardFunc builtins (not opcodes) because
// `.len()` / `.cap()` / `.close()` are ordinary method calls in the surface
// syntax; routing them through the same table as str/vec methods keeps the
// argument checking, LSP signature and result typing in one place.
func (c *codegen) emitBuiltinChanMethod(f *Function, inst *Inst, ff string) error {
	if len(inst.Args) == 0 {
		return fmt.Errorf("%s: missing receiver", ff)
	}
	ch := c.chanHandle(inst.Args[0])
	if ff == "chan-close" {
		fmt.Fprintf(c.sb, "  call void @nolang_chan_close(i8* %s)\n", ch)
		return nil
	}
	if ff == "chan-recv" {
		return c.emitChanAsyncRecv(f, inst)
	}
	if ff == "chan-send" {
		return c.emitChanAsyncSend(f, inst)
	}
	if ff == "chan-try-recv" || ff == "chan-recv-timeout" {
		return c.emitChanTryRecv(f, inst, ff)
	}
	fn := "nolang_chan_len"
	if ff == "chan-cap" {
		fn = "nolang_chan_cap"
	}
	slot := c.valSlot[inst.Dst]
	if slot == "" {
		return fmt.Errorf("%s: no result slot", ff)
	}
	c.loadSeq++
	r := fmt.Sprintf("%%chm.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call i64 @%s(i8* %s)\n", r, fn, ch)
	fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", r, slot)
	return nil
}

// emitChanRuntime appends the channel runtime: control block, panic helper, and
// the new/send/recv/close/free/len/cap entry points. Mirrors emitAsyncScheduler
// (hand-written textual IR appended to extraGlobals).
func (c *codegen) emitChanRuntime() {
	var b string

	b += fmt.Sprintf(`
; ---- channel runtime (chan[T]) ----
; control block: len, cap, head, elemsize, buf, closed, waiters, lock, bounded, send_waiters (%d bytes)
%%chancb = type { i64, i64, i64, i64, i8*, i64, i8*, i32, i64, i8* }
`, chanCBSize)
	b += `
@nolang_chan_msg_send = private unnamed_addr constant [41 x i8] c"nolang: send on a closed or nil channel\0A\00"
@nolang_chan_msg_bound = private unnamed_addr constant [47 x i8] c"nolang: with-bound: capacity must be positive\0A\00"

; Terminate a panicking program with an LLVM intrinsic, never with libc @exit:
; std declares @exit(i32) itself for the exit builtin, and this clang rejects
; a second declaration of a symbol already declared in the module ("invalid
; redefinition of function 'exit'"). @llvm.trap is a reserved intrinsic name, so
; it cannot collide with a Nolang symbol; it aborts with SIGILL after the
; diagnostic has been written.
declare void @llvm.trap()

; nolang_chan_panic(): write the fixed diagnostic to stderr and abort.
define void @nolang_chan_panic() {
entry:
  %p = getelementptr inbounds [41 x i8], [41 x i8]* @nolang_chan_msg_send, i64 0, i64 0
  %n = call i64 @nolang_write(i32 2, i8* %p, i64 40)
  call void @llvm.trap()
  unreachable
}

define void @nolang_chan_bound_panic() {
entry:
  %p = getelementptr inbounds [47 x i8], [47 x i8]* @nolang_chan_msg_bound, i64 0, i64 0
  %n = call i64 @nolang_write(i32 2, i8* %p, i64 46)
  call void @llvm.trap()
  unreachable
}
` + fmt.Sprintf(`
@nolang_chan_msg_bfull = private unnamed_addr constant [%d x i8] c"%s\0A\00"
define void @nolang_chan_send_timeout_panic() {
entry:
  %%p = getelementptr inbounds [%[1]d x i8], [%[1]d x i8]* @nolang_chan_msg_bfull, i64 0, i64 0
  %%n = call i64 @nolang_write(i32 2, i8* %%p, i64 %[3]d)
  call void @llvm.trap()
  unreachable
}
`, len(boundedSendTimeoutMsg)+2, boundedSendTimeoutMsg, len(boundedSendTimeoutMsg)+1) + `

@nolang_char_msg_range = private unnamed_addr constant [59 x i8] c"nolang: char arithmetic result out of range (0..0x10FFFF)\0A\00"

; char is a non-negative Unicode code point (0..0x10FFFF). A plain char
; arithmetic result outside that range (e.g. a - b with a < b) is a runtime
; error — never a negative char or a wrapped/clamped sentinel.
define void @nolang_char_panic() {
entry:
  %p = getelementptr inbounds [59 x i8], [59 x i8]* @nolang_char_msg_range, i64 0, i64 0
  %n = call i64 @nolang_write(i32 2, i8* %p, i64 58)
  call void @llvm.trap()
  unreachable
}

define i8* @nolang_chan_new(i64 %elemsize, i64 %capin, i64 %bounded) {
entry:
  %bis = icmp ne i64 %bounded, 0
  br i1 %bis, label %bcheck, label %alloccb
bcheck:
  %bpos = icmp sgt i64 %capin, 0
  br i1 %bpos, label %alloccb, label %badbound
badbound:
  call void @nolang_chan_bound_panic()
  unreachable
alloccb:
  %raw = call i8* @nolang_rc_alloc(i64 80)
  %cb = bitcast i8* %raw to %chancb*
  %f0 = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 0
  store i64 0, i64* %f0
  %f1 = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 1
  store i64 %capin, i64* %f1
  %f2 = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 2
  store i64 0, i64* %f2
  %f3 = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 3
  store i64 %elemsize, i64* %f3
  %f4 = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 4
  store i8* null, i8** %f4
  %f5 = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 5
  store i64 0, i64* %f5
  %f6 = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 6
  store i8* null, i8** %f6
  %f7 = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 7
  store i32 0, i32* %f7
  %f8 = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 8
  store i64 %bounded, i64* %f8
  %f9 = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 9
  store i8* null, i8** %f9
  %has = icmp sgt i64 %capin, 0
  br i1 %has, label %alloc, label %done
alloc:
  %bytes = mul i64 %capin, %elemsize
  %buf = call i8* @nolang_rc_alloc(i64 %bytes)
  store i8* %buf, i8** %f4
  br label %done
done:
  ret i8* %raw
}

; nolang_chan_grow(cb): double the ring (4 on first use), linearising it so
; head becomes 0. A single wrap suffices: i < len <= cap implies head+i < 2*cap.
define void @nolang_chan_grow(%chancb* %cb) {
entry:
  %pc = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 1
  %cap = load i64, i64* %pc
  %pl = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 0
  %len = load i64, i64* %pl
  %ph = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 2
  %head = load i64, i64* %ph
  %pe = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 3
  %esz = load i64, i64* %pe
  %pb = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 4
  %oldbuf = load i8*, i8** %pb
  %is0 = icmp eq i64 %cap, 0
  %dbl = mul i64 %cap, 2
  %newcap = select i1 %is0, i64 4, i64 %dbl
  %newbytes = mul i64 %newcap, %esz
  %newbuf = call i8* @nolang_rc_alloc(i64 %newbytes)
  br label %loop
loop:
  %i = phi i64 [ 0, %entry ], [ %i1, %body ]
  %more = icmp slt i64 %i, %len
  br i1 %more, label %body, label %fin
body:
  %idx0 = add i64 %head, %i
  %wrap = icmp sge i64 %idx0, %cap
  %idx = select i1 %wrap, i64 0, i64 %idx0
  %soff = mul i64 %idx, %esz
  %src = getelementptr i8, i8* %oldbuf, i64 %soff
  %doff = mul i64 %i, %esz
  %dst = getelementptr i8, i8* %newbuf, i64 %doff
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %dst, i8* %src, i64 %esz, i1 false)
  %i1 = add i64 %i, 1
  br label %loop
fin:
  %oldnull = icmp eq i8* %oldbuf, null
  br i1 %oldnull, label %store, label %freeold
freeold:
  call void @nolang_free(i8* %oldbuf)
  br label %store
store:
  store i8* %newbuf, i8** %pb
  store i64 %newcap, i64* %pc
  store i64 0, i64* %ph
  ret void
}

; nolang_chan_send(raw, val) -> i1: enqueue one element. Returns 0 when a
; BOUNDED channel is full (backpressure: the caller must wait and retry); a
; growable channel doubles its ring instead. Send on a closed/nil channel
; still aborts as before.
define i1 @nolang_chan_send(i8* %raw, i8* %val) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %bad, label %chk
chk:
  %cb = bitcast i8* %raw to %chancb*
  %pf = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 5
  %closed = load i64, i64* %pf
  %isc = icmp ne i64 %closed, 0
  br i1 %isc, label %bad, label %room
bad:
  call void @nolang_chan_panic()
  unreachable
room:
  %pl = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 0
  %pc = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 1
  %pb = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 8
  %len0 = load i64, i64* %pl
  %cap0 = load i64, i64* %pc
  %bounded = load i64, i64* %pb
  %full = icmp sge i64 %len0, %cap0
  %isbd = icmp ne i64 %bounded, 0
  %bfull = and i1 %full, %isbd
  br i1 %bfull, label %backpressure, label %growchk
backpressure:
  ret i1 0
growchk:
  br i1 %full, label %grow, label %store
grow:
  call void @nolang_chan_grow(%chancb* %cb)
  br label %store
store:
  %len1 = load i64, i64* %pl
  %cap1 = load i64, i64* %pc
  %ph = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 2
  %head = load i64, i64* %ph
  %pe = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 3
  %esz = load i64, i64* %pe
  %pbuf = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 4
  %buf = load i8*, i8** %pbuf
  %idx0 = add i64 %head, %len1
  %wrap = icmp sge i64 %idx0, %cap1
  %idx1 = select i1 %wrap, i64 0, i64 %idx0
  %off = mul i64 %idx1, %esz
  %dst = getelementptr i8, i8* %buf, i64 %off
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %dst, i8* %val, i64 %esz, i1 false)
  %len2 = add i64 %len1, 1
  store i64 %len2, i64* %pl
  call void @nolang_chan_wake(i8* %raw)
  ret i1 1
}

;__CHAN_SEND_BLOCK__

; nolang_chan_send_async(raw, val) -> i64: non-panicking send for ch.send(v).
; 0 = ok, 1 = nil (channel closed), 2 = err (uninitialised channel / full).
; Like @nolang_chan_send it takes the channel lock, so callers must NOT hold it.
define i64 @nolang_chan_send_async(i8* %raw, i8* %val) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %ret_err, label %chk
chk:
  %cb = bitcast i8* %raw to %chancb*
  %pf = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 5
  %closed = load i64, i64* %pf
  %isc = icmp ne i64 %closed, 0
  br i1 %isc, label %ret_nil, label %go
go:
  %ok = call i1 @nolang_chan_send(i8* %raw, i8* %val)
  br i1 %ok, label %ret_ok, label %ret_err
ret_ok:
  ret i64 0
ret_nil:
  ret i64 1
ret_err:
  ret i64 2
}

; nolang_chan_send_async_block(raw, val) -> i64: blocking bridge for ch.send
; outside a coroutine (no frame to park on). Drives the local scheduler and
; yields while a peer OS thread may free a slot; never declares a deadlock,
; returning err on timeout/cancellation instead.
define i64 @nolang_chan_send_async_block(i8* %raw, i8* %val) {
entry:
  br label %loop
loop:
  %st = call i64 @nolang_chan_send_async(i8* %raw, i8* %val)
  %full = icmp eq i64 %st, 2
  br i1 %full, label %wait, label %done
wait:
  %dexp = call i1 @nolang_deadline_expired()
  br i1 %dexp, label %expired, label %pump
expired:
  ret i64 2
pump:
  call void @nolang_async_drain_until(i8* null)
;__CHAN_SEND_ASYNC_PUMP__
  br label %loop
done:
  ret i64 %st
}

define i64 @nolang_chan_recv(i8* %raw, i8* %out) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %nilch, label %chk
nilch:
  ret i64 2
chk:
  %cb = bitcast i8* %raw to %chancb*
  %pl = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 0
  %len0 = load i64, i64* %pl
  %iszero = icmp eq i64 %len0, 0
  br i1 %iszero, label %empty, label %take
empty:
  %pf = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 5
  %closed = load i64, i64* %pf
  %isc = icmp ne i64 %closed, 0
  %r = select i1 %isc, i64 1, i64 2
  ret i64 %r
take:
  %pc = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 1
  %cap0 = load i64, i64* %pc
  %ph = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 2
  %head = load i64, i64* %ph
  %pe = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 3
  %esz = load i64, i64* %pe
  %pb = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 4
  %buf = load i8*, i8** %pb
  %off = mul i64 %head, %esz
  %src = getelementptr i8, i8* %buf, i64 %off
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %out, i8* %src, i64 %esz, i1 false)
  %head1 = add i64 %head, 1
  %wrap = icmp sge i64 %head1, %cap0
  %head2 = select i1 %wrap, i64 0, i64 %head1
  store i64 %head2, i64* %ph
  %len1 = sub i64 %len0, 1
  store i64 %len1, i64* %pl
  call void @nolang_chan_wake_send(i8* %raw)
  ret i64 0
}

define void @nolang_chan_close(i8* %raw) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %done, label %set
set:
  %cb = bitcast i8* %raw to %chancb*
  %pf = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 5
  store i64 1, i64* %pf
  call void @nolang_chan_wake(i8* %raw)
  call void @nolang_chan_wake_send(i8* %raw)
  br label %done
done:
  ret void
}

define i64 @nolang_chan_len(i8* %raw) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %zero, label %load
load:
  %cb = bitcast i8* %raw to %chancb*
  %pl = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 0
  %len = load i64, i64* %pl
  ret i64 %len
zero:
  ret i64 0
}

define i64 @nolang_chan_cap(i8* %raw) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %zero, label %load
load:
  %cb = bitcast i8* %raw to %chancb*
  %pc = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 1
  %cap = load i64, i64* %pc
  ret i64 %cap
zero:
  ret i64 0
}

; nolang_chan_ready(raw) -> i1: "a receive would not block right now".
;
; True for a null handle (there is no channel to wait on, and the receive has to
; report the uninitialized handle), for len > 0, and for a CLOSED channel (its
; receive is the terminal nil). False means "open and empty": the only case a
; coroutine parks on.
define i1 @nolang_chan_ready(i8* %raw) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %yes, label %chk
chk:
  %cb = bitcast i8* %raw to %chancb*
  %pl = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 0
  %len = load i64, i64* %pl
  %has = icmp sgt i64 %len, 0
  br i1 %has, label %yes, label %chkc
chkc:
  %pf = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 5
  %closed = load i64, i64* %pf
  %isc = icmp ne i64 %closed, 0
  br i1 %isc, label %yes, label %no
yes:
  ret i1 true
no:
  ret i1 false
}

; nolang_chan_park(raw): push the running task onto the channel's waiter chain.
;
; The chain is threaded through %task field 6 (next), so a task occupies at
; most one place in at most one chain at a time — which holds because a parked
; task is never resumed by anything except @nolang_chan_wake, and that pops the
; whole chain (and clears the field) before enqueueing.
;
; A null channel or a null current task is a no-op: the first cannot block, and
; the second means some non-coroutine caller asked to park, which the callers
; guard against anyway.
define void @nolang_chan_park(i8* %raw) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %out, label %chk
chk:
  %cur = load i8*, i8** @nolang_current_task
  %cnull = icmp eq i8* %cur, null
  br i1 %cnull, label %out, label %push
push:
  %cb = bitcast i8* %raw to %chancb*
  %pw = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 6
  %old = load i8*, i8** %pw
  %ct = bitcast i8* %cur to %task*
  %ng = getelementptr inbounds %task, %task* %ct, i32 0, i32 14
  store i8* %old, i8** %ng
  store i8* %cur, i8** %pw
  br label %out
out:
  ret void
}

; nolang_chan_try_park(raw) -> i1: atomically decide whether a receive can
; proceed right now; if it cannot, link the current task into the channel's
; waiter chain. Returns true when the caller should continue (null channel,
; readable element, closed channel, or no current task), false when the task
; was linked and must return to the scheduler.
;
; The readiness check and the link happen in one critical section (the
; thread-safe wrapper puts @nolang_chan_lock around this function), so a send
; or close on another OS thread cannot slip between them and lose the wake-up.
define i1 @nolang_chan_try_park(i8* %raw) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %yes, label %chk
chk:
  %cb = bitcast i8* %raw to %chancb*
  %pl = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 0
  %len = load i64, i64* %pl
  %has = icmp sgt i64 %len, 0
  br i1 %has, label %yes, label %chkc
chkc:
  %pf = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 5
  %closed = load i64, i64* %pf
  %isc = icmp ne i64 %closed, 0
  br i1 %isc, label %yes, label %cur
cur:
  %task = load i8*, i8** @nolang_current_task
  %cnull = icmp eq i8* %task, null
  br i1 %cnull, label %yes, label %push
push:
  %pw = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 6
  %old = load i8*, i8** %pw
  %ct = bitcast i8* %task to %task*
  %ng = getelementptr inbounds %task, %task* %ct, i32 0, i32 14
  store i8* %old, i8** %ng
  store i8* %task, i8** %pw
  ret i1 false
yes:
  ret i1 true
}

; nolang_chan_wake(raw): detach the whole waiter chain and enqueue every task in
; it.
;
; Wake ALL of them rather than one: a send adds exactly one element, so every
; woken task re-runs the readiness test and all but one park again. Waking one
; would need to know which one can make progress, and the chain carries no such
; information.
define void @nolang_chan_wake(i8* %raw) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %out, label %pop
pop:
  %cb = bitcast i8* %raw to %chancb*
  %pw = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 6
  %head = load i8*, i8** %pw
  %hempty = icmp eq i8* %head, null
  br i1 %hempty, label %out, label %detach
detach:
  store i8* null, i8** %pw
  br label %loop
loop:
  %cur = phi i8* [ %head, %detach ], [ %nx, %body ]
  %ct = bitcast i8* %cur to %task*
  %ng = getelementptr inbounds %task, %task* %ct, i32 0, i32 14
  %nx = load i8*, i8** %ng
  store i8* null, i8** %ng
  call void @nolang_async_enqueue(i8* %cur)
  br label %body
body:
  %more = icmp ne i8* %nx, null
  br i1 %more, label %loop, label %out
out:
  ret void
}

; nolang_chan_try_park_send(raw) -> i1: atomically decide whether an async send
; can proceed right now; if the bounded ring is full, link the current task
; into %chancb.send_waiters (field 9) and return false so the coroutine parks.
; Closed channels proceed so ch.send(v) can return nil instead of aborting.
define i1 @nolang_chan_try_park_send(i8* %raw) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %yes, label %chk
chk:
  %cb = bitcast i8* %raw to %chancb*
  %pf = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 5
  %closed = load i64, i64* %pf
  %isc = icmp ne i64 %closed, 0
  br i1 %isc, label %yes, label %room
room:
  %pb = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 8
  %bounded = load i64, i64* %pb
  %isbd = icmp ne i64 %bounded, 0
  br i1 %isbd, label %chkroom, label %yes
chkroom:
  %pl = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 0
  %pc = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 1
  %len = load i64, i64* %pl
  %cap = load i64, i64* %pc
  %hasroom = icmp slt i64 %len, %cap
  br i1 %hasroom, label %yes, label %cur
cur:
  %task = load i8*, i8** @nolang_current_task
  %cnull = icmp eq i8* %task, null
  br i1 %cnull, label %yes, label %push
push:
  %psw = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 9
  %old = load i8*, i8** %psw
  %ct = bitcast i8* %task to %task*
  %ng = getelementptr inbounds %task, %task* %ct, i32 0, i32 14
  store i8* %old, i8** %ng
  store i8* %task, i8** %psw
  ret i1 false
yes:
  ret i1 true
}

; nolang_chan_wake_send(raw): detach the whole sender waiter chain and enqueue
; every task. Called from @nolang_chan_recv / @nolang_chan_close while the
; channel lock is held; never acquires the channel lock itself.
define void @nolang_chan_wake_send(i8* %raw) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %out, label %pop
pop:
  %cb = bitcast i8* %raw to %chancb*
  %psw = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 9
  %head = load i8*, i8** %psw
  %hempty = icmp eq i8* %head, null
  br i1 %hempty, label %out, label %detach
detach:
  store i8* null, i8** %psw
  br label %loop
loop:
  %cur = phi i8* [ %head, %detach ], [ %nx, %body ]
  %ct = bitcast i8* %cur to %task*
  %ng = getelementptr inbounds %task, %task* %ct, i32 0, i32 14
  %nx = load i8*, i8** %ng
  store i8* null, i8** %ng
  call void @nolang_async_enqueue(i8* %cur)
  br label %body
body:
  %more = icmp ne i8* %nx, null
  br i1 %more, label %loop, label %out
out:
  ret void
}

; nolang_chan_try_park_timeout(raw, ms) -> i1: like @nolang_chan_try_park,
; but also registers an absolute deadline with the scheduler's timer chain
; before linking the task onto the channel's waiter chain. Both happen under
; the channel lock (the thread-safe wrapper), so neither a send nor a timer
; expiry can slip between them. When the deadline expires, the scheduler's
; drain loop wakes this task and the resumed coroutine reports timeout.
define i1 @nolang_chan_try_park_timeout(i8* %raw, i64 %ms) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %yes, label %chk
chk:
  %exp = call i1 @nolang_deadline_expired()
  br i1 %exp, label %unlink, label %chkl
chkl:
  %cb = bitcast i8* %raw to %chancb*
  %pl = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 0
  %len = load i64, i64* %pl
  %has = icmp sgt i64 %len, 0
  br i1 %has, label %unlink, label %chkc
chkc:
  %pf = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 5
  %closed = load i64, i64* %pf
  %isc = icmp ne i64 %closed, 0
  br i1 %isc, label %unlink, label %cur
cur:
  %task = load i8*, i8** @nolang_current_task
  %cnull = icmp eq i8* %task, null
  br i1 %cnull, label %yes, label %reg
reg:
  call void @nolang_timer_register(i64 %ms)
  %pw = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 6
  %old = load i8*, i8** %pw
  %ct = bitcast i8* %task to %task*
  %ng = getelementptr inbounds %task, %task* %ct, i32 0, i32 14
  store i8* %old, i8** %ng
  store i8* %task, i8** %pw
  ret i1 false
; A timer wake re-enqueues the task without touching the channel's waiter
; chain. Unlink our own node here (under the channel lock) before continuing,
; so a later @nolang_chan_wake cannot enqueue the already-resumed task again.
unlink:
  %cbu = bitcast i8* %raw to %chancb*
  %pwu = getelementptr inbounds %chancb, %chancb* %cbu, i32 0, i32 6
  %ucent = load i8*, i8** @nolang_current_task
  %pp = alloca i8**
  store i8** %pwu, i8*** %pp
  br label %uloop
uloop:
  %ppv = load i8**, i8*** %pp
  %node = load i8*, i8** %ppv
  %nn = icmp eq i8* %node, null
  br i1 %nn, label %yes, label %ubody
ubody:
  %nct = bitcast i8* %node to %task*
  %ntg = getelementptr inbounds %task, %task* %nct, i32 0, i32 14
  %nnx = load i8*, i8** %ntg
  %teq = icmp eq i8* %node, %ucent
  br i1 %teq, label %uremove, label %uadv
uremove:
  store i8* %nnx, i8** %ppv
  store i8* null, i8** %ntg
  br label %yes
uadv:
  store i8** %ntg, i8*** %pp
  br label %uloop
yes:
  ret i1 true
}

; nolang_chan_recv_timeout_coro(raw, out): the coroutine-side receive after a
; timed park. Status 2 (empty) here means the park resumed because the timer
; fired (or a wake race lost the element), so it is folded into timeout (3).
define i64 @nolang_chan_recv_timeout_coro(i8* %raw, i8* %out) {
entry:
  %st = call i64 @nolang_chan_recv(i8* %raw, i8* %out)
  %empty = icmp eq i64 %st, 2
  br i1 %empty, label %to, label %ret
to:
  ret i64 3
ret:
  ret i64 %st
}

;__CHAN_RECV_BLOCK__

;__CHAN_RECV_TIMEOUT_BLOCK__

; nolang_chan_free(cb): release the ring. Elements still queued keep their own
; heap (they were cloned on send) and are intentionally not walked — dropping a
; non-empty channel leaks them (documented limitation, see syntax.md §chan).
define void @nolang_chan_free(i8* %raw) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %done, label %waiters
waiters:
  ; A task parked on this channel holds only a raw i64 handle in its frame,
  ; NOT a reference to the control block. Freeing cb here would leave that
  ; task on a chain that no longer exists; when it resumed it would read the
  ; freed cb in nolang_chan_ready -> use-after-free. Fail loudly instead:
  ; a channel must outlive every task waiting on it (normally the owning
  ; function's group-tail await guarantees this; reaching here means the
  ; program destroyed the channel while a receiver was still parked).
  %cbw = bitcast i8* %raw to %chancb*
  %pww = getelementptr inbounds %chancb, %chancb* %cbw, i32 0, i32 6
  %wh = load i8*, i8** %pww
  %sww = getelementptr inbounds %chancb, %chancb* %cbw, i32 0, i32 9
  %sh = load i8*, i8** %sww
  %wnull = icmp eq i8* %wh, null
  %snull = icmp eq i8* %sh, null
  %noWaiters = and i1 %wnull, %snull
  br i1 %noWaiters, label %freebuf, label %bad
bad:
  call void @nolang_deadlock_abort()
  unreachable
freebuf:
  %cb = bitcast i8* %raw to %chancb*
  %pb = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 4
  %buf = load i8*, i8** %pb
  %bufnull = icmp eq i8* %buf, null
  br i1 %bufnull, label %freeraw, label %freebuf2
freebuf2:
  call void @nolang_free(i8* %buf)
  br label %freeraw
freeraw:
  call void @nolang_free(i8* %raw)
  br label %done
done:
  ret void
}
`

	b = strings.Replace(b, ";__CHAN_RECV_BLOCK__\n", c.chanRecvBlockIR(), 1)
	b = strings.Replace(b, ";__CHAN_SEND_BLOCK__\n", c.chanSendBlockIR(), 1)
	b = strings.Replace(b, ";__CHAN_RECV_TIMEOUT_BLOCK__\n", c.chanRecvTimeoutBlockIR(), 1)
	sendPump := ""
	if c.needsActiveThreads {
		sendPump = `  %act = load atomic i64, i64* @nolang_active_threads seq_cst, align 8
  %has = icmp sgt i64 %act, 0
  br i1 %has, label %yield, label %loop
yield:
  call i32 @sched_yield()
`
	}
	b = strings.Replace(b, ";__CHAN_SEND_ASYNC_PUMP__\n", sendPump, 1)
	usesSelect := c.mod.scanChanSelectUse()
	if usesSelect {
		// Every send / close wakes select parks too. Patch only the
		// @nolang_chan_wake definition (other helpers also have `out:` labels).
		marker := "define void @nolang_chan_wake(i8* %raw) {"
		if idx := strings.Index(b, marker); idx >= 0 {
			end := strings.Index(b[idx:], "\n}\n")
			if end > 0 {
				seg := b[idx : idx+end]
				patched := strings.Replace(seg, "out:\n  ret void", "out:\n  call void @nolang_chan_wake_select(i8* %raw)\n  ret void", 1)
				b = b[:idx] + patched + b[idx+end:]
			}
		}
	}
	if c.usesThreads {
		b = threadSafeChanRuntime(b)
	}
	c.extraGlobals = append(c.extraGlobals, b)
	if usesSelect {
		c.extraGlobals = append(c.extraGlobals, c.chanSelectIR())
	}
}

// chanRecvBlockIR returns the blocking receive helper for code that has no
// coroutine frame to park on. Without threads it keeps the historical
// pump-the-ready-queue-then-deadlock behaviour byte for byte. With threads the
// two callers are separated:
//
//   - a `th` OS thread only polls the channel (and checks its deadline) — it
//     must NEVER drive the coroutine ready queue, because that would execute
//     other threads' coroutines on this thread's stack;
//   - the main thread still drives the ready queue, but yields and retries
//     while any `th` thread is alive (and honours its own deadline) instead of
//     declaring a deadlock the moment the queue runs dry.
func (c *codegen) chanRecvBlockIR() string {
	if !c.usesThreads {
		return `; nolang_chan_recv_block(raw, out) -> status: the receive for code that has no
; frame to park on.
;
; It retries: receive, and if the channel is open and empty, drive the ready
; queue (@nolang_async_drain_until with a null target runs it dry) and try
; again. When the queue is exhausted and the channel is STILL empty, no task can
; ever send — this program cannot make progress, so it aborts with a deadlock
; diagnostic instead of spinning or returning a value nobody sent.
define i64 @nolang_chan_recv_block(i8* %raw, i8* %out) {
entry:
  %st = call i64 @nolang_chan_recv(i8* %raw, i8* %out)
  %empty = icmp eq i64 %st, 2
  br i1 %empty, label %pump, label %done
pump:
  call void @nolang_async_drain_until(i8* null)
  %st2 = call i64 @nolang_chan_recv(i8* %raw, i8* %out)
  %empty2 = icmp eq i64 %st2, 2
  br i1 %empty2, label %dead, label %done2
done:
  ret i64 %st
done2:
  ret i64 %st2
dead:
  call void @nolang_deadlock_abort()
  unreachable
}
`
	}
	return `; nolang_chan_recv_block(raw, out) -> status: the receive for code that has no
; frame to park on. Thread-aware variant: see chanRecvBlockIR.
define i64 @nolang_chan_recv_block(i8* %raw, i8* %out) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %ret_err, label %checkth
ret_err:
  ret i64 2
checkth:
  %inth = load i1, i1* @nolang_in_th_thread
  br i1 %inth, label %thstart, label %mainstart
mainstart:
  %st = call i64 @nolang_chan_recv(i8* %raw, i8* %out)
  %ready = icmp ne i64 %st, 2
  br i1 %ready, label %mainret, label %mainpump
mainret:
  ret i64 %st
mainpump:
  call void @nolang_async_drain_until(i8* null)
  %st2 = call i64 @nolang_chan_recv(i8* %raw, i8* %out)
  %ready2 = icmp ne i64 %st2, 2
  br i1 %ready2, label %mainret2, label %maincheck
mainret2:
  ret i64 %st2
maincheck:
  %act = load atomic i64, i64* @nolang_active_threads seq_cst, align 8
  %hasth = icmp sgt i64 %act, 0
  br i1 %hasth, label %mainwait, label %maindead
mainwait:
  %dexp = call i1 @nolang_deadline_expired()
  br i1 %dexp, label %mainexp, label %mainyield
mainexp:
  ret i64 1
mainyield:
  call i32 @sched_yield()
  br label %mainpump
maindead:
  %dexp2 = call i1 @nolang_deadline_expired()
  br i1 %dexp2, label %mainexp2, label %mainabort
mainexp2:
  ret i64 1
mainabort:
  call void @nolang_deadlock_abort()
  unreachable
thstart:
  %tst = call i64 @nolang_chan_recv(i8* %raw, i8* %out)
  %tready = icmp ne i64 %tst, 2
  br i1 %tready, label %thret, label %thcheck
thret:
  ret i64 %tst
thcheck:
  %tdexp = call i1 @nolang_deadline_expired()
  br i1 %tdexp, label %thexp, label %thwait
thexp:
  ret i64 1
thwait:
  call i32 @sched_yield()
  br label %thstart
}
`
}

// chanSendBlockIR returns the blocking send used by every `ch <- v`.
// For a growable channel the first @nolang_chan_send always succeeds. For a
// bounded one it returns 0 when the ring is full, and this helper applies
// backpressure: drive the coroutine ready queue (or yield in a `th` thread)
// until a receiver frees a slot. If no task can ever make progress, abort with
// the same deadlock diagnostic as a blocking receive. If a deadline expires
// while still blocked, abort with a dedicated diagnostic instead of silently
// dropping the unsent value (`ch <- v` has no failure arm).
func (c *codegen) chanSendBlockIR() string {
	if !c.usesThreads {
		return `define void @nolang_chan_send_block(i8* %raw, i8* %val) {
entry:
  %ok = call i1 @nolang_chan_send(i8* %raw, i8* %val)
  br i1 %ok, label %done, label %pump
pump:
  call void @nolang_async_drain_until(i8* null)
  %ok2 = call i1 @nolang_chan_send(i8* %raw, i8* %val)
  br i1 %ok2, label %done, label %dead
dead:
  call void @nolang_deadlock_abort()
  unreachable
done:
  ret void
}
`
	}
	return `define void @nolang_chan_send_block(i8* %raw, i8* %val) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %done, label %loop
loop:
  %ok = call i1 @nolang_chan_send(i8* %raw, i8* %val)
  br i1 %ok, label %done, label %checkth
checkth:
  %inth = load i1, i1* @nolang_in_th_thread
  br i1 %inth, label %thwait, label %mainpump
thwait:
  %tdexp = call i1 @nolang_deadline_expired()
  br i1 %tdexp, label %thtimeout, label %thyield
thtimeout:
  call void @nolang_chan_send_timeout_panic()
  unreachable
thyield:
  call i32 @sched_yield()
  br label %loop
mainpump:
  call void @nolang_async_drain_until(i8* null)
  %ok2 = call i1 @nolang_chan_send(i8* %raw, i8* %val)
  br i1 %ok2, label %done, label %act
act:
  %na = load atomic i64, i64* @nolang_active_threads seq_cst, align 8
  %has = icmp sgt i64 %na, 0
  br i1 %has, label %mainyield, label %dead
mainyield:
  call i32 @sched_yield()
  br label %loop
dead:
  %dexp = call i1 @nolang_deadline_expired()
  br i1 %dexp, label %maintimeout, label %abort
maintimeout:
  call void @nolang_chan_send_timeout_panic()
  unreachable
abort:
  call void @nolang_deadlock_abort()
  unreachable
done:
  ret void
}
`
}

// chanRecvTimeoutBlockIR returns the receive-with-timeout helper behind
// `ch.recv-timeout(ms)`. Unlike `@nolang_chan_recv_block` it NEVER declares a
// deadlock: an empty channel simply waits until the deadline and returns status
// 3 (timeout, folded into `err` in the ?T result). Each round pumps the
// coroutine ready queue so other tasks can send, then sleeps 1ms before the
// next attempt to avoid spinning on an idle channel.
func (c *codegen) chanRecvTimeoutBlockIR() string {
	if !c.usesThreads {
		return `define i64 @nolang_chan_recv_timeout_block(i8* %raw, i8* %out, i64 %ms) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %ret_empty, label %chkms
chkms:
  %nonpos = icmp sle i64 %ms, 0
  br i1 %nonpos, label %once, label %deadline
once:
  %st0 = call i64 @nolang_chan_recv(i8* %raw, i8* %out)
  %empty0 = icmp eq i64 %st0, 2
  br i1 %empty0, label %ret_timeout, label %ret_st0
deadline:
  %now0 = call i64 @nolang.now_ms()
  %dl = add i64 %now0, %ms
  br label %loop
loop:
  %st = call i64 @nolang_chan_recv(i8* %raw, i8* %out)
  %empty = icmp eq i64 %st, 2
  br i1 %empty, label %tcheck, label %ret_st
tcheck:
  %now = call i64 @nolang.now_ms()
  %exp = icmp sge i64 %now, %dl
  br i1 %exp, label %ret_timeout, label %pump
pump:
  call void @nolang_async_drain_until(i8* null)
  %st2 = call i64 @nolang_chan_recv(i8* %raw, i8* %out)
  %empty2 = icmp eq i64 %st2, 2
  br i1 %empty2, label %tcheck2, label %ret_st2
tcheck2:
  %now2 = call i64 @nolang.now_ms()
  %exp2 = icmp sge i64 %now2, %dl
  br i1 %exp2, label %ret_timeout, label %sleep
sleep:
  %ts = alloca [16 x i8]
  %ts.ptr = bitcast [16 x i8]* %ts to i8*
  %ts.i64 = bitcast [16 x i8]* %ts to i64*
  store i64 0, i64* %ts.i64
  %ts.nsec = getelementptr i64, i64* %ts.i64, i64 1
  store i64 1000000, i64* %ts.nsec
  %sl = call i32 @nanosleep(i8* %ts.ptr, i8* null)
  br label %loop
ret_st0:
  ret i64 %st0
ret_st:
  ret i64 %st
ret_st2:
  ret i64 %st2
ret_timeout:
  ret i64 3
ret_empty:
  ret i64 2
}
`
	}
	return `define i64 @nolang_chan_recv_timeout_block(i8* %raw, i8* %out, i64 %ms) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %ret_empty, label %chkms
chkms:
  %nonpos = icmp sle i64 %ms, 0
  br i1 %nonpos, label %once, label %deadline
once:
  %st0 = call i64 @nolang_chan_recv(i8* %raw, i8* %out)
  %empty0 = icmp eq i64 %st0, 2
  br i1 %empty0, label %ret_timeout, label %ret_st0
deadline:
  %now0 = call i64 @nolang.now_ms()
  %dl = add i64 %now0, %ms
  br label %loop
loop:
  %st = call i64 @nolang_chan_recv(i8* %raw, i8* %out)
  %empty = icmp eq i64 %st, 2
  br i1 %empty, label %tcheck, label %ret_st
tcheck:
  %now = call i64 @nolang.now_ms()
  %exp = icmp sge i64 %now, %dl
  br i1 %exp, label %ret_timeout, label %pump
pump:
  %inth = load i1, i1* @nolang_in_th_thread
  br i1 %inth, label %sleep, label %dodrain
dodrain:
  call void @nolang_async_drain_until(i8* null)
  %st2 = call i64 @nolang_chan_recv(i8* %raw, i8* %out)
  %empty2 = icmp eq i64 %st2, 2
  br i1 %empty2, label %tcheck2, label %ret_st2
tcheck2:
  %now2 = call i64 @nolang.now_ms()
  %exp2 = icmp sge i64 %now2, %dl
  br i1 %exp2, label %ret_timeout, label %sleep
sleep:
  %ts = alloca [16 x i8]
  %ts.ptr = bitcast [16 x i8]* %ts to i8*
  %ts.i64 = bitcast [16 x i8]* %ts to i64*
  store i64 0, i64* %ts.i64
  %ts.nsec = getelementptr i64, i64* %ts.i64, i64 1
  store i64 1000000, i64* %ts.nsec
  %sl = call i32 @nanosleep(i8* %ts.ptr, i8* null)
  br label %loop
ret_st0:
  ret i64 %st0
ret_st:
  ret i64 %st
ret_st2:
  ret i64 %st2
ret_timeout:
  ret i64 3
ret_empty:
  ret i64 2
}
`
}

// threadSafeChanRuntime wraps the channel's EXTERNAL entry points in a
// per-channel spinlock (control-block field 7), so `th` threads and `co`
// coroutines can share a chan[T] without tearing the ring buffer, while
// operations on DIFFERENT channels no longer serialize against each other.
//
// Internal helpers (@nolang_chan_grow, @nolang_chan_wake) are called from
// @nolang_chan_send / @nolang_chan_close while that channel's lock is already
// held, so locking them too would self-deadlock. @nolang_chan_recv is locked
// because it is an external entry point; @nolang_chan_recv_block calls it and
// then @nolang_async_drain_until, so it must stay unlocked as well.
//
// @nolang_chan_free is deliberately NOT wrapped: its body releases the control
// block itself, so a trailing unlock would write into freed memory. Freeing a
// channel concurrently with send/recv is a use-after-free in user code anyway;
// the documented contract is that the channel outlives every user.
//
// Lock order: channel lock -> @nolang_sched_lock (via @nolang_chan_wake ->
// @nolang_async_enqueue). Nothing holding @nolang_sched_lock acquires a channel
// lock, so the order is acyclic.
func threadSafeChanRuntime(ir string) string {
	var out strings.Builder
	lockDefs := `
define void @nolang_chan_lock_acquire(i8* %raw) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %done, label %spin
spin:
  %cb = bitcast i8* %raw to %chancb*
  %pl = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 7
  %cas = cmpxchg i32* %pl, i32 0, i32 1 seq_cst seq_cst
  %won = extractvalue { i32, i1 } %cas, 1
  br i1 %won, label %done, label %wait
wait:
  call i32 @sched_yield()
  br label %spin
done:
  ret void
}

define void @nolang_chan_lock_release(i8* %raw) {
entry:
  %isnull = icmp eq i8* %raw, null
  br i1 %isnull, label %done, label %rel
rel:
  %cb = bitcast i8* %raw to %chancb*
  %pl = getelementptr inbounds %chancb, %chancb* %cb, i32 0, i32 7
  store atomic i32 0, i32* %pl seq_cst, align 4
  br label %done
done:
  ret void
}
`
	lockedEntries := map[string]bool{
		"@nolang_chan_send(":             true,
		"@nolang_chan_recv(":             true,
		"@nolang_chan_close(":            true,
		"@nolang_chan_len(":              true,
		"@nolang_chan_cap(":              true,
		"@nolang_chan_ready(":            true,
		"@nolang_chan_park(":             true,
		"@nolang_chan_try_park(":         true,
		"@nolang_chan_try_park_send(":    true,
		"@nolang_chan_try_park_timeout(": true,
	}
	defs := regexp.MustCompile(`(?m)^define `).Split(ir, -1)
	for idx, def := range defs {
		if idx == 0 {
			// Preamble (type declarations, globals, comments) before the first
			// `define`: emit verbatim, never prefix it with `define`.
			out.WriteString(def)
			continue
		}
		def = "define " + def
		head := def
		if i := strings.IndexByte(head, '\n'); i >= 0 {
			head = head[:i]
		}
		lock := false
		for entry := range lockedEntries {
			if strings.Contains(head, entry) {
				lock = true
				break
			}
		}
		if !lock {
			out.WriteString(def)
			continue
		}
		lines := strings.Split(def, "\n")
		var body strings.Builder
		acquired := false
		for _, ln := range lines {
			if strings.HasPrefix(ln, "  ret ") || strings.TrimSpace(ln) == "unreachable" {
				body.WriteString("  call void @nolang_chan_lock_release(i8* %raw)\n")
			}
			body.WriteString(ln)
			body.WriteByte('\n')
			if !acquired && ln == "entry:" {
				body.WriteString("  call void @nolang_chan_lock_acquire(i8* %raw)\n")
				acquired = true
			}
		}
		out.WriteString(body.String())
	}
	// The lock helpers reference %chancb, so they must follow its definition
	// (emitted by emitChanRuntime after the wrapped entry points' text).
	out.WriteString(lockDefs)
	return out.String()
}
