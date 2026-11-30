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

function Get-BytesHmacSha256Hex([byte[]]$PayloadBytes, [string]$PassFile) {
    $passBytes = [IO.File]::ReadAllBytes($PassFile)
    $sha = [System.Security.Cryptography.SHA256]::Create()
    try {
        $macKey = $sha.ComputeHash($passBytes)
    } finally {
        $sha.Dispose()
    }
    $hmac = [System.Security.Cryptography.HMACSHA256]::new($macKey)
    try {
        $hashBytes = $hmac.ComputeHash($PayloadBytes)
        return ([BitConverter]::ToString($hashBytes) -replace '-', '').ToLowerInvariant()
    } finally {
        $hmac.Dispose()
    }
}

function Get-ManifestCanonicalBytes($m) {
    $baselineOrdered = [ordered]@{
        orders_total          = [int64]$m.baseline.orders_total
        paid_orders           = [int64]$m.baseline.paid_orders
        paid_total_kes        = [int64]$m.baseline.paid_total_kes
        mpesa_transactions    = [int64]$m.baseline.mpesa_transactions
        fulfilled_orders      = [int64]$m.baseline.fulfilled_orders
        payment_audit_records = [int64]$m.baseline.payment_audit_records
    }
    $canonical = [ordered]@{
        snapshot_at_utc   = [string]$m.snapshot_at_utc
        created_at_utc    = [string]$m.created_at_utc
        database          = [string]$m.database
        encrypted_archive = [string]$m.encrypted_archive
        encrypted_sha256  = [string]$m.encrypted_sha256
        dump_sha256       = [string]$m.dump_sha256
        retention_days    = [int]$m.retention_days
        baseline          = $baselineOrdered
    }
    $json = $canonical | ConvertTo-Json -Depth 10 -Compress
    return [Text.UTF8Encoding]::new($false).GetBytes($json)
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

$snapOutFile = Join-Path $backupDir 'snapshot.json'
$snapTag = "bliss_snap_$suffix"
$snapJob = $null

try {
    if ($ProjectName) {
        $cid = (& docker ps -q --filter "label=com.docker.compose.project=$ProjectName" --filter "label=com.docker.compose.service=$DbService" | Select-Object -First 1)
        if ($cid) { $cid = $cid.Trim() }
    } else {
        $cid = (Invoke-Compose -ComposeArgs @('ps', '-q', $DbService)).Trim()
    }
    if (-not $cid) { throw "Could not resolve container ID for $DbService" }

    # 1. Export a consistent PostgreSQL REPEATABLE READ snapshot and capture its timestamp + baseline counts from that exact snapshot
    $remoteSnap = "/tmp/bliss-snap-$suffix.json"
    $snapSql = @"
BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY;
\o $remoteSnap
SELECT json_build_object(
    'snapshot_id', pg_export_snapshot(),
    'snapshot_at_utc', to_char(now() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
    'baseline', json_build_object(
        'orders_total', (SELECT count(*) FROM public."Order"),
        'paid_orders', (SELECT count(*) FROM public."Order" WHERE "paymentStatus" = 'PAID'),
        'paid_total_kes', (SELECT coalesce(sum("totalKes"), 0) FROM public."Order" WHERE "paymentStatus" = 'PAID'),
        'mpesa_transactions', (SELECT count(*) FROM public."MpesaTransaction"),
        'fulfilled_orders', (SELECT count(*) FROM public.order_fulfillment WHERE status = 'fulfilled'),
        'payment_audit_records', (SELECT count(*) FROM public.payment_audit_ledger)
    )
)::text;
\o
SELECT pg_sleep(180) /* $snapTag */;
COMMIT;
"@
    $snapJob = Start-Job -ScriptBlock {
        param($containerId, $dbUser, $dbName, $sql)
        $sql | & docker exec -i $containerId psql -X -At -v ON_ERROR_STOP=1 -U $dbUser -d $dbName | Out-Null
    } -ArgumentList $cid, $DbUser, $DbName, $snapSql

    $snapInfo = $null
    for ($i = 0; $i -lt 40; $i++) {
        $ErrorActionPreference = 'Continue'
        $rawSnap = (& docker exec $cid cat $remoteSnap 2>$null | Out-String).Trim()
        $catExit = $LASTEXITCODE
        $ErrorActionPreference = 'Stop'
        if ($catExit -eq 0 -and $rawSnap.StartsWith('{')) {
            $snapInfo = $rawSnap | ConvertFrom-Json
            break
        }
        Start-Sleep -Milliseconds 500
    }
    if (-not $snapInfo -or -not $snapInfo.snapshot_id) {
        throw 'Failed to export consistent PostgreSQL snapshot for backup'
    }

    # 2. Dump PostgreSQL using the exact exported snapshot outside runtime volumes
    $dumpPath = Join-Path $stagingDir 'database.dump'
    $remoteDump = "/tmp/bliss-backup-$suffix.dump"
    try {
        & docker exec $cid pg_dump --format=custom --schema=public "--snapshot=$($snapInfo.snapshot_id)" -U $DbUser -d $DbName -f $remoteDump
        if ($LASTEXITCODE -ne 0) { throw 'pg_dump with exported snapshot failed' }
        & docker cp "${cid}:$remoteDump" $dumpPath
        if ($LASTEXITCODE -ne 0) { throw 'docker cp of database.dump failed' }
    } finally {
        & docker exec $cid rm -f $remoteDump $remoteSnap | Out-Null
        "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query LIKE '%$snapTag%' AND query NOT LIKE '%pg_stat_activity%' AND pid <> pg_backend_pid();" | & docker exec -i $cid psql -X -At -U $DbUser -d $DbName | Out-Null
        if ($snapJob) {
            Stop-Job -Job $snapJob -ErrorAction SilentlyContinue | Out-Null
            Remove-Job -Job $snapJob -Force -ErrorAction SilentlyContinue | Out-Null
        }
    }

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

    # 4. Package, encrypt (AES-256-CBC + PBKDF2), and authenticate (keyed HMAC-SHA256)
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

    $manifestBody = [ordered]@{
        snapshot_at_utc   = $snapInfo.snapshot_at_utc
        created_at_utc    = (Get-Date).ToUniversalTime().ToString('o')
        database          = $DbName
        encrypted_archive = 'bundle.tar.gz.enc'
        encrypted_sha256  = $encHash
        dump_sha256       = $dumpHash
        retention_days    = $RetentionDays
        baseline          = $snapInfo.baseline
    }
    $manifestHmac = Get-BytesHmacSha256Hex -PayloadBytes (Get-ManifestCanonicalBytes $manifestBody) -PassFile $PassphraseFile
    $manifest = [ordered]@{
        snapshot_at_utc   = $manifestBody.snapshot_at_utc
        created_at_utc    = $manifestBody.created_at_utc
        database          = $manifestBody.database
        encrypted_archive = $manifestBody.encrypted_archive
        encrypted_sha256  = $manifestBody.encrypted_sha256
        dump_sha256       = $manifestBody.dump_sha256
        retention_days    = $manifestBody.retention_days
        baseline          = $manifestBody.baseline
        hmac_sha256       = $manifestHmac
    }
    $manifestPath = Join-Path $backupDir 'manifest.json'
    [IO.File]::WriteAllText($manifestPath, ($manifest | ConvertTo-Json -Depth 10), [Text.UTF8Encoding]::new($false))
} finally {
    if ($snapJob) {
        Stop-Job -Job $snapJob -ErrorAction SilentlyContinue | Out-Null
        Remove-Job -Job $snapJob -Force -ErrorAction SilentlyContinue | Out-Null
    }
    Remove-Item -LiteralPath $snapOutFile -Force -ErrorAction SilentlyContinue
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
