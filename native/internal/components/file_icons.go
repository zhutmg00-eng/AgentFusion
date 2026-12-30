package components

import (
	"path"
	"strings"
)

// FileIcon selects artwork by display name only. No filesystem access is needed.
func FileIcon(name string) IconName {
	base := path.Base(strings.ReplaceAll(strings.ToLower(name), "\\", "/"))
	ext := path.Ext(base)
	switch {
	case base == "readme" || base == "readme.md" || base == "readme.txt" || base == "readme.rst":
		return "files/readme"
	case base == "dockerfile" || strings.HasPrefix(base, "dockerfile.") || base == ".dockerignore":
		return "files/docker"
	case (strings.Contains(base, "openapi") || strings.Contains(base, "swagger")) &&
		(ext == ".json" || ext == ".yaml" || ext == ".yml"):
		return "files/openapi"
	}
	switch ext {
	case ".md", ".mdx", ".markdown":
		return "files/markdown"
	case ".txt", ".log", ".rst", ".ini", ".env":
		return "files/plain-text"
	case ".csv", ".tsv":
		return "files/csv"
	case ".json", ".jsonc", ".jsonl", ".yaml", ".yml", ".toml":
		return "files/json-yaml"
	case ".sql":
		return "files/sql"
	case ".py", ".pyi", ".pyw", ".ipynb":
		return "files/python"
	case ".html", ".htm", ".css", ".scss", ".less":
		return "files/html-css"
	case ".go", ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".java", ".c", ".h", ".cpp", ".hpp", ".cs", ".rs", ".rb", ".php", ".swift", ".kt", ".sh", ".ps1", ".bat", ".xml", ".vue":
		return "files/code"
	case ".pdf":
		return "files/pdf"
	case ".doc", ".docx", ".docm", ".odt", ".rtf":
		return "files/word"
	case ".xls", ".xlsx", ".xlsm", ".ods":
		return "files/excel"
	case ".ppt", ".pptx", ".pptm", ".odp":
		return "files/powerpoint"
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".svg", ".ico", ".avif", ".tif", ".tiff":
		return "files/image"
	case ".mp3", ".wav", ".ogg", ".m4a", ".flac", ".aac":
		return "files/audio"
	case ".mp4", ".mov", ".webm", ".m4v", ".ogv", ".mkv", ".avi":
		return "files/video"
	case ".zip", ".rar", ".7z", ".tar", ".gz", ".bz2", ".xz", ".tgz":
		return "files/archive"
	}
	return "files/file"
}
