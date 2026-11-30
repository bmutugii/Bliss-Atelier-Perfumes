[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)][string]$BackupDir,
    [Parameter(Mandatory = $true)][string]$PassphraseFile,
    [string]$ComposeFile = 'compose.staging.yaml',
    [Parameter(Mandatory = $true)][string]$ProjectName,
    [string]$DbService = 'db',
    [string]$DbUser = 'bliss_admin',
    [string]$DbName = 'bliss_dev',
    [string]$ArtifactsTargetDir = '',
    [bool]$ApplyRetention = $true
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
        $stdin | & docker compose -f $ComposeFile -p $ProjectName @ComposeArgs
    } else {
        & docker compose -f $ComposeFile -p $ProjectName @ComposeArgs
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

$sw = [System.Diagnostics.Stopwatch]::StartNew()

$manifestPath = Join-Path $BackupDir 'manifest.json'
if (-not (Test-Path -LiteralPath $manifestPath)) { throw "Missing manifest.json in $BackupDir" }
if (-not (Test-Path -LiteralPath $PassphraseFile)) { throw "Passphrase file not found: $PassphraseFile" }

$manifest = Get-Content -LiteralPath $manifestPath -Raw | ConvertFrom-Json
$encPath = Join-Path $BackupDir $manifest.encrypted_archive
if (-not (Test-Path -LiteralPath $encPath)) { throw "Missing encrypted archive: $encPath" }

# Verify keyed HMAC-SHA256 over canonical manifest metadata (which binds snapshot_at_utc, baseline, and encrypted_sha256), then verify ciphertext SHA-256
if (-not $manifest.hmac_sha256) {
    throw 'Backup manifest missing hmac_sha256 authentication tag'
}
$actualHmac = Get-BytesHmacSha256Hex -PayloadBytes (Get-ManifestCanonicalBytes $manifest) -PassFile $PassphraseFile
if ($actualHmac -ne $manifest.hmac_sha256) {
    throw "Backup manifest HMAC-SHA256 verification failed: expected $($manifest.hmac_sha256), got $actualHmac"
}

$actualEncHash = (Get-FileHash -Algorithm SHA256 -LiteralPath $encPath).Hash.ToLowerInvariant()
if ($actualEncHash -ne $manifest.encrypted_sha256) {
    throw "Encrypted backup SHA-256 mismatch: expected $($manifest.encrypted_sha256), got $actualEncHash"
}

$openssl = Resolve-OpenSSL
$repoRoot = Split-Path $PSScriptRoot -Parent
if (-not $ArtifactsTargetDir) {
    $ArtifactsTargetDir = Join-Path $repoRoot ".local/restored-$ProjectName"
}
$workDir = Join-Path ([System.IO.Path]::GetTempPath()) ('bliss-restore-' + [guid]::NewGuid().ToString('N').Substring(0, 8))
New-Item -ItemType Directory -Force -Path $workDir | Out-Null

try {
    $tarPath = Join-Path $workDir 'bundle.tar.gz'
    & $openssl enc -d -aes-256-cbc -pbkdf2 -in $encPath -out $tarPath -pass "file:$PassphraseFile"
    if ($LASTEXITCODE -ne 0) { throw 'Failed to decrypt backup archive' }

    $extractDir = Join-Path $workDir 'extracted'
    New-Item -ItemType Directory -Force -Path $extractDir | Out-Null
    Push-Location $workDir
    try {
        & tar -xzf 'bundle.tar.gz' -C 'extracted'
        if ($LASTEXITCODE -ne 0) { throw 'Failed to extract decrypted tar archive' }
    } finally {
        Pop-Location
    }

    $dumpPath = Join-Path $extractDir 'database.dump'
    if (-not (Test-Path -LiteralPath $dumpPath)) { throw 'Restored archive missing database.dump' }
    $actualDumpHash = (Get-FileHash -Algorithm SHA256 -LiteralPath $dumpPath).Hash.ToLowerInvariant()
    if ($actualDumpHash -ne $manifest.dump_sha256) {
        throw "Decrypted dump SHA-256 mismatch: expected $($manifest.dump_sha256), got $actualDumpHash"
    }

    # Restore bundled config and assets to explicit target location
    New-Item -ItemType Directory -Force -Path $ArtifactsTargetDir | Out-Null
    foreach ($sub in @('config', 'assets')) {
        $srcSub = Join-Path $extractDir $sub
        if (Test-Path -LiteralPath $srcSub) {
            $dstSub = Join-Path $ArtifactsTargetDir $sub
            if (Test-Path -LiteralPath $dstSub) { Remove-Item -LiteralPath $dstSub -Recurse -Force }
            Copy-Item -LiteralPath $srcSub -Destination $dstSub -Recurse -Force
        }
    }

    # Ensure target DB has exact approved schema, bliss_ops.schema_ready(), and role grants
    Invoke-Compose -ComposeArgs @('run', '--rm', 'migrate') | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Target migrate initialization failed' }

    # Copy dump into isolated target DB container and restore data cleanly
    $cid = (Invoke-Compose -ComposeArgs @('ps', '-q', $DbService)).Trim()
    if (-not $cid) { throw "Could not resolve target container ID for $DbService in project $ProjectName" }

    $remoteDump = '/tmp/bliss-restore.dump'
    & docker cp $dumpPath "${cid}:$remoteDump"
    if ($LASTEXITCODE -ne 0) { throw 'docker cp into target db container failed' }
    try {
        $truncateSql = @"
DO `$`$
DECLARE stmt text;
BEGIN
    SELECT 'TRUNCATE TABLE ' || string_agg(format('%I.%I', schemaname, tablename), ', ') || ' RESTART IDENTITY CASCADE'
    INTO stmt
    FROM pg_tables
    WHERE schemaname = 'public';
    IF stmt IS NOT NULL THEN
        EXECUTE stmt;
    END IF;
END `$`$;
"@
        $truncateSql | Invoke-Compose -ComposeArgs @('exec', '-T', $DbService, 'psql', '-X', '-v', 'ON_ERROR_STOP=1', '-U', $DbUser, '-d', $DbName) | Out-Null
        if ($LASTEXITCODE -ne 0) { throw 'Failed to truncate target tables before data restore' }
        Invoke-Compose -ComposeArgs @('exec', '-T', $DbService, 'pg_restore', '--data-only', '--disable-triggers', '--exit-on-error', '-U', $DbUser, '-d', $DbName, $remoteDump) | Out-Null
        if ($LASTEXITCODE -ne 0) { throw 'pg_restore failed' }
    } finally {
        Invoke-Compose -ComposeArgs @('exec', '-T', $DbService, 'sh', '-c', "rm -f $remoteDump 2>/dev/null || true") | Out-Null
    }

    # Reapply R01 data-lifecycle retention rules before reopening access
    if ($ApplyRetention) {
        Invoke-Compose -ComposeArgs @('run', '--rm', '--entrypoint', '/app/devstack', 'migrate', 'apply-retention') | Out-Null
        if ($LASTEXITCODE -ne 0) { throw 'Post-restore apply-retention failed' }
    }

    # Verify counts/receipts/totals match pre-backup manifest (pipe SQL via stdin to preserve double-quoted identifiers)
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
    if ($LASTEXITCODE -ne 0 -or -not $countsRaw) { throw 'Failed to query restored counts' }
    $restored = ($countsRaw | Out-String).Trim() | ConvertFrom-Json

    foreach ($field in @('orders_total', 'paid_orders', 'paid_total_kes', 'mpesa_transactions', 'fulfilled_orders', 'payment_audit_records')) {
        if ($restored.$field -ne $manifest.baseline.$field) {
            throw "Restored verification mismatch for ${field}: expected $($manifest.baseline.$field), got $($restored.$field)"
        }
    }

    $sw.Stop()
    [ordered]@{
        rto_seconds          = [Math]::Round($sw.Elapsed.TotalSeconds, 2)
        snapshot_at_utc      = $manifest.snapshot_at_utc
        artifacts_restored   = $ArtifactsTargetDir
        restored             = $restored
    } | ConvertTo-Json -Depth 5
} finally {
    Remove-Item -LiteralPath $workDir -Recurse -Force -ErrorAction SilentlyContinue
}
