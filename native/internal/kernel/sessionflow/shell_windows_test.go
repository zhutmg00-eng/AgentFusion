//go:build windows

package sessionflow

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestWindowsShellExitCodeAndUTF8(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	// 1. Native command non-zero exit code must be propagated, not reset to 0.
	out, code, timedOut, err := runContainedShell(ctx, dir, `cmd /c "echo native-fail && exit 7"`, 15*time.Second)
	if err != nil || timedOut {
		t.Fatalf("native fail err=%v timedOut=%v", err, timedOut)
	}
	if code != 7 || !strings.Contains(out, "native-fail") {
		t.Fatalf("expected exit code 7 and output, got code=%d out=%q", code, out)
	}

	// 2. Non-terminating PowerShell cmdlet error must return non-zero exit code.
	out, code, timedOut, err = runContainedShell(ctx, dir, `Write-Error 'cmdlet-boom'`, 15*time.Second)
	if err != nil || timedOut {
		t.Fatalf("cmdlet error err=%v timedOut=%v", err, timedOut)
	}
	if code == 0 || !strings.Contains(out, "cmdlet-boom") {
		t.Fatalf("expected non-zero exit code for Write-Error, got code=%d out=%q", code, out)
	}

	// 3. Parse error (bash heredoc) must be readable UTF-8 with non-zero exit code.
	out, code, timedOut, err = runContainedShell(ctx, dir, `python - <<'EOF'`, 15*time.Second)
	if err != nil || timedOut {
		t.Fatalf("parse error err=%v timedOut=%v", err, timedOut)
	}
	if code == 0 || strings.ContainsRune(out, '\ufffd') || strings.TrimSpace(out) == "" {
		t.Fatalf("expected readable non-zero parse error, got code=%d out=%q", code, out)
	}

	// 4. Environment injects PYTHONUTF8=1 and strips ANSI escapes, preserving UTF-8.
	out, code, timedOut, err = runContainedShell(ctx, dir, "Write-Output (\"$([char]27)[32;1m中文OK$([char]27)[0m \" + $env:PYTHONUTF8)", 15*time.Second)
	if err != nil || timedOut || code != 0 {
		t.Fatalf("utf8/ansi check failed code=%d timedOut=%v err=%v out=%q", code, timedOut, err, out)
	}
	if strings.Contains(out, "\x1b") || !strings.Contains(out, "中文OK 1") {
		t.Fatalf("expected stripped ANSI and UTF-8 + PYTHONUTF8=1, got %q", out)
	}

	// 5. Trailing comment + explicit exit work cleanly.
	_, code, timedOut, err = runContainedShell(ctx, dir, "Write-Output ok # trailing comment", 15*time.Second)
	if err != nil || timedOut || code != 0 {
		t.Fatalf("trailing comment failed code=%d timedOut=%v err=%v", code, timedOut, err)
	}
	_, code, timedOut, err = runContainedShell(ctx, dir, "exit 5", 15*time.Second)
	if err != nil || timedOut || code != 5 {
		t.Fatalf("explicit exit failed code=%d timedOut=%v err=%v", code, timedOut, err)
	}
}
