// Actions：视图向外发出的全部回调（由 app 层注入；视图本身不做 I/O）。

package views

import (
	"context"

	"github.com/egoist/mygo/ui"
)

// Actions 是视图上抛给入口的动作回调。
//
// 视图不在内部假装任何决定已经生效：提交、停止、验收、审批裁决、设置保存、
// 删除与重命名都只调用这里，由入口发请求、等服务确认、再更新 Model。
// 没有接线时（回调为 nil）点击什么都不发生，界面也不会自己改状态。
type Actions struct {
	// OnSubmit 提交追问（或在未提供 OnCreateTask 时提交新任务）。
	// 只有服务端受理成功后，调用方才 ClearDraft。
	OnSubmit func(text, markdown string)
	// OnSubmitFull 提交携带图片 / `@` 引用 / 视觉策略或重确认标记的追问（AF01 / AF02）。
	OnSubmitFull func(req MessageSubmit)
	// OnCreateTask 提交新任务表单（含预设、项目、标题、资料条、思考强度、图片与引用）。
	OnCreateTask func(req NewTaskSubmit)
	// OnPickAttachments 打开系统文件对话框选择并校验参考资料。
	OnPickAttachments func()
	// OnPickImages 打开系统文件对话框选择 PNG/JPEG 图片附件（AF01）。
	OnPickImages func()
	// OnAddImageFiles 异步读取并校验拖入或剪贴板复制的 PNG/JPEG 文件路径（AF01，视图不做磁盘 I/O）。
	OnAddImageFiles func(paths []string)
	// LoadSessionImageThumb 加载已发送会话图片的缩略图或预览图，重启后可回看（AF01）。
	LoadSessionImageThumb func(ctx context.Context, sessionID, fileID string) *ui.Bitmap
	// SearchReferences 搜索 `@` 候选材料（项目文件、会话文件、已交付产物版本）（AF02）。
	SearchReferences func(ctx context.Context, projectID, sessionID, query string) ([]ReferenceCandidate, error)
	// ResolveReference 校验并锁定一条 `@` 引用的行范围与内容摘要（AF02）。
	ResolveReference func(ctx context.Context, projectID, sessionID string, ref DraftReference) (DraftReference, error)
	// OnOpenDiff 打开本轮项目改动的逐行对比弹窗（AF03）。
	OnOpenDiff func(turnID, entryID string)
	// OnRevalidateGoal 把某条 Goal 验收标准标记为过期需重新验证（AF04）。
	OnRevalidateGoal func(criterionID string)
	// OnRestoreSwarm 还原最近一次分稿模式 swarm 改动过的项目文件（docs/SWARM.md）。
	OnRestoreSwarm func()
	// OnStop 停止当前回合（需要从快照取得 turn_id，由入口决定）。
	OnStop            func()
	OnCancelAdmission func(attempt string)
	// OnAccept 验收当前会话。
	OnAccept func()
	// OnDeleteSession 确认删除某个会话（DELETE /api/sessions/:id）。
	OnDeleteSession func(id string)
	// OnRenameSession 重命名某个会话（PATCH /api/sessions/:id {title}）。
	OnRenameSession func(id, title string)
	// OnApproval 上报一条审批裁决：请求 ID 与决定。
	OnApproval func(id string, d ApprovalDecision)
	// OnNewTask 开始新任务。
	OnNewTask func()
	// OnSelectSession 切换到某个会话（模型已切好，入口去拉最新快照）。
	OnSelectSession func(id string)
	// OnSelectProject 项目筛选变化（模型已改好，入口可按需刷新）。
	OnSelectProject func(id string)
	// OnAddProject 打开系统文件夹选择框，把选中的本地文件夹注册为项目
	//（POST /api/projects）。取消选择没有副作用；结果写入模型的
	// WorkbenchNotice / WorkbenchError 反馈信号。
	OnAddProject func()
	// OnAnswerAsk 回答一条挂起的 ask_user 提问（POST /api/sessions/:id/asks/:askId/answer），
	// 答案注入原回合，问题消失时释放对应草稿。
	OnAnswerAsk func(askID, text string)
	// OnApprovePlan 提交当前展示的计划版本并启动执行。
	OnApprovePlan func()
	// OnRefresh 重试连接或重新拉取快照。
	OnRefresh func()
	// OnOpenSettings 打开设置（默认打开模型连接区）。
	OnOpenSettings func()
	// OnOpenSettingsSection 打开设置并定位到指定区。
	OnOpenSettingsSection func(sec SettingsSection)
	// OnSelectSettingsSection 在设置弹窗内切换分区（模型已切好，入口按需预取该区数据）。
	OnSelectSettingsSection func(sec SettingsSection)
	// OnSaveConnection 保存模型连接配置（apiKey==nil 保留现有密钥；"" 清除；非空写入/替换）。
	OnSaveConnection func(provider, gatewayURL string, apiKey *string)
	// OnSaveAuxSettings 保存辅助模型配置（PUT /api/settings {aux:...}，BUG-05）。
	OnSaveAuxSettings func(req AuxSettingsSubmit)
	// OnSelectModel 设置默认模型（PUT /api/settings {model}）。
	OnSelectModel func(modelID string)
	// OnRefreshModels 刷新模型目录（POST /api/models/refresh + GET /api/models）。
	OnRefreshModels func()
	// OnVerifyModel 显式验证手动模型 ID（POST /api/models/verify）。
	OnVerifyModel func(modelID string)
	// OnSetApprovalMode 切换审批模式（PUT /api/approval/mode）。
	OnSetApprovalMode func(mode string)
	// OnCheckUpdate 显式检查版本更新（GET /api/update/status）。
	OnCheckUpdate func()

	// Subagents
	OnRefreshSubagents func() // GET /api/agents
	// Skills
	OnRefreshSkills       func()                    // GET /api/skills + /api/skills/proposals
	OnReviewSkillProposal func(id, decision string) // POST /api/skills/proposals/:id/review {decision}
	OnAdoptSkillProposal  func(id string)           // POST /api/skills/proposals/:id/adopt
	// Memory
	OnRefreshMemory func()                                       // GET /api/memory
	OnSearchMemory  func(query string)                           // GET /api/memory/search?q=
	OnAddMemory     func(content string, pinned bool)            // POST /api/memory
	OnUpdateMemory  func(id string, content string, pinned bool) // PUT /api/memory/:id
	OnDeleteMemory  func(id string)                              // DELETE /api/memory/:id
	// Extensions
	OnRefreshExtensions func()                           // GET /api/mcp + GET /api/plugins
	OnReloadMCP         func()                           // POST /api/mcp/reload
	OnReloadPlugins     func()                           // POST /api/plugins/reload
	OnAddMCPServer      func(name, command, args string) // POST /api/mcp/servers
	OnRemoveMCPServer   func(name string)                // DELETE /api/mcp/servers/:name
	OnToggleMCPServer   func(name string, enable bool)   // POST /api/mcp/servers/:name/(connect|disconnect)
	OnInstallPlugin     func(sourceDir string)           // POST /api/plugins/install
	OnRemovePlugin      func(id string)                  // DELETE /api/plugins/:id
	// Automation
	OnRefreshAutomation func() // GET /api/automation/status?refresh=1
	OnAutomationKill    func() // POST /api/automation/kill {stopped:true}
	OnAutomationResume  func() // POST /api/automation/kill {stopped:false} 清除紧急停止
	// OnToggleTheme 切换明暗主题。
	OnToggleTheme func()
	// OnOpenFile 打开检查器里的文件预览。
	OnOpenFile func(id string)
	// LoadPreview 由 MyGo 异步调用，切换文件或关闭预览时取消请求。
	LoadPreview    func(ctx context.Context, sessionID, fileID string) Preview
	LoadDocument   func(context.Context, DocumentFile) (*DocumentContent, error)
	ExportDocument func(DocumentFile, bool) (string, error)
	// OnChangeEffort 本轮思考强度变化。
	OnChangeEffort func(e Effort)
	// OnConfirmExit 在退出确认弹层里用户点击「停止并退出」。
	OnConfirmExit func()
	// OnCancelExit 在退出确认弹层里用户取消退出。
	OnCancelExit func()

	// 产物页（Wave 2 / BUG-04 接线）。
	// OnOpenArtifacts 在用户点左栏「产物」后调用（入口拉首页分组；页面已切好）。
	OnOpenArtifacts func()
	// OnNeedAllArtifacts 在产物首页第一次切到「类型」分组或开始搜索时调用（之后每次进入首页、
	// 且仍处于类型分组或搜索中时再调用一次）：入口这时才按项目补读全量成果，只看「项目」分组
	// 的用户不付出逐项目读取的代价（ui-polish-2 第 2 轮默认，可逆）。
	OnNeedAllArtifacts func()
	// OnOpenArtifactsProject 点击项目分组进入项目产物页（入口拉项目分页）。
	OnOpenArtifactsProject func(projectID string)
	// OnLoadMoreArtifacts 项目页加载下一页。
	OnLoadMoreArtifacts func(projectID string)
	// OnOpenArtifact 打开一份成果的预览（入口从产物预览端点填版本列表、内容与来源会话）。
	OnOpenArtifact func(id string)
	// OnSelectArtifactVersion 在产物预览对话框里切换到指定历史版本。
	OnSelectArtifactVersion func(artifactID string, version int)
	// OnRemoveArtifact 从项目产物移除（DELETE /api/artifacts/:id）。
	OnRemoveArtifact func(id string)
	// LoadArtifactThumb 读取并解码图片或 PDF 首页缩略图；没有位图时返回 nil。
	LoadArtifactThumb func(id string, version int) *ui.Bitmap
	// LoadArtifactExcerpt 读取一份文档 / 网页 / 代码 / 表格类成果开头的原文（卡片首屏预览）；
	// 读不到或是二进制时返回空串。
	LoadArtifactExcerpt func(id string) string
	// PostToMain 把缩略图回填投回主线程（入口注入 ui.Context.Post；nil 时同步执行）。
	PostToMain func(fn func())

	// 会话回顾 / 复盘（Wave 2 接线）。
	// OnRecapJump 按依据定位原消息（seq）。
	OnRecapJump func(seq int)
	// OnRecapJumpArtifact 打开依据引用的产物。
	OnRecapJumpArtifact func(artifactID string)
	// OnReflectionConfirm / OnReflectionDismiss 确认或驳回一条复盘候选。
	OnReflectionConfirm func(id string)
	OnReflectionDismiss func(id string)
}

// post 把 fn 投回主线程（缩略图回填用）。入口未注入时同步执行。
func (a Actions) post(fn func()) {
	if a.PostToMain != nil {
		a.PostToMain(fn)
		return
	}
	fn()
}
