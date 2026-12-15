<#
.SYNOPSIS
  Build caffeinate.exe (release layout, symbols stripped) into .\dist\.
.PARAMETER Version
  Version string embedded in the binary (shown by --version). Defaults to
  the CAFFEINATE_VERSION environment variable, or 0.1.0.
.EXAMPLE
  .\build.ps1
  .\build.ps1 -Version 1.2.3
#>
[CmdletBinding()]
param(
    [string]$Version = $(if ($env:CAFFEINATE_VERSION) { $env:CAFFEINATE_VERSION } else { "0.1.0" })
)

$ErrorActionPreference = "Stop"

if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    throw "Go 1.21+ not found on PATH. Install it with: winget install --id GoLang.Go --exact"
}

$root = if ($PSScriptRoot) { $PSScriptRoot } else { (Get-Location).Path }
$dist = Join-Path $root "dist"
New-Item -ItemType Directory -Force -Path $dist | Out-Null
$out = Join-Path $dist "caffeinate.exe"

Push-Location $root
try {
    & go build -trimpath -ldflags "-s -w -X main.version=$Version" -o $out .
    if ($LASTEXITCODE -ne 0) {
        throw "go build failed with exit code $LASTEXITCODE"
    }
}
finally {
    Pop-Location
}

$size = [math]::Round((Get-Item -LiteralPath $out).Length / 1MB, 2)
Write-Host "Built $out ($size MB, version $Version)"
Write-Host "Try it:  $out --help"
