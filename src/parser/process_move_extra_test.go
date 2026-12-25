package parser

// process_move_extra_test.go — acmved01 的裸重绑判据 / 分支作用域 / 非移动实参。

import (
	"strings"
	"testing"
)

// 字段写 `b.f = 0` 没有换掉 b 的 fd（它还是在读 b），不得当成 rebind 解除失效。
func TestMovedEndpointFieldWriteNotRebind(t *testing.T) {
	src := `worker = (ep ipc.ep) {
}
t = (b ipc.ep) {
    awy {
        pr worker(b)
    }
    b.f = 0
    ipc.send(b, 'late')
}
`
	got := parseErrors(t, src)
	if !strings.Contains(got, "[acmved01]") {
		t.Fatalf("field write must not rebind moved endpoint, got: %q", got)
	}
}

// 分支内的重绑不能解除块外的失效：分支可能不执行，读到的仍是已交出的旧 fd。
func TestMovedEndpointBranchRebindDoesNotClear(t *testing.T) {
	src := `worker = (ep ipc.ep) {
}
t = (b ipc.ep, c bool) {
    awy {
        pr worker(b)
    }
    c -> {
        b, d = ipc.pair()
    }
    ipc.send(b, 'late')
}
`
	got := parseErrors(t, src)
	if !strings.Contains(got, "[acmved01]") {
		t.Fatalf("rebind inside a branch must not clear moved outside, got: %q", got)
	}
}

// 非标识符实参 `h.e` 不是移动：父侧自己的 b 仍然有效，读它不报 acmved01。
func TestMovedEndpointNonIdentifierArgNotMoved(t *testing.T) {
	src := `holder {
    e ipc.ep
}
worker = (ep ipc.ep) {
}
t = (b ipc.ep) {
    h holder = holder{
        e: b
    }
    awy {
        pr worker(h.e)
    }
    ipc.send(b, 'still-mine')
}
`
	got := parseErrors(t, src)
	if strings.Contains(got, "[acmved01]") {
		t.Fatalf("field ep arg is borrowed, not moved, got: %q", got)
	}
}

// 块形态捕获 []ipc.ep 不是移动：父侧切片仍可用，读它不报 acmved01。
func TestMovedEndpointSliceCaptureNotMoved(t *testing.T) {
	src := `worker = (eps []ipc.ep) {
}
t = (eps []ipc.ep) {
    awy {
        pr {
            n = eps.len()
        }
    }
    m = eps.len()
}
`
	got := parseErrors(t, src)
	if strings.Contains(got, "[acmved01]") {
		t.Fatalf("slice capture is shared, not moved, got: %q", got)
	}
}
