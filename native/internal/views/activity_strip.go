// 实时流程状态条：运行中显示在输入框上方，让用户一眼看出当前步骤、阶段、流式字节进度与实时耗时，
// 不再在 30–60 秒大工具调用生成或 AI 自动审阅期间误以为界面卡死。空闲时完全隐藏（零帧）。

package views

import (
	"fmt"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// liveActivityStrip 渲染输入区上方的单行实时进度条。
// 当审批卡或提问卡已经占据输入区上方时隐藏，避免双重状态条叠压时间轴高度。
func liveActivityStrip(m *Model) {
	visible := ui.NewMemo(func() bool {
		d := m.Detail.Get()
		return d != nil && d.Running() && len(d.Approvals) == 0 && len(d.Asks) == 0
	})
	ui.Show(visible.Get, func() {
		headline := func() string {
			d := m.Detail.Get()
			if d == nil {
				return ""
			}
			a := m.LiveActivity.Get()
			if a.SessionID != "" && a.SessionID != d.ID {
				a = LiveActivity{}
			}
			return FormatActivityHeadline(d, a)
		}
		meta := func() string {
			d := m.Detail.Get()
			if d == nil {
				return ""
			}
			a := m.LiveActivity.Get()
			if a.SessionID != "" && a.SessionID != d.ID {
				a = LiveActivity{}
			}
			return FormatActivityMeta(a)
		}
		ui.Row().Label("当前执行流程").Style(
			components.HRow, s.Gap(components.SpaceS),
			s.Padding(components.SpaceXSPlus, components.SpaceM),
			s.Background(components.WashColor),
			s.BorderWidth(1), s.BorderColor(components.DividerColor),
			s.Radius(components.RadiusControl),
			s.Shrink(0), s.MinWidth(0),
		).Children(func() {
			components.QuietDot(components.ToneRunning, components.DotSize)
			ui.Text(headline).Tooltip(headline).Unselectable().Style(
				components.SmallText, s.TextColor(components.TextColor),
				s.SingleLine(true), s.Grow(1), s.Basis(0), s.MinWidth(0),
			)
			ui.Text(meta).Unselectable().Style(
				components.MetaText, components.NumericText, s.NoWrap(true), s.Shrink(0),
			)
		})
	})
}

// FormatActivityHeadline 把当前实时阶段格式化为人可读的一行流程说明。
func FormatActivityHeadline(d *SessionDetail, a LiveActivity) string {
	if d != nil && d.Stopping {
		return "正在停止本轮，等待当前操作安全收尾…"
	}
	stepPrefix := ""
	if d != nil && d.Swarm != nil && d.Swarm.Running() {
		stepPrefix = "Orchestrator · "
	}
	if a.Step > 0 {
		stepPrefix += "第 " + itoa(a.Step) + " 步 · "
	}
	toolAction := func(tool, verb string) string {
		label := friendlyToolName(tool)
		sep := " "
		if strings.HasSuffix(verb, "：") {
			sep = ""
		}
		if a.Target != "" {
			return verb + sep + label + "（" + a.Target + "）"
		}
		return verb + sep + label
	}
	switch a.Phase {
	case "model_wait":
		return stepPrefix + "等待模型响应"
	case "thinking":
		return stepPrefix + "正在深度思考"
	case "tool_generating":
		if a.Tool != "" {
			return stepPrefix + toolAction(a.Tool, "正在生成调用参数：")
		}
		return stepPrefix + "正在生成工具调用"
	case "approval_review":
		if a.Tool != "" {
			return stepPrefix + "AI 自动审阅 " + friendlyToolName(a.Tool)
		}
		return stepPrefix + "AI 自动审阅中"
	case "tool_running":
		if a.Tool != "" {
			return stepPrefix + toolAction(a.Tool, "正在执行")
		}
		return stepPrefix + "正在执行工具"
	case "compacting":
		return stepPrefix + "正在整理压缩上下文摘要"
	case "replying":
		return stepPrefix + "正在输出回复"
	case "retrying":
		if a.Attempt > 0 && a.MaxAttempts > 0 {
			return fmt.Sprintf("连接重试中（第 %d/%d 次）", a.Attempt, a.MaxAttempts)
		}
		return "正在重试模型连接"
	}
	if d != nil && len(d.Asks) > 0 {
		return "等待你的回答"
	}
	if d != nil && len(d.Approvals) > 0 {
		return "等待你的审批确认"
	}
	return "正在执行本轮任务…"
}

// FormatActivityMeta 把实时字节/字数进度与跳秒耗时拼成右侧紧凑指标。
func FormatActivityMeta(a LiveActivity) string {
	var parts []string
	switch a.Phase {
	case "tool_generating":
		if a.Bytes > 0 {
			parts = append(parts, "已接收 "+formatByteProgress(a.Bytes))
		}
	case "thinking":
		if a.Chars > 0 {
			parts = append(parts, "已思考 "+itoa(a.Chars)+" 字")
		}
	case "replying":
		if a.Chars > 0 {
			parts = append(parts, "已输出 "+itoa(a.Chars)+" 字")
		}
	}
	if a.PhaseSec > 0 {
		parts = append(parts, "本步 "+TurnDurationLabel(time.Duration(a.PhaseSec)*time.Second))
	}
	if a.TurnSec > 0 && a.TurnSec != a.PhaseSec {
		parts = append(parts, "总计 "+TurnDurationLabel(time.Duration(a.TurnSec)*time.Second))
	}
	if a.IdleSec >= 15 && (a.Phase == "model_wait" || a.Phase == "approval_review" || a.Phase == "compacting") {
		parts = append(parts, "等待上游响应")
	}
	return strings.Join(parts, " · ")
}

func formatByteProgress(n int) string {
	if n < 1024 {
		return itoa(n) + " B"
	}
	return fmt.Sprintf("%.1f KB", float64(n)/1024)
}

func friendlyToolName(tool string) string {
	switch strings.TrimSpace(tool) {
	case "read":
		return "读取文件"
	case "read_document":
		return "读取文档"
	case "read_skill":
		return "查阅内置指南"
	case "write":
		return "写入文件"
	case "edit":
		return "编辑文件"
	case "ls":
		return "列目录"
	case "grep":
		return "搜索文本"
	case "find":
		return "查找文件"
	case "powershell":
		return "PowerShell 命令"
	case "bash":
		return "Shell 命令"
	case "task_file_save":
		return "保存交付文件"
	case "subagent":
		return "子代理"
	case "swarm_add_worker":
		return "派发子智能体"
	case "swarm_finish":
		return "确认协作收尾"
	case "board_post":
		return "更新协作看板"
	case "board_read", "swarm_wait", "swarm_start":
		return "查看协作看板"
	case "ask_user":
		return "向你确认"
	default:
		return tool
	}
}
