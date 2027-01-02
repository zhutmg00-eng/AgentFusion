// 视图模型 · 输入相关：思考强度、检查器标签、流式目标、草稿。

package views

import ()

// Effort 是本轮思考强度。
type Effort int

const (
	// EffortLow 是低。
	EffortLow Effort = iota
	// EffortMedium 是中。
	EffortMedium
	// EffortHigh 是高。
	EffortHigh
	// EffortDefault 是默认（省略 thinking_level，兼容不支持按轮调整思考强度的模型）。
	EffortDefault
)

// EffortLevels 是供分段与单选控件使用的全部档位。
var EffortLevels = []Effort{EffortDefault, EffortLow, EffortMedium, EffortHigh}

// String 是档位的显示文字。
func (e Effort) String() string {
	switch e {
	case EffortDefault:
		return "默认"
	case EffortLow:
		return "低"
	case EffortHigh:
		return "高"
	default:
		return "中"
	}
}

// Hint 是一句说明，提示这是本轮（本次提交）的思考强度。
func (e Effort) Hint() string {
	switch e {
	case EffortDefault:
		return "使用模型默认思考强度（兼容所有模型）"
	case EffortLow:
		return "本轮思考强度低，回答更快"
	case EffortHigh:
		return "本轮思考强度高，耗时更长"
	default:
		return "本轮思考强度中"
	}
}

// InspectorTab 是检查器的标签页：文件、上下文与改动。
type InspectorTab int

const (
	// InspectorFiles 列出输入资料与交付物。
	InspectorFiles InspectorTab = iota
	// InspectorContext 显示上下文水位与用量。
	InspectorContext
	// InspectorChanges 显示本轮项目改动与逐行对比（AF03）。
	InspectorChanges
)

// String 是标签页标题。
func (t InspectorTab) String() string {
	switch t {
	case InspectorContext:
		return "上下文"
	case InspectorChanges:
		return "改动"
	default:
		return "文件"
	}
}

// Live 是最后一条流式正文的目标与文本。字段可比，因此用普通信号即可。
type Live struct {
	BlockID string
	Text    string
	Done    bool
}

// LiveActivity 描述当前运行回合的实时阶段、字节/字数进度与耗时，供实时流程条使用。
type LiveActivity struct {
	SessionID   string
	TurnID      string
	Phase       string
	Step        int
	MaxSteps    int
	Tool        string
	Target      string
	Bytes       int
	Chars       int
	Attempt     int
	MaxAttempts int
	PhaseSec    int
	TurnSec     int
	IdleSec     int
}

// NewTaskKey 是新任务草稿在 Draft 里的键（新任务没有会话 ID）。
const NewTaskKey = "\x00new-task"

// Draft 按目标隔离草稿：键是会话 ID，新任务用 NewTaskKey。
// 只有调用方收到成功响应后才 Clear——视图与模型都不主动清空草稿。
type Draft struct{ by map[string]string }

// NewDraft 创建空的草稿表。
func NewDraft() *Draft { return &Draft{by: map[string]string{}} }

// Get 读取某个目标的草稿。
func (d *Draft) Get(key string) string {
	if d == nil {
		return ""
	}
	return d.by[key]
}

// Set 保存某个目标的草稿。
func (d *Draft) Set(key, text string) {
	if d == nil {
		return
	}
	if text == "" {
		delete(d.by, key)
		return
	}
	d.by[key] = text
}

// Clear 清掉某个目标的草稿（提交成功、或用户手动清空）。
func (d *Draft) Clear(key string) {
	if d == nil {
		return
	}
	delete(d.by, key)
}
