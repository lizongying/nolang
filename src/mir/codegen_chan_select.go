package mir

import (
	"fmt"
	"strings"
)

// codegen_chan_select.go — `i <- c1 | c2 | ...: { ... }` 多通道 select 的运行时。
//
// 两层分派：第一层主语是**通道本身**（i / it 均为选中的 chan[T] 句柄），臂按
// 通道身份分派；通道臂内的裸 `ok / nil / err ->` 会被 parser 改写成对该通道
// 接收结果 `?T` 的 match（`<通道>.try-recv()`，Synthetic 标记），ok 臂的 it
// （以及外层 `i <- ...` 时绑定的 i）是收到的元素。
//
// 运行时按期轮询全部通道（全局轮转计数 @nolang_sel_rot 保证公平）：
//   - 找到 len > 0 的通道 ⇒ 返回其下标（0..n-1）；
//   - 关闭且排空的通道 ⇒ 返回 idx | 0x100000000，只报告一次（调用方在循环
//     局部的 retired 位图里置位后跳过它），从而让该通道的 nil 臂恰好跑一次；
//   - 全部通道已关闭且已退场 ⇒ 返回 -1（循环结束）；
//   - 否则（存在打开但空的通道）⇒ 返回 -2（等待）。
//
// 通道数组末尾（下标 n）额外存放 retired 位图（i64*），由调用方栈上分配、
// 进入 select 循环时清零。等待槽只拷贝前 n 个通道句柄，不含位图。
//
// 等待分两条路：
//   - 协程：@nolang_chan_select_try_park 把当前任务登记到全局 select 等待槽，
//     @nolang_chan_wake_select 由 @nolang_chan_wake（send / close）唤醒；
//   - 普通函数：@nolang_chan_select_block 驱动就绪队列并重试，无法推进则 deadlock。
//
// 等待槽用独立自旋锁 @nolang_sel_lock 保护，锁序 channel -> sel -> sched，
// 与现有 @nolang_chan_wake -> @nolang_async_enqueue 一致，无环。

const (
	// chanSelectMax 是单条 select 允许的最大通道数（等待槽固定 64 项）。
	chanSelectMax = 64
	// chanSelectSlotSize 是 %selwait 的大小：next(8)+task(8)+n(4)+pad(4)+[64 x i8*](512)。
	chanSelectSlotSize = 536
)

// emitChanSelectArray 把一組 MIR 通道句柄寫成棧上的 [n+1 x i8*] 陣列，回傳
// 指向首元素的 i8*（供運行期函式使用）與通道數 n。最後一格（下標 n）存
// retired 位圖的 i64*（見 emitChanSelectRecv），運行期由此讀取並跳過已報告
// 關閉的通道。
func (c *codegen) emitChanSelectArray(chans []ValueID, maskPtr string) (string, int) {
	n := len(chans)
	c.loadSeq++
	arr := fmt.Sprintf("%%chsela.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = alloca [%d x i8*]\n", arr, n+1)
	for i, a := range chans {
		h := c.chanHandle(a)
		c.loadSeq++
		p := fmt.Sprintf("%%chselp.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds [%d x i8*], [%d x i8*]* %s, i32 0, i32 %d\n", p, n+1, n+1, arr, i)
		fmt.Fprintf(c.sb, "  store i8* %s, i8** %s\n", h, p)
	}
	if maskPtr != "" {
		c.loadSeq++
		mp := fmt.Sprintf("%%chselmp.%d", c.loadSeq)
		c.loadSeq++
		p := fmt.Sprintf("%%chselpm.%d", c.loadSeq)
		fmt.Fprintf(c.sb, "  %s = bitcast i64* %s to i8*\n", mp, maskPtr)
		fmt.Fprintf(c.sb, "  %s = getelementptr inbounds [%d x i8*], [%d x i8*]* %s, i32 0, i32 %d\n", p, n+1, n+1, arr, n)
		fmt.Fprintf(c.sb, "  store i8* %s, i8** %s\n", mp, p)
	}
	c.loadSeq++
	arr8 := fmt.Sprintf("%%chselb.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast [%d x i8*]* %s to i8*\n", arr8, n+1, arr)
	return arr8, n
}

// emitChanSelectRecv lowers OpChanSelectRecv：選出一個就緒通道並把它的句柄
// 存入 inst.Dst；status（0 選中 / 1 全部關閉 / 2 重試）存入 Results[1]；
// Results[2] 是循環局部的 retired 位圖槽（關閉並排空的通道報告一次後置位）。
func (c *codegen) emitChanSelectRecv(f *Function, inst *Inst, allocaFor func(ValueID) string) error {
	dstSlot := c.valSlot[inst.Dst]
	if dstSlot == "" {
		return fmt.Errorf("chan-select-recv: no result slot")
	}
	var statusSlot string
	if len(inst.Results) > 1 && inst.Results[1] > NoVal {
		statusSlot = allocaFor(inst.Results[1])
	}
	n := len(inst.Args)
	if n == 0 || n > chanSelectMax {
		return fmt.Errorf("chan-select-recv: channel count %d out of range (1..%d)", n, chanSelectMax)
	}
	maskSlot := ""
	if len(inst.Results) > 2 && inst.Results[2] > NoVal {
		maskSlot = allocaFor(inst.Results[2])
	}
	if maskSlot == "" {
		return fmt.Errorf("chan-select-recv: missing retired-channel mask")
	}
	arr8, n := c.emitChanSelectArray(inst.Args, maskSlot)
	fn := "nolang_chan_select_block"
	if f.IsCoro && f.Coro != nil {
		fn = "nolang_chan_select_ready"
	}
	c.loadSeq++
	rawIdx := fmt.Sprintf("%%chseli.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = call i64 @%s(i8* %s, i32 %d)\n", rawIdx, fn, arr8, n)
	// A closed+drained channel is returned with bit 32 set (see
	// nolang_chan_select_ready). Mark it retired in the loop-local mask so it
	// is selected (nil status) exactly once, then continue with its real index.
	c.loadSeq++
	isClosedFlag := fmt.Sprintf("%%chselcf.%d", c.loadSeq)
	c.loadSeq++
	lowIdx := fmt.Sprintf("%%chsellow.%d", c.loadSeq)
	c.loadSeq++
	idx := fmt.Sprintf("%%chselr.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sge i64 %s, 4294967296\n", isClosedFlag, rawIdx)
	fmt.Fprintf(c.sb, "  %s = and i64 %s, 4294967295\n", lowIdx, rawIdx)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %s, i64 %s\n", idx, isClosedFlag, lowIdx, rawIdx)
	c.loadSeq++
	curMask := fmt.Sprintf("%%chselmk.%d", c.loadSeq)
	c.loadSeq++
	bitV := fmt.Sprintf("%%chselbt.%d", c.loadSeq)
	c.loadSeq++
	orMask := fmt.Sprintf("%%chselor.%d", c.loadSeq)
	c.loadSeq++
	updMask := fmt.Sprintf("%%chselup.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load i64, i64* %s\n", curMask, maskSlot)
	fmt.Fprintf(c.sb, "  %s = shl i64 1, %s\n", bitV, idx)
	fmt.Fprintf(c.sb, "  %s = or i64 %s, %s\n", orMask, curMask, bitV)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 %s, i64 %s\n", updMask, isClosedFlag, orMask, curMask)
	fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", updMask, maskSlot)
	c.loadSeq++
	notneg := fmt.Sprintf("%%chselnn.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = icmp sge i64 %s, 0\n", notneg, rawIdx)
	c.loadSeq++
	st := fmt.Sprintf("%%chselst.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = select i1 %s, i64 0, i64 1\n", st, notneg)
	c.loadSeq++
	selBlk := fmt.Sprintf("chselsel.%d", c.loadSeq)
	c.loadSeq++
	doneBlk := fmt.Sprintf("chselsedone.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  br i1 %s, label %%%s, label %%%s\n", notneg, selBlk, doneBlk)
	fmt.Fprintf(c.sb, "%s:\n", selBlk)
	c.loadSeq++
	off := fmt.Sprintf("%%chselo.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = shl i64 %s, 3\n", off, idx)
	c.loadSeq++
	gep := fmt.Sprintf("%%chselg.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = getelementptr i8, i8* %s, i64 %s\n", gep, arr8, off)
	c.loadSeq++
	gepp := fmt.Sprintf("%%chselgp.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = bitcast i8* %s to i8**\n", gepp, gep)
	c.loadSeq++
	ch := fmt.Sprintf("%%chselc.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = load i8*, i8** %s\n", ch, gepp)
	c.loadSeq++
	chi := fmt.Sprintf("%%chselci.%d", c.loadSeq)
	fmt.Fprintf(c.sb, "  %s = ptrtoint i8* %s to i64\n", chi, ch)
	fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", chi, dstSlot)
	fmt.Fprintf(c.sb, "  br label %%%s\n", doneBlk)
	fmt.Fprintf(c.sb, "%s:\n", doneBlk)
	if statusSlot != "" {
		fmt.Fprintf(c.sb, "  store i64 %s, i64* %s\n", st, statusSlot)
	}
	return nil
}

// chanSelectIR 返回多通道 select 的 LLVM 運行時定義。只在模組真的用到
// OpChanSelectRecv 時追加（不影響未使用 select 的程式碼）。
func (c *codegen) chanSelectIR() string {
	lockAcq := ""
	lockRel := ""
	if c.usesThreads {
		lockAcq = "  call void @nolang_sel_lock_acquire()\n"
		lockRel = "  call void @nolang_sel_lock_release()\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, `
; ---- multi-channel select runtime ----
%%selwait = type { i8*, i8*, i32, i32, [%d x i8*] }
@nolang_sel_slots = global [%d x i8*] zeroinitializer
@nolang_sel_rot = global i32 0
@nolang_sel_lock = global i32 0

define void @nolang_sel_lock_acquire() {
entry:
  br label %%spin
spin:
  %%cur = load atomic i32, i32* @nolang_sel_lock seq_cst, align 4
  %%busy = icmp ne i32 %%cur, 0
  br i1 %%busy, label %%spin, label %%cas
cas:
  %%old = cmpxchg i32* @nolang_sel_lock, i32 0, i32 1 seq_cst seq_cst
  %%won = extractvalue { i32, i1 } %%old, 1
  br i1 %%won, label %%done, label %%spin
done:
  ret void
}

define void @nolang_sel_lock_release() {
entry:
  store atomic i32 0, i32* @nolang_sel_lock seq_cst, align 4
  ret void
}

; @nolang_chan_select_ready(chans, n) -> i64:
;   >= 0                    index of a channel with queued elements
;   index | 0x100000000     closed+drained channel (nil status; selected once)
;   -1                      every channel is closed/retired (loop ends)
;   -2                      at least one open empty channel (caller must wait)
; chans has n channel pointers followed by the retired-mask pointer at [n].
define i64 @nolang_chan_select_ready(i8* %%chans, i32 %%n) {
entry:
  %%r0 = load atomic i32, i32* @nolang_sel_rot seq_cst, align 4
  %%r1 = add i32 %%r0, 1
  store atomic i32 %%r1, i32* @nolang_sel_rot seq_cst, align 4
  %%rot = urem i32 %%r1, %%n
  %%nb = sext i32 %%n to i64
  %%n8 = shl i64 %%nb, 3
  %%mpp = getelementptr i8, i8* %%chans, i64 %%n8
  %%mp2 = bitcast i8* %%mpp to i64**
  %%mp = load i64*, i64** %%mp2
  %%mask = load i64, i64* %%mp
  %%anyopen = alloca i64
  store i64 0, i64* %%anyopen
  %%closedidx = alloca i64
  store i64 -1, i64* %%closedidx
  br label %%loop
loop:
  %%k = phi i32 [ 0, %%entry ], [ %%k1, %%next ]
  %%done = icmp sge i32 %%k, %%n
  br i1 %%done, label %%finish, label %%body
body:
  %%ki = add i32 %%rot, %%k
  %%idx0 = urem i32 %%ki, %%n
  %%idx = sext i32 %%idx0 to i64
  %%bit = shl i64 1, %%idx
  %%ret = and i64 %%mask, %%bit
  %%isret = icmp ne i64 %%ret, 0
  br i1 %%isret, label %%next, label %%liven
liven:
  %%off = shl i64 %%idx, 3
  %%p = getelementptr i8, i8* %%chans, i64 %%off
  %%pp = bitcast i8* %%p to i8**
  %%raw = load i8*, i8** %%pp
  %%isnull = icmp eq i8* %%raw, null
  br i1 %%isnull, label %%next, label %%chk
chk:
  %%cb = bitcast i8* %%raw to %%chancb*
  %%pl = getelementptr inbounds %%chancb, %%chancb* %%cb, i32 0, i32 0
  %%len = load i64, i64* %%pl
  %%has = icmp sgt i64 %%len, 0
  br i1 %%has, label %%found, label %%chkc
chkc:
  %%pf = getelementptr inbounds %%chancb, %%chancb* %%cb, i32 0, i32 5
  %%closed = load i64, i64* %%pf
  %%isc = icmp ne i64 %%closed, 0
  br i1 %%isc, label %%markclosed, label %%markopen
markclosed:
  %%ci = load i64, i64* %%closedidx
  %%ciunset = icmp slt i64 %%ci, 0
  %%ci2 = select i1 %%ciunset, i64 %%idx, i64 %%ci
  store i64 %%ci2, i64* %%closedidx
  br label %%next
markopen:
  store i64 1, i64* %%anyopen
  br label %%next
found:
  ret i64 %%idx
next:
  %%k1 = add i32 %%k, 1
  br label %%loop
finish:
  %%ci3 = load i64, i64* %%closedidx
  %%hasclosed = icmp sge i64 %%ci3, 0
  br i1 %%hasclosed, label %%retclosed, label %%finish2
retclosed:
  %%cidx = and i64 %%ci3, 4294967295
  %%cflag = or i64 %%cidx, 4294967296
  ret i64 %%cflag
finish2:
  %%ao = load i64, i64* %%anyopen
  %%any = icmp ne i64 %%ao, 0
  %%res = select i1 %%any, i64 -2, i64 -1
  ret i64 %%res
}

; @nolang_chan_select_try_park(chans, n) -> i1: true = proceed to select_ready,
; false = current coroutine linked into a global select wait slot and returned.
define i1 @nolang_chan_select_try_park(i8* %%chans, i32 %%n) {
entry:
  %%task = load i8*, i8** @nolang_current_task
  %%tnull = icmp eq i8* %%task, null
  br i1 %%tnull, label %%yes, label %%check
check:
  %%idx = call i64 @nolang_chan_select_ready(i8* %%chans, i32 %%n)
  %%wait = icmp eq i64 %%idx, -2
  br i1 %%wait, label %%lock, label %%yes
lock:
%s  br label %%slotloop
slotloop:
  %%k = phi i32 [ 0, %%lock ], [ %%k1, %%slotnext ]
  %%full = icmp sge i32 %%k, %d
  br i1 %%full, label %%yes_unlock, label %%slotbody
slotbody:
  %%kidx = sext i32 %%k to i64
  %%sp = getelementptr inbounds [%d x i8*], [%d x i8*]* @nolang_sel_slots, i32 0, i64 %%kidx
  %%old = load i8*, i8** %%sp
  %%snull = icmp eq i8* %%old, null
  br i1 %%snull, label %%park, label %%slotnext
slotnext:
  %%k1 = add i32 %%k, 1
  br label %%slotloop
park:
  %%node = call i8* @nolang_rc_alloc(i64 %d)
  %%nw = bitcast i8* %%node to %%selwait*
  %%pn = getelementptr inbounds %%selwait, %%selwait* %%nw, i32 0, i32 2
  store i32 %%n, i32* %%pn
  %%pt = getelementptr inbounds %%selwait, %%selwait* %%nw, i32 0, i32 1
  store i8* %%task, i8** %%pt
  %%pa = getelementptr inbounds %%selwait, %%selwait* %%nw, i32 0, i32 4
  %%pa8 = bitcast [64 x i8*]* %%pa to i8*
  %%nb = sext i32 %%n to i64
  %%sz = mul i64 %%nb, 8
  call void @llvm.memcpy.p0i8.p0i8.i64(i8* %%pa8, i8* %%chans, i64 %%sz, i1 false)
  store i8* %%node, i8** %%sp
%s  ret i1 false
yes_unlock:
%s  br label %%yes
yes:
  ret i1 true
}

; @nolang_chan_wake_select(raw): wake every select park waiting on raw.
define void @nolang_chan_wake_select(i8* %%raw) {
entry:
%s  br label %%outer
outer:
  %%i = phi i32 [ 0, %%entry ], [ %%i1, %%outer_next ]
  %%done = icmp sge i32 %%i, %d
  br i1 %%done, label %%exit, label %%slot
slot:
  %%idx = sext i32 %%i to i64
  %%sp = getelementptr inbounds [%d x i8*], [%d x i8*]* @nolang_sel_slots, i32 0, i64 %%idx
  %%node = load i8*, i8** %%sp
  %%null = icmp eq i8* %%node, null
  br i1 %%null, label %%outer_next, label %%check
check:
  %%nw = bitcast i8* %%node to %%selwait*
  %%pn = getelementptr inbounds %%selwait, %%selwait* %%nw, i32 0, i32 2
  %%n = load i32, i32* %%pn
  br label %%inner
inner:
  %%j = phi i32 [ 0, %%check ], [ %%j1, %%inner_next ]
  %%jdone = icmp sge i32 %%j, %%n
  br i1 %%jdone, label %%outer_next, label %%inner_body
inner_body:
  %%jdx = sext i32 %%j to i64
  %%chp = getelementptr inbounds %%selwait, %%selwait* %%nw, i32 0, i32 4, i64 %%jdx
  %%ch = load i8*, i8** %%chp
  %%match = icmp eq i8* %%ch, %%raw
  br i1 %%match, label %%wake, label %%inner_next
inner_next:
  %%j1 = add i32 %%j, 1
  br label %%inner
wake:
  store i8* null, i8** %%sp
  %%pt = getelementptr inbounds %%selwait, %%selwait* %%nw, i32 0, i32 1
  %%task = load i8*, i8** %%pt
  call void @nolang_async_enqueue(i8* %%task)
  call void @nolang_free(i8* %%node)
  br label %%outer_next
outer_next:
  %%i1 = add i32 %%i, 1
  br label %%outer
exit:
%s  ret void
}

%s
`,
		chanSelectMax,      // %selwait = type { ..., [%d x i8*] }
		chanSelectMax,      // @nolang_sel_slots = global [%d x i8*]
		lockAcq,            // @nolang_chan_select_try_park: lock:
		chanSelectMax,      // %full = icmp sge i32 %k, %d
		chanSelectMax,      // gep @nolang_sel_slots (array size)
		chanSelectMax,      // gep @nolang_sel_slots ([%d x i8*]*)
		chanSelectSlotSize, // @nolang_rc_alloc(i64 %d)
		lockRel,            // park: ret i1 false
		lockRel,            // yes_unlock: br label %yes
		lockAcq,            // @nolang_chan_wake_select: entry
		chanSelectMax,      // outer: %done = icmp sge i32 %i, %d
		chanSelectMax,      // gep @nolang_sel_slots (array size)
		chanSelectMax,      // gep @nolang_sel_slots ([%d x i8*]*)
		lockRel,            // exit: ret void
		c.chanSelectBlockIR())
	return b.String()
}

// chanSelectBlockIR 返回非协程路徑的阻塞等待（輪流就緒佇列 / 執行緒讓出）。
func (c *codegen) chanSelectBlockIR() string {
	if !c.usesThreads {
		return `define i64 @nolang_chan_select_block(i8* %chans, i32 %n) {
entry:
  %idx = call i64 @nolang_chan_select_ready(i8* %chans, i32 %n)
  %wait = icmp eq i64 %idx, -2
  br i1 %wait, label %pump, label %done
pump:
  call void @nolang_async_drain_until(i8* null)
  %idx2 = call i64 @nolang_chan_select_ready(i8* %chans, i32 %n)
  %wait2 = icmp eq i64 %idx2, -2
  br i1 %wait2, label %dead, label %done2
done:
  ret i64 %idx
done2:
  ret i64 %idx2
dead:
  call void @nolang_deadlock_abort()
  unreachable
}
`
	}
	return `define i64 @nolang_chan_select_block(i8* %chans, i32 %n) {
entry:
  %inth = load i1, i1* @nolang_in_th_thread
  br i1 %inth, label %thstart, label %mainstart
mainstart:
  %idx = call i64 @nolang_chan_select_ready(i8* %chans, i32 %n)
  %ready = icmp ne i64 %idx, -2
  br i1 %ready, label %mainret, label %mainpump
mainret:
  ret i64 %idx
mainpump:
  call void @nolang_async_drain_until(i8* null)
  %idx2 = call i64 @nolang_chan_select_ready(i8* %chans, i32 %n)
  %ready2 = icmp ne i64 %idx2, -2
  br i1 %ready2, label %mainret2, label %maincheck
mainret2:
  ret i64 %idx2
maincheck:
  %act = load atomic i64, i64* @nolang_active_threads seq_cst, align 8
  %hasth = icmp sgt i64 %act, 0
  br i1 %hasth, label %mainwait, label %maindead
mainwait:
  %dexp = call i1 @nolang_deadline_expired()
  br i1 %dexp, label %mainexp, label %mainyield
mainexp:
  ret i64 -1
mainyield:
  call i32 @sched_yield()
  br label %mainpump
maindead:
  %dexp2 = call i1 @nolang_deadline_expired()
  br i1 %dexp2, label %mainexp2, label %mainabort
mainexp2:
  ret i64 -1
mainabort:
  call void @nolang_deadlock_abort()
  unreachable
thstart:
  %tidx = call i64 @nolang_chan_select_ready(i8* %chans, i32 %n)
  %tready = icmp ne i64 %tidx, -2
  br i1 %tready, label %thret, label %thcheck
thret:
  ret i64 %tidx
thcheck:
  %tdexp = call i1 @nolang_deadline_expired()
  br i1 %tdexp, label %thexp, label %thwait
thexp:
  ret i64 -1
thwait:
  call i32 @sched_yield()
  br label %thstart
}
`
}
