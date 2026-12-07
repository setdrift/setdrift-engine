@echo off
setlocal
rem runs setdrift helm-postrender on Windows under whichever name SetDrift was installed as
rem setdrift.exe for a release binary, kubectl-setdrift.exe for a kubectl plugin like one from krew
rem the arguments are the ones Helm passes from --post-renderer-args
rem setlocal above keeps SETDRIFT out of the caller's environment
set "SETDRIFT="
rem searching PATH only for each name, cmd would otherwise run a setdrift.exe from the current folder first
for %%N in (setdrift.exe kubectl-setdrift.exe) do (
  if not defined SETDRIFT set "SETDRIFT=%%~$PATH:N"
)
rem checking if neither name is on PATH, if so it exits with 9009, the code cmd gives a missing command
if not defined SETDRIFT (
  echo setdrift-chart-repo: neither setdrift nor kubectl-setdrift is on PATH; install SetDrift first 1>&2
  exit /b 9009
)
rem invoking setdrift helm-postrender with Helm's arguments and exiting with its status
"%SETDRIFT%" helm-postrender %*
exit /b %errorlevel%

rem Copyright The SetDrift Authors
rem SPDX-License-Identifier: Apache-2.0
