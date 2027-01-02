# 内置办公指南

桌面端主代理有一个 `read_skill` 工具，按需读取内置的 PDF / Word（docx）/ PowerPoint（pptx）/ Excel（xlsx）操作指南。它们不出现在设置 · 技能里，用户无需操作。

- 来源：[anthropics/skills](https://github.com/anthropics/skills) 的 docx、pdf、pptx、xlsx（Apache-2.0，commit 719bc4d），原样收录在 `native/internal/kernel/officeskills/skills/`；三份相同的 `scripts/office` 只存一份（`_shared/office`）。
- 首次调用时解压到 `<数据根>/builtin-skills/<内容哈希>/`，脚本可以直接用 shell 运行；内容变化后自动换新目录并清理旧版本。
- 工具返回指南正文，并附上：指南目录的绝对路径、相对路径的换算方式、"产物写在工作区"、"这是用户电脑不是沙箱：缺包 pip install --user，没有 LibreOffice/Node 就换方法"、"不要向用户提及技能本身"。
- `file` 参数可读取指南目录内的其他文本文件（如 FORMS.md），不能越出该目录。
- 系统提示只加了一句：创建、编辑、转换办公文档或做复杂处理前先读对应指南；只读内容直接用 read / read_document。

更新：把新版的四个目录覆盖进 `skills/`，删掉 docx/pptx/xlsx 下的 `scripts/office` 并用 docx 的那份替换 `_shared/office`，跑 `go test ./internal/kernel/officeskills/`。
