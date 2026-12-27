package tray

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

// writeTemp writes text to a new temp file and returns its path.
func writeTemp(pattern, text string) (string, error) {
	f, err := os.CreateTemp("", pattern)
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(text)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// checkedScript returns the program and parameters that run the PowerShell script text saved
// at path, for running elevated. Any program of the same user can change the file while the
// UAC prompt is open, so the command line, which they can't change, carries the text's hash:
// it reads the file once, compares, and runs what it read. PowerShell and its modules come
// from the system folder, not from the user's PATH (searched before modules are loaded) or
// Documents. SHA256Cng also works where Windows is set to FIPS algorithms only. args are plain words.
func checkedScript(path, text string, args ...string) (exe, params string, err error) {
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return "", "", err
	}
	// Base64, because PowerShell ends a quoted string at curly quotes too, and a folder name
	// may hold any of them.
	path64 := base64.StdEncoding.EncodeToString([]byte(path))
	cmd := fmt.Sprintf(`$ErrorActionPreference = 'Stop'
$env:PATH = $PSHOME
$env:PSModulePath = "$PSHOME\Modules"
$b = [IO.File]::ReadAllBytes([Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('%s')))
$h = [BitConverter]::ToString([Security.Cryptography.SHA256Cng]::new().ComputeHash($b)).Replace('-', '')
if ($h -ne '%X') { exit 3 }
& ([scriptblock]::Create([Text.Encoding]::UTF8.GetString($b))) %s
exit 0`, path64, sha256.Sum256([]byte(text)), strings.Join(args, " "))

	var enc []byte
	for _, u := range utf16.Encode([]rune(cmd)) {
		enc = binary.LittleEndian.AppendUint16(enc, u)
	}
	return filepath.Join(sys, "WindowsPowerShell", "v1.0", "powershell.exe"),
		"-NoProfile -NonInteractive -ExecutionPolicy Bypass -EncodedCommand " + base64.StdEncoding.EncodeToString(enc), nil
}
