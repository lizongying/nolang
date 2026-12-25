package hir_test

import "testing"

// `pr` 展开出的步骤带 FlagPrStep：AsyncGroupPlan 必须原样透传、不 flush 在飞的
// co/th handle，让 co/th 与 pr 的 fork 段重叠；组尾未标记的 wait-all 仍是最后
// 一道屏障，pending 的 co 句柄最终仍被 await。
func TestPrStepsDoNotBarrierCoSpawns(t *testing.T) {
	src := `work = (n i64) {
    print(n)
}
main = () {
    awy {
        co work(1)
        pr work(2)
        co work(3)
    }
}
`
	shape := normalizeShape(shapeOf(t, hirOf(t, src), "main"))
	var runs, awys []int
	for i, s := range shape {
		switch s {
		case "run":
			runs = append(runs, i)
		case "awy":
			awys = append(awys, i)
		}
	}
	if len(runs) != 2 {
		t.Fatalf("shape = %v, want 2 co spawns", shape)
	}
	for _, a := range awys {
		if a > runs[0] && a < runs[1] {
			t.Fatalf("pr steps flushed in-flight co between spawns: shape=%v", shape)
		}
	}
	tailAwaits := 0
	for _, a := range awys {
		if a > runs[1] {
			tailAwaits++
		}
	}
	if tailAwaits < 2 {
		t.Fatalf("group tail awaits = %d, want >= 2 (shape=%v)", tailAwaits, shape)
	}
}
