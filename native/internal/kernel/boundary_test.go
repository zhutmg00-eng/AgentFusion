package kernel_test

import (
	"os/exec"
	"strings"
	"testing"
)

// Check transitive production imports as well as direct ones. The desktop can
// call the kernel, but a provider or turn must work without a desktop session.
func TestKernelDoesNotImportDesktop(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", "./...")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	for _, dep := range strings.Fields(string(out)) {
		for _, prefix := range []string{
			"github.com/egoist/mygo",
			"agentfusion/native/cmd",
			"agentfusion/native/internal/app",
			"agentfusion/native/internal/client",
			"agentfusion/native/internal/components",
			"agentfusion/native/internal/host",
			"agentfusion/native/internal/views",
			"agentfusion/native/internal/state",
		} {
			if dep == prefix || strings.HasPrefix(dep, prefix+"/") {
				t.Errorf("kernel depends on desktop package %q", dep)
			}
		}
	}
}
