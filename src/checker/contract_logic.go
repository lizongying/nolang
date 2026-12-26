package checker

// contract_logic.go — 形式验证注解（#{in=...} / #{out=...}）的符号项与公式表示。
//
// 设计要点（与「静态证明」的可靠性直接相关）：
//
//   - 逻辑层只做**可靠过近似**：程序里的每个运算（+、-、*、len、索引…）都建模为
//     一个对参数确定的未解释函数（UF atom）。求解器不会假设溢出无关的环论
//     （a+b == b+a 之类的线性代数在 Nolang 的 option 算术下并不成立），
//     因此不会把不成立的等式「证明」出来。
//   - 求解器层面只在**整数比较约束**上做线性规划（Fourier–Motzkin over Q）+
//     同余闭包（congruence closure）。整数变量的数学语义与运行期一致（忽略
//     溢出，而语言级算术已降为不透明原子，故不会因此失声）。
//   - 公式构造是哈希 cons 的（节点按结构键 intern），故节点指针即逻辑等价；
//     比较与布尔连接词在构造期做规范化（De Morgan / 比较取反 / 常量折叠），
//     让 DNF 转换与同余闭包都保持简单。

import (
	"sort"
	"strconv"
	"strings"
)

type cSort uint8

const (
	csInt cSort = iota
	csBool
	csVal
)

type cKind uint8

const (
	ckInt cKind = iota // 整数常量
	ckBool             // 布尔常量
	ckAtom             // 原子项 / 未解释函数应用（name + args，带 sort）
	ckNot              // 逻辑非（规范化后只包布尔原子）
	ckAnd
	ckOr
	ckEq // 项相等（对称；int 比较会另由求解器线性化）
	ckNe // 项不等（仅用于非 int 排序；int 的 != 在构造期展开为 < 或 >）
	ckLe // a <= b（int）
	ckLt // a < b（int）
)

type cNode struct {
	kind cKind
	sort cSort
	name string
	ival int64
	bval bool
	args []int
}

type cPool struct {
	nodes   []cNode
	intern  map[string]int
	trueID  int
	falseID int
	zeroID  int

	// strLitLen 记录字符串字面量原子 → UTF-8 字节长度，用于 len 常量折叠。
	strLitLen map[int]int64

	// atomBounds 记录原子项的类型值域（例如 u32 → [0, 4294967295]），
	// 供求解器作为附加公理使用（长度函数也在此登记 [0, MaxInt64]）。
	atomBounds map[int][2]int64
}

func newCPool() *cPool {
	p := &cPool{
		intern:     make(map[string]int),
		strLitLen:  make(map[int]int64),
		atomBounds: make(map[int][2]int64),
	}
	p.trueID = p.mkBoolNode(true)
	p.falseID = p.mkBoolNode(false)
	p.zeroID = p.mkIntNode(0)
	return p
}

func (p *cPool) node(id int) *cNode { return &p.nodes[id] }

func (p *cPool) internNode(n cNode) int {
	var b strings.Builder
	switch n.kind {
	case ckInt:
		b.WriteString("i:")
		b.WriteString(strconv.FormatInt(n.ival, 10))
	case ckBool:
		b.WriteString("b:")
		if n.bval {
			b.WriteString("1")
		} else {
			b.WriteString("0")
		}
	case ckAtom:
		b.WriteString("a:")
		b.WriteString(strconv.Itoa(int(n.sort)))
		b.WriteString(":")
		b.WriteString(n.name)
		b.WriteString("(")
		for i, a := range n.args {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(strconv.Itoa(a))
		}
		b.WriteString(")")
	case ckNot:
		b.WriteString("not(")
		b.WriteString(strconv.Itoa(n.args[0]))
		b.WriteString(")")
	case ckAnd, ckOr:
		if n.kind == ckAnd {
			b.WriteString("and(")
		} else {
			b.WriteString("or(")
		}
		for i, a := range n.args {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(strconv.Itoa(a))
		}
		b.WriteString(")")
	case ckEq, ckNe:
		if n.kind == ckEq {
			b.WriteString("eq(")
		} else {
			b.WriteString("ne(")
		}
		for i, a := range n.args {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(strconv.Itoa(a))
		}
		b.WriteString(")")
	case ckLe, ckLt:
		if n.kind == ckLe {
			b.WriteString("le(")
		} else {
			b.WriteString("lt(")
		}
		for i, a := range n.args {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(strconv.Itoa(a))
		}
		b.WriteString(")")
	}
	key := b.String()
	if id, ok := p.intern[key]; ok {
		return id
	}
	id := len(p.nodes)
	p.nodes = append(p.nodes, n)
	p.intern[key] = id
	return id
}

func (p *cPool) mkIntNode(v int64) int {
	return p.internNode(cNode{kind: ckInt, sort: csInt, ival: v})
}

func (p *cPool) mkBoolNode(v bool) int {
	return p.internNode(cNode{kind: ckBool, sort: csBool, bval: v})
}

func (p *cPool) Int(v int64) int { return p.mkIntNode(v) }
func (p *cPool) Bool(v bool) int { return p.mkBoolNode(v) }

// Atom 构造原子项（未解释函数应用）。args 可为空（变量）。
func (p *cPool) Atom(name string, sort cSort, args ...int) int {
	cp := make([]int, len(args))
	copy(cp, args)
	return p.internNode(cNode{kind: ckAtom, sort: sort, name: name, args: cp})
}

// StrLiteral 返回字符串字面量对应的值原子（同内容同节点），并登记其字节长度。
func (p *cPool) StrLiteral(s string) int {
	name := "lit:" + strconv.Quote(s)
	id := p.Atom(name, csVal)
	p.strLitLen[id] = int64(len(s))
	return id
}

// SetBounds 登记原子项的值域（多次调用取交集）。min > max 时记为空域（调
// 用方通常会在构造期先自行检测，或留给求解器报 unsat）。
func (p *cPool) SetBounds(id int, min, max int64) {
	if b, ok := p.atomBounds[id]; ok {
		if min > b[0] {
			b[0] = min
		}
		if max < b[1] {
			b[1] = max
		}
		p.atomBounds[id] = b
		return
	}
	p.atomBounds[id] = [2]int64{min, max}
}

func (p *cPool) sortOf(id int) cSort {
	if id < 0 || id >= len(p.nodes) {
		return csVal
	}
	return p.nodes[id].sort
}

// Not 构造逻辑非，并把否定下推到比较与 De Morgan（返回的公式不含深层否定）。
func (p *cPool) Not(a int) int {
	n := p.node(a)
	switch n.kind {
	case ckBool:
		return p.mkBoolNode(!n.bval)
	case ckNot:
		return n.args[0]
	case ckAnd:
		args := make([]int, len(n.args))
		for i, x := range n.args {
			args[i] = p.Not(x)
		}
		return p.Or(args...)
	case ckOr:
		args := make([]int, len(n.args))
		for i, x := range n.args {
			args[i] = p.Not(x)
		}
		return p.And(args...)
	case ckEq:
		return p.Ne(n.args[0], n.args[1])
	case ckNe:
		return p.Eq(n.args[0], n.args[1])
	case ckLe:
		return p.Lt(n.args[1], n.args[0])
	case ckLt:
		return p.Le(n.args[1], n.args[0])
	default:
		return p.internNode(cNode{kind: ckNot, sort: csBool, args: []int{a}})
	}
}

func (p *cPool) And(ids ...int) int {
	var flat []int
	seen := make(map[int]bool)
	absorb := false
	var add func(id int)
	add = func(id int) {
		n := p.node(id)
		if n.kind == ckAnd {
			for _, a := range n.args {
				add(a)
			}
			return
		}
		if n.kind == ckBool {
			if !n.bval {
				absorb = true
			}
			return
		}
		if !seen[id] {
			seen[id] = true
			flat = append(flat, id)
		}
	}
	for _, id := range ids {
		add(id)
	}
	if absorb {
		return p.falseID
	}
	if len(flat) == 0 {
		return p.trueID
	}
	if len(flat) == 1 {
		return flat[0]
	}
	sort.Ints(flat)
	// x && !x → false（布尔原子的简单互补）
	for _, x := range flat {
		if p.node(x).kind == ckNot {
			a := p.node(x).args[0]
			if seen[a] {
				return p.falseID
			}
		}
	}
	return p.internNode(cNode{kind: ckAnd, sort: csBool, args: flat})
}

func (p *cPool) Or(ids ...int) int {
	var flat []int
	seen := make(map[int]bool)
	absorb := false
	var add func(id int)
	add = func(id int) {
		n := p.node(id)
		if n.kind == ckOr {
			for _, a := range n.args {
				add(a)
			}
			return
		}
		if n.kind == ckBool {
			if n.bval {
				absorb = true
			}
			return
		}
		if !seen[id] {
			seen[id] = true
			flat = append(flat, id)
		}
	}
	for _, id := range ids {
		add(id)
	}
	if absorb {
		return p.trueID
	}
	if len(flat) == 0 {
		return p.falseID
	}
	if len(flat) == 1 {
		return flat[0]
	}
	sort.Ints(flat)
	for _, x := range flat {
		if p.node(x).kind == ckNot {
			a := p.node(x).args[0]
			if seen[a] {
				return p.trueID
			}
		}
	}
	return p.internNode(cNode{kind: ckOr, sort: csBool, args: flat})
}

// Eq 构造项相等（仅对同 sort 的项调用）。布尔相等在符号层用 And/Or 展开，
// 不经过这里。
func (p *cPool) Eq(a, b int) int {
	if a == b {
		return p.trueID
	}
	na, nb := p.node(a), p.node(b)
	if na.kind == ckInt && nb.kind == ckInt {
		return p.mkBoolNode(na.ival == nb.ival)
	}
	if na.kind == ckBool && nb.kind == ckBool {
		return p.mkBoolNode(na.bval == nb.bval)
	}
	if a > b {
		a, b = b, a
	}
	return p.internNode(cNode{kind: ckEq, sort: csBool, args: []int{a, b}})
}

// Ne 构造项不等。整数排序的不等展开为 (a<b) || (b<a)，保证求解器只看到
// 比较与等式的正规形；其他排序保留为同余闭包的不等约束。
func (p *cPool) Ne(a, b int) int {
	if a == b {
		return p.falseID
	}
	na, nb := p.node(a), p.node(b)
	if p.sortOf(a) == csInt && p.sortOf(b) == csInt {
		if na.kind == ckInt && nb.kind == ckInt {
			return p.mkBoolNode(na.ival != nb.ival)
		}
		return p.Or(p.Lt(a, b), p.Lt(b, a))
	}
	if na.kind == ckBool && nb.kind == ckBool {
		return p.mkBoolNode(na.bval != nb.bval)
	}
	if a > b {
		a, b = b, a
	}
	return p.internNode(cNode{kind: ckNe, sort: csBool, args: []int{a, b}})
}

// Le 构造整数 a <= b。
func (p *cPool) Le(a, b int) int {
	if a == b {
		return p.trueID
	}
	na, nb := p.node(a), p.node(b)
	if na.kind == ckInt && nb.kind == ckInt {
		return p.mkBoolNode(na.ival <= nb.ival)
	}
	return p.internNode(cNode{kind: ckLe, sort: csBool, args: []int{a, b}})
}

// Lt 构造整数 a < b。
func (p *cPool) Lt(a, b int) int {
	if a == b {
		return p.falseID
	}
	na, nb := p.node(a), p.node(b)
	if na.kind == ckInt && nb.kind == ckInt {
		return p.mkBoolNode(na.ival < nb.ival)
	}
	return p.internNode(cNode{kind: ckLt, sort: csBool, args: []int{a, b}})
}
