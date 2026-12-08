//go:generate ../../../tools/readme_config_includer/generator
package time_field

import (
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/filter"
	"github.com/influxdata/telegraf/internal"
	"github.com/influxdata/telegraf/plugins/processors"
)

// hasGlobMeta 判断字符串是否包含 glob 通配符。
// gobwas/glob 支持的元字符为 * ? [ 三类。
func hasGlobMeta(s string) bool { return strings.ContainsAny(s, "*?[") }

//go:embed sample.conf
var sampleConfig string

const (
	onErrorDropField  = "drop_field"  // 解析失败时移除该字段，保留 metric
	onErrorDropMetric = "drop_metric" // 解析失败时丢弃整条 metric
	onErrorKeep       = "keep"        // 解析失败时保留原始（未转换）值
)

// Mapping 定义一条"指定 metric 下哪些字段按什么格式转换为 time.Time"的规则。
//
// 各字段含义见 sample.conf 内注释。
// nameMatcher / fieldMatcher / location 由 Init() 编译填充，不从 TOML 直接读取。
type Mapping struct {
	Name     string   `toml:"name"`           // 匹配的 metric 名，支持 glob，空 = 匹配所有
	Fields   []string `toml:"fields"`         // 要转换的字段名列表，支持 glob
	Format   string   `toml:"source_format"`  // 源时间格式（"unix"/"unix_ms"/"unix_us"/"unix_ns" 或 Go time layout）
	Timezone string   `toml:"source_timezone"` // 当 Format 不含时区时使用的时区，默认 "UTC"

	nameMatcher  filter.Filter // 编译后的 metric 名称匹配器；nil 表示匹配所有
	fieldMatcher filter.Filter // 编译后的字段名匹配器
	location     *time.Location // 解析后的时区对象
}

// TimeField 是 time_field processor 的运行时结构。
//
// 支持的配置形态（可共存）：
//   - 顶层 fields / source_format：兜底规则，对所有 metric 生效。
//   - [[processors.time_field.mapping]] 块：按 metric 名精确匹配或 glob 匹配的规则；
//     优先级高于顶层规则——mapping 认领过的字段，顶层不再重试。
//
// 内部组织：
//   - byName:        精确 metric 名的 mapping，O(1) 查表。
//   - globMappings:  名字含 glob 通配符的 mapping，按声明顺序线性扫描。
//   - catchAll:      名字为空的 mapping，无条件命中。
//   - fallback:      顶层规则编译后的单条 Mapping。
//
// 分类在 Init() 完成，convert() 热路径只需一次 map 查询 + 少量 glob 扫描。
type TimeField struct {
	Mappings []Mapping `toml:"mapping"` // 按 metric 名的映射规则列表

	Fields   []string `toml:"fields"`          // 顶层兜底规则：要转换的字段
	Format   string   `toml:"source_format"`   // 顶层兜底规则：源时间格式
	Timezone string   `toml:"source_timezone"` // 顶层兜底规则：时区

	OnError string `toml:"on_error"` // 解析失败策略，全局生效

	Log telegraf.Logger `toml:"-"` // 由 telegraf 框架注入

	// 以下字段由 Init() 填充，不从 TOML 读取
	byName       map[string][]*Mapping // 精确 metric 名 → 匹配的规则列表
	globMappings []*Mapping            // name 含 glob 通配符的规则，按配置顺序
	catchAll     []*Mapping            // name 为空的规则，匹配所有 metric
	fallback     *Mapping              // 顶层规则编译结果
}

func (*TimeField) SampleConfig() string {
	return sampleConfig
}

// Init 校验配置、编译 filter、按 name 类型将 mapping 分桶。
//
// 分桶逻辑：
//   - name 为空        → catchAll
//   - name 含 *?[      → globMappings（保留 nameMatcher 做运行时匹配）
//   - name 为精确字符串 → byName[name]（运行时 O(1) 命中）
func (t *TimeField) Init() error {
	// 校验 on_error
	switch t.OnError {
	case "":
		t.OnError = onErrorDropField
	case onErrorDropField, onErrorDropMetric, onErrorKeep:
	default:
		return fmt.Errorf("invalid on_error %q", t.OnError)
	}

	// 编译顶层兜底规则
	if len(t.Fields) > 0 || t.Format != "" || t.Timezone != "" {
		fb, err := compileMapping(Mapping{
			Fields:   t.Fields,
			Format:   t.Format,
			Timezone: t.Timezone,
		}, "top-level")
		if err != nil {
			return err
		}
		t.fallback = &fb
	}

	// 编译 mapping 并按 name 类型分桶
	hasAny := false
	for i, m := range t.Mappings {
		compiled, err := compileMapping(m, fmt.Sprintf("mapping %d", i))
		if err != nil {
			return err
		}
		hasAny = true

		switch {
		case m.Name == "":
			// 空 name = 通配所有 metric
			t.catchAll = append(t.catchAll, &compiled)
		case hasGlobMeta(m.Name):
			// 含 glob 元字符，运行时需线性扫描 nameMatcher
			t.globMappings = append(t.globMappings, &compiled)
		default:
			// 精确字符串，直接入 map 实现 O(1) 查找
			if t.byName == nil {
				t.byName = make(map[string][]*Mapping)
			}
			t.byName[m.Name] = append(t.byName[m.Name], &compiled)
		}
	}

	// 至少要有一种规则，否则 processor 空转
	if t.fallback == nil && !hasAny {
		return errors.New("at least one of top-level fields/source_format or [[mapping]] must be configured")
	}
	return nil
}

// compileMapping 对一条 Mapping 做编译期准备工作：
//   - 校验 fields / format 非空
//   - 解析时区
//   - 编译字段名 filter（支持 glob）
//   - 如果 Name 非空，编译 metric 名 filter
func compileMapping(m Mapping, label string) (Mapping, error) {
	if len(m.Fields) == 0 {
		return m, fmt.Errorf("%s: fields must not be empty", label)
	}
	if m.Format == "" {
		return m, fmt.Errorf("%s: source_format must be set", label)
	}

	// 时区：未指定时默认 UTC
	tz := m.Timezone
	if tz == "" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return m, fmt.Errorf("%s: invalid source_timezone %q: %w", label, m.Timezone, err)
	}
	m.location = loc

	fm, err := filter.Compile(m.Fields)
	if err != nil {
		return m, fmt.Errorf("%s: compiling field filter failed: %w", label, err)
	}
	m.fieldMatcher = fm

	// 仅当 Name 非空时才编译 name 匹配器；nil 的 nameMatcher 表示"匹配所有"
	if m.Name != "" {
		nm, err := filter.Compile([]string{m.Name})
		if err != nil {
			return m, fmt.Errorf("%s: compiling name filter failed: %w", label, err)
		}
		m.nameMatcher = nm
	}
	return m, nil
}

// Apply 是 telegraf processor 的入口。对每条 metric 执行转换，返回处理后的 metric 列表。
func (t *TimeField) Apply(in ...telegraf.Metric) []telegraf.Metric {
	out := make([]telegraf.Metric, 0, len(in))
	for _, m := range in {
		if t.convert(m) {
			out = append(out, m)
		} else {
			m.Drop() // on_error = drop_metric 时整条丢弃
		}
	}
	return out
}

// resolve 根据 metric 名查找所有匹配的 Mapping。
//
// 查找顺序：
//  1. byName 精确匹配（O(1)）
//  2. globMappings 线性扫描（仅含 glob 的条目，大部分场景下为空或极少）
//  3. catchAll 无条件追加（空 name 的规则）
//
// 返回的切片元素为指针，调用方不得修改其指向的内容。
func (t *TimeField) resolve(name string) []*Mapping {
	var out []*Mapping

	// 精确命中：当 mapping 数量很大（如 200+）时，这是性能瓶颈的消除点。
	if t.byName != nil {
		out = append(out, t.byName[name]...)
	}

	// glob 扫描：只有 name 含通配符的 mapping 才走到这里。
	for _, r := range t.globMappings {
		if r.nameMatcher.Match(name) {
			out = append(out, r)
		}
	}

	// 通配规则无条件追加。
	out = append(out, t.catchAll...)
	return out
}

// convert 对单条 metric 执行所有匹配的 mapping 规则 + 顶层兜底规则。
//
// 执行流程：
//  1. resolve 找出所有匹配当前 metric 名的 mapping
//  2. 逐条 applyRule，已转换的字段在后续规则中自动跳过
//  3. 若有顶层兜底规则，将 mapping 已认领的字段加入 excluded 集合，避免重复处理
//  4. applyRule 应用兜底规则（仅处理 excluded 之外的字段）
//
// 返回 false 表示应丢弃整条 metric（仅当某条规则的 on_error=drop_metric 且解析失败时）。
func (t *TimeField) convert(m telegraf.Metric) bool {
	matched := t.resolve(m.Name())

	// 逐条应用匹配的 mapping 规则
	for _, r := range matched {
		if !t.applyRule(m, r, nil) {
			return false // drop_metric
		}
	}

	// 顶层兜底规则：只处理未被任何 mapping 认领的字段
	if t.fallback != nil {
		// 构建 excluded 集合——任何匹配的 mapping 的 fieldMatcher 覆盖到的字段名。
		// 注意：即使 mapping 因解析失败保留了原始值（on_error=keep），
		// 该字段仍被视为"已认领"，顶层不再重试。
		var excluded map[string]struct{}
		if len(matched) > 0 {
			excluded = make(map[string]struct{})
			for _, f := range m.FieldList() {
				for _, r := range matched {
					if r.fieldMatcher.Match(f.Key) {
						excluded[f.Key] = struct{}{}
						break // 一个字段被任意一条 mapping 认领即跳过
					}
				}
			}
		}
		if !t.applyRule(m, t.fallback, excluded) {
			return false
		}
	}
	return true
}

// applyRule 用单条 Mapping 规则处理 metric 的字段。
//
// 处理逻辑：
//   - 跳过 excluded 中的字段（已被更高优先级的 mapping 认领）
//   - 跳过不匹配 fieldMatcher 的字段
//   - 跳过已经是 time.Time 的字段（幂等，避免已转换字段被重新解析）
//   - 对匹配的字段调用 internal.ParseTimestamp 做转换
//   - 转换成功：AddField 原地替换为 time.Time 值
//   - 转换失败：根据 on_error 策略处理
//
// 先将待处理字段快照到 pending 切片再逐个处理，因为 RemoveField 会移动底层
// slice，AddField 可能触发扩容，直接遍历 fieldList 会漏元素或越界。
func (t *TimeField) applyRule(m telegraf.Metric, r *Mapping, excluded map[string]struct{}) bool {
	type kv struct {
		key   string
		value interface{}
	}

	// 快照待转换字段（避免遍历过程中 slice 移位/扩容导致的问题）
	var pending []kv
	for _, f := range m.FieldList() {
		if _, skip := excluded[f.Key]; skip {
			continue
		}
		if !r.fieldMatcher.Match(f.Key) {
			continue
		}
		// 已经是 time.Time 则跳过——幂等保证，也防止重复解析报错
		if _, ok := f.Value.(time.Time); ok {
			continue
		}
		pending = append(pending, kv{f.Key, f.Value})
	}

	for _, f := range pending {
		ts, err := internal.ParseTimestamp(r.Format, f.value, r.location)
		if err != nil {
			t.Log.Debugf("metric %q field %q parse failed: %v", m.Name(), f.key, err)
			switch t.OnError {
			case onErrorDropMetric:
				return false // 丢弃整条 metric
			case onErrorKeep:
				// 保留原始值，不做任何修改
			default:
				m.RemoveField(f.key) // drop_field：移除该字段
			}
			continue
		}
		// AddField：key 已存在时原地更新 value，不存在时追加
		m.AddField(f.key, ts)
	}
	return true
}

func init() {
	processors.Add("time_field", func() telegraf.Processor {
		return &TimeField{}
	})
}
