package autostart

import (
	"encoding/xml"
	"fmt"
	"path/filepath"
	"strings"
)

func definition(system, home, exe, path string) (string, string) {
	switch system {
	case "linux":
		quote := func(s string) string {
			return "\"" + strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "%", "%%", "$", "$$").Replace(s) + "\""
		}
		return filepath.Join(home, ".config/systemd/user/szu-net.service"), fmt.Sprintf(`# Managed by szu-net
[Unit]
Description=SZU network monitor
[Service]
ExecStart=%s --internal-service -c %s
Restart=on-abnormal
RestartSec=30
[Install]
WantedBy=default.target
`, quote(exe), quote(path))
	case "darwin":
		escape := func(s string) string { var b strings.Builder; xml.EscapeText(&b, []byte(s)); return b.String() }
		return filepath.Join(home, "Library/LaunchAgents/"+label+".plist"), fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!-- Managed by szu-net -->
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>--internal-service</string><string>-c</string><string>%s</string></array>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><dict><key>Crashed</key><true/></dict>
<key>ThrottleInterval</key><integer>30</integer>
</dict></plist>
`, label, escape(exe), escape(path))
	case "openwrt":
		quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
		return "/etc/init.d/szu-net", fmt.Sprintf(`#!/bin/sh /etc/rc.common
# Managed by szu-net
START=99
USE_PROCD=1
start_service() {
 procd_open_instance main
 procd_set_param env HOME=%s
 procd_set_param command %s --internal-service -c %s
 procd_close_instance
}
`, quote(home), quote(exe), quote(path))
	}
	return "", ""
}

const windowsPrelude = `$ErrorActionPreference='Stop'; $user=[Security.Principal.WindowsIdentity]::GetCurrent(); $name='szu-net-'+$user.User.Value; $task=Get-ScheduledTask -TaskPath '\' | Where-Object { $_.TaskName -eq $name };
$argsExpected='--internal-service -c "'+$env:SZU_CONFIG+'"';
if ($task -and ($task.Actions.Count -ne 1 -or $task.Actions[0].Execute -ne $env:SZU_EXE -or $task.Actions[0].Arguments -ne $argsExpected -or ($task.Description -and $task.Description -ne 'Managed by szu-net'))) { throw 'Task ownership mismatch' }; `

var windowsScripts = map[string]string{
	"status":  `if ($task) { $task.State } else { 'Absent' }`,
	"stop":    `if (!$task) { throw 'Task missing' }; Stop-ScheduledTask -InputObject $task`,
	"start":   `if (!$task) { throw 'Task missing' }; Start-ScheduledTask -InputObject $task`,
	"disable": `if ($task) { Stop-ScheduledTask -InputObject $task; Unregister-ScheduledTask -InputObject $task -Confirm:$false }`,
	"enable":  `$a=New-ScheduledTaskAction -Execute $env:SZU_EXE -Argument ('--internal-service -c "'+$env:SZU_CONFIG+'"'); $t=New-ScheduledTaskTrigger -AtLogOn -User $user.Name; $s=New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries; $p=New-ScheduledTaskPrincipal -UserId $user.Name -LogonType Interactive; if ($task) { Stop-ScheduledTask -InputObject $task }; Register-ScheduledTask -Description 'Managed by szu-net' -TaskName $name -Action $a -Trigger $t -Settings $s -Principal $p -Force | Out-Null; Start-ScheduledTask -TaskName $name -TaskPath '\'`,
}
