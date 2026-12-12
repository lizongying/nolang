package parser

// moved_endpoint_test.go — `pr` 交出端点之后，父侧不得再用那个名字。
//
// 设计稿 §3.6：parent-drop 关掉的是父侧那份 fd，变量里留下的 f 是悬空值。
// 交出去的端点当**移动**语义用：交出之后父侧再读就是 use-after-move（可能
// 关掉一个被内核复用的无辜 fd，或自己跟自己连着）。编译器必须在降糖期
// 把这个承诺兑现成诊断，而不是让手写 parent-drop 的记忆成为唯一防线。
//
// 判据靠 sem 表的型别信息：只有 `ipc.ep` 是 fd，str / []T 等快照值交出去
// 之后父侧副本仍然有效。测试用显式 `(b ipc.ep)` 参数标注提供型别，避免
// 依赖 std 签名表（parser 单测没有内嵌 blob）。

import (
	"strings"
	"testing"
)

// 调用形态：`pr worker(b)` 把 b 交给子进程，父侧随后再读 b 必须报 acmved01。
func TestMovedEndpointCallFormRejected(t *testing.T) {
	src := `worker = (ep ipc.ep) {
}
t = (b ipc.ep) {
    awy {
        pr worker(b)
        ipc.send(b, 'late')
    }
}
`
	got := parseErrors(t, src)
	if !strings.Contains(got, "[acmved01]") {
		t.Fatalf("want [acmved01] for use-after-handover, got: %q", got)
	}
	if !strings.Contains(got, "no longer valid in the parent") {
		t.Fatalf("want explanatory message, got: %q", got)
	}
}

// 块形态：`pr { ipc.send(b, ...) }` 捕获 b 交出，父侧随后再读同样要报。
func TestMovedEndpointBlockFormRejected(t *testing.T) {
	src := `t = (b ipc.ep) {
    awy {
        pr {
            ipc.send(b, 'bye')
        }
        ipc.send(b, 'late')
    }
}
`
	got := parseErrors(t, src)
	if !strings.Contains(got, "[acmved01]") {
		t.Fatalf("want [acmved01] for block-form use-after-handover, got: %q", got)
	}
}

// 组尾之后也算「函数内」：awy 组结束后再用 b 仍要报 —— 失效不随组结束而恢复。
func TestMovedEndpointAfterGroupRejected(t *testing.T) {
	src := `worker = (ep ipc.ep) {
}
t = (b ipc.ep) {
    awy {
        pr worker(b)
    }
    ipc.send(b, 'late')
}
`
	got := parseErrors(t, src)
	if !strings.Contains(got, "[acmved01]") {
		t.Fatalf("want [acmved01] after the group, got: %q", got)
	}
}

// 抢单：同一端点交给多个 pr。每个交出点本身合法，不能被前一条的诊断误伤。
func TestMovedEndpointRaceAccepted(t *testing.T) {
	src := `worker = (ep ipc.ep) {
}
t = (b ipc.ep) {
    awy {
        pr worker(b)
        pr worker(b)
    }
}
`
	got := parseErrors(t, src)
	if strings.Contains(got, "[acmved01]") {
		t.Fatalf("race handover points must not diagnose, got: %q", got)
	}
}

// 重新绑定：pr 交出 b 之后父侧再 `b, c = ipc.pair()` 拿到新端点，
// 此后读 b 是合法的 —— 失效随重新赋值解除。
func TestMovedEndpointReboundAccepted(t *testing.T) {
	src := `worker = (ep ipc.ep) {
}
t = (b ipc.ep) {
    awy {
        pr worker(b)
        b, c = ipc.pair()
        ipc.send(b, 'fresh')
    }
}
`
	got := parseErrors(t, src)
	if strings.Contains(got, "[acmved01]") {
		t.Fatalf("rebound endpoint must be usable again, got: %q", got)
	}
}

// 非端点型别：str / []T 是快照，交出去之后父侧副本仍有效，不报。
func TestMovedEndpointNonEndpointAccepted(t *testing.T) {
	src := `worker = (s str) {
}
t = (tag str) {
    awy {
        pr worker(tag)
        print(tag)
    }
}
`
	got := parseErrors(t, src)
	if strings.Contains(got, "[acmved01]") {
		t.Fatalf("snapshot types must not diagnose, got: %q", got)
	}
}
