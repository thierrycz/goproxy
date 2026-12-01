@echo off
setlocal
if not "%~2"=="" (
    echo Usage: %~nx0 [home] 1>&2
    exit /b 2
)
if not exist "%~dp0proxygo.exe" (
    echo Build proxygo.exe first and place it beside this command file. 1>&2
    exit /b 1
)
if "%~1"=="" (
    "%~dp0proxygo.exe" -port 8888 -target-port 9000
) else (
    "%~dp0proxygo.exe" -port 8888 
)
exit /b %errorlevel%
