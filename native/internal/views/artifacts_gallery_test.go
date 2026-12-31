package views

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// galleryModel 是一份有全量回填的产物模型：3 个项目、9 份成果、四种类别。
func galleryModel() *ArtifactsModel {
	m := NewArtifactsModel()
	m.SetGroups(polishArtifactGroups())
	m.SetAll(polishArtifactAll())
	return m
}

// TestArtifactsGalleryGroupSwitch：分段切换「项目 / 类型」改变分组标题；切换只换分组，
// 搜索词与卡片的打开行为不变；分组方式留在模型里。
func TestArtifactsGalleryGroupSwitch(t *testing.T) {
	m := galleryModel()
	opened := ""
	tt := openArtifactsPage(t, m, ArtifactsActions{OnOpenArtifact: func(id string) { opened = id }, OnOpenProject: func(string) {}}, 1200, 900)
	defer tt.Close()
	tt.Advance(100 * time.Millisecond)

	for _, want := range []string{"最近", "AgentFusion", "用户研究", "发布工程", "查看全部", "共 9 份 · 3 个项目"} {
		if !tt.HasText(want) {
			t.Errorf("按项目分组缺 %q: %q", want, tt.Texts())
		}
	}
	if tt.HasText("网页") && hasExactText(tt, "网页") {
		t.Error("按项目分组时不应出现类别分组标题")
	}
	if err := tt.Click("类型"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(500 * time.Millisecond)
	if m.GroupBy.Peek() != ArtifactsByType {
		t.Fatalf("分段切换后 GroupBy = %d", m.GroupBy.Peek())
	}
	for _, want := range []string{"图片", "文档", "网页", "表格", "代码", "其他"} {
		if !hasExactText(tt, want) {
			t.Errorf("按类型分组缺标题 %q: %q", want, tt.Texts())
		}
	}
	if tt.HasText("查看全部") {
		t.Error("按类型分组不应有「查看全部」（那是进项目页的入口）")
	}
	// 类型分组里元信息带项目、不带类别。
	if !tt.HasText("AgentFusion · 昨天 18:40 · v1") {
		t.Errorf("类型分组的卡片元信息应为「项目 · 时间 · 版本」: %q", tt.Texts())
	}
	if err := tt.Focus("落地页.html"); err != nil {
		t.Fatal(err)
	}
	tt.Key(0, ui.KeyEnter)
	if opened != "a3" {
		t.Errorf("点击卡片应打开 a3，得到 %q", opened)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}

// TestArtifactsGallerySearch：搜索按名称、项目、类别实时过滤；无结果时是克制的空状态 +
// 「清除搜索」；Esc 清空。
func TestArtifactsGallerySearch(t *testing.T) {
	m := galleryModel()
	tt := openArtifactsPage(t, m, ArtifactsActions{OnOpenArtifact: func(string) {}}, 1200, 900)
	defer tt.Close()
	tt.Advance(100 * time.Millisecond)

	if err := tt.Focus("搜索产物"); err != nil {
		t.Fatal(err)
	}
	tt.Type("网页")
	tt.Advance(200 * time.Millisecond)
	if m.Query.Peek() != "网页" {
		t.Fatalf("搜索框应写入 Query，得到 %q", m.Query.Peek())
	}
	if !tt.HasText("落地页.html") || tt.HasText("安装包.zip") || tt.HasText("最近") {
		t.Errorf("按类别搜索「网页」只应留下落地页，且搜索时不列「最近」: %q", tt.Texts())
	}
	if !tt.HasText("找到 1 份") {
		t.Errorf("应显示命中数: %q", tt.Texts())
	}
	m.Query.Set("用户研究")
	tt.Advance(200 * time.Millisecond)
	if !tt.HasText("验收记录.csv") || !tt.HasText("访谈结论.pdf") || tt.HasText("落地页.html") {
		t.Errorf("按项目名搜索应留下该项目的成果: %q", tt.Texts())
	}
	m.Query.Set("不存在的关键词")
	tt.Advance(200 * time.Millisecond)
	for _, want := range []string{"没有找到相关的产物", "清除搜索"} {
		if !tt.HasText(want) {
			t.Errorf("无结果态缺 %q: %q", want, tt.Texts())
		}
	}
	if tt.HasText("安装包.zip") {
		t.Error("无结果时不应残留卡片")
	}
	if err := tt.Click("清除搜索"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(200 * time.Millisecond)
	if m.Query.Peek() != "" || !tt.HasText("安装包.zip") {
		t.Errorf("清除搜索后应恢复全部: %q", tt.Texts())
	}
	// Esc 清空搜索词。
	if err := tt.Focus("搜索产物"); err != nil {
		t.Fatal(err)
	}
	tt.Type("图标")
	tt.Key(0, ui.KeyEscape)
	tt.Advance(200 * time.Millisecond)
	if m.Query.Peek() != "" {
		t.Errorf("Esc 应清空搜索，得到 %q", m.Query.Peek())
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}

// TestArtifactsGalleryStates：加载中是静止占位（不请求帧），错误态有说明与重试，
// 全局为空只有一句说明与返回对话；都没有搜索框与分段。
func TestArtifactsGalleryStates(t *testing.T) {
	m := NewArtifactsModel()
	m.Loading.Set(true)
	retries := 0
	tt := openArtifactsPage(t, m, ArtifactsActions{OnRetry: func() { retries++ }, OnBack: func() {}}, 1000, 700)
	defer tt.Close()
	tt.Advance(time.Second)
	if !tt.HasText("正在读取产物…") || tt.HasText("搜索产物") || tt.HasText("分组方式") {
		t.Errorf("加载态应只有占位与说明: %q", tt.Texts())
	}
	tt.Advance(time.Second)
	if tt.Animating() {
		t.Error("加载占位应静止，不持续请求帧")
	}
	m.Loading.Set(false)
	m.Error.Set("产物索引暂时不可用")
	tt.Advance(300 * time.Millisecond)
	for _, want := range []string{"没能读取产物", "产物索引暂时不可用", "重试"} {
		if !tt.HasText(want) {
			t.Errorf("错误态缺 %q: %q", want, tt.Texts())
		}
	}
	if tt.HasText("交付的文件会按项目出现在这里") {
		t.Error("错误时不应误报为空")
	}
	if err := tt.Click("重试"); err != nil {
		t.Fatal(err)
	}
	if retries != 1 {
		t.Errorf("重试应回调一次，得到 %d", retries)
	}
	m.Error.Set("")
	tt.Advance(300 * time.Millisecond)
	for _, want := range []string{"还没有产物", "交付的文件会按项目出现在这里", "返回对话"} {
		if !tt.HasText(want) {
			t.Errorf("空态缺 %q: %q", want, tt.Texts())
		}
	}
}

// TestArtifactsGalleryAccessibleNames：每张卡片是一个以成果名为可访问名的按钮（键盘可达、
// Enter 打开），搜索框、分段、清除与「查看全部」都有可访问名。
func TestArtifactsGalleryAccessibleNames(t *testing.T) {
	m := galleryModel()
	var opened []string
	tt := openArtifactsPage(t, m, ArtifactsActions{OnOpenArtifact: func(id string) { opened = append(opened, id) }, OnOpenProject: func(string) {}}, 1200, 900)
	defer tt.Close()
	tt.Advance(100 * time.Millisecond)

	for _, name := range []string{"搜索产物", "分组方式", "查看全部", "应用图标-v3.png", "落地页.html", "安装包.zip"} {
		if _, ok := tt.Find(name); !ok {
			t.Errorf("找不到可访问名 %q", name)
		}
	}
	if err := tt.Focus("安装包.zip"); err != nil {
		t.Fatal(err)
	}
	tt.Key(0, ui.KeyEnter)
	if len(opened) != 1 || opened[0] != "a6" {
		t.Errorf("Enter 应打开聚焦的卡片，得到 %v", opened)
	}
	m.Query.Set("x")
	tt.Advance(200 * time.Millisecond)
	if _, ok := tt.Find("清除搜索"); !ok {
		t.Error("有搜索词时应有「清除搜索」")
	}
}

// TestArtifactsGalleryPreviewRequests：图片类卡片各请求一次缩略图、文档 / 网页 / 代码 / 表格类
// 各请求一次摘要；回填后卡片画出文字首屏，原本的扩展名占位消失。
func TestArtifactsGalleryPreviewRequests(t *testing.T) {
	m := NewArtifactsModel()
	m.SetGroups([]ArtifactGroup{{ProjectID: "p1", ProjectName: "演示", Total: 5, Latest: []ArtifactItem{
		{ID: "i1", Title: "封面.png", Type: "image", Version: 1},
		{ID: "d1", Title: "说明.md", Type: "document", Version: 1},
		{ID: "w1", Title: "首页.html", Type: "code", Version: 1},
		{ID: "z1", Title: "包.zip", Type: "archive", Version: 1},
		{ID: "p1", Title: "演示", FileName: "manual.PDF", Type: "document", Version: 2},
	}}})
	thumbs, excerpts := map[string]int{}, map[string]int{}
	tt := openArtifactsPage(t, m, ArtifactsActions{
		OnThumb:   func(id string, version int) { thumbs[id]++ },
		OnExcerpt: func(id string) { excerpts[id]++ },
	}, 1200, 800)
	defer tt.Close()
	tt.Advance(200 * time.Millisecond)
	if thumbs["i1"] != 1 || thumbs["p1"] != 1 || len(thumbs) != 2 {
		t.Errorf("图片与 PDF 各请求一次缩略图: %v", thumbs)
	}
	if excerpts["d1"] != 1 || excerpts["w1"] != 1 || len(excerpts) != 2 {
		t.Errorf("文档与网页各请求一次摘要: %v", excerpts)
	}
	if !hasExactText(tt, "HTML") {
		t.Errorf("回填前应显示扩展名占位: %q", tt.Texts())
	}
	m.SetExcerpt("w1", "<html><head><title>产品首页</title></head><body><p>一句介绍</p></body></html>")
	m.SetGroups(m.Groups.Peek()) // 刷新快照：已回填的摘要被带过去，不重新请求。
	tt.Advance(200 * time.Millisecond)
	if !tt.HasText("产品首页") || !tt.HasText("一句介绍") || hasExactText(tt, "HTML") {
		t.Errorf("回填后应画出网页首屏: %q", tt.Texts())
	}
	if excerpts["w1"] != 1 {
		t.Errorf("刷新快照不应重复请求摘要: %v", excerpts)
	}
}

// TestArtifactKindsAndExcerpt：类别按扩展名优先归类；摘要从 HTML / Markdown / CSV / 代码里取标题与正文。
func TestArtifactKindsAndExcerpt(t *testing.T) {
	cases := map[string]string{
		"a.png": "图片", "b.html": "网页", "c.md": "文档", "d.csv": "表格", "e.go": "代码", "f.zip": "其他", "g.pdf": "文档",
	}
	types := map[string]string{"a.png": "file", "b.html": "code", "c.md": "text", "d.csv": "file", "e.go": "code", "f.zip": "archive", "g.pdf": "file"}
	for name, want := range cases {
		if got := (ArtifactItem{Title: name, Type: types[name]}).KindLabel(); got != want {
			t.Errorf("%s 的类别 = %s，应为 %s", name, got, want)
		}
	}
	h := artifactExcerpt(ArtifactItem{Title: "x.html", Excerpt: "<!doctype html><html><head><title>标题 &amp; 副标</title><script>var x=1</script></head><body><h1>大字</h1><p>正文一段</p></body></html>"})
	if h.Head != "标题 & 副标" || !strings.Contains(h.Body, "正文一段") || strings.Contains(h.Body, "var x") || strings.Contains(h.Body, "<") {
		t.Errorf("HTML 摘要 = %+v", h)
	}
	md := artifactExcerpt(ArtifactItem{Title: "x.md", Type: "text", Excerpt: "# 发布说明\n\n- **加粗**项\n- [链接](http://x)\n"})
	if md.Head != "发布说明" || strings.ContainsAny(md.Body, "#*[]()") || !strings.Contains(md.Body, "链接") {
		t.Errorf("Markdown 摘要 = %+v", md)
	}
	csv := artifactExcerpt(ArtifactItem{Title: "x.csv", Excerpt: "a,b\n1,2\n"})
	if csv.Head != "a · b" || csv.Body != "1 · 2" {
		t.Errorf("CSV 摘要 = %+v", csv)
	}
	code := artifactExcerpt(ArtifactItem{Title: "x.go", Type: "code", Excerpt: "\n\npackage main\nfunc main() {}\n"})
	if !code.Mono || !strings.HasPrefix(code.Body, "package main") {
		t.Errorf("代码摘要 = %+v", code)
	}
	if (artifactExcerpt(ArtifactItem{Title: "x.md"})) != (artifactPreviewText{}) {
		t.Error("没有原文时摘要应为零值（回退为文件图标）")
	}
}

// TestRecentArtifacts：有时间戳按时间倒序；没有时间戳时在项目之间轮流取。
func TestRecentArtifacts(t *testing.T) {
	pool := []ArtifactItem{
		{ID: "a", ProjectID: "p1", DeliveredUnix: 10}, {ID: "b", ProjectID: "p1", DeliveredUnix: 30},
		{ID: "c", ProjectID: "p2", DeliveredUnix: 20},
	}
	got := recentArtifacts(pool, 2)
	if len(got) != 2 || got[0].ID != "b" || got[1].ID != "c" {
		t.Errorf("按时间倒序 = %v", got)
	}
	for i := range pool {
		pool[i].DeliveredUnix = 0
	}
	got = recentArtifacts(pool, 3)
	if len(got) != 3 || got[0].ID != "a" || got[1].ID != "c" || got[2].ID != "b" {
		t.Errorf("无时间戳时应在项目间轮流取 = %v", got)
	}
}

func hasExactText(tt *ui.Tester, s string) bool {
	for _, t := range tt.Texts() {
		if t == s {
			return true
		}
	}
	return false
}

// TestArtifactsGalleryLazyAll：全量成果懒加载——停在「项目」分组时不请求；切到「类型」或输入搜索词
// 才调用 OnNeedAll（第 2 轮默认，入口这时才逐项目补读）。
func TestArtifactsGalleryLazyAll(t *testing.T) {
	m := NewArtifactsModel()
	m.SetGroups(polishArtifactGroups())
	calls := 0
	tt := openArtifactsPage(t, m, ArtifactsActions{OnNeedAll: func() { calls++ }, OnOpenProject: func(string) {}}, 1200, 900)
	defer tt.Close()
	tt.Advance(100 * time.Millisecond)
	if calls != 0 {
		t.Fatalf("「项目」分组不应请求全量，calls=%d", calls)
	}
	if err := tt.Click("类型"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(300 * time.Millisecond)
	if calls != 1 {
		t.Fatalf("切到「类型」应请求一次全量，calls=%d", calls)
	}
	m.GroupBy.Set(ArtifactsByProject)
	tt.Advance(100 * time.Millisecond)
	m.Query.Set("图标")
	tt.Advance(100 * time.Millisecond)
	if calls != 2 {
		t.Fatalf("开始搜索应再请求一次（入口按代次去重），calls=%d", calls)
	}
}
