#Requires -Version 7.4
[CmdletBinding()]
param()

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$target = Join-Path $root 'data/test-all-build'
$run = $null
$keys = @('MOCK_TEST_SALES_URL', 'MOCK_TEST_ZHIBANG_URL', 'MOCK_TEST_LOG')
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

    $launch = & ./mock/start-local.ps1 -SalesPort 0 -MockPort 0 -DropFirstContractResponse -BuildTarget $target
    $launch | Select-Object -SkipLast 1 | Write-Host
    $run = $launch | Select-Object -Last 1 | ConvertFrom-Json
    $env:MOCK_TEST_SALES_URL = $run.sales
    $env:MOCK_TEST_ZHIBANG_URL = $run.mock
    $env:MOCK_TEST_LOG = Join-Path $run.data_dir 'mock.log'
    node --test mock/zhibang.test.mjs mock/contract-flow.test.mjs
    Assert-Exit 'Mock and HTTP integration tests'
    Write-Host 'Local automated checks passed.'
} catch {
    if ($run) { Write-Host "Test logs: $($run.data_dir)" }
    throw
} finally {
    foreach ($key in $keys) { [Environment]::SetEnvironmentVariable($key, $original[$key], 'Process') }
    if ($run) {
        Get-Process -Id $run.sales_pid,$run.mock_pid -ErrorAction SilentlyContinue | Stop-Process
    }
    Pop-Location
}
