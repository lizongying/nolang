package build

// Actor codec / 派发生成（P1-d / P1-e）。
//
// 设计正典：docs/design/nolang-actor.md §5.3 与 §7.4。为编译单元里每个
// `#{actor}` 类型生成这些**源码级**函数：
//
//	actor-codec-encode-<T>            = (v T) (out []byte)                状态编码
//	actor-codec-decode-<T>            = (b str) (out T, ok bool)          状态解码
//	actor-codec-decode-<T>-<m>        = (b str) (a0 …, ok bool)           方法参数解码
//	actor-loop-<T>                    = (link fd, st T)                   worker 事件循环
//	actor-worker-main                 = () (handled bool)                 进程入口（守卫目标）
//
// 为什么生成源码而不是在 MIR 里内联序列化指令：
//
//  1. std 运行时（worker 引导、cast/call 的发送侧）要**直接调用**这些函数，
//     而 MIR 内联意味着 std 里得有一份「按类型号分派」的生成物，等于把
//     codegen 的复杂度翻倍。
//  2. 生成源码能被 `no fmt` / 调试器看见。序列化代码写错是「数据静默错位」，
//     这种 bug 必须有可读的产物才能查（`NOLANG_ACTOR_CODEC_DUMP=1` 直接打印）。
//  3. 不需要反射：字段布局在 AST 里就是确定的，拼字符串比在 MIR 里构造
//     指令图简单一个数量级。
//
// 线格式（与设计文档一致，全小端）：
//
//	i8/i16/i32/i64、u8/u16/u32/u64、byte、char  按各自宽度定长
//	bool                                       1 字节（0 / 1）
//	f64                                        8 字节 IEEE754 位模式（bitcast）
//	str                                        u32 字节长度 + 原始字节
//	struct                                     字段按声明顺序
//	enum                                       u32 变体号 + 该变体的载荷
//	[]T / [N]T / ?T                            见 §5.3
//
// 其余类型（f32、i128/u128、`actor[T]`）明确报错而不是静默按零值编 ——
// 静默降级的 codec 会让「跨进程传了一半的状态」看起来像成功。方法参数/结果
// 不可编码时同样报错，除非该方法标了 `#{local}`（声明「不是消息」，
// 见 methodIsLocal）。

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// actorWireNode 是一个线格式节点的**递归**描述。
//
// P1-d1 用扁平的 kind 字符串描述字段；一旦要支持复合型别（struct 里的
// struct、`[]T` 的元素、`?T` 的载荷），一个字段就不再「是」一种线格式，
// 而是「由」一种线格式构成 —— 且它的组成部分可能又是复合型别。扁平字符串
// 表达不了这个，所以改成树。
//
// 每个节点自带 decl（源码型别名）：线格式把 i64 与 u64 归成同一个 u64
// （位模式相同），但生成代码里的**声明**必须用原别名 —— `a0 u64` 传给
// `(by i64)` 参数是跨符号性的隐转，负值会变成巨大的正数。
//
// kind 取值：
//
//	"u8" "u16" "u32" "u64" "bool" "str"   标量
//	"f64"     8 字节 IEEE754 位模式（走 to-bits / from-bits 的 bitcast）
//	"struct"  字段按声明顺序；`#{local}` 字段跳过
//	"slice"   u32 len + 元素（`[]T`）
//	"array"   N 个元素、**无 len**（`[N]T`）
//	"option"  u8 tag（0=ok 1=nil 2=err）+ 载荷（`?T`）
//	"enum"    u32 变体号 + 该变体的载荷（tagged enum，含无载荷的裸 enum）
//	"actor"   u64 id + u32 gen + u32 node（`actor[T]`；pid/tmo 不进线格式）
type actorWireNode struct {
	kind     string             // 线格式种类
	decl     string             // 源码型别名（生成声明用）
	elem     *actorWireNode     // slice / array / option / actor 的元素
	fields   []actorWireField   // struct 的字段
	variants []actorWireVariant // enum 的变体（按声明顺序，下标即运行时 tag）
	n        int                // array 的 N
	name     string             // struct / enum 的类型名；actor 的**状态类型名** T
}

// actorWireField 是 struct 节点的一个字段。
type actorWireField struct {
	name string
	wire *actorWireNode
}

// actorWireVariant 是 enum 节点的一个变体。
//
// tag 取**声明顺序的下标**，不是 `TaggedEnumVariant.Index`：MIR 里
// `VariantInfo.Tag` 是在遍历变体时按 `len(Variants)` 顺序赋的
// （src/mir/hir2mir.go），所以两者一致；但线格式必须钉住"以谁为准"，
// 否则将来 Index 支持显式 `= 5` 时两端会静默错位。下标是唯一不会漂的来源。
type actorWireVariant struct {
	name   string           // 变体名（生成构造与匹配用）
	tag    int              // 运行时 tag
	fields []actorWireField // 载荷字段（无载荷为空）
}

// actorCodecField 是一个具名字段的编码规格：名字 + 递归线格式。
type actorCodecField struct {
	name string
	wire *actorWireNode
}

// kind 与 decl 是 actorWireNode 顶层字段的便捷读取器。
//
// 生成代码里 90% 的位置只关心「这个字段最外层是什么」，而递归下降需要
// 的是整棵树。保留两个单行访问器，让调用点读起来仍是 `p.kind` 的形状
// （改成 `p.wire.kind` 会让 6 处生成器全部变成噪音），同时保证只有一处
// 真相 —— 它们都是 actorWireNode 的字段，不存在「两份 kind 会漂」。
func (f actorCodecField) kind() string { return f.wire.kind }
func (f actorCodecField) decl() string { return f.wire.decl }

// actorCodecSpec 是一个 #{actor} 类型的生成规格。
type actorCodecSpec struct {
	name    string // 类型名（merged 里已带模块前缀）
	id      int    // 线协议类型号（1 起，按名字排序保证确定性）
	fields  []actorCodecField
	methods []actorMethodSpec
	// hasOnDown 表示该类型声明了 on-down（生命周期方法，不是消息）。
	// 事件循环据此决定「子链路断掉时要不要回调用户」——没有声明就不生成
	// 那次调用，避免为一个空方法占一个槽位。
	hasOnDown bool
}

// 生命周期方法名。它们**不是消息**：由运行时在对的时机直接调用（同进程、
// 不经线协议），所以既不进 mid 表，也不参与参数编解码（设计 §7.2 第 2 条）。
//
// 为什么必须在这里排除而不是让用户加 `#{local}`：`on-down` 的参数是
// `actor.exit-kind` —— 一个无载荷的 tagged enum。codec 对它的报错是
// 「plain enum ... 加 #{local} 或者改成 i64」，那条提示对生命周期方法完全是
// 误导（用户加 `#{local}` 会让 on-down 永远不被调用，且没有任何报错）。
// 名字本身就是判据：`init` / `on-stop` / `on-down` 是运行时契约的一部分，
// 不由用户声明「我是不是消息」。
var actorLifecycleMethods = map[string]bool{
	"init":    true,
	"on-stop": true,
	"on-down": true,
}

// actorOnDownParams 是 on-down 的参数型别拼写（设计 §2.1）。
//
// 只校验个数与拼写，不做深度型别推导：`actor.exit-kind` 在 merged 里可能带
// 模块前缀，写死一个精确串会在 std 改名时误报。个数错是最常见的错法
// （少写 code、把 kind 写在最后），拼写错交给 checker 报。
var actorOnDownParamCount = 3

// actorMethodSpec 是一个可派发的方法（= 一条消息）。
//
// mid 与 type-id 同一套确定性规则：**按方法名排序后从 1 编号**。用源码顺序
// 会在「方法挪了个位置」时悄悄改号，而号变了意味着父子两端对同一条消息的
// 理解不同 —— 这种错位不会有任何编译期或运行期报错，只会表现为「状态莫名
// 变成别的值」，是最难查的一类 bug。
type actorMethodSpec struct {
	name    string // 方法名（不含类型前缀）
	id      int    // mid（1 起）
	params  []actorCodecField
	results []actorCodecField
}

// actorFieldWireKind 把字段型别名规范化为线格式种类；不支持的返回 ""。
//
// 只认设计文档 §5.3 表里的定长整数族 + str。别名归一到这里是为了让
// 生成端只处理 5 种宽度（1/2/4/8 字节 + str），而不是逐个型别分支。
func actorFieldWireKind(t parser.Type) string {
	nt, ok := t.(*parser.NamedType)
	if !ok {
		return ""
	}
	switch nt.Value {
	case "i8", "u8", "byte":
		return "u8"
	case "bool":
		return "bool"
	case "i16", "u16":
		return "u16"
	case "i32", "u32", "char":
		return "u32"
	case "i64", "u64":
		return "u64"
	case "f64":
		// 位模式编码（8 字节），不是数值编码：NaN / -0.0 / 次正规数必须
		// 原样过去。`f64.to-bits` 是 std 里的 bitcast，见 emitActorWireEncode。
		return "f64"
	case "str":
		return "str"
	}
	return ""
}

// actorWireKindWidth 返回定长种类占几个字节；str 返回 0（变长）。
func actorWireKindWidth(kind string) int {
	switch kind {
	case "u8", "bool":
		return 1
	case "u16":
		return 2
	case "u32":
		return 4
	case "u64", "f64":
		return 8
	}
	return 0
}

// actorTypeIndex 是编译单元里的 struct / tagged-enum 定义索引。
//
// 为什么需要它：`buildActorWireNode` 拿到的是一个 `NamedType`，要判断它是
// 「内建标量」「用户 struct」还是「tagged enum」，只能靠查表。名字可能带
// 模块前缀（merged 之后），所以用全名索引，查询时先全等再后缀兜一层。
//
// 两种定义放一个结构里而不是两个平行参数：递归展开的每一层都要同时能查到
// 它们（`[]point` 与 `[]color` 走同一条路径），拆成两个参数只是把同一个
// 东西传两遍。
type actorTypeIndex struct {
	structs    map[string]*parser.StructDefinition
	enums      map[string]*parser.TaggedEnumDefinition
	plainEnums map[string]*parser.EnumDefinition
}

// actorTypeIndexOf 收集编译单元里的 struct / tagged-enum / 普通 enum 定义。
//
// 普通 enum（`color { red, green, blue }`，全是裸变体）单独记一份，**不是**
// 为了支持它，而是为了在用户拿它当字段型别时给出准确的报错：它是 i64 判别值，
// 与整数之间没有转换（见 buildActorWireNode 的对应分支）。
func actorTypeIndexOf(prog *parser.Program) *actorTypeIndex {
	idx := &actorTypeIndex{
		structs:    map[string]*parser.StructDefinition{},
		enums:      map[string]*parser.TaggedEnumDefinition{},
		plainEnums: map[string]*parser.EnumDefinition{},
	}
	if prog == nil {
		return idx
	}
	for _, st := range prog.Statements {
		switch d := st.(type) {
		case *parser.StructDefinition:
			if d != nil && d.Name != "" {
				if _, dup := idx.structs[d.Name]; !dup {
					idx.structs[d.Name] = d
				}
			}
		case *parser.TaggedEnumDefinition:
			if d != nil && d.Name != "" {
				if _, dup := idx.enums[d.Name]; !dup {
					idx.enums[d.Name] = d
				}
			}
		case *parser.EnumDefinition:
			if d != nil && d.Name != "" {
				if _, dup := idx.plainEnums[d.Name]; !dup {
					idx.plainEnums[d.Name] = d
				}
			}
		}
	}
	return idx
}

// structOf 按拼写找 struct 定义，允许模块前缀差异。
func (idx *actorTypeIndex) structOf(name string) *parser.StructDefinition {
	if sd, ok := idx.structs[name]; ok {
		return sd
	}
	// merged 之后同一条定义只出现一次，但名字可能带前缀；后缀匹配兜底。
	var best *parser.StructDefinition
	for k, sd := range idx.structs {
		if strings.HasSuffix(k, "."+name) {
			if best == nil || len(k) < len(best.Name) {
				best = sd
			}
		}
	}
	return best
}

// enumOf 按拼写找 tagged enum 定义（后缀匹配规则同 structOf）。
func (idx *actorTypeIndex) enumOf(name string) *parser.TaggedEnumDefinition {
	if ed, ok := idx.enums[name]; ok {
		return ed
	}
	var best *parser.TaggedEnumDefinition
	for k, ed := range idx.enums {
		if strings.HasSuffix(k, "."+name) {
			if best == nil || len(k) < len(best.Name) {
				best = ed
			}
		}
	}
	return best
}

// plainEnumOf 按拼写找普通 enum 定义（`color { red, green, blue }`）。
func (idx *actorTypeIndex) plainEnumOf(name string) *parser.EnumDefinition {
	if ed, ok := idx.plainEnums[name]; ok {
		return ed
	}
	var best *parser.EnumDefinition
	for k, ed := range idx.plainEnums {
		if strings.HasSuffix(k, "."+name) {
			if best == nil || len(k) < len(best.Name) {
				best = ed
			}
		}
	}
	return best
}

// buildActorWireNode 把一个 parser 型别递归翻译成线格式节点。
//
// stack 是「正在展开的类型名」栈，用于环检测：`node { next ?node }` 这类递归
// 状态在线格式里会展开成无限长的字节流，必须在编译期挡住 —— 报错比生成一个
// 「编译期挂死」的递归展开好得多。要表达递归结构，用 `?actor[T]` 把递归的
// 部分放到另一个进程里（那才是 Actor 模型的用法）。
//
// struct 与 enum 共用一个栈，但键带 `struct:` / `enum:` 前缀：同名 struct 与
// enum 在源码里不冲突，共用一个裸名字栈会把它们误判成互相递归。
func buildActorWireNode(t parser.Type, idx *actorTypeIndex, stack []string) (*actorWireNode, error) {
	if t == nil {
		return nil, fmt.Errorf("nil type")
	}
	decl := typeDisplayName(t)
	switch tt := t.(type) {
	case *parser.NamedType:
		if k := actorFieldWireKind(t); k != "" {
			return &actorWireNode{kind: k, decl: decl}, nil
		}
		if sd := idx.structOf(tt.Value); sd != nil {
			key := "struct:" + sd.Name
			if actorWireInStack(stack, key) {
				return nil, fmt.Errorf("type %s is recursive (%s → %s); actor state must be finite — "+
					"put the recursive part behind `?actor[T]` instead of a direct field", decl, sd.Name, sd.Name)
			}
			node := &actorWireNode{kind: "struct", decl: decl, name: sd.Name}
			inner := append(append([]string{}, stack...), key)
			for _, f := range sd.Fields {
				if f == nil || f.Name == "" {
					continue
				}
				// `#{local}`：进程本地资源（fd、连接、缓存），不参与传输。
				// 设计文档 §5.3：子进程里零初始化，必须由 init 自己建立。
				if fieldIsLocal(f) {
					continue
				}
				sub, err := buildActorWireNode(f.Type, idx, inner)
				if err != nil {
					return nil, fmt.Errorf("struct %s field %s: %w", sd.Name, f.Name, err)
				}
				node.fields = append(node.fields, actorWireField{name: f.Name, wire: sub})
			}
			return node, nil
		}
		if ed := idx.enumOf(tt.Value); ed != nil {
			return buildActorWireEnumNode(ed, decl, idx, stack)
		}
		if pd := idx.plainEnumOf(tt.Value); pd != nil {
			// 普通 enum（全是裸变体）在 MIR 里就是 i64 判别值，不是 struct 值
			// （见 hir2mir 的 collectLocalEnumVariants 注释）。它与整数之间
			// **没有转换**：`n i64 = c` 与 `c color = <运行期整数>` 都不成立
			// （实测），所以编码侧读不出判别值、解码侧也造不回变体。
			//
			// 这与 `actor[T]` 卡在 `fd` 是同一类问题：缺的是语言层的显式
			// 转换，不该在 codec 里打补丁。给两条可走的路，而不是"不支持"。
			return nil, fmt.Errorf("%s: plain enum %s is an i64 discriminant with no conversion "+
				"to/from integers, so its tag can neither be read out nor rebuilt from bytes; "+
				"give the enum at least one payload variant to make it a tagged enum (a real value), "+
				"or keep the field as i64 and map it in the methods", decl, pd.Name)
		}
		return nil, fmt.Errorf("type %s is not a wire-serializable scalar and has no struct/enum definition in this compilation unit", decl)

	case *parser.SliceType:
		sub, err := buildActorWireNode(tt.Elem, idx, stack)
		if err != nil {
			return nil, fmt.Errorf("%s element: %w", decl, err)
		}
		return &actorWireNode{kind: "slice", decl: decl, elem: sub}, nil

	case *parser.ArrayType:
		// 定长数组的长度必须是字面量：线格式没有地方放「这个数组多长」，
		// 编解码两端只能靠同一个编译期常量对齐。`[N]T` 的 N 是标识符
		// （常量名）时无法在这里求值 —— 那是常量折叠的职责，不在 codec。
		il, ok := tt.Size.(*parser.IntegerLiteral)
		if !ok || il == nil {
			return nil, fmt.Errorf("%s: fixed array size must be an integer literal (the wire format carries no length for `[N]T`)", decl)
		}
		if il.Value <= 0 {
			return nil, fmt.Errorf("%s: fixed array size must be positive, got %d", decl, il.Value)
		}
		sub, err := buildActorWireNode(tt.Elem, idx, stack)
		if err != nil {
			return nil, fmt.Errorf("%s element: %w", decl, err)
		}
		return &actorWireNode{kind: "array", decl: decl, elem: sub, n: int(il.Value)}, nil

	case *parser.NullableType:
		// `?T`：u8 tag + 载荷。tag 0=ok 1=nil 2=err。
		sub, err := buildActorWireNode(tt.Type, idx, stack)
		if err != nil {
			return nil, fmt.Errorf("%s payload: %w", decl, err)
		}
		return &actorWireNode{kind: "option", decl: decl, elem: sub}, nil

	case *parser.ActorType:
		// `actor[T]` 的线格式：u64 id + u32 gen + u32 node（设计 §5.3）。
		//
		// pid 与 tmo 刻意**不进线格式**：
		//   - pid 是「谁 fork 谁回收」的本地记账，跨进程传过去对端也用不了
		//     （对端不是这个 pid 的父进程，waitpid 拿不到它）；
		//   - tmo 是 spawn 时的本地策略，接收方拿到句柄后按自己的策略调用
		//     更合理；跨进程沿用它会让「对端逾时」变成远端写死的行为。
		// 收件方解出来的句柄 pid = 0、tmo = 0，正好等于「不是本进程 fork 的」
		// 与「不限」，两条语义都与设计文档一致（§2.4）。
		//
		// 这条路径能通，靠的是 P2 把 `id` 从 `fd` 改成 `u64`：`fd` 是封闭
		// newtype，与整数之间没有隐式赋值，读不出也写不进（P1 因此只能让
		// 句柄留在本进程）。
		elem := typeDisplayName(tt.Elem)
		if elem == "" {
			return nil, fmt.Errorf("%s: cannot determine the state type of the actor handle", decl)
		}
		return &actorWireNode{kind: "actor", decl: decl, name: elem}, nil
	}
	return nil, fmt.Errorf("type %s is not wire-serializable yet (supported: integers, bool, f64, str, struct, enum, []T, [N]T, ?T)", decl)
}

// actorWireInStack 判断某个类型键是否已在展开栈上（环检测）。
func actorWireInStack(stack []string, key string) bool {
	for _, s := range stack {
		if s == key {
			return true
		}
	}
	return false
}

// buildActorWireEnumNode 把一个 tagged enum 定义翻译成 enum 节点。
//
// 线格式：`u32 变体号` + 该变体的载荷字段（按声明顺序）。
//
// 为什么变体号用 u32 而不是 u8：变体数上限是 2^32，实际远小于 255，但 u32
// 与「方法 mid」「类型 id」同一套宽度约定，读代码时不用记"这个字段为什么窄
// 一号"。4 字节的代价在单帧 64 MiB 的预算里可以忽略。
//
// 载荷的三种声明形态都要处理：
//
//	name                unit 变体，无载荷
//	name t              旧式单载荷，Fields 为空、Type 非空，字段名 = 变体名
//	name(v t, w u)      新式具名载荷，Fields 非空
func buildActorWireEnumNode(ed *parser.TaggedEnumDefinition, decl string, idx *actorTypeIndex, stack []string) (*actorWireNode, error) {
	if ed.Builtin {
		// `option` / `err` 这类内建 tagged enum 的布局由 runtime 决定，源码侧
		// 没有可构造的变体（`?T` 走 NullableType 分支，不经过这里）。
		return nil, fmt.Errorf("%s: builtin enum %s has no source-level layout and cannot be encoded", decl, ed.Name)
	}
	key := "enum:" + ed.Name
	if actorWireInStack(stack, key) {
		return nil, fmt.Errorf("type %s is recursive (%s → %s); actor state must be finite — "+
			"put the recursive part behind `?actor[T]` instead of a payload", decl, ed.Name, ed.Name)
	}
	node := &actorWireNode{kind: "enum", decl: decl, name: ed.Name}
	inner := append(append([]string{}, stack...), key)
	for pos, v := range ed.Variants {
		if v == nil || v.Name == "" {
			continue
		}
		wv := actorWireVariant{name: v.Name, tag: pos}
		if len(v.Fields) > 0 {
			for i, f := range v.Fields {
				if f == nil {
					continue
				}
				if f.Type == nil {
					// `next(tree)` —— 括号里只写了**型别**、没写字段名 —— 会被
					// parser 记成一个 `Name = "tree"`、`Type = nil` 的字段
					// （decl.go 的变体解析：先吃 IDENT 当字段名，再试型别，
					// 型别解析认不得 `)` 就留空）。如果这里 `continue`，载荷
					// 会**静默消失**：声明了 `next(tree)` 的变体编出来跟单元变体
					// 一模一样，跨进程后载荷凭空丢掉，且没有任何报错。
					//
					// 这种写法在 MIR 侧也走不通（实测报 `[missing-drop]`），
					// 所以直接报错并给出正确写法，不给"半个变体"。
					return nil, fmt.Errorf("enum %s variant %s: payload field %d has no type — "+
						"a field name is required inside the parentheses (`%s(name %s)`); "+
						"a bare type (`%s(%s)`) is not a valid payload",
						ed.Name, v.Name, i, v.Name, f.Name, v.Name, f.Name)
				}
				name := f.Name
				if name == "" && i < len(v.FieldNames) {
					name = v.FieldNames[i]
				}
				if name == "" {
					return nil, fmt.Errorf("enum %s variant %s: payload field %d has no name", ed.Name, v.Name, i)
				}
				sub, err := buildActorWireNode(f.Type, idx, inner)
				if err != nil {
					return nil, fmt.Errorf("enum %s variant %s field %s: %w", ed.Name, v.Name, name, err)
				}
				wv.fields = append(wv.fields, actorWireField{name: name, wire: sub})
			}
		} else if v.Type != nil {
			name := v.Name
			if len(v.FieldNames) > 0 && v.FieldNames[0] != "" {
				name = v.FieldNames[0]
			}
			sub, err := buildActorWireNode(v.Type, idx, inner)
			if err != nil {
				return nil, fmt.Errorf("enum %s variant %s payload: %w", ed.Name, v.Name, err)
			}
			wv.fields = append(wv.fields, actorWireField{name: name, wire: sub})
		}
		node.variants = append(node.variants, wv)
	}
	if len(node.variants) == 0 {
		return nil, fmt.Errorf("enum %s has no variants", ed.Name)
	}
	return node, nil
}

// collectActorCodecSpecs 收集编译单元里所有 #{actor} 类型的编码规格。
//
// 遇到不支持的字段型别直接返回错误：这是编译期能给出的最清晰时机，等到
// 运行期才发现「状态传丢了」是最坏的情况。
func collectActorCodecSpecs(prog *parser.Program) ([]actorCodecSpec, error) {
	if prog == nil {
		return nil, nil
	}
	idx := actorTypeIndexOf(prog)
	var out []actorCodecSpec
	for _, st := range prog.Statements {
		sd, ok := st.(*parser.StructDefinition)
		if !ok {
			continue
		}
		isActor := false
		for _, a := range sd.GetAnnotations() {
			if a != nil && a.Key == "actor" {
				isActor = true
				break
			}
		}
		if !isActor {
			continue
		}
		spec := actorCodecSpec{name: sd.Name}
		for _, f := range sd.Fields {
			// `#{local}`：进程本地资源（fd、连接、缓存），不参与传输。
			// 设计文档 §5.3：子进程里零初始化，必须由 init 自己建立。
			if fieldIsLocal(f) {
				continue
			}
			wire, err := buildActorWireNode(f.Type, idx, []string{"struct:" + sd.Name})
			if err != nil {
				return nil, fmt.Errorf("actor type %q: field %q: %w", sd.Name, f.Name, err)
			}
			spec.fields = append(spec.fields, actorCodecField{name: f.Name, wire: wire})
		}
		methods, err := collectActorMethods(prog, sd.Name, idx)
		if err != nil {
			return nil, err
		}
		spec.methods = methods
		hasOnDown, lerr := collectActorLifecycle(prog, sd.Name)
		if lerr != nil {
			return nil, lerr
		}
		spec.hasOnDown = hasOnDown
		out = append(out, spec)
	}
	// 类型号必须跨进程、跨编译单元稳定：按名字排序后从 1 编号。
	// 用源码出现顺序会在「同一个类型在文件里挪了个位置」时悄悄改号，
	// 而号变了意味着父进程 spawn 出去的 type-id 与子进程的派发表对不上。
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	for i := range out {
		out[i].id = i + 1
	}
	return out, nil
}

// fieldIsLocal 判断字段是否带 `#{local}` 注解（不参与序列化）。
func fieldIsLocal(f *parser.StructField) bool {
	for _, a := range f.GetAnnotations() {
		if a != nil && a.Key == "local" {
			return true
		}
	}
	return false
}

// collectActorMethods 收集某个 actor 类型上**可作为消息派发**的方法。
//
// 判据是 `FunctionDefinition.IsMethodDef` + 接收者名匹配（方法全名是
// `<接收者>.<方法>`；merged 后接收者可能带模块前缀，故用「等于或后缀」匹配）。
//
// 排除项（都不是消息）：
//   - 生成物自己（`actor-` 前缀）：`actor-loop-<T>` 之类的名字虽然也挂在类型上
//     的可能性不大，但一旦挂上就会自递归，必须挡住。
//   - 静态方法（无接收者的 `T.m`？）—— 本语言的方法一律带隐式接收者，
//     没有静态方法这一层，故不额外判断。
//
// 参数 / 结果型别必须是 codec 支持的线格式：P1-e 只派发「参数可编码」的方法。
// 不支持时**编译期报错**，而不是生成一个运行期静默零值调用的派发表。
func collectActorMethods(prog *parser.Program, typeName string, idx *actorTypeIndex) ([]actorMethodSpec, error) {
	var out []actorMethodSpec
	for _, st := range prog.Statements {
		fd, ok := st.(*parser.FunctionDefinition)
		if !ok || !fd.IsMethodDef {
			continue
		}
		owner, method := splitMethodName(fd.Name)
		if method == "" || !receiverMatches(owner, typeName) {
			continue
		}
		if strings.HasPrefix(method, "actor-") {
			continue
		}
		// 生命周期方法（init / on-stop / on-down）不是消息：见
		// actorLifecycleMethods 的注释。把它们当消息会得到一条误导性的
		// codec 报错（enum 参数不可序列化），而且 mid 表会多出三个
		// 永远不会被帧命中的号。
		if actorLifecycleMethods[method] {
			continue
		}
		// `#{local}`：这个方法只是本地方法（单元测试、内部辅助），不当消息派发。
		// 没有这个注解又不可编码时，下面直接报错 —— 不静默跳过，否则用户
		// cast 一条永远不会被处理的消消，只会看到「状态没变」。
		if methodIsLocal(fd) {
			continue
		}
		spec := actorMethodSpec{name: method}
		for _, p := range fd.Parameters {
			if p == nil {
				continue
			}
			wire, err := buildActorWireNode(p.Type, idx, nil)
			if err != nil {
				return nil, fmt.Errorf(
					"actor type %q: method %q: parameter %q: %w; "+
						"add `#{local}` above the method to declare it is not a message",
					typeName, method, p.Name, err)
			}
			spec.params = append(spec.params, actorCodecField{name: p.Name, wire: wire})
		}
		for _, r := range parser.DeclaredResults(fd) {
			if r == nil {
				continue
			}
			wire, err := buildActorWireNode(r.Type, idx, nil)
			if err != nil {
				return nil, fmt.Errorf(
					"actor type %q: method %q: result %q: %w; "+
						"add `#{local}` above the method to declare it is not a message",
					typeName, method, r.Name, err)
			}
			spec.results = append(spec.results, actorCodecField{name: r.Name, wire: wire})
		}
		out = append(out, spec)
	}
	// mid 与 type-id 同规则：按方法名排序后从 1 编号（见 actorMethodSpec）。
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	for i := range out {
		out[i].id = i + 1
	}
	return out, nil
}

// collectActorLifecycle 找出某个 actor 类型声明了哪些生命周期方法。
//
// 现在只关心 on-down（它是事件循环要回调的唯一一个）。校验放在这里而不是
// checker：报错信息需要「哪个类型的哪个方法、期望几个参数」，而这一层正好
// 有类型名与方法定义；checker 的 actor 支持只到句柄型别（见 checker/actor.go）。
//
// 只校验参数**个数**，不校验型别拼写：`actor.exit-kind` 在 merged 里带模块
// 前缀，写死精确串会在 std 改名时误报；而个数错（漏 code、把 kind 写到末尾）
// 是最常见的错法，且错了以后生成代码会编译失败在一句看不懂的位置上。
func collectActorLifecycle(prog *parser.Program, typeName string) (hasOnDown bool, err error) {
	for _, st := range prog.Statements {
		fd, ok := st.(*parser.FunctionDefinition)
		if !ok || !fd.IsMethodDef {
			continue
		}
		owner, method := splitMethodName(fd.Name)
		if method != "on-down" || !receiverMatches(owner, typeName) {
			continue
		}
		n := 0
		for _, p := range fd.Parameters {
			if p != nil {
				n++
			}
		}
		if n != actorOnDownParamCount {
			return false, fmt.Errorf(
				"actor type %q: on-down takes %d parameters `(id u64, kind actor.exit-kind, code i64)`, got %d; "+
					"lifecycle methods are called by the runtime, not dispatched as messages",
				typeName, actorOnDownParamCount, n)
		}
		hasOnDown = true
	}
	return hasOnDown, nil
}

// methodIsLocal 判断方法是否带 `#{local}` 注解（声明「不是消息」）。
//
// 为什么要这个注解：`?actor[T]` 句柄、`[]T` 切片这些型别 P1-e 的线格式还不支持，
// 但它们是**合法的本地方法参数**（tests/actor-unit.no 就用 `?actor[counter]`
// 参数做本地单元测试，不起进程）。所以「不可编码」不能一律当错误，也不能
// 一律静默跳过 —— 用注解把意图写明：标了 `#{local}` 才是「只在本进程调用」。
func methodIsLocal(fd *parser.FunctionDefinition) bool {
	for _, a := range fd.GetAnnotations() {
		if a != nil && a.Key == "local" {
			return true
		}
	}
	return false
}

// splitMethodName 把 `owner.method` 拆成两段（按最后一个点）。
func splitMethodName(full string) (owner, method string) {
	i := strings.LastIndexByte(full, '.')
	if i <= 0 || i == len(full)-1 {
		return full, ""
	}
	return full[:i], full[i+1:]
}

// receiverMatches 判断方法全名里的接收者是否就是这个类型。
//
// merged 程序里 std 类型会带模块前缀（`vec.vec.push` 的接收者是 `vec.vec`），
// 而 StructDefinition.Name 走的是同一套前缀，所以先比全等；用户类型在单文件
// 编译时是裸名，这里再用后缀兜一层，避免把 `mycounter` 误认成 `counter`。
func receiverMatches(owner, typeName string) bool {
	if owner == typeName {
		return true
	}
	return strings.HasSuffix(owner, "."+typeName)
}

// typeDisplayName 返回一个型别的源码拼写。
//
// 两个用途，都不能用 Go 的型别名（`*parser.NullableType` 这种）：
//   - 错误信息里要让人看见 `?actor[counter]` 而不是 `*parser.NullableType`；
//   - 生成代码里的**型别声明**直接用这个串（`a0 ?i64` / `r1 []str`），
//     拼错就是 "unknown type"。
//
// 所有 Type 实现都有 String()，且 NamedType.String() 就是 Value —— 与旧逻辑
// 对扁平标量的行为逐字一致。
func typeDisplayName(t parser.Type) string {
	if t == nil {
		return "<nil>"
	}
	return t.String()
}

// actorCodecFuncName 是生成的函数名。
//
// 🔴 不能用设计文檔裡寫的 `__wire-encode-<T>`：`__` 開頭在 **lexer** 層就是
// ILLEGAL（見 lexer/underscore_test.go 的 double-underscore-rejected）——
// `__` 只保留給編譯器在 HIR/MIR 層注入的內部符號，那些不經過 lexer。生成物
// 是**原始碼**，必須是合法識別符。
//
// 用 `actor-codec-` 前綴而不是 `wire-`：`wire` 太通用，容易撞上使用者自己
// 定義的輔助函式；`actor-codec` 明確表達「編譯器為 Actor 生成的編解碼」。
func actorCodecFuncName(kind, typeName string) string {
	return "actor-codec-" + kind + "-" + actorTypeNameOf(typeName)
}

// actorTypeNameOf 把类型拼写规范成可以用在**生成函数名**里的形式。
//
// merged 里 std 类型带模块前缀（`vec.vec`、`actor-wire.frame`）。而
// `a.b = (...)` 在源码里是**方法定义**（b 是 a 的方法），不是自由函数 ——
// 所以把带点的类型名直接拼进生成名，`actor-codec-encode-mod.counter = ...`
// 会被解析成「`counter` 是 `actor-codec-encode-mod` 的方法」，接收者凭空
// 多一个，调用点对不上。把点换成短横线即消掉这个歧义。
func actorTypeNameOf(name string) string {
	return strings.ReplaceAll(name, ".", "-")
}

// actorLoopFuncName 是 worker 事件循环的生成名（与 actorCodecFuncName 同源，
// 只是不带 kind 段）。
func actorLoopFuncName(typeName string) string {
	return "actor-loop-" + actorTypeNameOf(typeName)
}

// buildActorCodecSource 生成一个类型的 encode/decode 源码。
func buildActorCodecSource(spec actorCodecSpec) string {
	var b strings.Builder

	// ── encode ──
	enc := actorCodecFuncName("encode", spec.name)
	fmt.Fprintf(&b, "; %s: %s 的线编码（编译器生成，勿手写）\n", enc, spec.name)
	fmt.Fprintf(&b, "; v: 要编码的状态\n")
	fmt.Fprintf(&b, "; out: 载荷字节\n")
	fmt.Fprintf(&b, "; [%s](#%s)\n", enc, enc)
	fmt.Fprintf(&b, "%s = (v %s) (out []byte) {\n", enc, spec.name)
	etmp := &actorWireTmp{}
	wv := beginWriter(&b, etmp)
	for _, f := range spec.fields {
		emitActorWireEncode(&b, f.wire, "v."+f.name, "    ", etmp)
	}
	fmt.Fprintf(&b, "    out = %s.buf\n", wv)
	fmt.Fprintf(&b, "}\n\n")

	// ── decode ──
	dec := actorCodecFuncName("decode", spec.name)
	fmt.Fprintf(&b, "; %s: %s 的线解码（编译器生成，勿手写）\n", dec, spec.name)
	fmt.Fprintf(&b, "; b: 载荷（字节流，按字节偏移读）\n")
	fmt.Fprintf(&b, "; out: 解出的状态（失败为零值）\n")
	fmt.Fprintf(&b, "; ok: 是否完整解出（截断一律 false）\n")
	fmt.Fprintf(&b, "; [%s](#%s)\n", dec, dec)
	fmt.Fprintf(&b, "%s = (b str) (out %s, ok bool) {\n", dec, spec.name)
	fmt.Fprintf(&b, "    out = %s{}\n", spec.name)
	fmt.Fprintf(&b, "    ok = false\n")
	fmt.Fprintf(&b, "    raw = b.bytes()\n")
	fmt.Fprintf(&b, "    n = raw.len()\n")
	// v 是「解到一半」的局部副本：直接往结果参数 out 的字段上写会让
	// 每条字段赋值都变成对出参的修改，出参可写性规则与 arm 作用域都会
	// 牵扯进来；副本到最后一并赋出去，只有一处写结果。
	fmt.Fprintf(&b, "    v = %s{}\n", spec.name)
	fmt.Fprintf(&b, "    off = 0\n")

	tmp := &actorWireTmp{}
	for _, f := range spec.fields {
		emitActorWireDecode(&b, f.wire, "v."+f.name, "    ", tmp)
	}
	fmt.Fprintf(&b, "    out = v\n")
	fmt.Fprintf(&b, "    ok = true\n")
	fmt.Fprintf(&b, "}\n")
	return b.String()
}

// ── 线格式的递归编解码生成 ──
//
// 这两个函数是**唯一**把线格式变成源码的地方：状态、方法参数、方法结果、
// 发送侧实参、发送侧回执，五条路径全部经过它们。递归下降而不是运行期分派
// 的理由与「生成源码而不是内联 MIR 指令」同源（见文件头）：AST 已经知道
// 布局，展开出来的就是手写序列化会写的那几行，且能被 `no fmt` 看见。

// actorWireTmp 生成递归展开时用的唯一临时变量名。
//
// 为什么需要：`[]T` 的每个元素、`?T` 的载荷、嵌套 struct 的中间值都要先落到
// 一个局部再赋值给目标。手写时人会给 `tmp1`/`elem` 这种名字，生成器必须
// 保证同一函数里不重名 —— 计数器是唯一不会错的办法。
//
// writer 是编码侧 writer 变量的**生成名**。它不能直接叫 `w`：
// enum 的匹配臂会绑定载荷字段名（`rect(w, h) -> …`），而实测确认臂内绑定
// **遮蔽**外层同名变量 —— 于是臂内的 `w.u32(0)` 就变成"在 f64 载荷上调
// u32"，编译失败。`w` 恰好是 `rect(w f64, h f64)` 这种最常见写法的字段名，
// 所以这不是理论风险。带数字后缀的生成名（`wc1`）用户不会写，遮蔽不了。
type actorWireTmp struct {
	n      int
	writer string
}

func (t *actorWireTmp) next(prefix string) string {
	t.n++
	return fmt.Sprintf("%s%d", prefix, t.n)
}

// w 返回编码侧 writer 变量名（未显式设置时为 `w`）。
func (t *actorWireTmp) w() string {
	if t.writer == "" {
		return "w"
	}
	return t.writer
}

// beginWriter 生成编码函数的 writer 声明，并把生成名登记到 t 上。
//
// 三处编码函数（状态、回执、实参）共用这一条路径，就是为了让 writer 的名字
// **只有一处来源**：任何一个模板里写死 `w.` 都会在 enum 载荷遮蔽时炸掉，
// 而那种炸法只会在用户的结构体字段恰好叫 `w` 时出现，很难在自测里撞到。
func beginWriter(b *strings.Builder, t *actorWireTmp) string {
	wv := t.next("wc")
	t.writer = wv
	fmt.Fprintf(b, "    %s = actor-wire.writer{}\n", wv)
	return wv
}

// emitActorWireEncode 生成「把 src 处的值编码进 writer w」的语句。
//
// src 是一个可读**表达式路径**：字段路径（`v.a.b`）、局部变量（`a0`）、
// 循环里的 `it`。它必须已经存在且型别匹配节点 —— 这个函数不声明任何东西，
// 只产出写入语句。
func emitActorWireEncode(b *strings.Builder, w *actorWireNode, src, ind string, t *actorWireTmp) {
	wv := t.w()
	switch w.kind {
	case "u8", "u16", "u32", "u64":
		fmt.Fprintf(b, "%s%s.%s(%s)\n", ind, wv, w.kind, src)
	case "f64":
		// bitcast 而不是数值转换：线格式要的是 IEEE754 的 64 位模式，`to-bits`
		// 是 `u64.from-bits` 的逆运算，两端都在 std（src/std/number.no）。
		fmt.Fprintf(b, "%s%s.u64(%s.to-bits())\n", ind, wv, src)
	case "bool":
		// bool 没有到整数的隐式转换：显式 0/1 两个 store 比在 std 里加一个
		// bool→i64 的辅助函数更容易看懂。
		fmt.Fprintf(b, "%s%s -> %s.u8(1)\n", ind, src, wv)
		fmt.Fprintf(b, "%s! %s -> %s.u8(0)\n", ind, src, wv)
	case "str":
		fmt.Fprintf(b, "%s%s.wire-str(%s)\n", ind, wv, src)
	case "struct":
		for _, f := range w.fields {
			emitActorWireEncode(b, f.wire, src+"."+f.name, ind, t)
		}
	case "slice":
		// 长度先落局部：`src.len()` 在循环里会被反复求值，而元素访问也
		// 依赖同一个上界。两者用同一个数字，才不会出现「写了 n 个但声明 m 个」。
		ln := t.next("slen")
		fmt.Fprintf(b, "%s%s = %s.len()\n", ind, ln, src)
		fmt.Fprintf(b, "%s%s.u32(%s)\n", ind, wv, ln)
		ei := t.next("si")
		fmt.Fprintf(b, "%s%s <- [0..%s) {\n", ind, ei, ln)
		emitActorWireEncodeElem(b, w.elem, src, ei, ind+"    ", t)
		fmt.Fprintf(b, "%s}\n", ind)
	case "array":
		// 定长数组没有 len 字段，但用同一个循环形状（上界是编译期常量）：
		// N 可能是 256（bigint 的 buf），展开成 256 行没有意义。
		ei := t.next("si")
		fmt.Fprintf(b, "%s%s <- [0..%d) {\n", ind, ei, w.n)
		emitActorWireEncodeElem(b, w.elem, src, ei, ind+"    ", t)
		fmt.Fprintf(b, "%s}\n", ind)
	case "enum":
		// u32 变体号 + 该变体的载荷。
		//
		// 与 option 同一条理由先落到局部变量：`v.phase: {` 会被 parser 当成
		// 方法定义（`标识符.标识符 :`），整块变成方法体，MIR 里表现为「读了
		// 一个没人产出的值」。
		//
		// 载荷绑定会遮蔽外层同名变量（实测），所以写入一律走 t.w() 的生成名，
		// 不写死 `w` —— `rect(w f64, h f64)` 是枚举最常见的写法之一。
		ev := t.next("ev")
		fmt.Fprintf(b, "%s%s = %s\n", ind, ev, src)
		fmt.Fprintf(b, "%s%s: {\n", ind, ev)
		for _, v := range w.variants {
			if len(v.fields) == 0 {
				fmt.Fprintf(b, "%s    %s -> %s.u32(%d)\n", ind, v.name, wv, v.tag)
				continue
			}
			names := make([]string, 0, len(v.fields))
			for _, f := range v.fields {
				names = append(names, f.name)
			}
			fmt.Fprintf(b, "%s    %s(%s) -> {\n", ind, v.name, strings.Join(names, ", "))
			fmt.Fprintf(b, "%s        %s.u32(%d)\n", ind, wv, v.tag)
			for _, f := range v.fields {
				emitActorWireEncode(b, f.wire, f.name, ind+"        ", t)
			}
			fmt.Fprintf(b, "%s    }\n", ind)
		}
		fmt.Fprintf(b, "%s}\n", ind)
	case "option":
		// 先落到局部变量再 match。直接写 `v.note: {` 不行：parser 把
		// `标识符.标识符 :` 当成**方法定义**的开头，于是整个块被解析成
		// 方法体而不是 match —— 编译器不会报语法错，而是继续往下走，
		// 最后在 MIR 里变成「读了一个没人产出的值」。落到局部变量后
		// `on1: {` 是普通的变量 match，没有歧义。
		ov := t.next("ov")
		fmt.Fprintf(b, "%s%s = %s\n", ind, ov, src)
		fmt.Fprintf(b, "%s%s: {\n", ind, ov)
		fmt.Fprintf(b, "%s    ok -> {\n", ind)
		fmt.Fprintf(b, "%s        %s.u8(0)\n", ind, wv)
		emitActorWireEncode(b, w.elem, "it", ind+"        ", t)
		fmt.Fprintf(b, "%s    }\n", ind)
		fmt.Fprintf(b, "%s    nil -> %s.u8(1)\n", ind, wv)
		fmt.Fprintf(b, "%s    err -> {\n", ind)
		fmt.Fprintf(b, "%s        %s.u8(2)\n", ind, wv)
		// 只带 msg：`err` 的 file/line/col 是**本进程**的位置信息，跨进程
		// 传过去就是错的（对端看到的行号指向另一份源码）。msg 是唯一
		// 两端都成立的内容。
		em := t.next("em")
		fmt.Fprintf(b, "%s        %s = it.msg\n", ind, em)
		fmt.Fprintf(b, "%s        %s.wire-str(%s)\n", ind, wv, em)
		fmt.Fprintf(b, "%s    }\n", ind)
		fmt.Fprintf(b, "%s}\n", ind)
	case "actor":
		// 16 字节定长：id(u64) | gen(u32) | node(u32)。
		//
		// 顺序与句柄的物理布局 `id | pid | gen | node | tmo` 一致但**不等长**：
		// pid 与 tmo 被剔除（理由见 buildActorWireNode 的 actor 分支），
		// 所以这里逐字段写而不是整块 memcpy —— 整块搬会把本地 pid 泄漏给
		// 对端，而对端拿到一个不属于自己的 pid 只会误用。
		fmt.Fprintf(b, "%s%s.u64(%s.id)\n", ind, wv, src)
		fmt.Fprintf(b, "%s%s.u32(%s.gen)\n", ind, wv, src)
		fmt.Fprintf(b, "%s%s.u32(%s.node)\n", ind, wv, src)
	}
}

// emitActorWireEncodeElem 生成「编码容器的一个元素」的语句。
//
// 容器的索引读返回 `?T`，必须先 match 再编码。`nil || err` 臂在这里
// **不可达**（上界就是 len），但语言要求穷尽，所以留一个空臂 —— 空臂而不是
// `w.u8(0)`：写一个假字节会让对端解出错位的数据，比少写一个字节更难查。
func emitActorWireEncodeElem(b *strings.Builder, elem *actorWireNode, src, idx, ind string, t *actorWireTmp) {
	fmt.Fprintf(b, "%s%s[%s]: {\n", ind, src, idx)
	fmt.Fprintf(b, "%s    ok -> {\n", ind)
	emitActorWireEncode(b, elem, "it", ind+"        ", t)
	fmt.Fprintf(b, "%s    }\n", ind)
	fmt.Fprintf(b, "%s    nil || err -> { }\n", ind)
	fmt.Fprintf(b, "%s}\n", ind)
}

// emitActorWireDecode 生成「从字节流解出一个线格式值，写进 target」的语句。
//
// 调用方约定（五条 decode 路径共用）：
//   - 已声明 `raw = b.bytes()` / `n = raw.len()` / `off = 0`
//   - 失败用 `return`（此时调用方的 ok 仍是 false，整条消息被丢弃）
//   - target 已声明且型别匹配节点
//
// 复合型别一律先解到**临时变量**再整体赋给 target：中途 `return` 时
// target 保持原值（通常是零值），不会留下半截数据。
func emitActorWireDecode(b *strings.Builder, w *actorWireNode, target, ind string, t *actorWireTmp) {
	switch w.kind {
	case "str":
		fmt.Fprintf(b, "%s; str: u32 字节长度 + 原始字节\n", ind)
		fmt.Fprintf(b, "%sn - off < 4 -> return\n", ind)
		fmt.Fprintf(b, "%sslen = raw.load-le-u32(off)\n", ind)
		fmt.Fprintf(b, "%sslen < 0 -> return\n", ind)
		fmt.Fprintf(b, "%soff = %s\n", ind, wrapAddExpr("off", "4"))
		fmt.Fprintf(b, "%sn - off < slen -> return\n", ind)
		// 终点偏移必须先落到局部变量：wrapAddExpr 里含 match，直接塞进
		// `b.slice(off, <expr>)` 的参数位就是「match 出现在表达式里」。
		fmt.Fprintf(b, "%seoff = %s\n", ind, wrapAddExpr("off", "slen"))
		// 用 slice-bytes-str 而不是 b.slice(...)：后者返回 ?[]byte，语义上
		// 还要再解一层 option；二进制帧的偏移是**字节**，不能用按码点的 s.slice。
		fmt.Fprintf(b, "%s%s = actor-wire.slice-bytes-str(b, off, eoff)\n", ind, target)
		fmt.Fprintf(b, "%soff = %s\n", ind, wrapAddExpr("off", "slen"))
	case "bool":
		// 1 字节：直接索引读（option 语义由 match 消费）。上面的
		// `n - off < 1` 已经保证不越界，所以 ok 臂一定命中。
		fmt.Fprintf(b, "%sn - off < 1 -> return\n", ind)
		fmt.Fprintf(b, "%sraw[off]: {\n", ind)
		fmt.Fprintf(b, "%s    ok -> %s = it != 0\n", ind, target)
		fmt.Fprintf(b, "%s    nil || err -> return\n", ind)
		fmt.Fprintf(b, "%s}\n", ind)
		fmt.Fprintf(b, "%soff = %s\n", ind, wrapAddExpr("off", "1"))
	case "struct":
		fmt.Fprintf(b, "%s%s = %s{}\n", ind, target, w.decl)
		for _, f := range w.fields {
			emitActorWireDecode(b, f.wire, target+"."+f.name, ind, t)
		}
	case "slice":
		ln := t.next("slen")
		fmt.Fprintf(b, "%s; []T: u32 元素个数 + 元素\n", ind)
		fmt.Fprintf(b, "%sn - off < 4 -> return\n", ind)
		fmt.Fprintf(b, "%s%s = raw.load-le-u32(off)\n", ind, ln)
		fmt.Fprintf(b, "%s%s < 0 -> return\n", ind, ln)
		fmt.Fprintf(b, "%soff = %s\n", ind, wrapAddExpr("off", "4"))
		// 有界检查：每个元素至少占 1 字节，所以声明长度超过剩余字节数
		// 一定是伪造的。没有这一条，一个 4 字节的载荷可以要求分配 40 亿个元素。
		fmt.Fprintf(b, "%s%s > n - off -> return\n", ind, ln)
		// 🔴 不在这里预分配 `target = with-cap(len)`。切片变量**二次赋值**
		// （先 `with-cap(0)` 声明、再 `with-cap(len)` 覆盖）会让 MIR 生成
		// 「释放旧值」的调用，而那条调用实测会拿到一个垃圾指针并崩在
		// __nolang_vec_free_*（cap 非 0、data = 0xfffffff0）。用 push 增长
		// 只有一次赋值，绕开那条路径；代价是若干次 realloc，而 codec 的
		// 载荷本来就小（单帧上限 64 MiB，实际状态是几百字节）。
		ei := t.next("ei")
		fmt.Fprintf(b, "%s%s = 0\n", ind, ei)
		fmt.Fprintf(b, "%s(%s < %s) {\n", ind, ei, ln)
		ev := t.next("ev")
		fmt.Fprintf(b, "%s    %s %s = %s\n", ind, ev, w.elem.decl, zeroLiteralOfNode(w.elem))
		emitActorWireDecode(b, w.elem, ev, ind+"    ", t)
		fmt.Fprintf(b, "%s    %s.push(%s)\n", ind, target, ev)
		fmt.Fprintf(b, "%s    %s = %s\n", ind, ei, wrapAddExpr(ei, "1"))
		fmt.Fprintf(b, "%s}\n", ind)
	case "array":
		// 定长：N 是编译期常量，不读长度。少读一个字节就 return，所以
		// 「声明 3 个但只给了 2 个」会在第三个元素处失败，不会静默补零。
		ai := t.next("ai")
		fmt.Fprintf(b, "%s%s = 0\n", ind, ai)
		fmt.Fprintf(b, "%s(%s < %d) {\n", ind, ai, w.n)
		av := t.next("av")
		fmt.Fprintf(b, "%s    %s %s = %s\n", ind, av, w.elem.decl, zeroLiteralOfNode(w.elem))
		emitActorWireDecode(b, w.elem, av, ind+"    ", t)
		fmt.Fprintf(b, "%s    %s[%s] = %s\n", ind, target, ai, av)
		fmt.Fprintf(b, "%s    %s = %s\n", ind, ai, wrapAddExpr(ai, "1"))
		fmt.Fprintf(b, "%s}\n", ind)
	case "option":
		tag := t.next("otag")
		fmt.Fprintf(b, "%s; ?T: u8 tag（0=ok 1=nil 2=err）+ 载荷\n", ind)
		fmt.Fprintf(b, "%sn - off < 1 -> return\n", ind)
		fmt.Fprintf(b, "%s%s = 0\n", ind, tag)
		fmt.Fprintf(b, "%sraw[off]: {\n", ind)
		fmt.Fprintf(b, "%s    ok -> %s = it\n", ind, tag)
		fmt.Fprintf(b, "%s    nil || err -> return\n", ind)
		fmt.Fprintf(b, "%s}\n", ind)
		fmt.Fprintf(b, "%soff = %s\n", ind, wrapAddExpr("off", "1"))
		fmt.Fprintf(b, "%s{\n", ind)
		fmt.Fprintf(b, "%s    %s == 1 -> %s = nil\n", ind, tag, target)
		fmt.Fprintf(b, "%s    %s == 2 -> {\n", ind, tag)
		// err 只带 msg：位置字段是本进程的，跨进程无意义。
		em := t.next("em")
		el := t.next("el")
		ee := t.next("ee")
		fmt.Fprintf(b, "%s        %s = ''\n", ind, em)
		fmt.Fprintf(b, "%s        n - off < 4 -> return\n", ind)
		fmt.Fprintf(b, "%s        %s = raw.load-le-u32(off)\n", ind, el)
		fmt.Fprintf(b, "%s        %s < 0 -> return\n", ind, el)
		fmt.Fprintf(b, "%s        off = %s\n", ind, wrapAddExpr("off", "4"))
		fmt.Fprintf(b, "%s        n - off < %s -> return\n", ind, el)
		fmt.Fprintf(b, "%s        %s = %s\n", ind, ee, wrapAddExpr("off", el))
		fmt.Fprintf(b, "%s        %s = actor-wire.slice-bytes-str(b, off, %s)\n", ind, em, ee)
		fmt.Fprintf(b, "%s        off = %s\n", ind, wrapAddExpr("off", el))
		fmt.Fprintf(b, "%s        %s = err(%s)\n", ind, target, em)
		fmt.Fprintf(b, "%s    }\n", ind)
		fmt.Fprintf(b, "%s    -> {\n", ind)
		ov := t.next("ov")
		fmt.Fprintf(b, "%s        %s %s = %s\n", ind, ov, w.elem.decl, zeroLiteralOfNode(w.elem))
		emitActorWireDecode(b, w.elem, ov, ind+"        ", t)
		fmt.Fprintf(b, "%s        %s = %s\n", ind, target, ov)
		fmt.Fprintf(b, "%s    }\n", ind)
		fmt.Fprintf(b, "%s}\n", ind)
	case "enum":
		// u32 变体号 + 该变体的载荷。
		//
		// 🔴 这里**不做 match 绑定**：载荷字段解到临时变量，再整体构造变体。
		// 解码方向本来就没有"现成的枚举值"可解构（值正是要从字节里造出来），
		// 所以天然不需要绑定用户字段名 —— 这也顺带保证 `raw`/`n`/`off` 三个
		// 游标不会被名为 `n` 的载荷字段遮蔽（那是静默错位，比编译错误难查）。
		tag := t.next("etag")
		fmt.Fprintf(b, "%s; enum: u32 变体号 + 该变体的载荷\n", ind)
		fmt.Fprintf(b, "%sn - off < 4 -> return\n", ind)
		fmt.Fprintf(b, "%s%s = raw.load-le-u32(off)\n", ind, tag)
		fmt.Fprintf(b, "%s%s < 0 -> return\n", ind, tag)
		fmt.Fprintf(b, "%soff = %s\n", ind, wrapAddExpr("off", "4"))
		fmt.Fprintf(b, "%s{\n", ind)
		for _, v := range w.variants {
			if len(v.fields) == 0 {
				fmt.Fprintf(b, "%s    %s == %d -> %s = %s\n", ind, tag, v.tag, target, v.name)
				continue
			}
			fmt.Fprintf(b, "%s    %s == %d -> {\n", ind, tag, v.tag)
			names := make([]string, 0, len(v.fields))
			for _, f := range v.fields {
				fv := t.next("ef")
				fmt.Fprintf(b, "%s        %s %s = %s\n", ind, fv, f.wire.decl, zeroLiteralOfNode(f.wire))
				emitActorWireDecode(b, f.wire, fv, ind+"        ", t)
				names = append(names, fv)
			}
			fmt.Fprintf(b, "%s        %s = %s(%s)\n", ind, target, v.name, strings.Join(names, ", "))
			fmt.Fprintf(b, "%s    }\n", ind)
		}
		// 未知变体号一律失败：跳过它继续读会把后面所有字段解错位，
		// 得到一个"成功解出但全是垃圾"的状态。
		fmt.Fprintf(b, "%s    -> {\n", ind)
		fmt.Fprintf(b, "%s        return\n", ind)
		fmt.Fprintf(b, "%s    }\n", ind)
		fmt.Fprintf(b, "%s}\n", ind)
	case "f64":
		// 8 字节 IEEE754 位模式。`from-bits` 是 `to-bits` 的逆运算（bitcast，
		// 不是数值转换），两端都在 std（src/std/number.no）。
		fb := t.next("fb")
		fmt.Fprintf(b, "%sn - off < 8 -> return\n", ind)
		fmt.Fprintf(b, "%s%s u64 = raw.load-le-u64(off)\n", ind, fb)
		fmt.Fprintf(b, "%s%s = %s.from-bits()\n", ind, target, fb)
		fmt.Fprintf(b, "%soff = %s\n", ind, wrapAddExpr("off", "8"))
	case "actor":
		// 16 字节定长，逐字段读。
		//
		// 为什么读出来要经过一个生成函数再赋值给 target：`actor[T]` 没有
		// 任何字面量语法（`actor[T]{}` 实测编译不过，报 setfield 无槽），
		// 唯一能造出句柄的形状是「出参 + 逐字段赋值」—— 见
		// buildActorWireHandleSource。所以这里只负责把三个标量读出来。
		hid := t.next("hid")
		hgen := t.next("hgen")
		hnode := t.next("hnode")
		// tmo 不在线上（句柄是值，逾时是本地策略）：解出来的句柄 tmo = 0 = 不限。
		// 「把句柄发给别人、别人用你的逾时」既无意义也无从校验 —— 两端对
		// call-timeout-ms 的理解本来就可以不同。
		fmt.Fprintf(b, "%s; actor[T]: u64 id + u32 gen + u32 node（pid/tmo 恒 0）\n", ind)
		fmt.Fprintf(b, "%sn - off < 16 -> return\n", ind)
		fmt.Fprintf(b, "%s%s u64 = raw.load-le-u64(off)\n", ind, hid)
		fmt.Fprintf(b, "%soff = %s\n", ind, wrapAddExpr("off", "8"))
		fmt.Fprintf(b, "%s%s = raw.load-le-u32(off)\n", ind, hgen)
		fmt.Fprintf(b, "%s%s < 0 -> return\n", ind, hgen)
		fmt.Fprintf(b, "%soff = %s\n", ind, wrapAddExpr("off", "4"))
		fmt.Fprintf(b, "%s%s = raw.load-le-u32(off)\n", ind, hnode)
		fmt.Fprintf(b, "%s%s < 0 -> return\n", ind, hnode)
		fmt.Fprintf(b, "%soff = %s\n", ind, wrapAddExpr("off", "4"))
		fmt.Fprintf(b, "%s%s = %s(%s, %s, %s, 0)\n", ind, target, actorWireHandleFuncName(w.name), hid, hgen, hnode)
	default:
		w8 := actorWireKindWidth(w.kind)
		fmt.Fprintf(b, "%sn - off < %d -> return\n", ind, w8)
		fmt.Fprintf(b, "%s%s = raw.load-le-%s(off)\n", ind, target, w.kind)
		fmt.Fprintf(b, "%soff = %s\n", ind, wrapAddExpr("off", fmt.Sprintf("%d", w8)))
	}
}

// zeroLiteralOfNode 返回一个线格式节点的零值表达式。
//
// 标量用字面量（” / false / 0）；复合型别用「型别名 + 空构造」，因为
// `[]T` 的零值是空切片、struct 的零值是全零字段、`?T` 的零值是 nil ——
// 它们的源码写法各不相同，而 `T{}` / `nil` 恰好都能被 parser 接受。
//
// `enum` 也用 `T{}`：实测 tagged enum 的空构造合法，且落在**第 0 个变体**
// （`box{ full(v i64), empty }` 的 `box{}` 解构出 `full(0)`）。解码方向每个
// 分支都会整体赋值，所以这个初值只是为了满足「声明即初始化」，不参与语义。
func zeroLiteralOfNode(w *actorWireNode) string {
	switch w.kind {
	case "str":
		return "''"
	case "bool":
		return "false"
	case "struct", "enum", "array":
		return w.decl + "{}"
	case "option":
		return "nil"
	case "slice":
		return "with-cap(0)"
	case "f64":
		// `0` 能不能隐式转 f64 取决于字面量规则；`0.0` 没有歧义。
		return "0.0"
	case "actor":
		// `actor[T]` 没有字面量语法（`actor[T]{}` 编译不过），零值只能由
		// 生成函数造出来。零句柄的 id = 0 表示「没有目标」——与层级 id 的
		// 根（main）用 0 不冲突：根从不作为句柄被持有，它只往下发。
		return fmt.Sprintf("%s(0, 0, 0, 0)", actorWireHandleFuncName(w.name))
	}
	return "0"
}

// buildActorLoopSource 生成一个类型的 worker 事件循环。
//
// 协议（P1-e 派发 / P1-f 回执）：
//
//	mid == 0         状态探针：把当前状态编码回去（codec 的端到端证明，
//	                 tests/actor-codec.no 用它做逐字段比对）
//	mid == 1..N      方法派发：按 mid 找到方法，解出参数，调 st.<m>(...)
//	KIND-STOP        退出循环
//	未知 mid         丢弃（协议不匹配不能猜）
//
// 回执：**只有 KIND-CALL 才回 KIND-REPLY**（seq 原样带回），KIND-CAST 不回。
// 这是 cast 与 call 的唯一区别——同一个 mid、同一条派发路径，回不回执由
// 帧类型决定，不由方法决定。所以「有结果的方法被 cast」是合法的：结果被
// 丢弃，语义就是异步 fire-and-forget；反过来「无结果的方法被 call」也合法，
// 回一个空载荷，让对端的等待有个确定的终点（否则只能等超时）。
//
// **mid 0 留给探针**是刻意的：方法号从 1 起编号，0 天然空出来，用它做
// 「只读状态」不需要任何额外字段，也不需要给每个类型硬塞一个 `get` 方法。
//
// 为什么用 `s = st` 而不是直接改 `st`：`st` 是**参数**（只读借用），
// `(self)` 方法要求可写接收者。循环入口拷一份到局部 `s`，派发都作用在 `s`
// 上，与「Actor 状态是进程私有的」这一语义一致。
func buildActorLoopSource(spec actorCodecSpec) string {
	var b strings.Builder
	enc := actorCodecFuncName("encode", spec.name)
	loop := actorLoopFuncName(spec.name)
	fmt.Fprintf(&b, "; %s: %s 的 worker 事件循环（编译器生成，勿手写）\n", loop, spec.name)
	fmt.Fprintf(&b, "; up: 上行链路（父）\n")
	fmt.Fprintf(&b, "; me: 本进程的层级 id\n")
	fmt.Fprintf(&b, "; st: 已解码的初始状态\n")
	fmt.Fprintf(&b, "; [%s](#%s)\n", loop, loop)
	fmt.Fprintf(&b, "%s = (up fd, me u64, st %s) {\n", loop, spec.name)
	fmt.Fprintf(&b, "    s = st\n")
	fmt.Fprintf(&b, "    actor-route.reset(me, up, true)\n")
	fmt.Fprintf(&b, "    running = true\n")
	fmt.Fprintf(&b, "    (running) {\n")
	fmt.Fprintf(&b, "        ; 取一帧：先「阻塞期间暂存」的信箱，空了才 poll 全部链路。\n")
	fmt.Fprintf(&b, "        ; 暂存的是 call 期间读到、但不该那时执行的帧 —— 那时执行会打破\n")
	fmt.Fprintf(&b, "        ; 「一次 handler 是原子的」（设计 §3.4 不重入）。\n")
	fmt.Fprintf(&b, "        f, body, lk, rok = actor-pump.recv(-1)\n")
	fmt.Fprintf(&b, "        {\n")
	fmt.Fprintf(&b, "            ! rok -> {\n")
	fmt.Fprintf(&b, "                ; 两种失败，语义完全不同：\n")
	fmt.Fprintf(&b, "                ;   lk < 0  → poll 本身失败（几乎没有），退出。\n")
	fmt.Fprintf(&b, "                ;   lk >= 0 → 那条链路断了。上行断 = 父进程没了（我被孤儿化）\n")
	fmt.Fprintf(&b, "                ;             → 退出，子 Actor 跟着退，整棵子树由内核的 fd\n")
	fmt.Fprintf(&b, "                ;             关闭顺序自然收掉。子链路断 = 那个子 Actor 死了\n")
	fmt.Fprintf(&b, "                ;             → 回收僵尸、从路由表摘掉、继续服务其它链路。\n")
	fmt.Fprintf(&b, "                ;             **不能**因为一个子死了就退出：那是「一棵树里\n")
	fmt.Fprintf(&b, "                ;             死一个节点整棵树倒掉」。\n")
	fmt.Fprintf(&b, "                die = lk < 0\n")
	fmt.Fprintf(&b, "                lk >= 0 -> {\n")
	fmt.Fprintf(&b, "                    up = actor-route.is-up(lk)\n")
	fmt.Fprintf(&b, "                    up -> die = true\n")
	fmt.Fprintf(&b, "                }\n")
	fmt.Fprintf(&b, "                die -> running = false\n")
	fmt.Fprintf(&b, "                ! die -> {\n")
	// 取帧带回来的是**链路 fd**，不是 poll 下标：下标会在摘表时整体位移，
	// 而阻塞期间暂存的帧可能跨过一次摘表。所以「fd → 下标」在这里才算。
	fmt.Fprintf(&b, "                    idx = actor-route.idx-of(lk)\n")
	// 先取槽位、再 drop：drop-at 用「与末位交换」维持紧凑，摘掉之后原下标就
	// 指向别的子 Actor 了。on-down 要「死的是谁」「我是否让它停」，重启判定
	// 要「原先的策略与额度」—— 四个问题都必须在这一刻问。
	//
	// 这几行**无条件**生成（不只在声明了 on-down 时）：重启策略与 on-down 是
	// 两件事，一个类型完全可以只要重启、不要回调。几次数组读在「一个子进程
	// 死掉」这个尺度上不构成开销。
	fmt.Fprintf(&b, "                    cslot = actor-route.slot-at(idx)\n")
	fmt.Fprintf(&b, "                    cid = actor-route.id-of-slot(cslot)\n")
	fmt.Fprintf(&b, "                    casked = actor-route.asked-stop(cslot)\n")
	fmt.Fprintf(&b, "                    _, dpid, dok = actor-route.drop-at(idx)\n")
	fmt.Fprintf(&b, "                    dok -> {\n")
	fmt.Fprintf(&b, "                        fs.close(lk)\n")
	fmt.Fprintf(&b, "                        dpid > 0 -> {\n")
	fmt.Fprintf(&b, "                            wcode = process.process-waitpid(dpid, 0)\n")
	fmt.Fprintf(&b, "                            ckind = crash\n")
	fmt.Fprintf(&b, "                            casked -> {\n")
	fmt.Fprintf(&b, "                                wcode == 0 -> ckind = stopped\n")
	fmt.Fprintf(&b, "                            }\n")
	// 重启的**判断与动作全部在 std**（actor-route.maybe-restart），生成代码
	// 只接一个 bool。这不是分层洁癖：这段逻辑有三层嵌套（不是我的 stop /
	// 策略是 on-failure / 额度未满）再叠一次「重拉失败要回调」，实测在 MIR
	// 上会把 on-down 的实参槽位挤坏（cid/wcode 读成别的值）。手写 std 里的
	// 嵌套没有这个问题 —— 生成代码的变量平铺在一个巨大的 match 里，与用户
	// 代码的槽分配规则不同，加一层嵌套就多一层风险。
	fmt.Fprintf(&b, "                            restarted = actor-route.maybe-restart(cslot, cid, wcode, casked)\n")
	if spec.hasOnDown {
		// 重拉成功就不回调：on-failure 的语义是「没放弃就不算 down」（§6.4）。
		// 重拉失败时 ckind 仍是 crash（此时必然不是我的 stop），正是想要的报告。
		fmt.Fprintf(&b, "                            ! restarted -> {\n")
		fmt.Fprintf(&b, "                                s.on-down(cid, ckind, wcode)\n")
		fmt.Fprintf(&b, "                            }\n")
	}
	fmt.Fprintf(&b, "                        }\n")
	fmt.Fprintf(&b, "                    }\n")
	fmt.Fprintf(&b, "                }\n")
	fmt.Fprintf(&b, "            }\n")
	fmt.Fprintf(&b, "            rok -> {\n")
	fmt.Fprintf(&b, "                ; dst 不是我 → 转发。**转发只发生在这里**，永远不在用户\n")
	fmt.Fprintf(&b, "                ; handler 中间：这样「一次 handler 是原子的」不会被路由\n")
	fmt.Fprintf(&b, "                ; 打断（设计 §3.3）。\n")
	fmt.Fprintf(&b, "                f.dst != me -> actor-route.forward(f, body)\n")
	fmt.Fprintf(&b, "                f.dst == me -> {\n")
	// 派发前先剥等待链前缀并判环（设计 §6.2）。三件事一次做完：
	//   1. cbody = 去掉 `[u8 cnt][(id,seq)×cnt]` 前缀的载荷（参数解码只认参数）；
	//   2. 成环时 actor-chain 已经回了一条 KIND-DEADLOCK 并打了诊断；
	//   3. 无论有没有链都调用它 —— C-N 在这里清零，否则一次 CAST 触发的
	//      handler 会拿着上一条 CALL 留下的陈旧链去发请求。
	//
	// 成环时不执行 handler。怎么做到「不执行」：把 cmid 打成 -1，于是下面
	// 每一条 `cmid == N` 都不匹配，落到末尾的兜底臂。不用 `! dead -> { ... }`
	// 再包一层嵌套：生成代码的变量平铺在一个巨大的 match 里，多一层嵌套就
	// 多一层槽串型的风险（见 actor-route.maybe-restart 的注释）。
	fmt.Fprintf(&b, "                    cbody, dead = actor-chain.enter(lk, f, body)\n")
	fmt.Fprintf(&b, "                    cmid = f.mid\n")
	fmt.Fprintf(&b, "                    dead -> cmid = -1\n")
	// 迟到的回执（REPLY / DEADLOCK）到了事件循环就是**无人认领的孤儿**：
	// 它的意义只在 actor-send.await 里 —— 「等到了自己的答案」。调用方逾时
	// 返回之后它才到，此时没有任何人在等它。
	//
	// 🔴 不拦的后果不是「忽略一条帧」，而是**按 mid 再执行一遍那个方法**：
	// 回执载荷是方法**结果**的线格式，派发臂却拿它当**参数**解。实测症状是
	// 逾时之后父进程莫名多出一个子 Actor（回执的 mid 恰好等于父进程某个
	// 无参/少参方法的号，方法被用垃圾实参调了一次）。丢弃是唯一正确处置：
	// 回执是端到端的，中间节点不该消费它。
	fmt.Fprintf(&b, "                    f.kind == actor-wire.KIND-REPLY -> cmid = -1\n")
	fmt.Fprintf(&b, "                    f.kind == actor-wire.KIND-DEADLOCK -> cmid = -1\n")
	fmt.Fprintf(&b, "                    f.kind == actor-wire.KIND-STOP -> running = false\n")
	fmt.Fprintf(&b, "                    f.kind != actor-wire.KIND-STOP -> {\n")
	fmt.Fprintf(&b, "                        ; mid 0：状态探针（回显）。codec 端到端与「cast 之后读状态」都用它。\n")
	fmt.Fprintf(&b, "                        ;\n")
	fmt.Fprintf(&b, "                        ; 回执的**帧类型跟着请求走**（与 emitActorReply 同一条规则）：\n")
	fmt.Fprintf(&b, "                        ; CALL 进来就必须回 REPLY（带 seq），否则 actor-send.call 会\n")
	fmt.Fprintf(&b, "                        ; 一直等到逾时。这条路径正是 actor.sync 的底座 —— 屏障不需要\n")
	fmt.Fprintf(&b, "                        ; 新帧类型，「发一条 CALL 并等到回执」就是「此前所有 cast 都处理完了」\n")
	fmt.Fprintf(&b, "                        ; （同一条链路上 FIFO）。\n")
	fmt.Fprintf(&b, "                        cmid == 0 -> {\n")
	fmt.Fprintf(&b, "                            out = %s(s)\n", enc)
	fmt.Fprintf(&b, "                            rf = actor-wire.frame{}\n")
	fmt.Fprintf(&b, "                            rf.kind = actor-wire.KIND-CAST\n")
	fmt.Fprintf(&b, "                            f.kind == actor-wire.KIND-CALL -> {\n")
	fmt.Fprintf(&b, "                                rf.kind = actor-wire.KIND-REPLY\n")
	fmt.Fprintf(&b, "                                rf.seq = f.seq\n")
	fmt.Fprintf(&b, "                            }\n")
	fmt.Fprintf(&b, "                            rf.mid = f.mid\n")
	fmt.Fprintf(&b, "                            rf.src = me\n")
	fmt.Fprintf(&b, "                            rf.dst = f.src\n")
	// 跨节点的回程帧头：src-node 是本节点，dst-node 取**来帧的** src-node。
	// 不写这两行的话，回执的 dst-node 是 0，远端网关会把它当成「本地帧」
	// 交给自己的树路由 —— 而在它的树里根本没有这个 id，回执静默丢失，
	// 表现为发起侧一次说不清的逾时。
	fmt.Fprintf(&b, "                            rf.src-node = actor-node.my-node()\n")
	fmt.Fprintf(&b, "                            rf.dst-node = f.src-node\n")
	fmt.Fprintf(&b, "                            wok = actor-wire.write-frame(lk, rf, out)\n")
	fmt.Fprintf(&b, "                            ! wok -> running = false\n")
	fmt.Fprintf(&b, "                        }\n")
	for _, m := range spec.methods {
		fmt.Fprintf(&b, "                        ; %s(%s)\n", m.name, methodParamSummary(m))
		fmt.Fprintf(&b, "                        cmid == %d -> {\n", m.id)
		ind := "                            "
		// 派发：有参数先解参数；有结果就接住（无结果的方法只能当语句调）。
		// 局部名一律带 mid 前缀：同一个函数里每条臂都声明 `a0` 在作用域上
		// 合法，但「同名跨臂」正是 MIR 槽串型的高危形状（历史 bug：两个函数
		// 的局部 `code` 串成 %vec）。加前缀零成本。
		argList := ""
		if len(m.params) > 0 {
			dec := actorMethodDecodeFuncName(spec.name, m.name)
			names := make([]string, 0, len(m.params)+1)
			for i := range m.params {
				names = append(names, fmt.Sprintf("a%d_%d", m.id, i))
			}
			dok := fmt.Sprintf("dok%d", m.id)
			names = append(names, dok)
			argList = strings.Join(names[:len(m.params)], ", ")
			fmt.Fprintf(&b, "%s%s = %s(cbody)\n", ind, strings.Join(names, ", "), dec)
			fmt.Fprintf(&b, "%s%s -> {\n", ind, dok)
			ind += "    "
		}
		if len(m.results) > 0 {
			rnames := make([]string, 0, len(m.results))
			for i := range m.results {
				rnames = append(rnames, fmt.Sprintf("r%d_%d", m.id, i))
			}
			fmt.Fprintf(&b, "%s%s = s.%s(%s)\n", ind, strings.Join(rnames, ", "), m.name, argList)
		} else {
			fmt.Fprintf(&b, "%ss.%s(%s)\n", ind, m.name, argList)
		}
		emitActorReply(&b, spec, m, ind)
		if len(m.params) > 0 {
			fmt.Fprintf(&b, "                        }\n")
		}
		fmt.Fprintf(&b, "                        }\n")
	}
	fmt.Fprintf(&b, "                        ; 未知 mid：丢弃。猜一个方法去执行比丢弃危险得多。\n")
	fmt.Fprintf(&b, "                        -> { }\n")
	fmt.Fprintf(&b, "                    }\n")
	fmt.Fprintf(&b, "                }\n")
	fmt.Fprintf(&b, "            }\n")
	fmt.Fprintf(&b, "        }\n")
	fmt.Fprintf(&b, "    }\n")
	fmt.Fprintf(&b, "}\n")
	return b.String()
}

// methodParamSummary 给生成代码的注释用的参数摘要（`by i64, tag str`）。
func methodParamSummary(m actorMethodSpec) string {
	if len(m.params) == 0 {
		return ""
	}
	parts := make([]string, 0, len(m.params))
	for _, p := range m.params {
		// 用源码型别名（decl），不用线格式种类（kind）：`by i64` 与
		// `by u64` 在线上同宽，但读注释的人关心的是原型别。
		parts = append(parts, p.name+" "+p.decl())
	}
	return strings.Join(parts, ", ")
}

// actorMethodDecodeFuncName 是「解一条消息的参数」的函数名。
//
// 与方法名拼在一起而不是共用一个「解参数列表」的通用函数：每个方法的参数
// 型别不同，通用函数需要运行期反射；而生成一份一方法的解码函数既直观又
// 能被 `no fmt` 看见，出错时能直接读生成物。
func actorMethodDecodeFuncName(typeName, method string) string {
	return "actor-codec-decode-" + actorTypeNameOf(typeName) + "-" + method
}

// buildActorMethodDecodeSource 生成一个方法的参数解码函数。
//
//	actor-codec-decode-<T>-<m> = (b str) (a0 i64, a1 str, ok bool)
//
// 截断一律 `ok = false`（调用方据此丢弃整条消息），绝不用「解到一半的值」
// 去调方法 —— 半个参数比不调用更难查。
func buildActorMethodDecodeSource(spec actorCodecSpec, m actorMethodSpec) string {
	var b strings.Builder
	name := actorMethodDecodeFuncName(spec.name, m.name)
	results := make([]string, 0, len(m.params)+1)
	for i := range m.params {
		// 用源码型别名而不是线格式种类（见 actorCodecField.decl）。
		results = append(results, fmt.Sprintf("a%d %s", i, m.params[i].decl()))
	}
	results = append(results, "ok bool")
	fmt.Fprintf(&b, "; %s: %s.%s 的参数解码（编译器生成，勿手写）\n", name, spec.name, m.name)
	fmt.Fprintf(&b, "; b: 载荷\n")
	fmt.Fprintf(&b, "; ok: 是否完整解出（截断一律 false）\n")
	fmt.Fprintf(&b, "; [%s](#%s)\n", name, name)
	fmt.Fprintf(&b, "%s = (b str) (%s) {\n", name, strings.Join(results, ", "))
	for i, p := range m.params {
		fmt.Fprintf(&b, "    a%d = %s\n", i, zeroLiteralOfNode(p.wire))
	}
	fmt.Fprintf(&b, "    ok = false\n")
	fmt.Fprintf(&b, "    raw = b.bytes()\n")
	fmt.Fprintf(&b, "    n = raw.len()\n")
	fmt.Fprintf(&b, "    off = 0\n")
	tmp := &actorWireTmp{}
	for i, p := range m.params {
		emitActorWireDecode(&b, p.wire, fmt.Sprintf("a%d", i), "    ", tmp)
	}
	fmt.Fprintf(&b, "    ok = true\n")
	fmt.Fprintf(&b, "}\n")
	return b.String()
}

// zeroLiteralOfNode 返回一个线格式节点的零值表达式。
func actorMethodReplyFuncName(typeName, method string) string {
	return "actor-codec-reply-" + actorTypeNameOf(typeName) + "-" + method
}

// emitActorReply 生成「如果是 CALL 就回一条 REPLY」的语句块。
//
// 三个决定：
//
//  1. **回执由帧类型决定，不由方法决定**。同一个 mid、同一条派发路径，收到
//     KIND-CALL 才回；KIND-CAST 直接丢弃结果。这样「有结果的方法被 cast」与
//     「无结果的方法被 call」都合法，不需要两套派发表。
//  2. **无结果的方法也回**（空载荷）。不回的话对端只能等超时——把一个立刻
//     可知的事实拖成 30 秒的等待，是延迟最贵的形态。
//  3. **seq 原样带回**。对端靠它把回执配到请求上；P1 单跳链路是 FIFO，本来
//     第一个回执就是答案，但 seq 是跨跳（P5 路由）唯一还能用的匹配依据，
//     现在不带，以后加路由时就没有锚点了。
func emitActorReply(b *strings.Builder, spec actorCodecSpec, m actorMethodSpec, ind string) {
	in := ind + "    "
	n := m.id
	enc := actorMethodReplyFuncName(spec.name, m.name)
	fmt.Fprintf(b, "%s; 只有 CALL 回执：cast 的结果按语义丢弃（fire-and-forget）\n", ind)
	fmt.Fprintf(b, "%sf.kind == actor-wire.KIND-CALL -> {\n", ind)
	if len(m.results) > 0 {
		rnames := make([]string, 0, len(m.results))
		for i := range m.results {
			// 与派发处的命名规则必须一致（同一条臂里的局部变量）。
			rnames = append(rnames, fmt.Sprintf("r%d_%d", m.id, i))
		}
		fmt.Fprintf(b, "%sout%d = %s(%s)\n", in, n, enc, strings.Join(rnames, ", "))
	} else {
		fmt.Fprintf(b, "%sout%d = %s()\n", in, n, enc)
	}
	fmt.Fprintf(b, "%srf%d = actor-wire.frame{}\n", in, n)
	fmt.Fprintf(b, "%srf%d.kind = actor-wire.KIND-REPLY\n", in, n)
	fmt.Fprintf(b, "%srf%d.mid = f.mid\n", in, n)
	fmt.Fprintf(b, "%srf%d.seq = f.seq\n", in, n)
	// 回执直接写在**来帧的那条链路**上（lk），不走路由查表：来帧的对端就是
	// 回程的下一跳，这比按 f.src 再算一遍更省也更不会错。src/dst 仍然填对，
	// 因为下一跳可能还要按 dst 继续转发（多跳回执）。
	fmt.Fprintf(b, "%srf%d.src = me\n", in, n)
	fmt.Fprintf(b, "%srf%d.dst = f.src\n", in, n)
	// 跨节点的回程帧头（与 mid 0 探针那条路径同一条规则）：dst-node 必须
	// 取来帧的 src-node，否则远端网关会把回执当成本地帧交给自己的树路由。
	fmt.Fprintf(b, "%srf%d.src-node = actor-node.my-node()\n", in, n)
	fmt.Fprintf(b, "%srf%d.dst-node = f.src-node\n", in, n)
	fmt.Fprintf(b, "%swok%d = actor-wire.write-frame(lk, rf%d, out%d)\n", in, n, n, n)
	fmt.Fprintf(b, "%s! wok%d -> running = false\n", in, n)
	fmt.Fprintf(b, "%s}\n", ind)
	fmt.Fprintf(b, "%s-> { }\n", ind)
}

// buildActorReplySource 生成一个方法结果的编码函数。
//
// 与状态 encode 共用 `actor-wire.writer`，但**不复用**状态 encode：回执载荷
// 的字段来自方法的**结果参数**，与类型字段没有对应关系。无结果的方法也生成
// 一个（返回空载荷），让调用点的形状统一，也避免在生成代码里写
// `with-cap(0)` 那种依赖型别推断的表达式。
func buildActorReplySource(spec actorCodecSpec, m actorMethodSpec) string {
	var b strings.Builder
	name := actorMethodReplyFuncName(spec.name, m.name)
	params := make([]string, 0, len(m.results))
	for i := range m.results {
		// 用源码型别名（见 actorCodecField.decl）：线格式把 i64/u64 归成 u64，
		// 但声明成 u64 再写进 writer 是对的，只是别把参数型别也写成 u64。
		params = append(params, fmt.Sprintf("r%d %s", i, m.results[i].decl()))
	}
	fmt.Fprintf(&b, "; %s: %s.%s 的回执载荷编码（编译器生成，勿手写）\n", name, spec.name, m.name)
	if len(m.results) == 0 {
		fmt.Fprintf(&b, "; 无结果的方法也回执：空载荷，让对端的等待有确定终点\n")
	}
	fmt.Fprintf(&b, "; out: 载荷字节\n")
	fmt.Fprintf(&b, "; [%s](#%s)\n", name, name)
	fmt.Fprintf(&b, "%s = (%s) (out []byte) {\n", name, strings.Join(params, ", "))
	if len(m.results) == 0 {
		fmt.Fprintf(&b, "    out = with-cap(0)\n")
		fmt.Fprintf(&b, "}\n")
		return b.String()
	}
	etmp := &actorWireTmp{}
	wv := beginWriter(&b, etmp)
	for i, r := range m.results {
		emitActorWireEncode(&b, r.wire, fmt.Sprintf("r%d", i), "    ", etmp)
	}
	fmt.Fprintf(&b, "    out = %s.buf\n", wv)
	fmt.Fprintf(&b, "}\n")
	return b.String()
}

// ── 发送侧（句柄路径，P1-g） ──
//
// `h.m(args)` 在 checker 里解析到 `T.m`（句柄解包成 T 查签名，结果包 ?T），
// MIR 侧把它降糖成这里生成的 `actor-send-<T>-<m>`，句柄作为第一个实参
// （见 src/mir/hir2mir.go 的 resolveCallee）。每个可派发方法生成三个函数：
//
//	actor-pack-<T>-<m>    (a0, a1, …)   -> []byte          实参编码
//	actor-unpack-<T>-<m>  (b str)       -> (?r0, ?r1, …)   回执解码（结果包 ?T）
//	actor-send-<T>-<m>    (h, a0, …)    -> (?r0, …)        发送
//
// 为什么 pack/unpack 不复用 worker 侧的 decode/reply：worker 的
// `actor-codec-decode-<T>-<m>` 解的是**实参**、`actor-codec-reply-<T>-<m>`
// 编的是**结果**；发送侧正好相反（编实参、解结果）。共用需要运行期知道
// 「现在站在哪一侧」，比多生成两个函数贵得多，也更容易在改一处时悄悄
// 把另一侧弄坏。
func actorPackFuncName(typeName, method string) string {
	return "actor-pack-" + actorTypeNameOf(typeName) + "-" + method
}

// actorUnpackFuncName 是回执解码的生成名。
func actorUnpackFuncName(typeName, method string) string {
	return "actor-unpack-" + actorTypeNameOf(typeName) + "-" + method
}

// actorSendFuncName 是句柄侧发送函数的生成名。
//
// 🔴 与 src/mir/hir2mir.go 的 actorSendFuncName **必须逐字一致**：MIR 侧用
// 它拼调用目标，拼错就是 "unknown callee actor-send-…"。两处都只做
// 「点换短横线」这一种规范化，不加任何别的前后缀。
func actorSendFuncName(typeName, method string) string {
	return "actor-send-" + actorTypeNameOf(typeName) + "-" + method
}

// buildActorPackSource 生成实参编码函数。
func buildActorPackSource(spec actorCodecSpec, m actorMethodSpec) string {
	var b strings.Builder
	name := actorPackFuncName(spec.name, m.name)
	params := make([]string, 0, len(m.params))
	for i := range m.params {
		// 用源码型别名（见 actorCodecField.decl），线格式的宽度在 writer 里定。
		params = append(params, fmt.Sprintf("a%d %s", i, m.params[i].decl()))
	}
	fmt.Fprintf(&b, "; %s: %s.%s 的实参编码（编译器生成，勿手写）\n", name, spec.name, m.name)
	for i := range m.params {
		fmt.Fprintf(&b, "; a%d: 第 %d 个实参\n", i, i+1)
	}
	fmt.Fprintf(&b, "; out: 载荷字节\n")
	fmt.Fprintf(&b, "; [%s](#%s)\n", name, name)
	fmt.Fprintf(&b, "%s = (%s) (out []byte) {\n", name, strings.Join(params, ", "))
	if len(m.params) == 0 {
		// 无参方法的载荷是空字节串。用 with-cap(0) 而不是 ''：载荷型别是
		// []byte，空 str 的 data 是 NULL，写帧时会走另一条零长分支。
		fmt.Fprintf(&b, "    out = with-cap(0)\n")
		fmt.Fprintf(&b, "}\n")
		return b.String()
	}
	etmp := &actorWireTmp{}
	wv := beginWriter(&b, etmp)
	for i, p := range m.params {
		emitActorWireEncode(&b, p.wire, fmt.Sprintf("a%d", i), "    ", etmp)
	}
	fmt.Fprintf(&b, "    out = %s.buf\n", wv)
	fmt.Fprintf(&b, "}\n")
	return b.String()
}

// buildActorUnpackSource 生成回执解码函数。
//
// 结果**一律包一层 option**（设计 §2.2）：跨进程调用必然可能失败，语言既有
// 约定是「会失败的操作返回 option」。解不出来时所有结果同时 nil —— 不存在
// 「一半成功」。
func buildActorUnpackSource(spec actorCodecSpec, m actorMethodSpec) string {
	var b strings.Builder
	name := actorUnpackFuncName(spec.name, m.name)
	results := make([]string, 0, len(m.results))
	for i := range m.results {
		results = append(results, fmt.Sprintf("r%d ?%s", i, m.results[i].decl()))
	}
	fmt.Fprintf(&b, "; %s: %s.%s 的回执解码（编译器生成，勿手写）\n", name, spec.name, m.name)
	fmt.Fprintf(&b, "; b: 回执载荷\n")
	for i := range m.results {
		fmt.Fprintf(&b, "; r%d: 第 %d 个结果（解不出即 nil）\n", i, i+1)
	}
	fmt.Fprintf(&b, "; [%s](#%s)\n", name, name)
	fmt.Fprintf(&b, "%s = (b str) (%s) {\n", name, strings.Join(results, ", "))
	for i := range m.results {
		fmt.Fprintf(&b, "    r%d = nil\n", i)
	}
	if len(m.results) == 0 {
		fmt.Fprintf(&b, "}\n")
		return b.String()
	}
	// 先解到局部，全部成功后才包成 ?T：截断时 emitActorWireDecode 直接
	// `return`，此时所有 r 还是 nil，半截值不会被当成成功结果交出去。
	for i, r := range m.results {
		fmt.Fprintf(&b, "    v%d %s = %s\n", i, r.decl(), zeroLiteralOfNode(r.wire))
	}
	fmt.Fprintf(&b, "    raw = b.bytes()\n")
	fmt.Fprintf(&b, "    n = raw.len()\n")
	fmt.Fprintf(&b, "    off = 0\n")
	tmp := &actorWireTmp{}
	for i, r := range m.results {
		emitActorWireDecode(&b, r.wire, fmt.Sprintf("v%d", i), "    ", tmp)
	}
	for i := range m.results {
		fmt.Fprintf(&b, "    r%d = v%d\n", i, i)
	}
	fmt.Fprintf(&b, "}\n")
	return b.String()
}

// actorCallTimeoutMS 是 `actor.opts{call-timeout-ms: 0}` 的默认值（设计 §2.3）。
//
// 它不是「生成代码里的固定逾时」—— 逾时本身在句柄的 tmo 字段里，spawn 时从
// opts 算出来（0 → 本常量，-1 → 0 即不限）。这个常量只出现在
// buildActorSpawnSource 的映射里，是**默认值**而不是**唯一值**。
const actorCallTimeoutMS = 30000

// actorRestartMaxDefault 是 `actor.opts{restart-max: 0}` 的默认值（设计 §2.3）。
//
// 0 在这里表示「没写」，与 call-timeout-ms 同一套零值约定；要表达「一次都
// 不重拉」得写 `restart: never`（或负数）。5 次大约覆盖「瞬时资源争用 /
// 端口还没释放 / 依赖刚重启」这类抖动，再多就基本是代码缺陷了。
const actorRestartMaxDefault = 5

// buildActorSendSource 生成句柄侧的发送函数。
//
// 两个形态由**方法有没有结果**决定，与设计 §2.2 的判据一致：
//
//	无结果 ⇒ cast：投递即返回，不等回执（失败不回报，见 actor-send.cast）
//	有结果 ⇒ call：阻塞到回执，每个结果包 ?T
func buildActorSendSource(spec actorCodecSpec, m actorMethodSpec) string {
	var b strings.Builder
	name := actorSendFuncName(spec.name, m.name)
	pack := actorPackFuncName(spec.name, m.name)
	unpack := actorUnpackFuncName(spec.name, m.name)
	params := make([]string, 0, len(m.params)+1)
	params = append(params, fmt.Sprintf("h actor[%s]", spec.name))
	for i := range m.params {
		params = append(params, fmt.Sprintf("a%d %s", i, m.params[i].decl()))
	}
	args := make([]string, 0, len(m.params))
	for i := range m.params {
		args = append(args, fmt.Sprintf("a%d", i))
	}
	results := make([]string, 0, len(m.results))
	for i := range m.results {
		results = append(results, fmt.Sprintf("r%d ?%s", i, m.results[i].decl()))
	}

	if len(m.results) == 0 {
		fmt.Fprintf(&b, "; %s: %s.%s 的跨进程发送（cast 形：无结果，不等回执）\n", name, spec.name, m.name)
	} else {
		fmt.Fprintf(&b, "; %s: %s.%s 的跨进程调用（call 形：等回执，结果包 ?T）\n", name, spec.name, m.name)
	}
	fmt.Fprintf(&b, "; h: 目标句柄（P1 单跳：id 即链路）\n")
	for i := range m.params {
		fmt.Fprintf(&b, "; a%d: 第 %d 个实参\n", i, i+1)
	}
	for i := range m.results {
		fmt.Fprintf(&b, "; r%d: 第 %d 个结果（失败即 nil）\n", i, i+1)
	}
	fmt.Fprintf(&b, "; [%s](#%s)\n", name, name)
	fmt.Fprintf(&b, "%s = (%s) (%s) {\n", name, strings.Join(params, ", "), strings.Join(results, ", "))

	if len(m.results) == 0 {
		fmt.Fprintf(&b, "    body = %s(%s)\n", pack, strings.Join(args, ", "))
		// 显式丢弃 ok：cast 的契约是「投递即遗忘」，失败通过监督（on-down）
		// 传播而不是返回值（设计 §2.6）。写 `_ =` 而不是假装成功，是为了让
		// 读代码的人看见这里确实丢了一个结果。
		fmt.Fprintf(&b, "    cok = actor-send.cast-at(h.id, h.gen, h.node, %d, body)\n", m.id)
		fmt.Fprintf(&b, "}\n")
		return b.String()
	}
	fmt.Fprintf(&b, "    body = %s(%s)\n", pack, strings.Join(args, ", "))
	// 逾时取自句柄：spawn 时由 actor.opts{call-timeout-ms} 决定，0 表示不限。
	// actor-send.call 的约定是 -1 = 不限，所以这里做一次映射 —— 句柄用 0
	// 表示不限是为了省掉 u32 装不下的负数哨兵（见 hir2mir.go 的 tmo 注释）。
	fmt.Fprintf(&b, "    tmo = h.tmo\n")
	fmt.Fprintf(&b, "    tmo == 0 -> tmo = -1\n")
	fmt.Fprintf(&b, "    rb, cok = actor-send.call-at(h.id, h.gen, h.node, %d, body, tmo)\n", m.id)
	fmt.Fprintf(&b, "    ! cok -> return\n")
	rnames := make([]string, 0, len(m.results))
	for i := range m.results {
		rnames = append(rnames, fmt.Sprintf("r%d", i))
	}
	fmt.Fprintf(&b, "    %s = %s(rb)\n", strings.Join(rnames, ", "), unpack)
	fmt.Fprintf(&b, "}\n")
	return b.String()
}

// actorHandleFuncName 是「把一条链路包成句柄」的生成名。
// actorWireHandleFuncName 是「从线格式三个标量造出句柄」的生成名。
//
// 与 actorHandleFuncName（spawn 用的构造器）分开而不是复用：那一个的入参是
// `(id, pid, tmo)`，语义是「本地 fork 出来的句柄」，gen 恒 1、node 恒 0；
// 这一个是「从字节里解出来的句柄」，入参是 `(id, gen, node)`，pid/tmo 恒 0。
// 两者的入参个数相同、含义完全不同，合用一个函数必然出现「把 gen 当 pid 传」
// 这种编译器不会报错的错位。
func actorWireHandleFuncName(typeName string) string {
	return "actor-wire-handle-" + actorTypeNameOf(typeName)
}

// buildActorWireHandleSource 生成 `actor[T]` 的线格式句柄构造器。
//
//	actor-wire-handle-<T> = (id u64, gen i64, node i64, tmo i64) (h actor[T])
//
// 为什么必须是「出参」而不是返回值：`actor[T]` 是内联的 24 字节结构，没有
// 字面量语法，`actor[T]{}` 实测编译不过（`setfield receiver has no slot`）。
// 出参是唯一能拿到「可写槽」的写法 —— 这也正是 spawn 侧构造器用的形状。
//
// gen / node 声明成 i64 而不是 u32：解码侧的 `load-le-u32` 返回 i64，直接
// 传进 u32 形参要靠隐式收窄，而这里再收窄一次没有语义收益（赋值给
// `h.gen` 时本来就要收窄一次）。
//
// tmo 必须在构造时给：远程 spawn 与本地 spawn 共用 `opts{call-timeout-ms}`
// 的语义，两条路的差别只有「谁 fork 的」。少一个参数就逼调用方拿到句柄
// 之后再写字段，而句柄常常是 `?actor[T]`（要先进 ok 臂才碰得到）。
func buildActorWireHandleSource(spec actorCodecSpec) string {
	var b strings.Builder
	name := actorWireHandleFuncName(spec.name)
	fmt.Fprintf(&b, "; %s: 从线格式的 id/gen/node 造出 %s 的句柄（编译器生成，勿手写）\n", name, spec.name)
	fmt.Fprintf(&b, "; id: 层级 id\n")
	fmt.Fprintf(&b, "; gen: 世代（0 = 对端没填，按「不校验」处理）\n")
	fmt.Fprintf(&b, "; node: 节点号（0 = 本节点）\n")
	fmt.Fprintf(&b, "; tmo: call 逾时毫秒（0 = 不限）\n")
	fmt.Fprintf(&b, "; h: 句柄（pid = 0 表示不是本进程 fork 的）\n")
	fmt.Fprintf(&b, "; [%s](#%s)\n", name, name)
	fmt.Fprintf(&b, "%s = (id u64, gen i64, node i64, tmo i64) (h actor[%s]) {\n", name, spec.name)
	fmt.Fprintf(&b, "    h.id = id\n")
	fmt.Fprintf(&b, "    h.gen = gen\n")
	fmt.Fprintf(&b, "    h.node = node\n")
	fmt.Fprintf(&b, "    h.pid = 0\n")
	fmt.Fprintf(&b, "    h.tmo = tmo\n")
	fmt.Fprintf(&b, "}\n")
	return b.String()
}

func actorHandleFuncName(typeName string) string {
	return "actor-handle-" + actorTypeNameOf(typeName)
}

// buildActorHandleCtorSource 生成句柄构造器。
//
// 为什么需要它：`actor[T]` 是 24 字节的内联句柄，没有任何字面量语法能造出来
// （`h actor[T]` 只给零值）。设计里的 `actor.spawn(state)` 要按**期望型别**
// 实例化（返回 `?actor[T]`），那是 P1-h 的语法糖；这一层先把「链路 + pid →
// 句柄」这一步显式化，让整条句柄路径（id 取链路、发消息、收回执、停止回收）
// 能被独立验证。换句话说：`actor.spawn` 将来就降糖到这四个字段的赋值。
//
// gen 由调用方给：spawn 时是 actor-proc 刚分配的那一代（last-gen），重启后
// 是新的一代。早期版本恒写 1，那是 P1 没有重启时的占位；现在真值必须来自
// spawn，否则「同一个 id 的上一代与这一代」在句柄里分辨不出来。
// node 恒 0：P1 单节点（多节点是 P5）。
// f: 链路（P1：句柄 id 就是它）
// p: 子进程 pid（0 = 不是本进程 fork 的）
// gen: 世代号（来自 actor-proc.new-gen，见上）
// tmo: call 逾时毫秒（0 = 不限，非 0 = 毫秒；spawn 侧已把 opts 的 0/-1 映射完）
// h: 句柄
// [actor-handle-T](#actor-handle-T)
func buildActorHandleCtorSource(spec actorCodecSpec) string {
	var b strings.Builder
	name := actorHandleFuncName(spec.name)
	fmt.Fprintf(&b, "; %s: 把链路 + pid + 世代 + 逾时包成 %s 的句柄（编译器生成，勿手写）\n", name, spec.name)
	fmt.Fprintf(&b, "; id: 层级 id（不是 fd：写哪条链路由 actor-route 决定）\n")
	fmt.Fprintf(&b, "; p: 子进程 pid（0 = 不是本进程 fork 的）\n")
	fmt.Fprintf(&b, "; gen: 世代号（来自 actor-proc，spawn 时分配）\n")
	fmt.Fprintf(&b, "; tmo: call 逾时毫秒（0 = 不限）\n")
	fmt.Fprintf(&b, "; h: 句柄（node = 0）\n")
	fmt.Fprintf(&b, "; [%s](#%s)\n", name, name)
	fmt.Fprintf(&b, "%s = (id u64, p i64, gen i64, tmo i64) (h actor[%s]) {\n", name, spec.name)
	fmt.Fprintf(&b, "    h.id = id\n")
	fmt.Fprintf(&b, "    h.pid = p\n")
	fmt.Fprintf(&b, "    h.gen = gen\n")
	fmt.Fprintf(&b, "    h.node = 0\n")
	fmt.Fprintf(&b, "    h.tmo = tmo\n")
	fmt.Fprintf(&b, "}\n")
	return b.String()
}

// actorStopFuncName 是「优雅停止一个 T 的 worker」的生成名。
func actorStopFuncName(typeName string) string {
	return "actor-stop-" + actorTypeNameOf(typeName)
}

// actorSyncFuncName 是「等 T 的 cast 全部处理完」的生成名。
func actorSyncFuncName(typeName string) string {
	return "actor-sync-" + actorTypeNameOf(typeName)
}

// buildActorStopSource 生成 `actor.stop(h)` 的落点。
//
// 两步，顺序不能换：**先发 STOP 再 waitpid**。反过来的话子进程还在读链路，
// 父进程已经把它当退出处理，STOP 帧写进一个半关闭的 fd —— 丢掉的是「排空
// 信箱」这件事，而这正是优雅停止与 kill 的区别。
//
// 发 STOP 之后链路就没有下一条消息了，所以紧接着关掉它：子进程的
// read-frame 会在读到 EOF 时返回，双保险（STOP 正常退出，EOF 兜底）。
//
// pid <= 0（远端句柄、或从别处转来的句柄）时不 waitpid：那不是本进程的
// 子进程，等它只会永远阻塞。这种情况下「停止」只剩协议语义。
// h: 目标句柄
// code: 子进程退出码（未回收时为 -1）
// ok: 是否发出了 STOP
// [actor-stop-T](#actor-stop-T)
func buildActorStopSource(spec actorCodecSpec) string {
	var b strings.Builder
	name := actorStopFuncName(spec.name)
	fmt.Fprintf(&b, "; %s: 优雅停止一个 %s 的 worker（编译器生成，勿手写）\n", name, spec.name)
	fmt.Fprintf(&b, "; h: 目标句柄\n")
	fmt.Fprintf(&b, "; code: 子进程退出码（pid <= 0 时为 -1）\n")
	fmt.Fprintf(&b, "; ok: 是否发出了 STOP\n")
	fmt.Fprintf(&b, "; [%s](#%s)\n", name, name)
	fmt.Fprintf(&b, "%s = (h actor[%s]) (code i64, ok bool) {\n", name, spec.name)
	fmt.Fprintf(&b, "    code = -1\n")
	fmt.Fprintf(&b, "    ok = actor-send.stop-at(h.id, h.gen, h.node)\n")
	fmt.Fprintf(&b, "    ; 只有本进程**直接 fork 出来**的子 Actor 才在路由表里。摘到才关 fd：\n")
	fmt.Fprintf(&b, "    ; 转手来的句柄（祖先、兄弟、别处传来的）不归本进程关，那条链路\n")
	fmt.Fprintf(&b, "    ; 由持有它的一端负责。\n")
	fmt.Fprintf(&b, "    lf, direct = actor-route.detach(h.id)\n")
	fmt.Fprintf(&b, "    direct -> fs.close(lf)\n")
	fmt.Fprintf(&b, "    h.pid <= 0 -> return\n")
	fmt.Fprintf(&b, "    code = process.process-waitpid(h.pid, 0)\n")
	fmt.Fprintf(&b, "}\n")
	return b.String()
}

// buildActorSyncSource 生成 `actor.sync(h)` 的落点。
//
// 屏障不需要新帧类型：mid 0 是保留号（方法从 1 起编号），worker 收到 mid 0
// 就把当前状态回给父进程。同一条链路上 FIFO，所以「探针的回执到了」严格
// 等价于「在探针之前投递的所有 cast 都已经执行完」。
//
// 回执载荷（状态快照）在这里丢弃：sync 的契约是「等」，不是「读」。要读状态
// 就让用户在 Actor 上定义一个 get 方法 —— 那才是用户自己的命名空间。
// h: 目标句柄
// ok: 是否等到（true = 此前的 cast 都处理完了）
// [actor-sync-T](#actor-sync-T)
func buildActorSyncSource(spec actorCodecSpec) string {
	var b strings.Builder
	name := actorSyncFuncName(spec.name)
	fmt.Fprintf(&b, "; %s: 等 %s 处理完此前的所有 cast（编译器生成，勿手写）\n", name, spec.name)
	fmt.Fprintf(&b, "; h: 目标句柄\n")
	fmt.Fprintf(&b, "; ok: 是否等到\n")
	fmt.Fprintf(&b, "; [%s](#%s)\n", name, name)
	fmt.Fprintf(&b, "%s = (h actor[%s]) (ok bool) {\n", name, spec.name)
	fmt.Fprintf(&b, "    ; 逾时取自句柄（与 call 形同源，见 actor-send 的 tmo 映射）\n")
	fmt.Fprintf(&b, "    tmo = h.tmo\n")
	fmt.Fprintf(&b, "    tmo == 0 -> tmo = -1\n")
	fmt.Fprintf(&b, "    ok = actor-send.sync-at(h.id, h.gen, h.node, tmo)\n")
	fmt.Fprintf(&b, "}\n")
	return b.String()
}

// actorSpawnFuncName 是「拉起一个 T 的 worker」的生成名。
func actorSpawnFuncName(typeName string) string {
	return "actor-spawn-" + actorTypeNameOf(typeName)
}

// actorSpawnOptsFuncName 是「带 opts 拉起一个 T 的 worker」的生成名。
//
// 为什么是两个函数而不是一个带可选参数：Nolang 没有默认参数，而 spawn 的
// 第二个实参在用户源码里是可写可不写的（`actor.spawn(v)` 与
// `actor.spawn(v, o)` 都合法）。两条生成路径各自独立，MIR 侧按实参个数选
// 目标名（见 hir2mir.go 的 spawn 重写），比在生成代码里塞一个「opts 是否
// 全零」的判断更直白——后者还要先能构造出「空 opts」。
func actorSpawnOptsFuncName(typeName string) string {
	return "actor-spawn-" + actorTypeNameOf(typeName) + "-opts"
}

// buildActorSpawnSource 生成 `actor.spawn(state)` / `actor.spawn(state, opts)` 的落点。
//
// `actor.spawn` 是设计文档 §2.3 的用户 API，但它的返回型别 `?actor[T]` 里的 T
// 只能从**实参**推出来（`actor.spawn(counter{n: 0})`），而 std 写不出泛型。
// 所以按类型生成一份，由 MIR 侧把 `actor.spawn` 重写成 `actor-spawn-<T>` /
// `actor-spawn-<T>-opts`（见 src/mir/hir2mir.go 的 splitActorCallee 附近）。
// 这也正是设计 §7.3「HIR 降糖：actor.spawn(v, o) → __actor-spawn(type-id, encode(v), o)」。
//
// 失败返回 nil 而不是 err：spawn 失败只有一种可行动的原因（进程起不来），
// 调用方要做的都是「换个办法/报错退出」，给 err 只是多一个没人读的码。
//
// 单参数版本只是双参数版本的空 opts 包装：把「默认值」集中在一处
// （`actor.opts{}` 的零值），而不是在两个函数里各写一遍 30000。
func buildActorSpawnSource(spec actorCodecSpec) string {
	var b strings.Builder
	name := actorSpawnFuncName(spec.name)
	optsName := actorSpawnOptsFuncName(spec.name)
	enc := actorCodecFuncName("encode", spec.name)
	handle := actorHandleFuncName(spec.name)

	fmt.Fprintf(&b, "; %s: 拉起一个 %s 的 worker 并返回句柄（编译器生成，勿手写）\n", name, spec.name)
	fmt.Fprintf(&b, "; v: 初始状态（编码后随 HELLO 交给子进程）\n")
	fmt.Fprintf(&b, "; h: 句柄（失败为 nil）\n")
	fmt.Fprintf(&b, "; [%s](#%s)\n", name, name)
	fmt.Fprintf(&b, "%s = (v %s) (h ?actor[%s]) {\n", name, spec.name, spec.name)
	fmt.Fprintf(&b, "    h = %s(v, actor.opts{})\n", optsName)
	fmt.Fprintf(&b, "}\n")

	fmt.Fprintf(&b, "\n; %s: 带 opts 的 spawn（编译器生成，勿手写）\n", optsName)
	fmt.Fprintf(&b, "; v: 初始状态\n")
	fmt.Fprintf(&b, "; o: spawn 选项（零值 = 全部默认）\n")
	fmt.Fprintf(&b, "; h: 句柄（失败为 nil）\n")
	fmt.Fprintf(&b, "; [%s](#%s)\n", optsName, optsName)
	fmt.Fprintf(&b, "%s = (v %s, o actor.opts) (h ?actor[%s]) {\n", optsName, spec.name, spec.name)
	// 🔴 显式 `h = nil`：`?T` 的零值是 **ok(零值)** 而不是 nil（option 的 tag 0
	// 就是 ok），所以不置 nil 的失败返回会让调用方在 ok 臂里拿到一个 id=0 的
	// 空句柄 —— 之后每条消息都发往一个不存在的目标，且没有任何报错。
	fmt.Fprintf(&b, "    h = nil\n")
	// opts 的 call-timeout-ms 语义（设计 §2.3）：0 = 默认 30000，-1 = 不限，
	// 正数 = 毫秒。句柄里压成「0 = 不限，非 0 = 毫秒」，所以两次映射都在这里做。
	// 顺序不能换：先判 0（默认），再判 <0（不限）；反过来的话 -1 会先命中
	// 「0 → 30000」之外的分支——其实两条互斥，但写成这个顺序读起来是
	// 「默认 → 不限 → 原值」，与设计文档的枚举顺序一致。
	fmt.Fprintf(&b, "    tmo = o.call-timeout-ms\n")
	fmt.Fprintf(&b, "    tmo == 0 -> tmo = %d\n", actorCallTimeoutMS)
	fmt.Fprintf(&b, "    tmo < 0 -> tmo = 0\n")
	fmt.Fprintf(&b, "    body = %s(v)\n", enc)
	// []byte → str：HELLO 载荷是 str。空载荷也要能过去，所以两个臂都给 ''。
	fmt.Fprintf(&b, "    st = body.to-str(): {\n")
	fmt.Fprintf(&b, "        ok -> it\n")
	fmt.Fprintf(&b, "\n")
	fmt.Fprintf(&b, "        nil || err -> ''\n")
	fmt.Fprintf(&b, "    }\n")
	// ── 远程 spawn（opts{at}）──────────────────────────────────────────
	//
	// 为什么这一支必须排在本地 spawn **之前**：两条路的区别是「谁来 fork」，
	// 而本地路径会立刻 reserve 一个本进程的层级 id 并 fork。先做本地再判 at
	// 等于每次远程 spawn 都白起一个子进程再把它扔掉 —— 而且那个子会真的
	// 跑起来（HELLO 已经发出去了），泄漏是永久的。
	//
	// 载荷里带**类型名**而不是让远端查表：type-id → type-name 的映射只有
	// 编译器知道（它按 #{actor} 声明生成），std 里没有这张表。带上名字比在
	// std 里造一份副本便宜，顺带让版本错配在 HELLO 阶段就暴露。
	//
	// 失败一律 return nil：与本地路径同一个契约（「spawn 失败只有一种可行动
	// 的原因」）—— 连接不上、远端拒绝、逾时，调用方要做的都是换个办法。
	fmt.Fprintf(&b, "\n    ; 远程 spawn：地址 → 对等链路 → SPAWN 帧 → 拿回层级 id\n")
	fmt.Fprintf(&b, "    at = o.at\n")
	fmt.Fprintf(&b, "    an = at.len-bytes()\n")
	fmt.Fprintf(&b, "    an > 0 -> {\n")
	fmt.Fprintf(&b, "        nd, cok = actor-node.connect-addr(at)\n")
	fmt.Fprintf(&b, "        ! cok -> return\n")
	// 句柄用 0 表示不限，spawn-request 的内部等待用 -1 表示不限（与
	// actor-send.await 同一套约定）。这一层做一次映射，别把两套哨兵漏到
	// 两个函数里各判一次。
	fmt.Fprintf(&b, "        rtmo = tmo\n")
	fmt.Fprintf(&b, "        rtmo == 0 -> rtmo = -1\n")
	fmt.Fprintf(&b, "        rid, rgen, rok = actor-send.spawn-request(nd, %d, '%s', st, rtmo)\n", spec.id, spec.name)
	fmt.Fprintf(&b, "        ! rok -> return\n")
	fmt.Fprintf(&b, "        h = %s(rid, 1, rgen, nd, tmo)\n", actorWireHandleFuncName(spec.name))
	fmt.Fprintf(&b, "        return\n")
	fmt.Fprintf(&b, "    }\n")
	// ── 子节点 spawn（opts{addr}）────────────────────────────────────────
	//
	// 与 `at` 的区别是「谁 fork」的另一半：`at` 让**别人的进程**拉起这个
	// Actor，`addr` 让自己 fork 出来的孩子**自己成节点**。两条路都排在本地
	// spawn 之前，理由相同（先本地 reserve 再判会把一个已经 fork 出来的子
	// 白扔掉）。
	//
	// 三步定序不能换：
	//   1. 查地址有没有已被本节点占用 —— `net.unix-listen` 会先 unlink 再
	//      bind，同地址的第二次监听**不会报错**，只会把路径从上一个节点手里
	//      抢走。抢走之后那个节点仍然活着但再也连不上，症状是「句柄突然
	//      全部逾时」，而日志里一个字都没有。
	//   2. 先定节点号再 spawn：句柄与被路由的每一帧都按这个号走，子进程是在
	//      HELLO 里**被告知**自己是几号，而不是自己 gen 一个再回来告诉父。
	//   3. spawn 之后再 connect：子进程在回 ACK 之前已经 bind 完成，所以这
	//      时候 dial 一定有人接。反过来（先 dial 再 spawn）只能靠重试。
	fmt.Fprintf(&b, "\n    ; 子节点 spawn：独占一个地址 → 本进程 fork → 对等链路接回来\n")
	fmt.Fprintf(&b, "    ad2 = o.addr\n")
	fmt.Fprintf(&b, "    adn = ad2.len-bytes()\n")
	fmt.Fprintf(&b, "    adn > 0 -> {\n")
	fmt.Fprintf(&b, "        has = actor-node.link-for-addr(ad2)\n")
	fmt.Fprintf(&b, "        has > 0 -> return\n")
	// 节点号先落局部：`actor-proc.spawn(…, actor-node.gen-id(), cid, ad2)`
	// 这种「把一次调用塞进实参位」的形状与之前踩过的 my-node 同一类 ——
	// MIR 会在那个位置复用槽，把相邻的 cid 覆盖掉。
	fmt.Fprintf(&b, "        nid = actor-node.gen-id()\n")
	fmt.Fprintf(&b, "        nid <= 0 -> return\n")
	fmt.Fprintf(&b, "        cid = actor-route.reserve-child()\n")
	fmt.Fprintf(&b, "        cid == 0 -> return\n")
	fmt.Fprintf(&b, "        spid, lk, sok = actor-proc.spawn(%d, '%s', st, nid, cid, ad2)\n", spec.id, spec.name)
	fmt.Fprintf(&b, "        ! sok -> return\n")
	fmt.Fprintf(&b, "        slot = actor-route.slot-of(cid)\n")
	fmt.Fprintf(&b, "        actor-route.add-child(slot, lk, spid)\n")
	// 接不回来时不能只 return：子进程已经 fork 出来了，而且它手里有一条
	// 上行 socketpair —— 关掉它才会让那个孩子看到 EOF 并退出。`actor.reap`
	// 就是这条纪律的实现（关链路 + 摘表 + waitpid），与网关侧看门用的是
	// 同一段代码。
	fmt.Fprintf(&b, "        nd, cok = actor-node.connect-addr(ad2)\n")
	fmt.Fprintf(&b, "        ! cok -> {\n")
	fmt.Fprintf(&b, "            actor.reap(lk)\n")
	fmt.Fprintf(&b, "            return\n")
	fmt.Fprintf(&b, "        }\n")
	// 句柄要带上 pid：这个子**是本进程 fork 出来的**，`actor.stop` 靠
	// `h.pid` 去 waitpid（线格式里的 pid 恒 0 —— pid 不进线，见设计 §5.3）。
	// 先造出非 option 的句柄再置 pid，是因为 `?actor[T]` 里改不了字段。
	//
	// 世代号取 spawn 刚分配的那个（last-gen）：子进程记的是 HELLO 里带的
	// 同一个值，两处必须一致，否则句柄描述的是一个从未存在过的世代。
	fmt.Fprintf(&b, "        agen = actor-proc.last-gen()\n")
	fmt.Fprintf(&b, "        hw = %s(cid, 1, agen, nd, tmo)\n", actorWireHandleFuncName(spec.name))
	fmt.Fprintf(&b, "        hw.pid = spid\n")
	fmt.Fprintf(&b, "        h = hw\n")
	fmt.Fprintf(&b, "        return\n")
	fmt.Fprintf(&b, "    }\n")
	// 先 reserve 再 spawn 再 add-child：三步分开是为了让失败路径不留痕。
	// reserve 只算 id，不登记；spawn 失败时路由表还是干净的；只有握手
	// 成功才登记。反过来（先登记再 spawn）会在失败时留一个指向 -1 的表项，
	// 之后每条发给它的消息都写进一个无效 fd。
	//
	// reserve-child **只返回一个值**：它后面紧跟着 `spid, lk, ok = spawn(...)`，
	// 两个相邻的多目标赋值会让 MIR 把前一个的末位与后一个的首位并进同一个槽
	// （见 actor-route.reserve-child 的注释），实测表现为 `cid == 0` 偶发为真、
	// spawn 无声失败。槽位由 slot-of 从 id 的低 8 位取回。
	// 本节点号先落局部再传：`actor-proc.spawn(…, actor-node.my-node(), cid)`
	// 这种「把一次调用塞进实参位」的形状实测会让 MIR 在该位置复用槽，把
	// 相邻的 `cid` / `spid` 覆盖掉（见 actor-route.reserve-child 的注释）。
	fmt.Fprintf(&b, "    mnd = actor-node.my-node()\n")
	fmt.Fprintf(&b, "    cid = actor-route.reserve-child()\n")
	fmt.Fprintf(&b, "    cid == 0 -> return\n")
	// 最后一个参数是 addr：本地 spawn 恒送空串（「这个子不自己成节点」）。
	// 🔴 少给一个参数**不会**报错，而是让后面那组隐式出参指针整体错一位 ——
	// 症状是 `actor-proc.spawn` 一进门就写空指针（实测在 arm64 上是
	// `str x8, [x6]` 且 x6 = 0）。改签名时这一行必须跟着改。
	fmt.Fprintf(&b, "    spid, lk, ok = actor-proc.spawn(%d, '%s', st, mnd, cid, '')\n", spec.id, spec.name)
	fmt.Fprintf(&b, "    ! ok -> return\n")
	// 槽位先落局部再传：`add-child(slot-of(cid), …)` 把一次调用塞进实参位，
	// 实测会让 MIR 在这个位置复用槽、把 `cid`/`spid` 覆盖掉（`h` 于是变成
	// 一个零句柄）。两行写法没有这个形状。
	fmt.Fprintf(&b, "    slot = actor-route.slot-of(cid)\n")
	fmt.Fprintf(&b, "    actor-route.add-child(slot, lk, spid)\n")
	// 监督信息只在 spawn 成功之后登记：这里是「这个子真的起来了」的唯一
	// 时点。登记的内容就是重启所需的全部东西 —— type-id、类型名、**已编码的
	// 初始状态**（重启 = 拿它重放，而不是拿当前状态：运行中的状态在父进程
	// 这边根本不存在）。
	//
	// restart 是 plain enum（全无载荷 ⇒ i64 判别值）。**必须先把字段读进局部
	// 再 match**：`o.restart: { … }` 这种「主语是字段访问」的 surface match
	// 实测不 load 字段，而是把每个臂折成 `臂tag != 0` 的常量比较 —— 于是
	// 第一个臂恒真、第二个臂恒假，最后落到哪个臂取决于臂的排列而不是值。
	// 这不会撞在编译期，只会让「never」被当成「on-failure」，表现成「默认
	// 一直在重启」。
	fmt.Fprintf(&b, "    pol = 0\n")
	fmt.Fprintf(&b, "    pl = o.restart\n")
	fmt.Fprintf(&b, "    pl: {\n")
	fmt.Fprintf(&b, "        never -> pol = 0\n")
	fmt.Fprintf(&b, "\n")
	fmt.Fprintf(&b, "        on-failure -> pol = 1\n")
	fmt.Fprintf(&b, "    }\n")
	// restart-max：0 = 默认 5，负数 = 不重拉。设计 §2.3 的零值约定是「0 走
	// 默认」，所以「显式关掉」只能写 `restart: never` 或负数。
	fmt.Fprintf(&b, "    smax = o.restart-max\n")
	fmt.Fprintf(&b, "    smax == 0 -> smax = %d\n", actorRestartMaxDefault)
	fmt.Fprintf(&b, "    smax < 0 -> smax = 0\n")
	fmt.Fprintf(&b, "    actor-route.record-super(slot, %d, '%s', st, pol, smax)\n", spec.id, spec.name)
	// 世代号先落局部再进实参位：`h = handle(cid, spid, actor-proc.last-gen(), tmo)`
	// 这种「调用塞进实参位」的形状实测会让 MIR 在该位置复用槽，把相邻的
	// cid/spid 覆盖掉（见 actor-route.reserve-child 的注释）。
	fmt.Fprintf(&b, "    hgen = actor-proc.last-gen()\n")
	fmt.Fprintf(&b, "    h = %s(cid, spid, hgen, tmo)\n", handle)
	fmt.Fprintf(&b, "}\n")
	return b.String()
}

// buildActorWorkerMainSource 生成 worker 进程入口（守卫调用的那个函数）。
//
// 这是「合成 main 第一条语句」的目标：命中 --nolang-actor 就接管进程，
// 按 type-id 找到对应的 decode + loop，跑完 exit。未命中返回 false，
// 调用方（main）继续跑顶层语句。
func buildActorWorkerMainSource(specs []actorCodecSpec) string {
	var b strings.Builder
	b.WriteString("; actor-worker-main: worker 进程入口（编译器生成，勿手写）\n")
	b.WriteString("; 合成 main 的第一条语句就是 `actor-worker-main() -> return`。\n")
	b.WriteString("; handled: 本进程是否为 worker（true 时 main 应立即返回）\n")
	b.WriteString("; [actor-worker-main](#actor-worker-main)\n")
	b.WriteString("actor-worker-main = () (handled bool) {\n")
	b.WriteString("    handled = false\n")
	b.WriteString("    _, is-worker = actor-proc.worker-type-id()\n")
	b.WriteString("    ! is-worker -> return\n")
	b.WriteString("    handled = true\n")
	b.WriteString("    tid, _, state, nd, id, ad, link, ok = actor-proc.read-hello()\n")
	b.WriteString("    ! ok -> exit(1)\n")
	// 节点号从 HELLO **继承**：子进程与父属于同一个节点。这正是「节点 =
	// 进程树」这句话在代码里的落点 —— 一个进程树里不可能一半孩子属于别的节点。
	// 不继承的后果是子进程 MY-NODE = 0，它写出的回执 dst-node 也是 0，
	// 远端网关会把回执当本地帧丢进自己的树路由，发起侧只能等逾时。
	b.WriteString("    actor-node.set-my-node(nd)\n")
	// `opts{addr}`：子进程要在自己身上开一个监听端点。**必须在回 ACK 之前**
	// 做完 —— ACK 是父进程认定「这个子起来了」的唯一依据，绑不上却先回了
	// ACK，父进程就会去连一个不存在的地址：调用方看到一次说不清原因的逾时，
	// 而这个子成了没人回收的孤儿。
	//
	// 失败用 exit(4)：父进程那条 `waitpid` 会把它记成 LAST-FAIL = 1004
	// （见 actor-proc 的编码表）。不走 ACK 的 status 通道 —— 「进程退了」
	// 和「握手被拒」是两种事件，混在两个编号空间里反而难读。
	//
	// 绑定监听端点用 bind 而不是 open：节点号是父进程在 HELLO 里给的，这里
	// 不能自己 gen —— 父进程手里的句柄已经按 nd 路由了。
	b.WriteString("    an = ad.len-bytes()\n")
	b.WriteString("    an > 0 -> {\n")
	b.WriteString("        lf, lok = actor-node.bind(ad)\n")
	b.WriteString("        ! lok -> exit(4)\n")
	b.WriteString("        actor-node.set-listen(lf)\n")
	b.WriteString("    }\n")
	// ACK 里回带的 type-id 是 tid 而不是 argv 里的：argv 那个只是命令行里
	// 写的数字，HELLO 里这个是父进程真正要 spawn 的类型，对账要用后者。
	b.WriteString("    aok = actor-proc.ack-ok(link, tid)\n")
	b.WriteString("    ! aok -> exit(5)\n")
	for _, spec := range specs {
		dec := actorCodecFuncName("decode", spec.name)
		loop := actorLoopFuncName(spec.name)
		fmt.Fprintf(&b, "    ; %s（type-id %d）\n", spec.name, spec.id)
		fmt.Fprintf(&b, "    tid == %d -> {\n", spec.id)
		// 每个分支用**独立的**局部名：同一函数里两条臂都声明 `st` 在作用域上
		// 合法，但 MIR 的槽是按名字复用的，第一个分支的 `%leaf` 会串到第二个
		// 分支的 `%relay` 上（实测报「parameter expects %relay but the argument
		// is %leaf」）。加 type-id 后缀零成本。
		fmt.Fprintf(&b, "        st%d, dok%d = %s(state)\n", spec.id, spec.id, dec)
		fmt.Fprintf(&b, "        ! dok%d -> exit(2)\n", spec.id)
		fmt.Fprintf(&b, "        %s(link, id, st%d)\n", loop, spec.id)
		// 事件循环正常结束（STOP / EOF）就是 worker 的终点：exit(0) 必须
		// 写在这个分支里，否则会落到下面的「未知 type-id」exit(3)。
		fmt.Fprintf(&b, "        exit(0)\n")
		fmt.Fprintf(&b, "    }\n")
	}
	b.WriteString("    ; 未知 type-id：协议不匹配，直接退出而不是空转\n")
	b.WriteString("    exit(3)\n")
	b.WriteString("}\n")
	return b.String()
}

// wrapAddExpr 生成一个「回绕加法」表达式。
//
// Nolang 的整数算术一律是 ?T，`#{overflow=wrap}` 只改溢出时的值、不消掉
// option，所以每个偏移累加都要显式消费。生成代码里内联 match 而不是调
// actor-link.add-wrap：codec 只依赖 actor-wire（编解码层），不该为了一个
// 加法把链路层拖进来。
func wrapAddExpr(a, b string) string {
	return fmt.Sprintf("%s + %s: {\n        ok -> it\n        -> %s\n    }", a, b, a)
}

// parseGeneratedActorCodec 把生成的源码解析成语句。
//
// 用 parser 而不是手工构造 AST：codec 里全是 match / 字段赋值 / 方法调用，
// 手工拼 AST 的代码量会十倍于生成的源码，且 parser 一改降糖形状就静默错位。
func parseGeneratedActorCodec(fileName, src string) ([]parser.Statement, error) {
	p := parser.New(lexer.NewCached(fileName, src))
	prog := p.ParseProgram()
	if len(prog.Errors) > 0 {
		return nil, fmt.Errorf("internal: generated actor codec %s does not parse: %v\n--- source ---\n%s", fileName, prog.Errors, src)
	}
	return prog.Statements, nil
}

// injectActorCodecs 为编译单元里的每个 #{actor} 类型生成 codec 并加入 merged。
//
// 与守卫注入同一时机（std 按需载入之前）：生成的函数体引用 actor-wire，
// 而 actor-wire 的加载靠引用扫描发现。
func (a *compileAssembly) injectActorCodecs() error {
	if a.actorCodecsInjected {
		return nil
	}
	specs, err := collectActorCodecSpecs(a.merged)
	if err != nil {
		return err
	}
	if len(specs) == 0 {
		if s2, err2 := collectActorCodecSpecs(a.program); err2 == nil {
			specs = s2
		} else {
			return err2
		}
	}
	if len(specs) == 0 {
		return nil
	}
	var added []parser.Statement
	for _, spec := range specs {
		src := buildActorCodecSource(spec) + "\n" + buildActorLoopSource(spec)
		src += "\n" + buildActorHandleCtorSource(spec)
		src += "\n" + buildActorWireHandleSource(spec)
		src += "\n" + buildActorSpawnSource(spec)
		src += "\n" + buildActorStopSource(spec)
		src += "\n" + buildActorSyncSource(spec)
		// 每个方法的参数解码函数与回执编码函数各一份：方法参数/结果型别
		// 各不相同，共用一份需要运行期反射。
		for _, m := range spec.methods {
			if len(m.params) > 0 {
				src += "\n" + buildActorMethodDecodeSource(spec, m)
			}
			src += "\n" + buildActorReplySource(spec, m)
			// 发送侧：实参编码 + 回执解码 + 发送函数（P1-g）。
			src += "\n" + buildActorPackSource(spec, m)
			src += "\n" + buildActorUnpackSource(spec, m)
			src += "\n" + buildActorSendSource(spec, m)
		}
		if os.Getenv("NOLANG_ACTOR_CODEC_DUMP") != "" {
			fmt.Fprintf(os.Stderr, "--- generated codec for %s ---\n%s\n", spec.name, src)
		}
		stmts, err := parseGeneratedActorCodec("actor-codec-"+spec.name+".no", src)
		if err != nil {
			return err
		}
		added = append(added, stmts...)
	}
	mainSrc := buildActorWorkerMainSource(specs)
	if os.Getenv("NOLANG_ACTOR_CODEC_DUMP") != "" {
		fmt.Fprintf(os.Stderr, "--- generated worker main ---\n%s\n", mainSrc)
	}
	mainStmts, err := parseGeneratedActorCodec("actor-worker-main.no", mainSrc)
	if err != nil {
		return err
	}
	added = append(added, mainStmts...)
	a.merged.Statements = append(a.merged.Statements, added...)
	a.actorCodecsInjected = true
	return nil
}
