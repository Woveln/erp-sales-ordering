#Requires -Version 7.4
[CmdletBinding()]
param(
    [ValidateRange(0, 65535)][int]$SalesPort = 3081,
    [ValidateRange(0, 65535)][int]$MockPort = 0,
    [ValidateRange(0, 65535)][int]$BridgePort = 0,
    [string]$BuildTarget,
    [string]$BridgeBin,
    [switch]$DropFirstContractResponse,
    [switch]$SkipBuild
)

# 本地联调入口：构建前端与后端，然后用 node mock/e2e-stack.mjs 拉起三层环境
# （开单服务 → 本地 zhibang-bridge → mock/zhibang.mjs），并输出各层地址。
# zhibang-bridge 二进制默认取 ../zhibang-bridge/target/debug/zhibang-bridge，
# 可用 -BridgeBin 或 MOCK_TEST_BRIDGE_BIN 指定。
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$run = Join-Path $root ('data/mock-run-' + [Guid]::NewGuid().ToString('N'))
$target = if ($BuildTarget) { [IO.Path]::GetFullPath($BuildTarget, $root) } else { Join-Path $root 'data/contract-build' }
function Assert-Native([string]$action) {
    if ($LASTEXITCODE -ne 0) { throw "$action failed with exit code $LASTEXITCODE" }
}

Push-Location $root
try {
    if (!$SkipBuild) {
        if (!(Test-Path 'web/node_modules/esbuild')) {
            $npm = Get-Command npm.cmd,npm -ErrorAction SilentlyContinue | Select-Object -First 1
            if (!$npm) { throw 'Install npm or restore web/node_modules before running the local build.' }
            & $npm --prefix web ci
            Assert-Native 'Installing frontend dependencies'
        }
        Push-Location web
        try { node build.mjs } finally { Pop-Location }
        Assert-Native 'Building frontend'
        cargo build --locked --target-dir $target
        Assert-Native 'Building sales ordering'
    }

    $arguments = @(
        'mock/e2e-stack.mjs', 'start', '--data-dir', $run,
        '--sales-port', "$SalesPort", '--mock-port', "$MockPort", '--target-dir', $target
    )
    if ($BridgePort -gt 0) { $arguments += @('--bridge-port', "$BridgePort") }
    if ($BridgeBin) { $arguments += @('--bridge-bin', $BridgeBin) }
    if ($DropFirstContractResponse) { $arguments += '--drop-first-contract-response' }
    $launch = node $arguments 2>&1
    if ($LASTEXITCODE -ne 0) {
        $launch | Write-Host
        throw "Starting three-layer local stack failed with exit code $LASTEXITCODE"
    }
    $manifest = $launch | Select-Object -Last 1 | ConvertFrom-Json

    [pscustomobject]@{
        sales = $manifest.sales
        mirror = $manifest.mirror
        mock = $manifest.mock
        bridge = $manifest.bridge
        data_dir = $manifest.data_dir
    } | ConvertTo-Json -Compress
} finally {
    Pop-Location
}
