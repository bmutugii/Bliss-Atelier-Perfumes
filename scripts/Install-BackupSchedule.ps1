[CmdletBinding(DefaultParameterSetName = 'Install')]
param(
    [Parameter(ParameterSetName = 'Install')][switch]$Install,
    [Parameter(ParameterSetName = 'Status')][switch]$Status,
    [Parameter(ParameterSetName = 'Uninstall')][switch]$Uninstall,
    [string]$TaskName = 'BlissAtelier-DailyBackup',
    [string]$At = '02:00',
    [string]$ComposeFile = 'compose.staging.yaml',
    [string]$ProjectName = 'bliss-staging',
    [string]$BackupRoot = '.local/backups',
    [string]$PassphraseFile = '.local/backup-key'
)

$ErrorActionPreference = 'Stop'
$repoRoot = Split-Path $PSScriptRoot -Parent
$backupScript = Join-Path $PSScriptRoot 'Backup-BlissRecovery.ps1'

if ($Uninstall) {
    $existing = Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
    if ($existing) {
        Unregister-ScheduledTask -TaskName $TaskName -Confirm:$false
    }
    [ordered]@{ task = $TaskName; status = 'uninstalled' } | ConvertTo-Json -Compress
    return
}

if ($Status) {
    $existing = Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
    if (-not $existing) {
        [ordered]@{ task = $TaskName; installed = $false } | ConvertTo-Json -Compress
        return
    }
    $trigger = $existing.Triggers | Select-Object -First 1
    [ordered]@{
        task      = $existing.TaskName
        installed = $true
        state     = [string]$existing.State
        interval  = if ($trigger.DaysInterval) { "$($trigger.DaysInterval)d" } else { 'daily' }
        execute   = $existing.Actions[0].Execute
        arguments = $existing.Actions[0].Arguments
    } | ConvertTo-Json -Compress
    return
}

$argList = @(
    '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass',
    '-File', "`"$backupScript`"",
    '-ComposeFile', "`"$ComposeFile`"",
    '-ProjectName', "`"$ProjectName`"",
    '-BackupRoot', "`"$BackupRoot`"",
    '-PassphraseFile', "`"$PassphraseFile`""
) -join ' '

$action = New-ScheduledTaskAction -Execute 'powershell.exe' -Argument $argList -WorkingDirectory $repoRoot
$trigger = New-ScheduledTaskTrigger -Daily -At $At
$settings = New-ScheduledTaskSettingsSet -StartWhenAvailable -ExecutionTimeLimit (New-TimeSpan -Hours 1)

Register-ScheduledTask -TaskName $TaskName -Action $action -Trigger $trigger -Settings $settings -Description 'Bliss Atelier daily encrypted off-volume backup (24h RPO)' -Force | Out-Null

$registered = Get-ScheduledTask -TaskName $TaskName
[ordered]@{
    task      = $registered.TaskName
    installed = $true
    state     = [string]$registered.State
    schedule  = "daily at $At"
} | ConvertTo-Json -Compress
