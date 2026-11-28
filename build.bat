@echo off
chcp 65001 >nul 2>nul
setlocal EnableExtensions

rem ===========================================================================
rem  One-click build for Windows cmd / PowerShell.
rem  Equivalent to ./build.sh in the repo root.
rem
rem  NOTE: this file is intentionally ASCII-only. cmd.exe parses .bat files
rem  with the console ANSI code page (GBK on a zh-CN Windows), so any UTF-8
rem  Chinese text gets mangled into garbage tokens and cmd tries to execute
rem  them -> "not recognized as an internal or external command".
rem  Windows refuses to load .bat files saved as UTF-8 with BOM too.
rem  English-only text is the only encoding-safe option here.
rem
rem  Usage (from the project root):
rem     build.bat             build for the current platform -> bin\
rem     build.bat linux       cross-compile Linux x64
rem     build.bat windows     cross-compile Windows x64
rem     build.bat all         build all three targets
rem ===========================================================================

cd /d "%~dp0"

echo.
echo   ToDoListCloud build
echo   ----------------------------------------

rem ---- locate bash ----
rem Prefer bash on PATH (Git for Windows / WSL). Fall back to common install
rem locations so the user does not have to fix PATH first.
set "BASH="
for %%B in (bash.exe) do if not defined BASH if exist "%%~$PATH:B" set "BASH=%%~$PATH:B"

if not defined BASH (
  if exist "%ProgramFiles%\Git\bin\bash.exe" set "BASH=%ProgramFiles%\Git\bin\bash.exe"
)
if not defined BASH (
  if exist "%ProgramFiles(x86)%\Git\bin\bash.exe" set "BASH=%ProgramFiles(x86)%\Git\bin\bash.exe"
)
if not defined BASH (
  if exist "%LocalAppData%\Programs\Git\bin\bash.exe" set "BASH=%LocalAppData%\Programs\Git\bin\bash.exe"
)

if not defined BASH (
  echo.
  echo   [ERROR] bash not found.
  echo.
  echo   build.bat needs the bash shipped with Git for Windows.
  echo   Pick one of:
  echo     1. Install Git for Windows  https://git-scm.com/download/win
  echo     2. Use WSL:  wsl ./build.sh
  echo     3. Build manually, in this exact order:
  echo          cd web ^&^& npm install ^&^& npm run build ^&^& cd ..
  echo          go build -o bin\todolistcloud.exe ./cmd/todolistcloud
  echo.
  exit /b 1
)

rem ---- preflight ----
where go >nul 2>nul
if errorlevel 1 (
  echo   [ERROR] go not found. Install Go 1.21+ : https://go.dev/dl/
  exit /b 1
)

echo   bash: %BASH%
echo.

"%BASH%" ./build.sh %*
set "RC=%ERRORLEVEL%"

if not "%RC%"=="0" (
  echo.
  echo   [FAILED] build did not finish, exit code %RC%
  exit /b %RC%
)

exit /b 0