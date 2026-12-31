// artifacts_project.go 是产物的项目页（某个项目的全部成果，图库网格 + 名称筛选 + 分页）
// 与工作台接线（导航入口、中栏页面、缩略图 / 摘要的异步回填）。
package views

import (
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// ArtifactsProjectPage 渲染项目页：返回 + 项目名 + 灰字总数，名称筛选，全部成果的图库网格
// （卡片右上角可移除），「加载更多」。筛选无结果时提供「清除筛选」；不显示空项目卡或样例成果。
func ArtifactsProjectPage(m *ArtifactsModel, a ArtifactsActions) func() {
	return func() {
		filtered := ui.NewMemoFunc(func() []ArtifactItem {
			q := strings.TrimSpace(strings.ToLower(m.Filter.Get()))
			p := m.Project.Get()
			if p == nil {
				return nil
			}
			if q == "" {
				return p.Items
			}
			var out []ArtifactItem
			for _, item := range p.Items {
				if strings.Contains(strings.ToLower(item.Title), q) {
					out = append(out, item)
				}
			}
			return out
		}, artifactItemsEqual)
		project := ui.NewMemoFunc(func() *ArtifactProject { return m.Project.Get() }, func(a, b *ArtifactProject) bool {
			if a == nil || b == nil {
				return a == b
			}
			return a.ProjectID == b.ProjectID && a.ProjectName == b.ProjectName && a.Total == b.Total && a.HasMore == b.HasMore && artifactItemsEqual(a.Items, b.Items)
		})
		header := ui.NewMemoFunc(func() [2]string {
			p := project.Get()
			if p == nil {
				return [2]string{}
			}
			return [2]string{p.ProjectName, itoa(p.Total)}
		}, func(a, b [2]string) bool { return a == b })
		hasFilter := ui.NewMemoFunc(func() bool { return strings.TrimSpace(m.Filter.Get()) != "" }, func(a, b bool) bool { return a == b })

		ui.ScrollView().Label("项目产物").Style(s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0)).Children(func() {
			ui.Column().Style(artifactsPageFrame).Children(func() {
				ui.Show(func() bool { return m.Error.Get() != "" }, func() {
					components.EmptyState(components.IconWarn, "没能读取项目产物", "", func() {
						ui.Text(func() string { return m.Error.Get() }).Style(components.MetaText)
						if a.OnRetry != nil {
							components.Button("重试", a.OnRetry)
						}
					})
				})
				ui.Show(func() bool { return project.Get() == nil }, func() {
					ui.Show(m.Loading.Get, func() {
						components.LoadingTiles("正在读取产物…", 4)
					}, func() {
						ui.Show(func() bool { return m.Error.Get() == "" }, func() {
							components.EmptyState(components.IconFolder, "还没有选择项目", "", func() {
								if a.OnBack != nil {
									components.Button("返回产物", a.OnBack)
								}
							})
						})
					})
				}, func() {
					ui.Column().Style(s.Gap(components.SpaceL), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
						ui.Row().Style(components.HRow, s.Gap(components.SpaceS), s.MinWidth(0), s.Width(s.Fill)).Children(func() {
							if a.OnBack != nil {
								components.IconButton("返回产物", components.IconChevL, a.OnBack).Tooltip("返回产物")
							}
							ui.Text(func() string { return header.Get()[0] }).Style(components.SubtitleText, s.SingleLine(true), s.MinWidth(0), s.Shrink(1))
							ui.Text(func() string { return header.Get()[1] + " 份" }).Style(components.MetaText, s.NoWrap(true), s.Shrink(0), s.MarginLeft(components.SpaceXS))
						})
						ui.Row().Style(components.HRow, s.Width(s.Fill)).Children(func() {
							components.SearchField(m.Filter, "名称筛选", "按名称筛选")
						})
					})
					ui.Show(func() bool { return len(filtered.Get()) == 0 }, func() {
						ui.Show(hasFilter.Get, func() {
							components.EmptyState(components.IconSearch, "没有匹配的成果", "", func() {
								components.Button("清除筛选", func() { m.Filter.Set("") })
							})
						}, func() {
							components.EmptyState(components.IconFolder, "该项目暂无正式产物", "对话里正式交付的文件会出现在这里。", nil)
						})
					}, func() {
						ui.Dynamic(func() {
							artifactGrid(m, filtered.Get(), a, artifactCardOpts{omitProject: true, withRemove: true})
						})
						ui.Show(func() bool {
							p := project.Get()
							return p != nil && p.HasMore && a.OnLoadMore != nil
						}, func() {
							ui.Row().Style(s.Justify(s.Center), s.Width(s.Fill)).Children(func() {
								components.Button("加载更多", func() {
									if p := project.Peek(); p != nil && a.OnLoadMore != nil {
										a.OnLoadMore(p.ProjectID)
									}
								})
							})
						})
					})
				})
			})
		})
	}
}

// ---------- 工作台接线（Wave 2）：导航入口与中栏页面 ----------

// artifactsActionsOf 把工作台的 Actions 桥接成产物页入口：打开项目页、打开成果预览、
// 加载更多、移除、重试、缩略图与摘要均直连 Controller；返回对话 / 返回产物切页面。
func artifactsActionsOf(m *Model, a Actions) ArtifactsActions {
	out := ArtifactsActions{
		OnBack: func() {
			if m.Page.Peek() == PageArtifactsProject {
				m.OpenArtifacts()
				if a.OnOpenArtifacts != nil {
					a.OnOpenArtifacts()
				}
				return
			}
			m.CloseArtifacts()
		},
		OnRetry: func() {
			if m.Page.Peek() == PageArtifactsProject {
				if pid := m.Artifacts.ProjectID(); pid != "" && a.OnOpenArtifactsProject != nil {
					a.OnOpenArtifactsProject(pid)
				}
				return
			}
			if a.OnOpenArtifacts != nil {
				a.OnOpenArtifacts()
			}
		},
		OnOpenProject: func(id string) {
			m.OpenArtifactsProject(id)
			if a.OnOpenArtifactsProject != nil {
				a.OnOpenArtifactsProject(id)
			}
		},
		OnLoadMore: a.OnLoadMoreArtifacts,
		OnNeedAll:  a.OnNeedAllArtifacts,
		OnOpenArtifact: func(id string) {
			if a.OnOpenArtifact != nil {
				a.OnOpenArtifact(id)
			}
		},
	}
	if a.OnRemoveArtifact != nil {
		out.OnRemove = a.OnRemoveArtifact
	}
	if a.LoadArtifactThumb != nil {
		out.OnThumb = func(id string, version int) { requestArtifactThumb(m, a, id, version) }
	}
	if a.LoadArtifactExcerpt != nil {
		out.OnExcerpt = func(id string) { requestArtifactExcerpt(m, a, id) }
	}
	return out
}

// requestArtifactThumb 异步读取一份图片类成果并解码为位图回填模型。读取与解码都在后台
// goroutine，回填通过 Post 回到主线程；失败或没有位图时什么都不做（文件图标仍能打开）。
func requestArtifactThumb(m *Model, a Actions, id string, version int) {
	go func() {
		thumb := a.LoadArtifactThumb(id, version)
		if thumb == nil {
			return
		}
		a.post(func() { m.Artifacts.SetThumb(id, version, thumb) })
	}()
}

// requestArtifactExcerpt 异步读取一份文本类成果开头的原文回填模型（卡片的首屏预览）。
func requestArtifactExcerpt(m *Model, a Actions, id string) {
	go func() {
		text := a.LoadArtifactExcerpt(id)
		if strings.TrimSpace(text) == "" {
			return
		}
		a.post(func() { m.Artifacts.SetExcerpt(id, text) })
	}()
}

// artifactsCenter 是中栏里的产物页：首页（PageArtifacts）或项目页（PageArtifactsProject）。
// 页面切换用 MotionFade 淡入淡出。
func artifactsCenter(m *Model, a Actions) {
	page := m.Page
	aa := artifactsActionsOf(m, a)
	ui.ZStack().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0), s.Align(s.Stretch)).Children(func() {
		ui.Show(func() bool { return page.Get() == PageArtifacts }, func() {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), components.MotionFade).Children(func() {
				ArtifactsPage(m.Artifacts, aa)()
			})
		})
		ui.Show(func() bool { return page.Get() == PageArtifactsProject }, func() {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), components.MotionFade).Children(func() {
				ArtifactsProjectPage(m.Artifacts, aa)()
			})
		})
	})
}

// navArtifactsItem 是左栏顶部的「产物」入口：选中态跟随 Page（首页或项目页都算在产物页）。
func (n navCtx) navArtifactsItem() ui.Element {
	return n.navItem("产物", components.IconFolder, func() bool {
		return n.m.Page.Get() != PageConversation
	}, func() {
		n.rs.open.Set(false)
		n.m.OpenArtifacts()
		if n.a.OnOpenArtifacts != nil {
			n.a.OnOpenArtifacts()
		}
	}, nil)
}

// railArtifactsItem 是图标栏里的「产物」入口。
func (n navCtx) railArtifactsItem() ui.Element {
	return n.railItem(func() string { return "产物" }, func() bool {
		return n.m.Page.Get() != PageConversation
	}, func() {
		n.rs.open.Set(false)
		n.m.OpenArtifacts()
		if n.a.OnOpenArtifacts != nil {
			n.a.OnOpenArtifacts()
		}
	}, func() {
		components.Icon(components.IconFolder, components.IconMd, components.TextColor)
	}, nil)
}
