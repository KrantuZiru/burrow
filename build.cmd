@echo off
rem Builds every platform switched on in platforms.json that this PC can build.
rem Uses the portable toolchain next to this folder if there is one.
setlocal
cd /d "%~dp0"
set "T=%~dp0..\_toolchain"
if exist "%T%\go\bin\go.exe" (
  set "PATH=%T%\go\bin;%T%\w64devkit\bin;%PATH%"
  set "GOPATH=%T%\gopath"
  set "GOCACHE=%T%\gocache"
  set "GOTOOLCHAIN=local"
)
go run ./tools/build %*
