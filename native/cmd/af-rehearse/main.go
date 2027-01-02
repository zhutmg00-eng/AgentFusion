// Command af-rehearse verifies an offline copy. Activation is opt-in and only
// projects explicitly selected historic data into a new, separate desktop.
package main

import (
	"agentfusion/native/internal/kernel/persistence"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
)

func main() {
	src := flag.String("source", "", "已停机、检查点完成的双库副本绝对路径")
	out := flag.String("out", "", "全新输出目录绝对路径")
	activate := flag.Bool("activate", false, "在新输出目录下额外创建可继续对话的 desktop；不覆盖现有目录")
	project := flag.String("project", "", "明确选定的旧项目 ID；使用 @unassigned 选择未归属会话")
	provider := flag.String("provider", "", "目标提供商，不接受旧密钥")
	base := flag.String("base", "", "新提供商接口地址；不发送网络请求")
	model := flag.String("model", "", "明确选择的目标模型")
	protocol := flag.String("protocol", "", "目标模型协议")
	flag.Parse()
	if *src == "" || *out == "" || flag.NArg() != 0 || *activate && (*project == "" || *provider == "" || *model == "" || *protocol == "") || !*activate && (*project != "" || *provider != "" || *base != "" || *model != "" || *protocol != "") {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var r any
	var e error
	if *activate {
		pid := *project
		if pid == "@unassigned" {
			pid = ""
		}
		r, e = persistence.ImportOfflineDesktop(ctx, *src, *out, persistence.DesktopImportOptions{Project: pid, Provider: *provider, Endpoint: *base, Model: *model, Protocol: *protocol})
	} else {
		r, e = persistence.RehearseMigration(ctx, *src, *out)
	}
	if w := json.NewEncoder(os.Stdout).Encode(r); e != nil || w != nil {
		fmt.Fprintln(os.Stderr, "操作未发布；查看报告中的阶段，原目录保持不变。")
		os.Exit(1)
	}
}
