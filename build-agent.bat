@echo off
setlocal
set "CGO_ENABLED=0"
set "GOOS=windows"
set "GOARCH=amd64"

if not exist ".\bin" mkdir ".\bin"
go build -o ".\bin\rssh.exe" .\cmd\rssh-agent
if %errorlevel% neq 0 exit /b %errorlevel%

echo Built .\bin\rssh.exe successfully.
endlocal