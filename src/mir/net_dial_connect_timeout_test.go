package mir

import (
	"strings"
	"testing"
)

// TestNetDialBoundsConnect 固定住 net-dial 的 connect 超时。
//
// 背景：connect(2) 没有超时参数，对端被防火墙静默丢包时内核只能按 SYN 重传
// 预算干等（Linux 默认 tcp_syn_retries=6 ⇒ 约 127 秒）。这个等待还会被放大：
// dns.dial 失败后换 IP 再连一次、TLS 1.3 协商失败后 connect-12 重新 dial 一次，
// 于是一次 git ls-remote 能拖到十几分钟 —— 2026-12-13 nohub 的 CI「同步清单」
// 就是这样挂满 6 小时的（macOS 采样：dns_dial -> __connect，3867/3867 样本）。
//
// 修法是在 connect 之前用 setsockopt 压住 TCP 层连接超时：
//   darwin: IPPROTO_TCP(6) / TCP_CONNECTIONTIMEOUT(0x20=32)，值单位「秒」
//   linux : IPPROTO_TCP(6) / TCP_SYNCNT(7)，值是 SYN 重传次数
//
// 断言只看「有没有发出这记 setsockopt」，不看具体数值 —— 数值属于可调策略，
// 消失才是回归。
func TestNetDialBoundsConnect(t *testing.T) {
	src := "main = () () {\n  fd = net.net-dial('127.0.0.1', 80)\n  print(fd)\n}\n"
	mod, _ := lowerSrcWithDiags(t, src)
	ll, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM failed: %v", err)
	}

	// setsockopt 必须被声明并真正调用。
	if !strings.Contains(ll, "declare i32 @setsockopt(i32, i32, i32, i8*, i32)") {
		t.Fatalf("net-dial 没有声明 setsockopt，connect 超时又会回到内核默认值")
	}
	// 只关心 netd.* 前缀的那一处调用，避免被别的 setsockopt（如 SO_REUSEADDR）误判。
	var hit string
	for _, line := range strings.Split(ll, "\n") {
		if strings.Contains(line, "call i32 @setsockopt(i32 %netd.sock") {
			hit = line
			break
		}
	}
	if hit == "" {
		t.Fatalf("net-dial 没有在 connect 之前调用 setsockopt，黑洞对端会一直挂到内核放弃")
	}

	switch targetGOOS() {
	case "darwin":
		if !strings.Contains(hit, "i32 6, i32 32,") {
			t.Fatalf("darwin 应该设 IPPROTO_TCP(6)/TCP_CONNECTIONTIMEOUT(32)，实际：%s", hit)
		}
	case "linux":
		if !strings.Contains(hit, "i32 6, i32 7,") {
			t.Fatalf("linux 应该设 IPPROTO_TCP(6)/TCP_SYNCNT(7)，实际：%s", hit)
		}
	}
}
