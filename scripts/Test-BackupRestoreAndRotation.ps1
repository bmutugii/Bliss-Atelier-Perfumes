[CmdletBinding()]
param(
    [string]$BackendTag = '',
    [string]$PostgresTag = ''
)

$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false
$repoRoot = Split-Path $PSScriptRoot -Parent
$runId = [guid]::NewGuid().ToString('N').Substring(0, 8)
$srcProject = 'bliss-r27-src-' + $runId
$dstProject = 'bliss-r27-dst-' + $runId
$srcSecrets = Join-Path $repoRoot ('.local/r27-src-sec-' + $runId)
$dstSecrets = Join-Path $repoRoot ('.local/r27-dst-sec-' + $runId)
$backupRoot = Join-Path $repoRoot ('.local/r27-backups-' + $runId)
$restoredArtifactsDir = Join-Path $repoRoot ('.local/r27-restored-artifacts-' + $runId)
$keyFile = Join-Path $repoRoot ('.local/r27-key-' + $runId)
$tag = 'r27-' + $runId

function FreePort {
    $l = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0)
    $l.Start()
    $p = [string]$l.LocalEndpoint.Port
    $l.Stop()
    return $p
}

function Status([string]$url) {
    for ($i = 0; $i -lt 12; $i++) {
        try { return [int](Invoke-WebRequest -UseBasicParsing -Uri $url -TimeoutSec 10).StatusCode }
        catch {
            if ($null -ne $_.Exception.Response) { return [int]$_.Exception.Response.StatusCode }
            if ($i -eq 11) { throw }
            Start-Sleep -Seconds 2
        }
    }
}

$envBackup = @{}
foreach ($k in @('COMPOSE_PROJECT_NAME','BLISS_SECRET_DIR','BLISS_HTTP_PORT','BLISS_HTTPS_PORT','BLISS_BACKEND_IMAGE','BLISS_FRONTEND_IMAGE','BLISS_POSTGRES_IMAGE','BLISS_LOCAL_DEV','BLISS_SITE_ADDRESS','POSTGRES_DB')) {
    $envBackup[$k] = [Environment]::GetEnvironmentVariable($k, 'Process')
}

Push-Location $repoRoot
try {
    New-Item -ItemType Directory -Force -Path $srcSecrets, $dstSecrets, $backupRoot | Out-Null
    [IO.File]::WriteAllText($keyFile, ([guid]::NewGuid().ToString('N') + [guid]::NewGuid().ToString('N')), [Text.UTF8Encoding]::new($false))

    $cleanupImages = $false
    if ($BackendTag -and $PostgresTag) {
        Write-Host "=== 1. Reusing provided R27 verification images ($BackendTag / $PostgresTag) ==="
        $backendImg = "bliss-backend:$BackendTag"
        $frontendImg = "bliss-frontend:$BackendTag"
        $postgresImg = "bliss-postgres:$PostgresTag"
    } else {
        Write-Host '=== 1. Building R27 verification images ==='
        $cleanupImages = $true
        $backendImg = "bliss-backend:$tag"
        $frontendImg = "bliss-frontend:$tag"
        $postgresImg = "bliss-postgres:$tag"
        docker build -t $backendImg -f Dockerfile .
        if ($LASTEXITCODE -ne 0) { throw 'Backend image build failed' }
        docker tag $backendImg $frontendImg
        if ($LASTEXITCODE -ne 0) { throw 'Frontend image tag failed' }
        docker build -t $postgresImg -f infra/docker/postgres.Dockerfile infra/docker
        if ($LASTEXITCODE -ne 0) { throw 'Postgres image build failed' }
    }

    go run ./cmd/devstack secrets $srcSecrets
    if ($LASTEXITCODE -ne 0) { throw 'Source secret generation failed' }
    go run ./cmd/devstack secrets $dstSecrets
    if ($LASTEXITCODE -ne 0) { throw 'Target secret generation failed' }

    $srcPort = FreePort
    $srcHttps = FreePort
    $dstPort = FreePort
    $dstHttps = FreePort

    $env:BLISS_BACKEND_IMAGE = $backendImg
    $env:BLISS_FRONTEND_IMAGE = $frontendImg
    $env:BLISS_POSTGRES_IMAGE = $postgresImg
    $env:BLISS_LOCAL_DEV = '1'
    $env:BLISS_SITE_ADDRESS = ':80'
    $env:POSTGRES_DB = 'bliss_dev'

    Write-Host '=== 2. Booting source staging stack and seeding pre-backup state ==='
    $env:COMPOSE_PROJECT_NAME = $srcProject
    $env:BLISS_SECRET_DIR = $srcSecrets
    $env:BLISS_HTTP_PORT = $srcPort
    $env:BLISS_HTTPS_PORT = $srcHttps

    docker compose -f compose.staging.yaml -p $srcProject up -d --wait --wait-timeout 240
    if ($LASTEXITCODE -ne 0) { throw 'Source staging stack failed to start' }
    $srcOrigin = "http://127.0.0.1:$srcPort"
    if ((Status "$srcOrigin/api/health/ready") -ne 200) { throw 'Source API readiness failed' }

    @"
UPDATE public.stock_control SET authority='replacement', reconciled_until=now() + interval '1 hour';
UPDATE public.catalog_product SET stock=10, opened=true WHERE id='p1';
"@ | docker compose -f compose.staging.yaml -p $srcProject exec -T db psql -X -v ON_ERROR_STOP=1 -U bliss_admin -d bliss_dev | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Failed to open catalog stock' }

    # Create Order A (paid before T0), Order B (pending before T0, paid after T0), plus aged retention fixtures.
    $orderA = Invoke-RestMethod -Method Post -Uri "$srcOrigin/api/orders" -ContentType 'application/json' -Body (@{
        customer = @{ name = 'PreBackup Paid'; phone = '0712345678'; delivery = 'pickup'; location = 'Mombasa' }
        items    = @(@{ id = 'p1'; qty = 1 })
    } | ConvertTo-Json -Depth 4)
    $orderB = Invoke-RestMethod -Method Post -Uri "$srcOrigin/api/orders" -ContentType 'application/json' -Body (@{
        customer = @{ name = 'PostBackup Paid'; phone = '0722334455'; delivery = 'pickup'; location = 'Mombasa' }
        items    = @(@{ id = 'p1'; qty = 1 })
    } | ConvertTo-Json -Depth 4)
    $orderAged = Invoke-RestMethod -Method Post -Uri "$srcOrigin/api/orders" -ContentType 'application/json' -Body (@{
        customer = @{ name = 'Aged Customer'; phone = '0733445566'; delivery = 'pickup'; location = 'Old Address' }
        items    = @(@{ id = 'p1'; qty = 1 })
    } | ConvertTo-Json -Depth 4)
    $orderAgedExc = Invoke-RestMethod -Method Post -Uri "$srcOrigin/api/orders" -ContentType 'application/json' -Body (@{
        customer = @{ name = 'Open Exception Customer'; phone = '0744556677'; delivery = 'pickup'; location = 'Protected Address' }
        items    = @(@{ id = 'p1'; qty = 1 })
    } | ConvertTo-Json -Depth 4)

    $idA = $orderA.order.id
    $idB = $orderB.order.id
    $idAged = $orderAged.order.id
    $idAgedExc = $orderAgedExc.order.id
    $totalA = $orderA.order.totalKes
    $totalB = $orderB.order.totalKes

    @"
INSERT INTO public."MpesaTransaction" (id, "createdAt", "updatedAt", "orderId", "mpesaReceiptNumber", status)
VALUES ('tx-a', now(), now(), '$idA', 'RCPT-R27-A', 'SUCCEEDED');
UPDATE public."Order" SET "paymentStatus"='PAID', "updatedAt"=now() WHERE id='$idA';
UPDATE public.order_fulfillment SET status='fulfilled', updated_at=now() - interval '95 days' WHERE order_id IN ('$idAged', '$idAgedExc');
UPDATE public."Order" SET "paymentStatus"='PAID', "updatedAt"=now() - interval '95 days' WHERE id IN ('$idAged', '$idAgedExc');
INSERT INTO public.payment_exception (id, order_id, exception_type, provider, customer_phone, expected_amount_kes, status, resolution_action, resolved_by, created_at, updated_at)
VALUES (gen_random_uuid(), '$idAged', 'DUPLICATE_RECEIPT', 'mpesa', '254733445566', $totalA, 'resolved', 'dismissed_duplicate', 'owner-r27', now() - interval '95 days', now() - interval '95 days');
INSERT INTO public.payment_exception (id, order_id, exception_type, provider, customer_phone, expected_amount_kes, status, created_at, updated_at)
VALUES (gen_random_uuid(), '$idAgedExc', 'AMOUNT_MISMATCH', 'mpesa', '254744556677', $totalA, 'open', now() - interval '95 days', now() - interval '95 days');
INSERT INTO public.admin_audit_log (id, user_id, actor_role, action, resource, resource_id, ip_address, metadata, created_at)
VALUES ('aud-r27-old', NULL, 'owner', 'old_sec_action', 'session', 'ses-r27', '127.0.0.1', '{}'::jsonb, now() - interval '370 days'),
       ('aud-r27-old-fin', NULL, 'owner', 'resolve_payment_exception', 'payment_exception', '$idAgedExc', '127.0.0.1', '{}'::jsonb, now() - interval '370 days');
"@ | docker compose -f compose.staging.yaml -p $srcProject exec -T db psql -X -v ON_ERROR_STOP=1 -U bliss_admin -d bliss_dev | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Failed to seed pre-backup state' }

    Write-Host '=== 3. Creating encrypted off-volume backup (T0) ==='
    $backupDir = (& (Join-Path $PSScriptRoot 'Backup-BlissRecovery.ps1') -ComposeFile 'compose.staging.yaml' -ProjectName $srcProject -BackupRoot $backupRoot -PassphraseFile $keyFile | Select-Object -Last 1).Trim()
    if ($LASTEXITCODE -ne 0 -or -not (Test-Path -LiteralPath $backupDir)) { throw 'Backup-BlissRecovery.ps1 failed' }
    if (Test-Path -LiteralPath (Join-Path $backupDir 'bundle.tar.gz')) { throw 'Plaintext bundle.tar.gz was not removed' }
    if (Test-Path -LiteralPath (Join-Path $backupDir 'staging')) { throw 'Plaintext staging directory was not removed' }
    $manifestObj = Get-Content -LiteralPath (Join-Path $backupDir 'manifest.json') -Raw | ConvertFrom-Json
    if (-not $manifestObj.snapshot_at_utc -or -not $manifestObj.hmac_sha256) {
        throw 'Backup manifest missing snapshot_at_utc or hmac_sha256'
    }
    Write-Host "Encrypted backup created at: $backupDir (snapshot=$($manifestObj.snapshot_at_utc))"

    # Negative control: prove tampered ciphertext + recomputed SHA-256 is rejected by HMAC-SHA256
    $tamperDir = Join-Path $backupRoot ('tamper-' + $runId)
    Copy-Item -LiteralPath $backupDir -Destination $tamperDir -Recurse -Force
    try {
        $tamperEnc = Join-Path $tamperDir 'bundle.tar.gz.enc'
        $bytes = [IO.File]::ReadAllBytes($tamperEnc)
        $bytes[0] = $bytes[0] -bxor 0xFF
        [IO.File]::WriteAllBytes($tamperEnc, $bytes)
        $tamperManifestPath = Join-Path $tamperDir 'manifest.json'
        $tamperManifest = Get-Content -LiteralPath $tamperManifestPath -Raw | ConvertFrom-Json
        $tamperManifest.encrypted_sha256 = (Get-FileHash -Algorithm SHA256 -LiteralPath $tamperEnc).Hash.ToLowerInvariant()
        [IO.File]::WriteAllText($tamperManifestPath, ($tamperManifest | ConvertTo-Json -Depth 10), [Text.UTF8Encoding]::new($false))
        $hmacRejected = $false
        try {
            & (Join-Path $PSScriptRoot 'Restore-BlissRecovery.ps1') -BackupDir $tamperDir -PassphraseFile $keyFile -ComposeFile 'compose.staging.yaml' -ProjectName $dstProject | Out-Null
        } catch {
            if ($_.Exception.Message -match 'HMAC-SHA256') { $hmacRejected = $true }
        }
        if (-not $hmacRejected) { throw 'Tampered backup archive was not rejected by HMAC-SHA256 verification' }

        # Negative control 2: restore valid ciphertext, tamper only snapshot_at_utc in manifest.json
        Copy-Item -LiteralPath (Join-Path $backupDir 'bundle.tar.gz.enc') -Destination $tamperEnc -Force
        Copy-Item -LiteralPath (Join-Path $backupDir 'manifest.json') -Destination $tamperManifestPath -Force
        $tamperMeta = Get-Content -LiteralPath $tamperManifestPath -Raw | ConvertFrom-Json
        $tamperMeta.snapshot_at_utc = '2026-01-01T00:00:00.000000Z'
        [IO.File]::WriteAllText($tamperManifestPath, ($tamperMeta | ConvertTo-Json -Depth 10), [Text.UTF8Encoding]::new($false))
        $metaRejected = $false
        try {
            & (Join-Path $PSScriptRoot 'Restore-BlissRecovery.ps1') -BackupDir $tamperDir -PassphraseFile $keyFile -ComposeFile 'compose.staging.yaml' -ProjectName $dstProject | Out-Null
        } catch {
            if ($_.Exception.Message -match 'HMAC-SHA256') { $metaRejected = $true }
        }
        if (-not $metaRejected) { throw 'Tampered manifest metadata was not rejected by HMAC-SHA256 verification' }
    } finally {
        Remove-Item -LiteralPath $tamperDir -Recurse -Force -ErrorAction SilentlyContinue
    }

    Write-Host '=== 4. Simulating post-backup payment collection (T1 > T0) for Order B ==='
    @"
INSERT INTO public."MpesaTransaction" (id, "createdAt", "updatedAt", "orderId", "mpesaReceiptNumber", status)
VALUES ('tx-b-post', now(), now(), '$idB', 'RCPT-R27-B', 'SUCCEEDED');
UPDATE public."Order" SET "paymentStatus"='PAID', "updatedAt"=now() WHERE id='$idB';
"@ | docker compose -f compose.staging.yaml -p $srcProject exec -T db psql -X -v ON_ERROR_STOP=1 -U bliss_admin -d bliss_dev | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Failed to simulate post-backup settlement on source' }

    Write-Host '=== 5. Booting isolated restore target and running measured restore ==='
    $env:COMPOSE_PROJECT_NAME = $dstProject
    $env:BLISS_SECRET_DIR = $dstSecrets
    $env:BLISS_HTTP_PORT = $dstPort
    $env:BLISS_HTTPS_PORT = $dstHttps

    docker compose -f compose.staging.yaml -p $dstProject up -d --wait --wait-timeout 240 db
    if ($LASTEXITCODE -ne 0) { throw 'Isolated target DB failed to start' }

    $restoreResultRaw = & (Join-Path $PSScriptRoot 'Restore-BlissRecovery.ps1') -BackupDir $backupDir -PassphraseFile $keyFile -ComposeFile 'compose.staging.yaml' -ProjectName $dstProject -ArtifactsTargetDir $restoredArtifactsDir -ApplyRetention $true
    if ($LASTEXITCODE -ne 0) { throw 'Restore-BlissRecovery.ps1 failed' }
    $restoreResult = ($restoreResultRaw | Out-String) | ConvertFrom-Json
    Write-Host "Measured RTO: $($restoreResult.rto_seconds)s"

    # Verify bundled config and assets were restored to the explicit target location
    if (-not (Test-Path -LiteralPath (Join-Path $restoredArtifactsDir 'config/compose.staging.yaml'))) { throw 'Restored config/compose.staging.yaml missing' }
    if (-not (Test-Path -LiteralPath (Join-Path $restoredArtifactsDir 'config/infra/docker/Caddyfile'))) { throw 'Restored config/infra/docker/Caddyfile missing' }
    if (-not (Test-Path -LiteralPath (Join-Path $restoredArtifactsDir 'assets/web/static'))) { throw 'Restored assets/web/static missing' }

    docker compose -f compose.staging.yaml -p $dstProject up -d --wait --wait-timeout 240
    if ($LASTEXITCODE -ne 0) { throw 'Isolated target stack failed to start after restore' }

    # Verify R01 retention re-application on restored DB (including payment_attempt & payment_exception copies)
    $agedPhone = ("SELECT ""customerPhone"" FROM public.""Order"" WHERE id='$idAged';" | docker compose -f compose.staging.yaml -p $dstProject exec -T db psql -X -At -U bliss_admin -d bliss_dev).Trim()
    $agedAttPhone = ("SELECT phone FROM public.payment_attempt WHERE order_id='$idAged' LIMIT 1;" | docker compose -f compose.staging.yaml -p $dstProject exec -T db psql -X -At -U bliss_admin -d bliss_dev).Trim()
    $agedExcPhone = ("SELECT customer_phone FROM public.payment_exception WHERE order_id='$idAged' LIMIT 1;" | docker compose -f compose.staging.yaml -p $dstProject exec -T db psql -X -At -U bliss_admin -d bliss_dev).Trim()
    $excPhone = ("SELECT ""customerPhone"" FROM public.""Order"" WHERE id='$idAgedExc';" | docker compose -f compose.staging.yaml -p $dstProject exec -T db psql -X -At -U bliss_admin -d bliss_dev).Trim()
    $openExcPhone = ("SELECT customer_phone FROM public.payment_exception WHERE order_id='$idAgedExc' LIMIT 1;" | docker compose -f compose.staging.yaml -p $dstProject exec -T db psql -X -At -U bliss_admin -d bliss_dev).Trim()
    $oldAuditCnt = [int]("SELECT count(*) FROM public.admin_audit_log WHERE id='aud-r27-old';" | docker compose -f compose.staging.yaml -p $dstProject exec -T db psql -X -At -U bliss_admin -d bliss_dev).Trim()
    $oldFinAuditCnt = [int]("SELECT count(*) FROM public.admin_audit_log WHERE id='aud-r27-old-fin';" | docker compose -f compose.staging.yaml -p $dstProject exec -T db psql -X -At -U bliss_admin -d bliss_dev).Trim()
    if ($agedPhone -ne '[redacted]') { throw "Expected aged order phone to be [redacted] after restore, got $agedPhone" }
    if ($agedAttPhone -ne '[redacted]') { throw "Expected aged payment_attempt.phone to be [redacted] after restore, got $agedAttPhone" }
    if ($agedExcPhone -ne '[redacted]') { throw "Expected aged resolved payment_exception.customer_phone to be [redacted] after restore, got $agedExcPhone" }
    if ($excPhone -eq '[redacted]' -or $openExcPhone -eq '[redacted]') { throw 'Open-exception order/exception phones should be preserved after restore' }
    if ($oldAuditCnt -ne 0) { throw "Expected expired non-financial admin_audit_log row to be purged, got $oldAuditCnt" }
    if ($oldFinAuditCnt -ne 1) { throw "Expected >365d financial-supporting admin_audit_log row to be preserved for 7 years, got $oldFinAuditCnt" }

    Write-Host '=== 6. Reconciling post-backup payment (Order B) against provider evidence ==='
    @"
INSERT INTO public."MpesaTransaction" (id, "createdAt", "updatedAt", "orderId", "mpesaReceiptNumber", status)
VALUES ('tx-b-rec', now(), now(), '$idB', 'RCPT-R27-B', 'SUCCEEDED');
UPDATE public."Order" SET "paymentStatus"='PAID', "updatedAt"=now() WHERE id='$idB';
UPDATE public.stock_reservation SET status='committed' WHERE order_id='$idB' AND status='active';
INSERT INTO public.payment_audit_ledger (id, order_id, action, amount_kes, receipt_number, provider, evidence, notes, authorized_by, created_at)
VALUES (gen_random_uuid(), '$idB', 'manual_settlement', $totalB, 'RCPT-R27-B', 'ncba', 'Provider receipt RCPT-R27-B verified', 'Post-backup provider reconciliation', 'operator-r27', now());
"@ | docker compose -f compose.staging.yaml -p $dstProject exec -T db psql -X -v ON_ERROR_STOP=1 -U bliss_admin -d bliss_dev | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Failed to reconcile post-backup payment' }

    $dstOrigin = "http://127.0.0.1:$dstPort"
    $bStatus = Invoke-RestMethod -Uri "$dstOrigin/api/orders/$idB/payment-status" -Headers @{ 'X-Guest-Token' = $orderB.guest_token } -TimeoutSec 10
    if ($bStatus.paymentStatus -ne 'PAID' -or $bStatus.receiptNumber -ne 'RCPT-R27-B') {
        throw "Post-backup reconciled Order B status mismatch: $($bStatus | ConvertTo-Json -Compress)"
    }
    $paidCountAfter = [int]("SELECT count(*) FROM public.""Order"" WHERE ""paymentStatus""='PAID';" | docker compose -f compose.staging.yaml -p $dstProject exec -T db psql -X -At -U bliss_admin -d bliss_dev).Trim()
    if ($paidCountAfter -ne 4) { throw "Expected 4 PAID orders after reconciling Order B, got $paidCountAfter" }

    Write-Host '=== 7. Executing secret rotation exercise (runtime & catalog DB roles) ==='
    $oldRuntimePw = (Get-Content -LiteralPath (Join-Path $dstSecrets 'runtime_password') -Raw).Trim()
    $newRuntimePw = [guid]::NewGuid().ToString('N') + [guid]::NewGuid().ToString('N')
    $newCatalogPw = [guid]::NewGuid().ToString('N') + [guid]::NewGuid().ToString('N')

    @"
ALTER ROLE bliss_runtime WITH PASSWORD '$newRuntimePw';
ALTER ROLE bliss_catalog WITH PASSWORD '$newCatalogPw';
"@ | docker compose -f compose.staging.yaml -p $dstProject exec -T db psql -X -v ON_ERROR_STOP=1 -U bliss_admin -d bliss_dev | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Failed to rotate DB role passwords' }

    foreach ($pair in @(
        @{ Name = 'runtime_password'; Val = $newRuntimePw },
        @{ Name = 'runtime_url'; Val = "postgresql://bliss_runtime:${newRuntimePw}@db:5432/bliss_dev?sslmode=disable" },
        @{ Name = 'catalog_password'; Val = $newCatalogPw },
        @{ Name = 'catalog_url'; Val = "postgresql://bliss_catalog:${newCatalogPw}@db:5432/bliss_dev?sslmode=disable" }
    )) {
        $secPath = Join-Path $dstSecrets $pair.Name
        (Get-Item -LiteralPath $secPath).IsReadOnly = $false
        [IO.File]::WriteAllText($secPath, $pair.Val, [Text.UTF8Encoding]::new($false))
        (Get-Item -LiteralPath $secPath).IsReadOnly = $true
    }

    # Prove old credential is rejected by PostgreSQL over TCP (scram-sha-256)
    $ErrorActionPreference = 'Continue'
    docker compose -f compose.staging.yaml -p $dstProject exec -T -e "PGPASSWORD=$oldRuntimePw" db psql -h 127.0.0.1 -U bliss_runtime -d bliss_dev -c 'SELECT 1;' 2>&1 | Out-Null
    $oldPwExit = $LASTEXITCODE
    $ErrorActionPreference = 'Stop'
    if ($oldPwExit -eq 0) { throw 'Old runtime password was still accepted after rotation' }

    # Recreate api, frontend, and proxy (to refresh upstream container IP) with rotated secrets and verify readiness
    docker compose -f compose.staging.yaml -p $dstProject up -d --force-recreate --wait --wait-timeout 240 api frontend proxy
    if ($LASTEXITCODE -ne 0) { throw 'Failed to recreate api/frontend/proxy with rotated secrets' }
    if ((Status "$dstOrigin/api/health/ready") -ne 200) { throw 'API readiness failed after secret rotation' }
    if ((Status "$dstOrigin/api/catalog") -ne 200) { throw 'Catalog endpoint failed after secret rotation' }

    Write-Host '=== 8. Verifying daily 24h backup schedule registration and unattended cron execution ==='
    $schedName = "BlissR27Test_$runId"
    $schedBackupRoot = Join-Path $backupRoot ('sched-' + $runId)
    $cronContainer = "bliss-r27-cron-$runId"
    New-Item -ItemType Directory -Force -Path $schedBackupRoot | Out-Null
    try {
        $missingCredRejected = $false
        try {
            & (Join-Path $PSScriptRoot 'Install-BackupSchedule.ps1') -Install -TaskName $schedName -LogonType Password -ComposeFile 'compose.staging.yaml' -ProjectName $dstProject -BackupRoot $schedBackupRoot -PassphraseFile $keyFile | Out-Null
        } catch {
            if ($_.Exception.Message -match 'Credential') { $missingCredRejected = $true }
        }
        if (-not $missingCredRejected) { throw 'Install-BackupSchedule.ps1 accepted LogonType Password without -Credential' }

        $repoMount = $repoRoot -replace '\\', '/'
        $bkpMount = $schedBackupRoot -replace '\\', '/'
        $keyMount = $keyFile -replace '\\', '/'
        docker run -d --name $cronContainer -v /var/run/docker.sock:/var/run/docker.sock -v "${repoMount}:/repo:ro" -v "${bkpMount}:/backups" -v "${keyMount}:/etc/bliss-backup.key:ro" alpine:latest sleep 300 | Out-Null
        if ($LASTEXITCODE -ne 0) { throw 'Failed to start Linux cron verification container' }

        $prepCmd = "set -eu; apk add --no-cache bash docker-cli openssl python3 >/dev/null; SOCK_GID=`$(stat -c '%g' /var/run/docker.sock); GRP=`$(getent group `"`$SOCK_GID`" | cut -d: -f1 || true); if [ -z `"`$GRP`" ]; then addgroup -g `"`$SOCK_GID`" dockersock; GRP=dockersock; fi; adduser -D -G `"`$GRP`" blissbackup; chown blissbackup /backups"
        docker exec $cronContainer sh -c $prepCmd
        if ($LASTEXITCODE -ne 0) { throw 'Failed to prepare least-privilege Linux user in cron container' }

        $ErrorActionPreference = 'Continue'
        docker exec $cronContainer bash /repo/scripts/install-backup-schedule.sh --install --mode cron --cron-layout busybox --cron-file /etc/crontabs/blissbackup --user root --at 02:00 --project-name $dstProject --backup-root /backups --passphrase-file /etc/bliss-backup.key --repo-root /repo 2>&1 | Out-Null
        $rootExit = $LASTEXITCODE
        docker exec $cronContainer bash /repo/scripts/install-backup-schedule.sh --install --mode systemd --user blissbackup --at 02:00 --project-name $dstProject --backup-root /backups --passphrase-file /etc/bliss-backup.key --repo-root /repo 2>&1 | Out-Null
        $systemdExit = $LASTEXITCODE
        $ErrorActionPreference = 'Stop'
        if ($rootExit -eq 0) { throw 'install-backup-schedule.sh accepted root user' }
        if ($systemdExit -eq 0) { throw 'install-backup-schedule.sh --mode systemd succeeded without systemctl' }

        $nowUtc = (Get-Date).ToUniversalTime()
        $nextUtc = if ($nowUtc.Second -gt 40) { $nowUtc.AddMinutes(2) } else { $nowUtc.AddMinutes(1) }
        $atTime = $nextUtc.ToString('HH:mm')

        $installJson = (docker exec $cronContainer bash /repo/scripts/install-backup-schedule.sh --install --mode cron --cron-layout busybox --cron-file /etc/crontabs/blissbackup --user blissbackup --at $atTime --project-name $dstProject --backup-root /backups --passphrase-file /etc/bliss-backup.key --repo-root /repo | Out-String) | ConvertFrom-Json
        if (-not $installJson.installed -or -not $installJson.unattended -or $installJson.principal_user -ne 'blissbackup') {
            throw "Linux cron schedule installation failed: $($installJson | ConvertTo-Json -Compress)"
        }

        $statusJson = (docker exec $cronContainer bash /repo/scripts/install-backup-schedule.sh --status --mode cron --cron-file /etc/crontabs/blissbackup | Out-String) | ConvertFrom-Json
        if (-not $statusJson.installed -or -not $statusJson.unattended) {
            throw "Linux cron schedule status check failed: $($statusJson | ConvertTo-Json -Compress)"
        }

        docker exec $cronContainer crond -b -l 8 -L /tmp/crond.log
        if ($LASTEXITCODE -ne 0) { throw 'Failed to start crond inside verification container' }

        $schedBackups = @()
        for ($i = 0; $i -lt 90; $i++) {
            $schedBackups = @(Get-ChildItem -LiteralPath $schedBackupRoot -Directory -Filter 'backup-*' -ErrorAction SilentlyContinue)
            if ($schedBackups.Count -ge 1) {
                $mPath = Join-Path $schedBackups[0].FullName 'manifest.json'
                $ePath = Join-Path $schedBackups[0].FullName 'bundle.tar.gz.enc'
                if ((Test-Path -LiteralPath $mPath) -and (Test-Path -LiteralPath $ePath)) {
                    break
                }
            }
            Start-Sleep -Seconds 2
        }
        if ($schedBackups.Count -lt 1 -or -not (Test-Path -LiteralPath (Join-Path $schedBackups[0].FullName 'manifest.json')) -or -not (Test-Path -LiteralPath (Join-Path $schedBackups[0].FullName 'bundle.tar.gz.enc'))) {
            $cronLog = (docker exec $cronContainer cat /tmp/crond.log 2>$null | Out-String)
            throw "Unattended cron backup did not produce encrypted bundle and manifest within 180s. crond.log: $cronLog"
        }
        $cronLogOut = (docker exec $cronContainer cat /tmp/crond.log 2>$null | Out-String)
        if ($cronLogOut -notmatch 'blissbackup') {
            throw "crond.log did not record execution under least-privilege user blissbackup: $cronLogOut"
        }
        $schedManifest = Get-Content -LiteralPath (Join-Path $schedBackups[0].FullName 'manifest.json') -Raw | ConvertFrom-Json
        if (-not $schedManifest.hmac_sha256 -or -not $schedManifest.encrypted_sha256) {
            throw 'Unattended cron backup manifest is missing hmac_sha256 or encrypted_sha256'
        }
    } finally {
        docker rm -f $cronContainer 2>$null | Out-Null
    }

    Write-Host "R27 drill passed: backup=$backupDir, RTO=$($restoreResult.rto_seconds)s, post-backup reconciliation verified, secret rotation verified, daily backup schedule verified."
} finally {
    $ErrorActionPreference = 'Continue'
    docker compose -f compose.staging.yaml -p $srcProject down -v --remove-orphans | Out-Null
    docker compose -f compose.staging.yaml -p $dstProject down -v --remove-orphans | Out-Null
    if ($cleanupImages) { docker image rm "bliss-backend:$tag" "bliss-frontend:$tag" "bliss-postgres:$tag" | Out-Null }
    Remove-Item -LiteralPath $srcSecrets, $dstSecrets, $backupRoot, $restoredArtifactsDir, $keyFile -Recurse -Force -ErrorAction SilentlyContinue
    foreach ($k in $envBackup.Keys) { [Environment]::SetEnvironmentVariable($k, $envBackup[$k], 'Process') }
    Pop-Location
}
