package sessionflow

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const localProject = "pilot-project" // Stable ID of the original managed workspace.
type projectBinding struct{ ID, Root string }

func (v *Server) projectList() []projectBinding {
	list := []projectBinding{{localProject, v.workspace}}
	if v.desktop != nil {
		list = append(list, v.desktop.profile.Projects...)
	}
	return list
}
func (v *Server) activeProject() string {
	if v.desktop != nil && v.desktop.profile.Active != "" {
		return v.desktop.profile.Active
	}
	return localProject
}
func (v *Server) projectRoot(pid string) string {
	for _, p := range v.projectList() {
		if p.ID == pid {
			return p.Root
		}
	}
	return ""
}
func (v *Server) projectName(pid string) string {
	if v.desktop == nil {
		return "迁移试用项目"
	}
	if pid == localProject {
		return "本地工作区"
	}
	return filepath.Base(v.projectRoot(pid))
}
func sameDir(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}
func insideDir(parent, child string) bool {
	rel, e := filepath.Rel(parent, child)
	return e == nil && (rel == "." || filepath.IsLocal(rel))
}
func (v *Server) validProject(dir string) bool {
	if !filepath.IsAbs(dir) || dir != filepath.Clean(dir) || filepath.Dir(dir) == dir || strings.ContainsAny(dir, "\r\n\x00") {
		return false
	}
	if runtime.GOOS == "windows" && (len(filepath.VolumeName(dir)) != 2 || strings.Contains(dir[2:], ":")) {
		return false
	}
	real, e := filepath.EvalSymlinks(dir)
	if e != nil || !sameDir(real, dir) {
		return false
	}
	if !sameDir(dir, v.workspace) && (insideDir(v.root, dir) || insideDir(dir, v.root)) {
		return false
	}
	f, e := os.Stat(dir)
	return e == nil && f.IsDir()
}
func (v *Server) projectView(p projectBinding) M {
	return M{"id": p.ID, "name": v.projectName(p.ID), "root_path": p.Root, "active": p.ID == v.activeProject(), "exists": v.validProject(p.Root)}
}
func (v *Server) addProject(b M) (int, any, error) {
	if e := checkedKeys(b, "root_path", "activate"); e != nil {
		return 0, nil, e
	}
	if _, ok := b["activate"]; ok {
		if _, ok = b["activate"].(bool); !ok {
			return 0, nil, bad(400, "激活选项无效")
		}
	}
	dir := s(b["root_path"])
	if !v.validProject(dir) {
		return 0, nil, bad(400, "请选择独立的本地项目目录，不可使用数据目录、父目录或链接")
	}
	if f, e := os.Open(dir); e != nil {
		return 0, nil, bad(400, "无法访问项目目录")
	} else {
		f.Close()
	}
	p := v.desktop.profile
	proj := projectBinding{ID: id("project-"), Root: dir}
	code := 201
	for _, item := range v.projectList() {
		if sameDir(dir, item.Root) {
			proj = item
			code = 200
			break
		}
	}
	if code == 201 {
		if len(p.Projects) >= 128 {
			return 0, nil, bad(409, "项目目录数量已达上限")
		}
		p.Projects = append(append([]projectBinding(nil), p.Projects...), proj)
	}
	if b["activate"] != false {
		p.Active = proj.ID
	}
	if e := v.commitProfile(p); e != nil {
		return 0, nil, e
	}
	return code, M{"project": v.projectView(proj), "active_project_id": v.activeProject(), "existed": code == 200}, nil
}
