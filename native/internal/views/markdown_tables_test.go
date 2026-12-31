package views

import "testing"

// TestAlignNumericTables：只把没写对齐、且非空单元格全是数字的列改成右对齐；文字列、已写对齐的列、
// 代码围栏里的表格保持原样。
func TestAlignNumericTables(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{
			"数字列右对齐",
			"| 项 | 耗时 | 占比 |\n| --- | --- | --- |\n| 读取 | 18 ms | 12% |\n| 运行 | 1,240 ms | 88% |",
			"| 项 | 耗时 | 占比 |\n| --- | ---: | ---: |\n| 读取 | 18 ms | 12% |\n| 运行 | 1,240 ms | 88% |",
		},
		{
			"文字列不动",
			"| 场景 | 重连后 |\n|---|---|\n| 当前会话 | 更新正文 |",
			"| 场景 | 重连后 |\n|---|---|\n| 当前会话 | 更新正文 |",
		},
		{
			"已写对齐的列不动；破折号占位不算非数字",
			"| a | b |\n|:--|---|\n| 1 | 2 |\n| 3 | — |",
			"| a | b |\n|:--| ---: |\n| 1 | 2 |\n| 3 | — |",
		},
		{
			"代码围栏里的表格不动",
			"```\n| a |\n|---|\n| 1 |\n```",
			"```\n| a |\n|---|\n| 1 |\n```",
		},
		{
			"混合列不动",
			"| v |\n|---|\n| 1 |\n| 两个 |",
			"| v |\n|---|\n| 1 |\n| 两个 |",
		},
	}
	for _, c := range cases {
		got := AlignNumericTables(c.in)
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}
