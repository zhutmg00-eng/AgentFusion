package officeskills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMaterializeAndRead(t *testing.T) {
	if got := List(); len(got) != 4 || got[1].Name != "pdf" || !strings.Contains(got[1].Description, "PDF") {
		t.Fatalf("list: %+v", got)
	}
	root := t.TempDir()
	dir, err := Materialize(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"docx/scripts/office/validate.py", "pptx/scripts/office/soffice.py", "xlsx/scripts/office/helpers/__init__.py", "pdf/FORMS.md"} {
		if _, e := os.Stat(filepath.Join(dir, filepath.FromSlash(p))); e != nil {
			t.Fatalf("missing %s: %v", p, e)
		}
	}
	again, err := Materialize(root)
	if err != nil || again != dir {
		t.Fatal("second materialize should reuse", again, err)
	}
	guide, err := Read(dir, "pdf", "")
	if err != nil || !strings.Contains(guide, "pypdf") || !strings.Contains(guide, filepath.Join(dir, "pdf")) || strings.Contains(guide, "license: Complete") {
		t.Fatalf("guide: %v\n%s", err, guide[:min(len(guide), 400)])
	}
	forms, err := Read(dir, "pdf", "FORMS.md")
	if err != nil || len(forms) < 100 {
		t.Fatal("FORMS.md", err)
	}
	if _, err := Read(dir, "pdf", "../docx/SKILL.md"); err == nil {
		t.Fatal("escape must be refused")
	}
	if _, err := Read(dir, "nope", ""); err == nil {
		t.Fatal("unknown guide")
	}
	if miss, err := Read(dir, "pptx", "nothing.md"); err == nil || !strings.Contains(err.Error(), "scripts/office/validate.py") {
		t.Fatal("missing file should list available files", miss, err)
	}
}
