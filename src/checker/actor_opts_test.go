package checker

// actor_opts_test.go — `actor.opts` 的「已声明但运行时未消费」守门。
//
// 背景：`actor.opts` 一次把所有阶段才需要的字段都声明了出来（P1 的决定，
// 理由是「用户写了 opts 却被静默忽略，比字段不存在编译失败难查得多」）。
// 但声明之后只有 call-timeout-ms / restart / restart-max 三项真的被生成
// 代码读走（src/build/actor_codec.go 的 buildActorSpawnSource）。剩下的字段
// 由 checker 接受类型、由运行时无视 —— 正好落回那个决定要避免的坑。
//
// 本檔钉住五档：
//   1. mailbox-bytes / env / dir  → 报错（欠账：P2 就该生效）
//   2. name / register            → 不报错（P6 预留，且
//      tests/actor-ac.no 明确承诺 `it.register` 现在不报错）
//   3. at / addr                   → 不报错（P5 已生效，生成代码真的读它们）
//   4. at + addr 同时出现         → 报错（两条链路要求互斥，必有一半意图被丢）
//      at|addr + restart: on-failure → 报错（重拉在发起者进程里不存在）
//   5. 用户自己定义的 `opts` 型别 → 不报错（只认全名 actor.opts）

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

func parseActorOptsProg(t *testing.T, src string) *parser.Program {
	t.Helper()
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	return prog
}

func actorOptsMessages(t *testing.T, src string) []string {
	t.Helper()
	out := make([]string, 0, 4)
	for _, r := range ValidateActorOpts(parseActorOptsProg(t, src)) {
		out = append(out, r.Message)
	}
	return out
}

// 欠账三字段：写了就该报，且要指名道姓。
func TestActorOptsReportsUnconsumedFields(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"mailbox-bytes", `o = actor.opts{mailbox-bytes: 1048576}`},
		{"env", `o = actor.opts{env: ['A=1']}`},
		{"dir", `o = actor.opts{dir: '/var/tmp'}`},
	}
	for _, c := range cases {
		msgs := actorOptsMessages(t, c.src)
		if len(msgs) != 1 {
			t.Fatalf("%s: got %d diagnostics (%v), want 1", c.name, len(msgs), msgs)
		}
		if !strings.Contains(msgs[0], c.name) {
			t.Fatalf("%s: message %q does not name the field", c.name, msgs[0])
		}
	}
}

// 生效字段一个都不能报。
func TestActorOptsAcceptsConsumedFields(t *testing.T) {
	src := "o = actor.opts{call-timeout-ms: 5000, restart: on-failure, restart-max: 2}"
	if msgs := actorOptsMessages(t, src); len(msgs) != 0 {
		t.Fatalf("got %v, want none", msgs)
	}
}

// `at` 在 P5 之后是生效字段：生成的 spawn 会读它并走远程分支。
func TestActorOptsAcceptsRemoteSpawnField(t *testing.T) {
	src := "o = actor.opts{at: 'unix://tmp/x.sock'}"
	if msgs := actorOptsMessages(t, src); len(msgs) != 0 {
		t.Fatalf("got %v, want none", msgs)
	}
}

// `addr` 在 P5 之后也是生效字段：它让这一个 Actor 独占一个地址、成为节点。
func TestActorOptsAcceptsOwnNodeField(t *testing.T) {
	src := "o = actor.opts{addr: 'unix://tmp/b.sock'}"
	if msgs := actorOptsMessages(t, src); len(msgs) != 0 {
		t.Fatalf("got %v, want none", msgs)
	}
}

// P6 预留字段保持沉默：字段存在是有意的，报错会破坏
// tests/actor-ac.no 对 `it.register` 的承诺。
func TestActorOptsSilentOnReservedFields(t *testing.T) {
	src := "o = actor.opts{name: 'db', register: 'db'}"
	if msgs := actorOptsMessages(t, src); len(msgs) != 0 {
		t.Fatalf("got %v, want none", msgs)
	}
}

// at 与 addr 是两条互斥的链路要求（设计 §2.7）：同时写必有一半意图被静默丢掉。
func TestActorOptsRejectsRemoteAndOwnNode(t *testing.T) {
	src := "o = actor.opts{at: 'unix://tmp/a.sock', addr: 'unix://tmp/b.sock'}"
	msgs := actorOptsMessages(t, src)
	if len(msgs) != 1 {
		t.Fatalf("got %d diagnostics (%v), want 1", len(msgs), msgs)
	}
	if !strings.Contains(msgs[0], "at") || !strings.Contains(msgs[0], "addr") {
		t.Fatalf("message %q does not name both fields", msgs[0])
	}
}

// 只写其中一个时不报（互斥检查不能变成「两个字段都不可用」）。
func TestActorOptsAcceptsEitherLinkField(t *testing.T) {
	for _, src := range []string{
		"o = actor.opts{at: 'unix://tmp/a.sock'}",
		"o = actor.opts{addr: 'unix://tmp/b.sock'}",
	} {
		if msgs := actorOptsMessages(t, src); len(msgs) != 0 {
			t.Fatalf("%s: got %v, want none", src, msgs)
		}
	}
}

// at / addr 与 restart 互斥：这两条链路的子进程都不由发起者持有，
// 「重拉」这个动作在发起者这边根本不存在（aopt3c3c）。
func TestActorOptsRejectsRestartOnRemoteNodes(t *testing.T) {
	for _, src := range []string{
		"o = actor.opts{at: 'unix://tmp/a.sock', restart: on-failure}",
		"o = actor.opts{addr: 'unix://tmp/b.sock', restart: on-failure}",
	} {
		msgs := actorOptsMessages(t, src)
		if len(msgs) != 1 {
			t.Fatalf("%s: got %d diagnostics (%v), want 1", src, len(msgs), msgs)
		}
		if !strings.Contains(msgs[0], "restart") {
			t.Fatalf("%s: message %q does not name restart", src, msgs[0])
		}
	}
}

// 显式关掉（restart: never）必须放行 —— 否则这个诊断会把「默认值」也拦住。
func TestActorOptsAcceptsNeverRestartOnRemoteNodes(t *testing.T) {
	src := "o = actor.opts{addr: 'unix://tmp/b.sock', restart: never}"
	if msgs := actorOptsMessages(t, src); len(msgs) != 0 {
		t.Fatalf("got %v, want none", msgs)
	}
}

// 只认全名：用户自己的 `opts`（或别的模块的 opts）不能被牵连。
func TestActorOptsIgnoresForeignOptsType(t *testing.T) {
	src := `o = opts{env: ['A=1']}`
	if msgs := actorOptsMessages(t, src); len(msgs) != 0 {
		t.Fatalf("got %v, want none", msgs)
	}
}

// 同一字面量里的多个坏字段各报一次，不合并、不重复。
func TestActorOptsReportsEachFieldOnce(t *testing.T) {
	src := "o = actor.opts{env: ['A=1'], dir: '/x', mailbox-bytes: 4096}"
	msgs := actorOptsMessages(t, src)
	if len(msgs) != 3 {
		t.Fatalf("got %d diagnostics (%v), want 3", len(msgs), msgs)
	}
}
