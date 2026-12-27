param(
    [string]$StagingUrl = 'http://129.151.166.196',
    [string]$OutputPath = 'docs/evidence/r29-browser-a11y-security.json'
)

$ErrorActionPreference = 'Stop'
$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
$scratchDir = Join-Path ([IO.Path]::GetTempPath()) ('bap-r29-' + [guid]::NewGuid().ToString('N').Substring(0, 8))
New-Item -ItemType Directory -Path $scratchDir -Force | Out-Null
$appBin = Join-Path $scratchDir 'r29-app.exe'

$savedAddr = [Environment]::GetEnvironmentVariable('GO_HTTP_ADDR', 'Process')
$savedWebUrl = [Environment]::GetEnvironmentVariable('BLISS_WEB_URL', 'Process')
$savedArtifacts = [Environment]::GetEnvironmentVariable('BLISS_BROWSER_ARTIFACTS', 'Process')

try {
    Write-Output '=== 1. Running Go security, auth, web, process, and httpapi tests ==='
    & go -C $repoRoot test -count=1 ./internal/httpapi/... ./internal/auth/... ./web/... ./internal/process/...
    if ($LASTEXITCODE -ne 0) { throw 'Go test suite failed' }

    Write-Output '=== 2. Building cmd/app for local browser acceptance ==='
    & go -C $repoRoot build -o $appBin ./cmd/app
    if ($LASTEXITCODE -ne 0) { throw 'go build ./cmd/app failed' }

    $listener = [System.Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, 0)
    $listener.Start()
    $port = $listener.LocalEndpoint.Port
    $listener.Stop()
    $localUrl = "http://127.0.0.1:$port"

    $env:GO_HTTP_ADDR = "127.0.0.1:$port"
    $env:BLISS_WEB_URL = $localUrl
    $env:BLISS_BROWSER_ARTIFACTS = $scratchDir

    $proc = Start-Process -FilePath $appBin -WorkingDirectory $repoRoot -PassThru -WindowStyle Hidden
    try {
        $ready = $false
        for ($i = 0; $i -lt 30; $i++) {
            try {
                if ((Invoke-WebRequest -UseBasicParsing -Uri "$localUrl/health/live" -TimeoutSec 2).StatusCode -eq 200) { $ready = $true; break }
            } catch {}
            Start-Sleep -Milliseconds 400
        }
        if (-not $ready) { throw 'Local cmd/app failed to become ready' }

        Push-Location $repoRoot
        try {
            & node web/admin.browser.cjs
            if ($LASTEXITCODE -ne 0) { throw 'admin.browser.cjs failed' }
            & node web/pwa.browser.cjs
            if ($LASTEXITCODE -ne 0) { throw 'pwa.browser.cjs failed' }
            & node web/acceptance.browser.cjs
            if ($LASTEXITCODE -ne 0) { throw 'acceptance.browser.cjs failed' }
        } finally {
            Pop-Location
        }
    } finally {
        if ($proc -and -not $proc.HasExited) { Stop-Process -Id $proc.Id -Force }
    }

    $browserReport = Get-Content -Raw (Join-Path $scratchDir 'r29-browser.json') | ConvertFrom-Json

    $stagingChecks = $null
    if ($StagingUrl) {
        Write-Output "=== 3. Running non-destructive security & header checks on $StagingUrl ==="
        $base = $StagingUrl.TrimEnd('/')
        $healthHeaders = & curl.exe -sS -i -m 15 "$base/api/health/ready"
        if ($LASTEXITCODE -ne 0) { throw 'Staging health check failed' }

        function Get-HttpStatus([string]$Url, [string]$Method = 'GET', [string]$Body = '') {
            if ($Method -eq 'POST') {
                return [int]($Body | & curl.exe -sS -m 15 -o NUL -w "%{http_code}" -X POST $Url -H "Content-Type: application/json" --data-binary "@-")
            }
            return [int](& curl.exe -sS -m 15 -o NUL -w "%{http_code}" $Url)
        }

        $homeStatus = Get-HttpStatus "$base/"
        $productStatus = Get-HttpStatus "$base/products/arabian-wood"
        $missingProductStatus = Get-HttpStatus "$base/products/does-not-exist-r29"
        $adminUsersStatus = Get-HttpStatus "$base/api/admin/users"
        $opsOrdersStatus = Get-HttpStatus "$base/api/operations/orders"
        $opsExchangesStatus = Get-HttpStatus "$base/api/operations/exchanges"
        $orderPollUnauthStatus = Get-HttpStatus "$base/api/orders/nonexistent-r29/payment-status"
        $invalidOrderStatus = Get-HttpStatus "$base/api/orders" 'POST' '{invalid'

        if ($homeStatus -ne 200) { throw "Expected 200 on /, got $homeStatus" }
        if ($missingProductStatus -ne 404) { throw "Expected 404 on missing product, got $missingProductStatus" }
        if ($adminUsersStatus -ne 401) { throw "Expected 401 on /api/admin/users, got $adminUsersStatus" }
        if ($opsOrdersStatus -ne 401) { throw "Expected 401 on /api/operations/orders, got $opsOrdersStatus" }
        if ($opsExchangesStatus -ne 401) { throw "Expected 401 on /api/operations/exchanges, got $opsExchangesStatus" }
        if ($orderPollUnauthStatus -ne 401) { throw "Expected 401 on unauthenticated order poll, got $orderPollUnauthStatus" }
        if ($invalidOrderStatus -ne 400) { throw "Expected 400 on invalid JSON order, got $invalidOrderStatus" }

        $hasNoSniff = [bool]($healthHeaders -match '(?i)X-Content-Type-Options:\s*nosniff')
        $hasFrameDeny = [bool]($healthHeaders -match '(?i)X-Frame-Options:\s*DENY')
        $hasReferrerPolicy = [bool]($healthHeaders -match '(?i)Referrer-Policy:\s*strict-origin-when-cross-origin')

        if (-not $hasNoSniff) { throw 'Missing X-Content-Type-Options: nosniff header on staging' }
        if (-not $hasFrameDeny) { throw 'Missing X-Frame-Options: DENY header on staging' }
        if (-not $hasReferrerPolicy) { throw 'Missing Referrer-Policy: strict-origin-when-cross-origin header on staging' }

        $stagingChecks = [ordered]@{
            targetUrl = $base
            hasNoSniff = $hasNoSniff
            hasFrameDeny = $hasFrameDeny
            hasReferrerPolicy = $hasReferrerPolicy
            homeStatus = $homeStatus
            productStatus = $productStatus
            missingProductStatus = $missingProductStatus
            adminUsersStatus = $adminUsersStatus
            opsOrdersStatus = $opsOrdersStatus
            opsExchangesStatus = $opsExchangesStatus
            orderPollUnauthStatus = $orderPollUnauthStatus
            invalidOrderStatus = $invalidOrderStatus
        }
    }

    $report = [ordered]@{
        capturedUtc = [DateTime]::UtcNow.ToString('o')
        commit = (& git -C $repoRoot rev-parse --short HEAD).Trim()
        goTestsPassed = $true
        browserAcceptance = $browserReport
        stagingSecurityChecks = $stagingChecks
    }

    $outFile = Join-Path $repoRoot $OutputPath
    $outParent = Split-Path -Parent $outFile
    if (-not (Test-Path -LiteralPath $outParent)) { New-Item -ItemType Directory -Path $outParent -Force | Out-Null }
    $report | ConvertTo-Json -Depth 12 | Set-Content -LiteralPath $outFile -Encoding UTF8
    Write-Output "R29_ACCEPTANCE_PASSED $OutputPath"
} finally {
    [Environment]::SetEnvironmentVariable('GO_HTTP_ADDR', $savedAddr, 'Process')
    [Environment]::SetEnvironmentVariable('BLISS_WEB_URL', $savedWebUrl, 'Process')
    [Environment]::SetEnvironmentVariable('BLISS_BROWSER_ARTIFACTS', $savedArtifacts, 'Process')
    Remove-Item -LiteralPath $scratchDir -Recurse -Force -ErrorAction SilentlyContinue
}
