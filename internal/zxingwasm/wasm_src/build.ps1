param(
    [Parameter(Mandatory = $true)]
    [string]$EmsdkDir,
    [Parameter(Mandatory = $true)]
    [string]$ZxingCppDir,
    [string]$BuildDir = ""
)

$ErrorActionPreference = "Stop"

$scriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$pkgDir = Split-Path -Parent $scriptDir
if (-not $BuildDir) {
    $BuildDir = Join-Path $scriptDir "build"
}

$toolchain = Join-Path $EmsdkDir "upstream\emscripten\cmake\Modules\Platform\Emscripten.cmake"
$emscriptenBin = Join-Path $EmsdkDir "upstream\emscripten"
$upstreamBin = Join-Path $EmsdkDir "upstream\bin"
$wasmOpt = Join-Path $upstreamBin "wasm-opt.exe"

$env:EMSDK = $EmsdkDir
$env:PATH = "$emscriptenBin;$upstreamBin;$env:PATH"

New-Item -ItemType Directory -Force -Path $BuildDir | Out-Null

& cmake -G Ninja `
    -S $scriptDir `
    -B $BuildDir `
    "-DCMAKE_TOOLCHAIN_FILE=$toolchain" `
    "-DCMAKE_BUILD_TYPE=MinSizeRel" `
    "-DZXING_CPP_DIR=$ZxingCppDir"
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

& cmake --build $BuildDir --target zxing_reader --parallel
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

$rawWasm = Join-Path $BuildDir "zxing_reader.wasm"
$outWasm = Join-Path $pkgDir "zxing_reader.wasm"

if (Test-Path $wasmOpt) {
    & $wasmOpt --enable-exception-handling --enable-gc --enable-multivalue --enable-reference-types --enable-bulk-memory --enable-nontrapping-float-to-int --enable-sign-ext --translate-to-exnref $rawWasm -o $outWasm
    if ($LASTEXITCODE -ne 0) {
        Write-Warning "wasm-opt translation failed, copying raw wasm instead"
        Copy-Item -Force $rawWasm $outWasm
    }
} else {
    Copy-Item -Force $rawWasm $outWasm
}

$size = (Get-Item $outWasm).Length
Write-Host "Built $outWasm ($size bytes)"
