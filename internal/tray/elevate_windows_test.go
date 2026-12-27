package tray

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/trustypangolin/mcp-broker/scripts"
)

// checkedScript is run here without elevation; only the harmless test script ever runs.
func TestCheckedScriptRunsOnlyTheTextItWasGiven(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "it's O’Brien's ‘x’);exit 7;#")
	os.Mkdir(dir, 0o700)
	out := filepath.Join(dir, "out.txt")
	quoted := out
	for _, q := range []string{"'", "’", "‘"} {
		quoted = strings.ReplaceAll(quoted, q, q+q)
	}
	script := "# comment first, like the real one\nparam([int]$Port = 1, [switch]$Remove)\n$ErrorActionPreference = 'Stop'\n" +
		"if ($Port -eq 9) { throw 'no' }\n[IO.File]::WriteAllText('" + quoted + "', \"$Port $Remove $((Get-Command Get-NetFirewallRule).Source)\")\n"
	path := filepath.Join(dir, "s.ps1")

	// A script by a cmdlet's name in a folder on PATH must not run in its place.
	planted := t.TempDir()
	os.WriteFile(filepath.Join(planted, "Get-NetFirewallRule.ps1"), []byte("'planted'"), 0o600)
	t.Setenv("PATH", planted+";"+os.Getenv("PATH"))

	run := func(content string, args ...string) (code int, wrote string) {
		t.Helper()
		os.Remove(out)
		os.WriteFile(path, []byte(content), 0o600)
		exe, params, err := checkedScript(path, script, args...)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(exe)
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `"` + exe + `" ` + params}
		err = cmd.Run()
		var ee *exec.ExitError
		if err != nil && !errors.As(err, &ee) {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(out)
		return cmd.ProcessState.ExitCode(), string(b)
	}
	if code, wrote := run(script, "-Port", "8765", "-Remove"); code != 0 || wrote != "8765 True NetSecurity" {
		t.Errorf("exit %d, wrote %q", code, wrote)
	}
	if code, _ := run(script, "-Port", "9"); code == 0 {
		t.Error("a script that fails reported success")
	}
	if code, wrote := run(script+"\n# changed", "-Port", "8765"); code != 3 || wrote != "" {
		t.Errorf("a changed script: exit %d, wrote %q", code, wrote)
	}
}

func TestFirewallCommandIsShort(t *testing.T) {
	_, params, err := checkedScript(`C:\Users\someone\AppData\Local\Temp\mcp-broker-firewall-123456789.ps1`, scripts.Firewall, "-Port", "65535", "-Remove")
	if err != nil || len(params) > 2000 {
		t.Errorf("%d characters, %v", len(params), err)
	}
}
