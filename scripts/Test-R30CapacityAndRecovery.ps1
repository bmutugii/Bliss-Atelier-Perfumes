param(
    [ValidateSet('smoke','full','soak')]
    [string]$Profile = 'smoke',
    [string]$StagingUrl = '',
    [string]$ImageTag = 'r27-73168e70',
    [string]$OutputPath = 'docs/evidence/r30-capacity-and-recovery.json'
)

$ErrorActionPreference = 'Stop'
$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
$runId = 'bap-r30-' + [guid]::NewGuid().ToString('N').Substring(0, 8)
$secretDir = Join-Path ([IO.Path]::GetTempPath()) $runId
$k6OutDir = Join-Path ([IO.Path]::GetTempPath()) ($runId + '-k6')
New-Item -ItemType Directory -Path $secretDir, $k6OutDir -Force | Out-Null
if ($env:OS -ne 'Windows_NT') { & chmod 0777 $k6OutDir }

$overrideFile = Join-Path $secretDir 'compose.r30.override.yaml'
$savedEnv = @{}
foreach ($k in @('COMPOSE_PROJECT_NAME','BLISS_SECRET_DIR','BLISS_HTTP_PORT','BLISS_IMAGE_TAG')) {
    $savedEnv[$k] = [Environment]::GetEnvironmentVariable($k, 'Process')
}

function New-HexSecret([int]$Bytes = 16) {
    $buf = New-Object byte[] $Bytes
    [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($buf)
    return ([BitConverter]::ToString($buf) -replace '-', '').ToLowerInvariant()
}

function Invoke-Compose {
    param([string[]]$ArgsList, [switch]$AllowFailure)
    $prev = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try {
        $out = & docker compose -f (Join-Path $repoRoot 'compose.yaml') -f $overrideFile @ArgsList 2>&1
        $code = $LASTEXITCODE
    } finally {
        $ErrorActionPreference = $prev
    }
    if ($code -ne 0 -and -not $AllowFailure) {
        throw "docker compose $($ArgsList -join ' ') failed: $($out -join [Environment]::NewLine)"
    }
    return [pscustomobject]@{ Code = $code; Output = ($out -join [Environment]::NewLine).Trim() }
}

function Format-K6Summary($Summary) {
    if ($null -eq $Summary -or $null -eq $Summary.metrics) { return $Summary }
    foreach ($prop in $Summary.metrics.PSObject.Properties) {
        $m = $prop.Value
        if ($null -ne $m -and $null -ne $m.thresholds) {
            $norm = [ordered]@{}
            foreach ($t in $m.thresholds.PSObject.Properties) {
                $crossed = [bool]$t.Value
                $norm[$t.Name] = [ordered]@{
                    crossed = $crossed
                    passed = (-not $crossed)
                }
            }
            $m.thresholds = $norm
        }
    }
    return $Summary
}

function Invoke-Sql([string]$Query) {
    $res = $Query | & docker compose -f (Join-Path $repoRoot 'compose.yaml') -f $overrideFile exec -T db psql -X -At -v ON_ERROR_STOP=1 -U bliss_admin -d bliss_dev
    if ($LASTEXITCODE -ne 0) { throw "psql failed for query: $Query" }
    return ($res -join "`n").Trim()
}

function Measure-Latency([string]$Url, [int]$Count) {
    $curlBin = if ($env:OS -eq 'Windows_NT') { 'curl.exe' } else { 'curl' }
    $nullTarget = if ($env:OS -eq 'Windows_NT') { 'NUL' } else { '/dev/null' }
    $times = New-Object System.Collections.Generic.List[double]
    for ($i = 0; $i -lt $Count; $i++) {
        $raw = & $curlBin -sS -m 20 -o $nullTarget -w "%{http_code} %{time_total}" $Url
        if ($LASTEXITCODE -ne 0) { throw "curl failed for $Url" }
        $parts = ($raw -split '\s+')
        if ($parts[0] -ne '200') { throw "Unexpected status $($parts[0]) from $Url" }
        $times.Add([math]::Round(([double]$parts[1]) * 1000, 2))
    }
    $sorted = $times | Sort-Object
    $p95Idx = [math]::Min($sorted.Count - 1, [int][math]::Ceiling($sorted.Count * 0.95) - 1)
    return [ordered]@{
        count = $sorted.Count
        avgMs = [math]::Round(($sorted | Measure-Object -Average).Average, 2)
        p95Ms = $sorted[$p95Idx]
        maxMs = $sorted[$sorted.Count - 1]
    }
}

try {
    $listener = [System.Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, 0)
    $listener.Start()
    $httpPort = $listener.LocalEndpoint.Port
    $listener.Stop()

    $adminPw = New-HexSecret
    $migratorPw = New-HexSecret
    $runtimePw = New-HexSecret
    $catalogPw = New-HexSecret
    $rabbitPw = New-HexSecret
    $drillToken = New-HexSecret

    [IO.File]::WriteAllText((Join-Path $secretDir 'admin_password'), $adminPw, [Text.UTF8Encoding]::new($false))
    [IO.File]::WriteAllText((Join-Path $secretDir 'migrator_password'), $migratorPw, [Text.UTF8Encoding]::new($false))
    [IO.File]::WriteAllText((Join-Path $secretDir 'runtime_password'), $runtimePw, [Text.UTF8Encoding]::new($false))
    [IO.File]::WriteAllText((Join-Path $secretDir 'catalog_password'), $catalogPw, [Text.UTF8Encoding]::new($false))
    [IO.File]::WriteAllText((Join-Path $secretDir 'rabbitmq_password'), $rabbitPw, [Text.UTF8Encoding]::new($false))
    [IO.File]::WriteAllText((Join-Path $secretDir 'drill_responder_token'), $drillToken, [Text.UTF8Encoding]::new($false))
    [IO.File]::WriteAllText((Join-Path $secretDir 'migrator_url'), "postgres://bliss_migrator:${migratorPw}@db:5432/bliss_dev?sslmode=disable", [Text.UTF8Encoding]::new($false))
    [IO.File]::WriteAllText((Join-Path $secretDir 'runtime_url'), "postgres://bliss_runtime:${runtimePw}@db:5432/bliss_dev?sslmode=disable", [Text.UTF8Encoding]::new($false))
    [IO.File]::WriteAllText((Join-Path $secretDir 'catalog_url'), "postgres://bliss_catalog:${catalogPw}@db:5432/bliss_dev?sslmode=disable", [Text.UTF8Encoding]::new($false))
    [IO.File]::WriteAllText((Join-Path $secretDir 'rabbitmq_url'), "amqp://bliss:${rabbitPw}@rabbitmq:5672/", [Text.UTF8Encoding]::new($false))
    $overrideYaml = @"
services:
  db:
    mem_limit: 1g
    cpus: 2.0
  api:
    mem_limit: 512m
    cpus: 2.0
  frontend:
    mem_limit: 256m
    cpus: 1.0
  redis:
    mem_limit: 128m
    cpus: 1.0
"@
    [IO.File]::WriteAllText($overrideFile, $overrideYaml, [Text.UTF8Encoding]::new($false))

    $env:COMPOSE_PROJECT_NAME = $runId
    $env:BLISS_SECRET_DIR = $secretDir
    $env:BLISS_HTTP_PORT = [string]$httpPort
    $env:BLISS_IMAGE_TAG = $ImageTag

    $localOrigin = "http://127.0.0.1:$httpPort"
    $k6LocalOrigin = "http://host.docker.internal:$httpPort"

    Write-Output "[$runId] Starting compose stack ($Profile) on $localOrigin"
    Invoke-Compose @('up', '-d', 'db', 'redis', 'fake-provider', 'api', 'frontend') | Out-Null

    $ready = $false
    for ($i = 0; $i -lt 60; $i++) {
        try {
            $r = Invoke-WebRequest -UseBasicParsing -Uri "$localOrigin/api/health/ready" -TimeoutSec 3
            if ($r.StatusCode -eq 200) { $ready = $true; break }
        } catch {}
        Start-Sleep -Seconds 2
    }
    if (-not $ready) { throw 'Local stack did not become ready in time' }

    Write-Output "[$runId] Seeding 23 products and 10,000 synthetic guest orders"
    Get-Content -Raw (Join-Path $repoRoot 'scripts\r30-seed.sql') | & docker compose -f (Join-Path $repoRoot 'compose.yaml') -f $overrideFile exec -T db psql -X -v ON_ERROR_STOP=1 -U bliss_admin -d bliss_dev | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Synthetic seed failed' }

    $seededOrders = [int](Invoke-Sql 'SELECT COUNT(*) FROM public."Order"')
    if ($seededOrders -lt 10000) { throw "Expected >= 10000 seeded orders, got $seededOrders" }

    Write-Output "[$runId] Measuring cold vs warm Redis cache"
    Invoke-Compose @('exec', '-T', 'redis', 'redis-cli', 'FLUSHDB') | Out-Null
    $coldCache = Measure-Latency -Url "$localOrigin/api/catalog" -Count 10
    $warmCache = Measure-Latency -Url "$localOrigin/api/catalog" -Count 50

    Write-Output "[$runId] Running grafana/k6 ($Profile)"
    $k6ScriptDir = Join-Path $repoRoot 'scripts\k6'
    & docker run --rm `
        --network "${runId}_edge" `
        -e "TARGET_URL=http://frontend:8080" `
        -e "R30_MODE=$Profile" `
        -v "${k6ScriptDir}:/scripts:ro" `
        -v "${k6OutDir}:/out" `
        grafana/k6:0.54.0 run --summary-export=/out/local-summary.json /scripts/r30-capacity.js
    $k6Exit = $LASTEXITCODE
    if ($k6Exit -ne 0 -and $k6Exit -ne 99) { throw "k6 local run failed with exit code $k6Exit" }

    $localSummary = Format-K6Summary (Get-Content -Raw (Join-Path $k6OutDir 'local-summary.json') | ConvertFrom-Json)

    for ($i = 0; $i -lt 30; $i++) {
        $pgReady = Invoke-Compose @('exec', '-T', 'db', 'pg_isready', '-U', 'bliss_admin', '-d', 'bliss_dev') -AllowFailure
        if ($pgReady.Code -eq 0) { break }
        Start-Sleep -Seconds 2
    }

    $dbActiveConns = [int](Invoke-Sql "SELECT COUNT(*) FROM pg_stat_activity WHERE datname='bliss_dev'")
    $outboxPending = [int](Invoke-Sql "SELECT COUNT(*) FROM public.outbox_event WHERE status <> 'published'")
    $statsParsed = @()
    $psIds = (& docker compose -f (Join-Path $repoRoot 'compose.yaml') -f $overrideFile ps -q) -split "`r?`n" | Where-Object { $_ }
    if ($psIds.Count -gt 0) {
        $statsRaw = & docker stats --no-stream --format '{{json .}}' @psIds
        $statsParsed = $statsRaw | ForEach-Object { $_ | ConvertFrom-Json }
    }

    Start-Sleep -Seconds 2
    Invoke-Compose @('exec', '-T', 'redis', 'redis-cli', 'FLUSHDB') | Out-Null
    Write-Output "[$runId] Exercising last-item concurrency race on p23 (stock=1)"
    Add-Type -AssemblyName System.Net.Http
    $httpClient = New-Object System.Net.Http.HttpClient
    $httpClient.Timeout = [TimeSpan]::FromSeconds(15)
    $raceTasks = 1..10 | ForEach-Object {
        $i = $_
        $payload = (@{
            customer = @{
                name = "Race Buyer $i"
                phone = "07110000$($i.ToString('00'))"
                location = 'Bliss Atelier showroom'
                delivery = 'showroom_pickup'
                notes = 'r30-race'
                payment = 'pay_now'
            }
            items = @(@{ id = 'p23'; qty = 1 })
        } | ConvertTo-Json -Depth 4 -Compress)
        $req = New-Object System.Net.Http.HttpRequestMessage([System.Net.Http.HttpMethod]::Post, "$localOrigin/api/orders")
        $req.Headers.TryAddWithoutValidation('Idempotency-Key', "r30-race-$runId-$i") | Out-Null
        $req.Headers.TryAddWithoutValidation('X-Forwarded-For', "198.51.100.$i") | Out-Null
        $req.Content = New-Object System.Net.Http.StringContent($payload, [Text.Encoding]::UTF8, 'application/json')
        $httpClient.SendAsync($req)
    }
    [System.Threading.Tasks.Task]::WaitAll($raceTasks)
    $raceOutcomes = $raceTasks | ForEach-Object {
        $resp = $_.Result
        $body = $resp.Content.ReadAsStringAsync().Result
        [pscustomobject]@{ status = [int]$resp.StatusCode; body = $body }
    }
    $raceStatuses = @($raceOutcomes | ForEach-Object { $_.status })
    $raceWins = @($raceStatuses | Where-Object { $_ -eq 201 -or $_ -eq 200 }).Count
    $p23Avail = [int](Invoke-Sql "SELECT p.stock - COALESCE((SELECT SUM(ri.quantity) FROM public.stock_reservation_item ri JOIN public.stock_reservation r ON r.id = ri.reservation_id WHERE ri.product_id = p.id AND r.status = 'active' AND r.expires_at > now()), 0) FROM public.catalog_product p WHERE p.id='p23'")
    if ($raceWins -ne 1 -or $p23Avail -ne 0) {
        $sampleBody = ($raceOutcomes | Select-Object -First 2 | ForEach-Object { "$($_.status):$($_.body)" }) -join ' | '
        throw "Last-item race invariant failed: wins=$raceWins, statuses=$($raceStatuses -join ','), remaining_available=$p23Avail, sample=$sampleBody"
    }

    Invoke-Compose @('exec', '-T', 'redis', 'redis-cli', 'FLUSHDB') | Out-Null
    Write-Output "[$runId] Exercising same-key idempotency race"
    $sharedKey = "r30-idem-$runId"
    $idemTasks = 1..5 | ForEach-Object {
        $payload = '{"customer":{"name":"Idem Buyer","phone":"0722000001","location":"Bliss Atelier showroom","delivery":"showroom_pickup","notes":"r30-idem","payment":"pay_now"},"items":[{"id":"p1","qty":1}]}'
        $req = New-Object System.Net.Http.HttpRequestMessage([System.Net.Http.HttpMethod]::Post, "$localOrigin/api/orders")
        $req.Headers.TryAddWithoutValidation('Idempotency-Key', $sharedKey) | Out-Null
        $req.Headers.TryAddWithoutValidation('X-Forwarded-For', '198.51.100.240') | Out-Null
        $req.Headers.TryAddWithoutValidation('X-Checkout-Token', 'r30-idem-token') | Out-Null
        $req.Content = New-Object System.Net.Http.StringContent($payload, [Text.Encoding]::UTF8, 'application/json')
        $httpClient.SendAsync($req)
    }
    [System.Threading.Tasks.Task]::WaitAll($idemTasks)
    $idemResults = $idemTasks | ForEach-Object {
        $resp = $_.Result
        $content = $resp.Content.ReadAsStringAsync().Result
        $oid = ''
        try { $oid = ($content | ConvertFrom-Json).order.id } catch {}
        [pscustomobject]@{ status = [int]$resp.StatusCode; orderId = $oid }
    }
    $httpClient.Dispose()
    $uniqueOrderIds = @($idemResults | Where-Object { $_.orderId } | Select-Object -ExpandProperty orderId -Unique)
    if ($uniqueOrderIds.Count -ne 1) {
        throw "Idempotency invariant failed: created $($uniqueOrderIds.Count) distinct orders"
    }

    Write-Output "[$runId] Exercising Redis cache outage recovery"
    Invoke-Compose @('stop', 'redis') | Out-Null
    $degradedRead = (Invoke-WebRequest -UseBasicParsing -Uri "$localOrigin/api/catalog" -TimeoutSec 25).StatusCode
    $degradedWriteBody = '{"customer":{"name":"Outage Buyer","phone":"0733000001","location":"Bliss Atelier showroom","delivery":"showroom_pickup","notes":"r30-outage","payment":"pay_now"},"items":[{"id":"p2","qty":1}]}'
    $degradedWrite = (Invoke-WebRequest -UseBasicParsing -Method Post -Uri "$localOrigin/api/orders" -ContentType 'application/json' -Headers @{
        'Idempotency-Key' = "r30-outage-$runId"
        'X-Forwarded-For' = '198.51.100.241'
    } -Body $degradedWriteBody -TimeoutSec 25).StatusCode
    if ($degradedRead -ne 200 -or ($degradedWrite -ne 201 -and $degradedWrite -ne 200)) {
        throw "Graceful degradation failed during Redis outage: read=$degradedRead write=$degradedWrite"
    }
    Invoke-Compose @('start', 'redis') | Out-Null
    Start-Sleep -Seconds 5

    Write-Output "[$runId] Exercising pg_dump backup and post-restore reconciliation"
    Invoke-Compose @('stop', 'api', 'frontend') | Out-Null
    Invoke-Compose @('exec', '-T', 'db', 'sh', '-c', 'pg_dump -Fc -U bliss_admin -d bliss_dev -f /tmp/r30-backup.dump') | Out-Null
    @"
DO `$`$
DECLARE
    stmt text;
BEGIN
    SELECT 'TRUNCATE TABLE ' || string_agg(format('%I.%I', schemaname, tablename), ', ') || ' RESTART IDENTITY CASCADE'
    INTO stmt
    FROM pg_tables
    WHERE schemaname = 'public';
    IF stmt IS NOT NULL THEN
        EXECUTE stmt;
    END IF;
END `$`$;
"@ | & docker compose -f (Join-Path $repoRoot 'compose.yaml') -f $overrideFile exec -T db psql -X -v ON_ERROR_STOP=1 -U bliss_admin -d bliss_dev | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Failed to truncate tables before restore' }
    Invoke-Compose @('exec', '-T', 'db', 'sh', '-c', 'pg_restore --data-only --disable-triggers --exit-on-error -U bliss_admin -d bliss_dev /tmp/r30-backup.dump && rm -f /tmp/r30-backup.dump') | Out-Null
    Invoke-Compose @('up', '-d', '--no-deps', 'api', 'frontend') | Out-Null
    $postRestoreOrders = [int](Invoke-Sql 'SELECT COUNT(*) FROM public."Order"')
    $negStock = [int](Invoke-Sql 'SELECT COUNT(*) FROM public.catalog_product WHERE stock < 0')
    if ($postRestoreOrders -lt 10002 -or $negStock -ne 0) {
        throw "Post-restore invariant failed: orders=$postRestoreOrders negStock=$negStock"
    }

    $stagingBaseline = $null
    if ($StagingUrl) {
        Write-Output "[$runId] Running non-destructive baseline against $StagingUrl"
        & docker run --rm `
            -e "TARGET_URL=$StagingUrl" `
            -e "R30_MODE=baseline-readonly" `
            -e "R30_STEADY_DURATION=30s" `
            -v "${k6ScriptDir}:/scripts:ro" `
            -v "${k6OutDir}:/out" `
            grafana/k6:0.54.0 run --summary-export=/out/staging-summary.json /scripts/r30-capacity.js
        $stagingExit = $LASTEXITCODE
        $stagingBaseline = [ordered]@{
            targetUrl = $StagingUrl
            exitCode = $stagingExit
            thresholdsPassed = ($stagingExit -eq 0)
            summary = Format-K6Summary (Get-Content -Raw (Join-Path $k6OutDir 'staging-summary.json') | ConvertFrom-Json)
        }
    }

    $commitSha = (& git -C $repoRoot rev-parse --short HEAD).Trim()
    $report = [ordered]@{
        runId = $runId
        capturedUtc = [DateTime]::UtcNow.ToString('o')
        commit = $commitSha
        profile = $Profile
        seededOrders = $seededOrders
        coldCache = $coldCache
        warmCache = $warmCache
        localLoad = [ordered]@{
            exitCode = $k6Exit
            thresholdsPassed = ($k6Exit -eq 0)
            summary = $localSummary
        }
        dbActiveConnections = $dbActiveConns
        outboxPendingAfterLoad = $outboxPending
        containerStats = $statsParsed
        drills = [ordered]@{
            lastItemRace = [ordered]@{ attempts = 10; wins = $raceWins; remainingAvailable = $p23Avail; passed = ($raceWins -eq 1 -and $p23Avail -eq 0) }
            idempotencyRace = [ordered]@{ attempts = 5; distinctOrders = $uniqueOrderIds.Count; passed = ($uniqueOrderIds.Count -eq 1) }
            cacheBrokerOutage = [ordered]@{ degradedReadStatus = $degradedRead; degradedWriteStatus = $degradedWrite; passed = $true }
            backupRestoreReconciliation = [ordered]@{ postRestoreOrders = $postRestoreOrders; negativeStockCount = $negStock; passed = $true }
        }
        stagingBaseline = $stagingBaseline
    }

    $outFile = Join-Path $repoRoot $OutputPath
    $outParent = Split-Path -Parent $outFile
    if (-not (Test-Path -LiteralPath $outParent)) { New-Item -ItemType Directory -Path $outParent -Force | Out-Null }
    $report | ConvertTo-Json -Depth 12 | Set-Content -LiteralPath $outFile -Encoding UTF8
    Write-Output "R30_SUCCESS $OutputPath"
} catch {
    Write-Output "=== Container logs on failure ==="
    Write-Output (Invoke-Compose @('logs', '--tail', '30', 'api', 'frontend', 'db', 'redis') -AllowFailure).Output
    throw
} finally {
    Invoke-Compose @('down', '-v', '--remove-orphans') -AllowFailure | Out-Null
    foreach ($k in $savedEnv.Keys) {
        [Environment]::SetEnvironmentVariable($k, $savedEnv[$k], 'Process')
    }
    Remove-Item -LiteralPath $secretDir, $k6OutDir -Recurse -Force -ErrorAction SilentlyContinue
}
