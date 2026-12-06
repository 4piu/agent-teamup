package plugins

import (
	"runtime"
	"slices"
	"testing"
)

func TestPluginBootstrapEnvironment(t *testing.T) {
	windowsEnvironment := []string{
		`AppData=C:\user\roaming`, `ComSpec=C:\Windows\System32\cmd.exe`,
		`HomeDrive=C:`, `HomePath=\user`, `LocalAppData=C:\user\local`,
		`Path=C:\Windows`, `PathExt=.EXE`, `ProgramData=C:\ProgramData`,
		`ProgramFiles=C:\Program Files`, `ProgramFiles(x86)=C:\Program Files (x86)`,
		`ProgramW6432=C:\Program Files`, `SystemDrive=C:`, `SystemRoot=C:\Windows`,
		`Temp=C:\temp`, `Tmp=C:\tmp`, `UserDomain=computer`, `UserName=user`,
		`UserProfile=C:\user`, `WinDir=C:\Windows`,
	}
	for _, launch := range []struct {
		name    string
		filter  func([]string) []string
		allowed string
		other   string
		marker  string
	}{
		{"client", clientBootstrapEnvironment, "DISPLAY=:1", "CODEX_HOME=/codex", ClientBootstrapFDEnvironment},
		{"service", bootstrapEnvironment, "CODEX_HOME=/codex", "DISPLAY=:1", bootstrapFDEnvironment},
	} {
		t.Run(launch.name, func(t *testing.T) {
			const noBrowser = "TEAMUP_WEBUI_NO_BROWSER=1"
			input := []string{"HOME=/home/user", launch.allowed, launch.other, launch.marker + "=99", "UNLISTED=private", noBrowser}
			input = append(input, windowsEnvironment...)
			want := []string{"HOME=/home/user", launch.allowed}
			if launch.name == "client" {
				want = append(want, noBrowser)
			}
			if runtime.GOOS == "windows" {
				want = append(want, windowsEnvironment...)
			}
			want = append(want, launch.marker+"=3")
			if got := launch.filter(input); !slices.Equal(got, want) {
				t.Fatalf("bootstrap environment = %q, want %q", got, want)
			}
			if got := launch.filter(nil); !slices.Equal(got, []string{launch.marker + "=3"}) {
				t.Fatalf("bootstrap environment with no input = %q, want only the bootstrap marker", got)
			}
		})
	}
}
