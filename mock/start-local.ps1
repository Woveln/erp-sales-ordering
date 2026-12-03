#Requires -Version 7.4
[CmdletBinding()]
param(
    [ValidateRange(0, 65535)][int]$SalesPort = 3081,
    [ValidateRange(0, 65535)][int]$MockPort = 3095,
    [string]$BuildTarget,
    [switch]$DropFirstContractResponse,
    [switch]$SkipBuild
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$run = Join-Path $root ('data/mock-run-' + [Guid]::NewGuid().ToString('N'))
$db = Join-Path $run 'sales.sqlite'
$target = if ($BuildTarget) { [IO.Path]::GetFullPath($BuildTarget, $root) } else { Join-Path $root 'data/contract-build' }
$appExe = Join-Path $target 'debug/sales-ordering.exe'
$started = @()

function Assert-Native([string]$action) {
    if ($LASTEXITCODE -ne 0) { throw "$action failed with exit code $LASTEXITCODE" }
}

function Wait-Service($process, [string]$log, [string]$healthPath) {
    for ($attempt = 0; $attempt -lt 60; $attempt++) {
        $process.Refresh()
        if ($process.HasExited) { throw "Service exited. Check logs in $run" }
        $address = Select-String -LiteralPath $log -Pattern 'http://127\.0\.0\.1:\d+' |
            Select-Object -First 1
        if ($address) {
            $base = $address.Matches[0].Value
            $health = Invoke-RestMethod -NoProxy -Uri ($base + $healthPath) -TimeoutSec 3
            if ($health.status -eq 'ok') { return $base }
        }
        Start-Sleep -Milliseconds 100
    }
    throw "Service did not start. Check logs in $run"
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
    New-Item -ItemType Directory -Path $run | Out-Null
    $adminHash = 'mock-sales-admin' | & $appExe hash-admin-password
    Assert-Native 'Preparing mock admin'
    $customerHash = 'mock-sales-customer' | & $appExe hash-admin-password
    Assert-Native 'Preparing mock customer'
    $access = @{
        mock = @{ review_customers = @(1); finance = $true; manual_order = $true }
        customer = @{ customer_id = 1; password_hash = $customerHash }
        othercustomer = @{ customer_id = 2; password_hash = $customerHash }
    } | ConvertTo-Json -Compress -Depth 4
    $mockLog = Join-Path $run 'mock.log'
    $mockStart = @{
        FilePath = 'node'; ArgumentList = 'mock/zhibang.mjs'; WorkingDirectory = $root
        Environment = @{ MOCK_ZHIBANG_PORT = "$MockPort"; MOCK_ZHIBANG_USER = 'mock';
            MOCK_ZHIBANG_CONTRACT_JSON_TEXT = '1';
            MOCK_ZHIBANG_PASSWORD = 'mock-password'; MOCK_ZHIBANG_DROP_ADD_RESPONSE_ONCE = "$([int]$DropFirstContractResponse.IsPresent)" }
        RedirectStandardOutput = $mockLog; RedirectStandardError = (Join-Path $run 'mock-error.log')
        WindowStyle = 'Hidden'; PassThru = $true
    }
    $mock = Start-Process @mockStart
    $started += $mock
    $mockBase = Wait-Service $mock $mockLog '/health'
    $salesLog = Join-Path $run 'sales.log'
    $salesStart = @{
        FilePath = $appExe; WorkingDirectory = $root
        Environment = @{
            SALES_PORT = "$SalesPort"; SALES_DB_PATH = $db; SALES_WEB_DIST = (Join-Path $root 'web/dist')
            SALES_CATALOG = 'zhibang'; SALES_COOKIE_SECURE = '0'; SALES_ADMIN_PASSWORD_HASH = $adminHash
            SALES_POLICY_OPERATORS = 'mock'; SALES_ACCOUNT_ACCESS = $access; ZHIBANG_URL = $mockBase
            ZHIBANG_CATALOG_SYNC_USER = 'mock'; ZHIBANG_CATALOG_SYNC_PASSWORD = 'mock-password'
            ZHIBANG_CATALOG_FIELDS = '{"customer_id":"customer_id","customer_name":"customer_name","customer_code":"customer_code","address":"address","customer_category":"customer_category","product_id":"product_id","product_code":"product_code","product_name":"product_name","product_model":"product_model","product_stock":"stock","product_auxiliary_unit":"auxiliary_unit","unit":"unit","price":"price","minimum_quantity":"minimum_quantity","quantity_multiple":"quantity_multiple"}'
            ZHIBANG_CONTRACT_LIST_FIELDS = '{"number":"htbh","customer":"CompanyName","id":"ord"}'
            ZHIBANG_CONTRACT_POLICY_FIELDS = '{"rebate_amount":"!B__SysCusmf_0_11001_9001_0","gift_summary":"!B__SysCusmf_0_11001_9002_0","freight_amount":"!B__SysCusmf_0_11001_9003_0","freight_mode":"!B__SysCusmf_0_11001_9004_0"}'
            ZHIBANG_CONTRACT_WRITE = '{"sort_name":"产品销售","status_name":"生效执行中","currency":"人民币","payment_status":0,"payback_mode":1,"invoice_status":3,"invoice_mode":0,"deferred_invoice_mode":1,"detail_total":"Money1","detail_price":"priceAfterTax","detail_unit":"Unit","detail_discount":"Concessions","header_fields":{"department":"DepartmentName","business_type":"!B__SysCusmf_0_11001_506_0","salesperson":"SalesPersonName","recipient":"DeliveryRecipient","recipient_phone":"DeliveryPhone"},"detail_fields":{"auxiliary_unit":"AssistUnitName","auxiliary_quantity":"AssistNum","warehouse":"WarehouseName","storage_location":"LocationName","outbound_method":"DeliveryMethod","points":"Points"},"contract_list_json_text":true}'
            ZHIBANG_SHIPMENT_SYNC_SECONDS = '3600'
            ZHIBANG_SHIPMENT_USER = 'mock'
            ZHIBANG_SHIPMENT_PASSWORD = 'mock-password'
            ZHIBANG_SHIPMENT_FIELDS = '{"id":"shipment_id","number":"shipment_number","actual_date":"actual_date","line_id":"line_id","line_contract_id":"contract_id","product_code":"product_code","product_name":"product_name","unit":"unit","quantity":"quantity"}'
        }
        RedirectStandardOutput = $salesLog; RedirectStandardError = (Join-Path $run 'sales-error.log')
        WindowStyle = 'Hidden'; PassThru = $true
    }
    $sales = Start-Process @salesStart
    $started += $sales
    $salesBase = Wait-Service $sales $salesLog '/api/health'
    node --no-warnings --input-type=module -e "import { DatabaseSync } from 'node:sqlite'; import { readFileSync } from 'node:fs'; const db = new DatabaseSync(process.argv[1]); db.exec(readFileSync('demo/seed.sql', 'utf8')); db.close()" $db
    Assert-Native 'Adding demo rules'
    [pscustomobject]@{
        sales = $salesBase; mock = $mockBase; sales_pid = $sales.Id; mock_pid = $mock.Id; data_dir = $run
    } | ConvertTo-Json -Compress
} catch {
    foreach ($process in $started) {
        if (!$process.HasExited) { $process | Stop-Process }
    }
    throw
} finally {
    Pop-Location
}
