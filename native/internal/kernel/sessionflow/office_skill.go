package sessionflow

import (
	"strings"

	"agentfusion/native/internal/kernel/officeskills"
)

// officeSkillSpec offers the built-in office guides (PDF, Word, PowerPoint,
// Excel) to the main agent. They are not listed in the skills UI; the model
// reads one when a task needs it.
func officeSkillSpec() M {
	var names []string
	var b strings.Builder
	b.WriteString("读取内置的办公文档操作指南（含可直接运行的脚本）。创建或修改文档前先读对应指南；file 可读取指南里提到的其他文件（如 FORMS.md、REFERENCE.md）。可用指南：")
	for _, g := range officeskills.List() {
		names = append(names, g.Name)
		d := []rune(g.Description)
		if len(d) > 180 {
			d = append(d[:180], '…')
		}
		b.WriteString("\n- " + g.Name + "：" + string(d))
	}
	return spec("read_skill", b.String(), M{
		"name": M{"type": "string", "enum": names},
		"file": M{"type": "string"},
	}, "name")
}

func (v *Server) readOfficeSkill(call M) M {
	args := o(call["args"])
	dir, e := officeskills.Materialize(v.root)
	if e != nil {
		return toolResult(call, "内置指南暂不可用："+e.Error(), true)
	}
	out, e := officeskills.Read(dir, s(args["name"]), s(args["file"]))
	if e != nil {
		return toolResult(call, e.Error(), true)
	}
	return toolResult(call, out, false)
}
