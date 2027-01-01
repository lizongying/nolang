package builtin

import (
	"github.com/lizongying/nolang/parser"
)

func init() {
	// cancelled: 协作式自我取消检查。
	// 读取当前正在执行的任务（@nolang_current_task 全局，由事件循环在调度时写入）
	// 的 cancelled 标志（%task field 3），返回 bool。
	// 异步函数（如 Agent Loop）可在每个步骤的开头调用本函数，
	// 若返回 true 则提前返回，从而实现“被外部取消后及时退出”。
	// 这是协作式取消：长阻塞调用（如 LLM 请求）无法被强制中断，
	// 但函数可在阻塞返回后、下一个步骤开始前检查本标志。
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "cancelled",
		Params:       []parser.Type{},
		Return:       []parser.Type{parser.TypeBool},
		Doc:          "Returns true if the currently running async task has been cancelled",
		ForwardFunc:  "cancelled",
	})

	// async-yield: 主动让出控制权，使事件循环可以调度其他就绪任务。
	// 在含 awy 的协程函数中，作为「顶层语句」使用时会被转换为真正的协程挂起点：
	// 保存协程状态（coro_state）、把当前任务重新入就绪队列、ret void —— 待事件循环
	// 稍后再次调度时从上一点继续。这使得 Agent Loop 等协程能在两步之间让出控制权，
	// 让并发到达的“stop”消息被处理（从而实现可中断的 Agent Loop，见 D10）。
	// 在非协程上下文或嵌套位置退化为运行时 @nolang_async_yield（仅将当前任务自入队后返回），
	// 此时不构成状态保存式挂起。
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "async-yield",
		Params:       []parser.Type{},
		Doc:          "Yield control back to the event loop so other ready tasks (e.g. a stop handler) can run; a true coroutine suspend point when used as a top-level statement in an async function",
		ForwardFunc:  "async-yield",
	})

	// join-set runtime (compiler-internal). These three builtins implement the
	// "spawn everything, then join all" schedule for `co` statements that live
	// inside a control-flow arm (loop/if/match), where a static per-spawn handle
	// binding cannot survive cross-iteration rebinding:
	//
	//   __join-enter()      push a fresh frame on the join stack
	//   __join-push(h)      record a run handle in the current frame
	//   __join-leave()      drain the ready queue, retire every recorded handle,
	//                       then pop the frame
	//
	// DesugarAsyncGroups synthesizes these calls; they are not surfaced in the
	// language. The handle array is a fixed-size global stack (see the runtime
	// in codegen), mirroring the fixed depth guard on %task: a program that
	// spawns more than the cap in one group aborts with a diagnostic rather than
	// corrupting memory.
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "__join-enter",
		Params:       []parser.Type{},
		Doc:          "internal: push a coroutine join-set frame",
		ForwardFunc:  "join-enter",
	})
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "__join-push",
		Params:       []parser.Type{&parser.PointerType{Type: parser.TypeI8}},
		Doc:          "internal: record a task handle in the current join-set frame",
		ForwardFunc:  "join-push",
	})
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "__join-leave",
		Params:       []parser.Type{},
		Doc:          "internal: drain + retire all handles in the current join-set frame",
		ForwardFunc:  "join-leave",
	})
	// `__thread-join-push(h)`: `th` handles are pthread_t values, not coroutine
	// task handles. DesugarAsyncGroups emits this for `th` spawns inside
	// control-flow arms; __join-leave joins them with pthread_join instead of
	// draining them as coroutine tasks.
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "__thread-join-push",
		Params:       []parser.Type{&parser.PointerType{Type: parser.TypeI8}},
		Doc:          "internal: record an OS thread handle for pthread_join at the group tail",
		ForwardFunc:  "thread-join-push",
	})

	// __set-timeout(h, ms): compiler-internal. DesugarAsyncGroups emits it right
	// after a `co` spawn whose statement carried `#{timeout = <ms>}`, so the
	// deadline is measured from the SPAWN rather than from the group tail.
	//
	// It stores one field on the task: deadline_ms = now + ms (0 when ms <= 0).
	// `cancelled()` compares the clock against that field, which keeps the timeout
	// cooperative — no timer queue, no preemption. A task that never checks
	// `cancelled()` (a pure CPU loop, or one parked forever on a channel) cannot
	// be interrupted — cancellation is purely cooperative, never preemptive.
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "__set-timeout",
		Params: []parser.Type{
			&parser.PointerType{Type: parser.TypeI8},
			parser.TypeI64,
		},
		Doc:         "internal: set the co spawn's deadline (ms from now) for cooperative cancellation",
		ForwardFunc: "set-timeout",
	})

	// __set-current-timeout(ms): the `pr` counterpart. `pr` forks a process and
	// LowerSurface emits this inside the CHILD branch right after child-reset.
	// A forked child has no task handle (the parent only holds a pid), and the
	// inherited @nolang_current_task may be null, so the deadline goes into a
	// process-local global that `cancelled()` reads in both the null and live
	// task arms. Semantics stay per-spawn and cooperative, exactly like `co`.
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "__set-current-timeout",
		Params:       []parser.Type{parser.TypeI64},
		Doc:          "internal: set the forked process deadline (ms from now) for cooperative cancellation",
		ForwardFunc:  "set-current-timeout",
	})
}
