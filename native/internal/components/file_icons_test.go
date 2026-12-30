package components

import "testing"

func TestDaydreamArtwork(t *testing.T) {
	for name, svg := range icons {
		if unsupported := svg.Unsupported(); len(unsupported) > 0 {
			t.Errorf("%s: %v", name, unsupported)
		}
	}
	for _, name := range []IconName{"daydream", IconSend, IconStop, IconMoon, IconSun, IconSettings, IconFolder, IconBranch, IconSkill, IconMemory, IconAutomation, IconExtension} {
		if icons[name] == nil {
			t.Errorf("missing %s", name)
		}
	}
}

func TestFileIcon(t *testing.T) {
	for name, want := range map[string]string{
		"说明.md": "markdown", "D:\\资料\\README.MD": "readme", "samples/Dockerfile.dev": "docker",
		"openapi.yaml": "openapi", "Swagger.json": "openapi", "app.yml": "json-yaml",
		"查询.sql": "sql", "index.css": "html-css", "main.go": "code", "report.py": "python",
		"结果.PDF": "pdf", "答复.docx": "word", "收入.xlsx": "excel", "总结.pptx": "powerpoint",
		"data.csv": "csv", "日志.txt": "plain-text", "写真.png": "image", "音乐.flac": "audio",
		"演示.mp4": "video", "压缩.tar.gz": "archive", "无后缀": "file", "未知.xyz": "file",
	} {
		got := FileIcon(name)
		if got != IconName("files/"+want) || icons[got] == nil {
			t.Errorf("%s: got %s, want %s", name, got, want)
		}
	}
}
