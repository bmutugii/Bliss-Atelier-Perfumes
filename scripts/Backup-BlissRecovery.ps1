[CmdletBinding()]
param(
    [string]$ComposeFile = 'compose.staging.yaml',
    [string]$ProjectName = $env:COMPOSE_PROJECT_NAME,
    [string]$DbService = 'db',
    [string]$DbUser = 'bliss_admin',
    [string]$DbName = 'bliss_dev',
    [string]$BackupRoot = '.local/backups',
    [Parameter(Mandatory = $true)][string]$PassphraseFile,
    [int]$RetentionDays = 30,
    [string[]]$ConfigPaths = @('compose.staging.yaml', 'infra/docker/Caddyfile', 'docs/templates/opening-stock.json'),
    [string[]]$AssetPaths = @('web/static')
)

$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false

function Resolve-OpenSSL {
    $cmd = Get-Command openssl -ErrorAction SilentlyContinue
    if ($cmd) { return $cmd.Source }
    $gitOpenSSL = 'C:\Program Files\Git\usr\bin\openssl.exe'
    if (Test-Path -LiteralPath $gitOpenSSL) { return $gitOpenSSL }
    throw 'openssl binary not found on PATH or in Git for Windows'
}

function Invoke-Compose {
    param([string[]]$ComposeArgs)
    $stdin = @($input)
    if ($stdin.Count -gt 0) {
        if ($ProjectName) { $stdin | & docker compose -f $ComposeFile -p $ProjectName @ComposeArgs }
        else { $stdin | & docker compose -f $ComposeFile @ComposeArgs }
    } else {
        if ($ProjectName) { & docker compose -f $ComposeFile -p $ProjectName @ComposeArgs }
        else { & docker compose -f $ComposeFile @ComposeArgs }
    }
}

if (-not (Test-Path -LiteralPath $PassphraseFile)) {
    throw "Backup passphrase file not found: $PassphraseFile"
}

$openssl = Resolve-OpenSSL
$repoRoot = Split-Path $PSScriptRoot -Parent
$resolvedRoot = if ([System.IO.Path]::IsPathRooted($BackupRoot)) { $BackupRoot } else { Join-Path $repoRoot $BackupRoot }
New-Item -ItemType Directory -Force -Path $resolvedRoot | Out-Null

$stamp = (Get-Date).ToUniversalTime().ToString('yyyyMMddTHHmmssZ')
$suffix = [guid]::NewGuid().ToString('N').Substring(0, 8)
$backupDir = Join-Path $resolvedRoot "backup-$stamp-$suffix"
$stagingDir = Join-Path $backupDir 'staging'
New-Item -ItemType Directory -Force -Path $stagingDir, (Join-Path $stagingDir 'config'), (Join-Path $stagingDir 'assets') | Out-Null

try {
    # 1. Dump PostgreSQL outside runtime volumes
    $dumpPath = Join-Path $stagingDir 'database.dump'
    $remoteDump = "/tmp/bliss-backup-$suffix.dump"
    Invoke-Compose -ComposeArgs @('exec', '-T', $DbService, 'pg_dump', '--format=custom', '--schema=public', '-U', $DbUser, '-d', $DbName, '-f', $remoteDump) | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'pg_dump inside container failed' }
    try {
        $cid = (Invoke-Compose -ComposeArgs @('ps', '-q', $DbService)).Trim()
        if (-not $cid) { throw "Could not resolve container ID for $DbService" }
        & docker cp "${cid}:$remoteDump" $dumpPath
        if ($LASTEXITCODE -ne 0) { throw 'docker cp of database.dump failed' }
    } finally {
        Invoke-Compose -ComposeArgs @('exec', '-T', $DbService, 'rm', '-f', $remoteDump) | Out-Null
    }

    # 2. Capture pre-backup verification baseline counts/totals (pipe SQL via stdin to preserve double-quoted identifiers)
    $countsSql = @"
SELECT json_build_object(
    'orders_total', (SELECT count(*) FROM public."Order"),
    'paid_orders', (SELECT count(*) FROM public."Order" WHERE "paymentStatus" = 'PAID'),
    'paid_total_kes', (SELECT coalesce(sum("totalKes"), 0) FROM public."Order" WHERE "paymentStatus" = 'PAID'),
    'mpesa_transactions', (SELECT count(*) FROM public."MpesaTransaction"),
    'fulfilled_orders', (SELECT count(*) FROM public.order_fulfillment WHERE status = 'fulfilled'),
    'payment_audit_records', (SELECT count(*) FROM public.payment_audit_ledger)
)::text;
"@
    $countsRaw = $countsSql | Invoke-Compose -ComposeArgs @('exec', '-T', $DbService, 'psql', '-X', '-At', '-U', $DbUser, '-d', $DbName)
    if ($LASTEXITCODE -ne 0 -or -not $countsRaw) { throw 'Failed to query pre-backup baseline counts' }
    $baseline = ($countsRaw | Out-String).Trim() | ConvertFrom-Json

    # 3. Copy non-secret config and catalog/media assets
    foreach ($rel in $ConfigPaths) {
        $src = Join-Path $repoRoot $rel
        if (Test-Path -LiteralPath $src) {
            $dest = Join-Path $stagingDir (Join-Path 'config' $rel)
            New-Item -ItemType Directory -Force -Path (Split-Path $dest -Parent) | Out-Null
            Copy-Item -LiteralPath $src -Destination $dest -Recurse -Force
        }
    }
    foreach ($rel in $AssetPaths) {
        $src = Join-Path $repoRoot $rel
        if (Test-Path -LiteralPath $src) {
            $dest = Join-Path $stagingDir (Join-Path 'assets' $rel)
            New-Item -ItemType Directory -Force -Path (Split-Path $dest -Parent) | Out-Null
            Copy-Item -LiteralPath $src -Destination $dest -Recurse -Force
        }
    }

    # 4. Package and encrypt off-volume archive (AES-256-CBC + PBKDF2)
    $tarPath = Join-Path $backupDir 'bundle.tar.gz'
    $encPath = Join-Path $backupDir 'bundle.tar.gz.enc'
    Push-Location $backupDir
    try {
        & tar -czf 'bundle.tar.gz' -C 'staging' .
        if ($LASTEXITCODE -ne 0) { throw 'tar archive creation failed' }
    } finally {
        Pop-Location
    }

    & $openssl enc -aes-256-cbc -pbkdf2 -salt -in $tarPath -out $encPath -pass "file:$PassphraseFile"
    if ($LASTEXITCODE -ne 0) { throw 'openssl encryption failed' }

    $encHash = (Get-FileHash -Algorithm SHA256 -LiteralPath $encPath).Hash.ToLowerInvariant()
    $dumpHash = (Get-FileHash -Algorithm SHA256 -LiteralPath $dumpPath).Hash.ToLowerInvariant()

    $manifest = [ordered]@{
        created_at_utc    = (Get-Date).ToUniversalTime().ToString('o')
        database          = $DbName
        encrypted_archive = 'bundle.tar.gz.enc'
        encrypted_sha256  = $encHash
        dump_sha256       = $dumpHash
        retention_days    = $RetentionDays
        baseline          = $baseline
    }
    $manifestPath = Join-Path $backupDir 'manifest.json'
    [IO.File]::WriteAllText($manifestPath, ($manifest | ConvertTo-Json -Depth 10), [Text.UTF8Encoding]::new($false))
} finally {
    # Ensure zero unencrypted dump/tar files remain on disk
    Remove-Item -LiteralPath (Join-Path $backupDir 'bundle.tar.gz') -Force -ErrorAction SilentlyContinue
    Remove-Item -LiteralPath $stagingDir -Recurse -Force -ErrorAction SilentlyContinue
}

# 5. Enforce rolling backup retention (default 30 days)
$cutoff = (Get-Date).ToUniversalTime().AddDays(-$RetentionDays)
Get-ChildItem -LiteralPath $resolvedRoot -Directory -Filter 'backup-*' | Where-Object {
    $_.LastWriteTimeUtc -lt $cutoff
} | ForEach-Object {
    Remove-Item -LiteralPath $_.FullName -Recurse -Force
}

Write-Output $backupDir
