# Installs the Store package's contents on a throwaway GitHub machine and checks
# that Windows accepts it. It turns on developer mode, so don't run it on your own PC.
$ErrorActionPreference = 'Stop'
if (-not $env:GITHUB_ACTIONS) { throw 'only meant for GitHub Actions' }
function Fail($m) { Write-Output "::error::store package: $m"; $script:bad = $true }

go test -c -o platform.test.exe ./internal/platform
if ($LASTEXITCODE) { exit 1 }
$key = 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\AppModelUnlock'
if (-not (Test-Path $key)) { New-Item $key -Force | Out-Null }
Set-ItemProperty $key AllowDevelopmentWithoutDevLicense 1 -Type DWord

$name = (Get-Content assets\store\identity.json | ConvertFrom-Json).name
Add-AppxPackage -Register dist\store\package\AppxManifest.xml
$pkg = Get-AppxPackage $name
if (-not $pkg) { Fail 'not installed'; exit 1 }
Write-Output "installed $($pkg.PackageFullName)"

$rules = @(Get-NetFirewallApplicationFilter | Where-Object { $_.Program -like '*\dist\store\package\bunshare.exe' } | Get-NetFirewallRule)
$rules | Select-Object DisplayName, Direction, Action, Profile, Enabled | Format-Table | Out-String | Write-Output
if ($rules.Count -lt 2) { Fail "found $($rules.Count) firewall rules" }
if ($rules | Where-Object { "$($_.Profile)" -match 'Public|Any' }) { Fail 'a firewall rule covers public networks' }

# Run the platform tests as if they were part of the installed app.
$out = "$PWD\store-test.txt"
$cmd = "$PWD\store-test.cmd"
Set-Content $cmd -Encoding ascii "@set BUNSHARE_STORE_TEST=1`r`n@`"$PWD\platform.test.exe`" -test.v -test.run TestStoreVersion > `"$out`" 2>&1`r`n@echo finished >> `"$out`""
Invoke-CommandInDesktopPackage -PackageFamilyName $pkg.PackageFamilyName -AppId Bunshare -Command cmd.exe -Args "/c `"$cmd`"" -PreventBreakaway
for ($i = 0; $i -lt 60 -and -not ((Test-Path $out) -and (Select-String -Quiet 'finished' $out)); $i++) { Start-Sleep 1 }
if (Test-Path $out) { Get-Content $out; Get-Content $out | Select-String '--- FAIL|_test\.go:|panic' | ForEach-Object { Fail $_ } }
if (-not (Test-Path $out) -or -not (Select-String -Quiet '^PASS' $out)) { Fail 'the platform tests did not pass inside the package' }

# Open it the way the Start menu does. It must use the package's own folder.
Start-Process "shell:AppsFolder\$($pkg.PackageFamilyName)!Bunshare"
$data = "$env:LOCALAPPDATA\Packages\$($pkg.PackageFamilyName)\LocalState\Bunshare"
for ($i = 0; $i -lt 20 -and -not (Test-Path "$data\identity.key"); $i++) { Start-Sleep 1 }
Get-ChildItem $data -ErrorAction SilentlyContinue | Select-Object Name, Length | Format-Table | Out-String | Write-Output
if (-not (Test-Path "$data\identity.key")) { Fail 'the app did not start, or kept its settings somewhere else' }
if (Test-Path "$env:APPDATA\Bunshare") { Fail 'settings ended up in the shared AppData folder' }
$p = Get-Process bunshare -ErrorAction SilentlyContinue
Write-Output "window open: $([bool]$p)"
$p | Stop-Process -Force
Remove-AppxPackage $pkg.PackageFullName
if ($bad) { exit 1 }
