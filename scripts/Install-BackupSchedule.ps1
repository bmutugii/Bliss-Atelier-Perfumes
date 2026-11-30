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
    [string]$PassphraseFile = '.local/backup-key',
    [string]$RunAsUser = "$env:USERDOMAIN\$env:USERNAME",
    [ValidateSet('Password', 'S4U', 'Interactive')][string]$LogonType = 'S4U',
    [pscredential]$Credential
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
    $info = Get-ScheduledTaskInfo -TaskName $TaskName
    $lt = [string]$existing.Principal.LogonType
    [ordered]@{
        task             = $existing.TaskName
        installed        = $true
        state            = [string]$existing.State
        interval         = if ($trigger.DaysInterval) { "$($trigger.DaysInterval)d" } else { 'daily' }
        principal_user   = [string]$existing.Principal.UserId
        logon_type       = $lt
        run_level        = [string]$existing.Principal.RunLevel
        unattended       = ($lt -in @('Password', 'S4U', 'ServiceAccount'))
        last_run_time    = if ($info.LastRunTime) { $info.LastRunTime.ToUniversalTime().ToString('o') } else { $null }
        last_task_result = $info.LastTaskResult
        execute          = $existing.Actions[0].Execute
        arguments        = $existing.Actions[0].Arguments
    } | ConvertTo-Json -Compress
    return
}

if ($LogonType -eq 'Password' -and -not $Credential) {
    throw 'LogonType Password requires -Credential for a least-privilege unattended backup account'
}

$argList = @(
    '-NoProfile', '-NonInteractive', '-InputFormat', 'None', '-ExecutionPolicy', 'Bypass',
    '-File', "`"$backupScript`"",
    '-ComposeFile', "`"$ComposeFile`"",
    '-ProjectName', "`"$ProjectName`"",
    '-BackupRoot', "`"$BackupRoot`"",
    '-PassphraseFile', "`"$PassphraseFile`""
) -join ' '

$action = New-ScheduledTaskAction -Execute 'powershell.exe' -Argument $argList -WorkingDirectory $repoRoot
$trigger = New-ScheduledTaskTrigger -Daily -At $At
$settings = New-ScheduledTaskSettingsSet -StartWhenAvailable -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -ExecutionTimeLimit (New-TimeSpan -Hours 1)

if ($LogonType -eq 'Password') {
    $netCred = $Credential.GetNetworkCredential()
    $userId = if ($netCred.Domain) { "$($netCred.Domain)\$($netCred.UserName)" } else { $netCred.UserName }
    $principal = New-ScheduledTaskPrincipal -UserId $userId -LogonType Password -RunLevel Limited
    Register-ScheduledTask -TaskName $TaskName -Principal $principal -Action $action -Trigger $trigger -Settings $settings -User $userId -Password $netCred.Password -Description 'Bliss Atelier daily encrypted off-volume backup (24h RPO)' -Force | Out-Null
} else {
    $principal = New-ScheduledTaskPrincipal -UserId $RunAsUser -LogonType $LogonType -RunLevel Limited
    Register-ScheduledTask -TaskName $TaskName -Principal $principal -Action $action -Trigger $trigger -Settings $settings -Description 'Bliss Atelier daily encrypted off-volume backup (24h RPO)' -Force | Out-Null
}

$registered = Get-ScheduledTask -TaskName $TaskName
[ordered]@{
    task           = $registered.TaskName
    installed      = $true
    state          = [string]$registered.State
    principal_user = [string]$registered.Principal.UserId
    logon_type     = [string]$registered.Principal.LogonType
    unattended     = ([string]$registered.Principal.LogonType -in @('Password', 'S4U'))
    schedule       = "daily at $At"
} | ConvertTo-Json -Compress
