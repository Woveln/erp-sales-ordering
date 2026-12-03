#Requires -Version 7.4
[CmdletBinding()]
param()

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$target = Join-Path $root 'data/test-all-build'
$run = $null
$keys = @(
    'MOCK_TEST_SALES_URL', 'MOCK_TEST_MIRROR_SALES_URL', 'MOCK_TEST_ZHIBANG_URL',
    'MOCK_TEST_BRIDGE_URL', 'MOCK_TEST_LOG'
)
$original = @{}
foreach ($key in $keys) { $original[$key] = [Environment]::GetEnvironmentVariable($key, 'Process') }

function Assert-Exit([string]$step) {
    if ($LASTEXITCODE -ne 0) { throw "$step exited with code $LASTEXITCODE" }
}

Push-Location $root
try {
    cargo fmt --check
    Assert-Exit 'Rust formatting check'
    cargo test --locked --target-dir $target
    Assert-Exit 'Rust tests'

    npm --prefix web run build
    Assert-Exit 'Frontend build'

    # 三层端到端：开单服务 → 本地 zhibang-bridge → mock/zhibang.mjs。
    # bridge 二进制缺失时明确告警并跳过端到端测试（contract-flow.test.mjs 会打印跳过原因），
    # 其余检查照常执行，不静默当作通过。
    $manifest = $null
    try {
        $launch = node mock/e2e-stack.mjs start --target-dir $target --drop-first-contract-response 2>&1
        if ($LASTEXITCODE -eq 0) {
            $manifest = $launch | Select-Object -Last 1 | ConvertFrom-Json
            $run = $manifest.data_dir
        } else {
            Write-Warning '三层端到端环境未就绪，跳过端到端测试：'
            $launch | ForEach-Object { Write-Warning "  $_" }
        }
    } catch {
        Write-Warning "三层端到端环境启动失败，跳过端到端测试：$_"
    }

    if ($manifest) {
        $env:MOCK_TEST_SALES_URL = $manifest.sales
        $env:MOCK_TEST_MIRROR_SALES_URL = $manifest.mirror
        $env:MOCK_TEST_ZHIBANG_URL = $manifest.mock
        $env:MOCK_TEST_BRIDGE_URL = $manifest.bridge
        $env:MOCK_TEST_LOG = $manifest.log
    } else {
        foreach ($key in $keys) { [Environment]::SetEnvironmentVariable($key, $null, 'Process') }
    }

    node --test mock/zhibang.test.mjs mock/contract-flow.test.mjs
    Assert-Exit 'Mock and HTTP integration tests'
    if ($manifest) {
        Write-Host 'Local automated checks passed.'
    } else {
        Write-Warning 'Local automated checks passed，但三层端到端测试被跳过（原因见上）。'
    }
} catch {
    if ($run) { Write-Host "Test logs: $run" }
    throw
} finally {
    foreach ($key in $keys) { [Environment]::SetEnvironmentVariable($key, $original[$key], 'Process') }
    if ($run) { node mock/e2e-stack.mjs stop $run 2>&1 | Out-Null }
    Pop-Location
}
