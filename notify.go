package main

import (
	"os/exec"
	"runtime"
	"time"
)

// The text never includes the command: it can show on a locked screen, and it is put into a script.
const notifyText = "Gemini is waiting for your answer in the geminipc window."

func notifyCommand() *exec.Cmd {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
			`$n=[Windows.UI.Notifications.ToastNotificationManager,Windows.UI.Notifications,ContentType=WindowsRuntime];`+
				`$x=$n::GetTemplateContent([Windows.UI.Notifications.ToastTemplateType]::ToastText02);`+
				`$t=$x.GetElementsByTagName('text');`+
				`[void]$t.Item(0).AppendChild($x.CreateTextNode('geminipc'));`+
				`[void]$t.Item(1).AppendChild($x.CreateTextNode('`+notifyText+`'));`+
				`$n::CreateToastNotifier('{1AC14E77-02E7-4E5D-B744-2EB1AE5198B7}\WindowsPowerShell\v1.0\powershell.exe').Show([Windows.UI.Notifications.ToastNotification]::new($x))`)
	case "darwin":
		return exec.Command("osascript", "-e", `display notification "`+notifyText+`" with title "geminipc" sound name "Ping"`)
	default:
		return exec.Command("notify-send", "--app-name=geminipc", "geminipc", notifyText)
	}
}

// notifyDesktop is best effort. The window has the question either way.
func notifyDesktop() error {
	cmd := notifyCommand()
	proc, err := start(cmd)
	if err != nil {
		return err
	}
	stuck := time.AfterFunc(10*time.Second, proc.kill)
	err = cmd.Wait()
	stuck.Stop()
	proc.release()
	return err
}
