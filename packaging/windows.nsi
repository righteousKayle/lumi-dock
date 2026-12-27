Unicode true
RequestExecutionLevel user
Name "LumiDock"
OutFile "..\dist\LumiDock-0.2.0-windows-x64.exe"
InstallDir "$LOCALAPPDATA\Programs\LumiDock"
SetCompressor zlib
!include "FileFunc.nsh"
!include "LogicLib.nsh"
!define AppKey "Software\Microsoft\Windows\CurrentVersion\Uninstall\LumiDock"
Page instfiles
UninstPage uninstConfirm
UninstPage instfiles
Section
  SetOutPath "$INSTDIR"
  File "..\dist\windows\LumiDock.exe"
  File "..\dist\windows\lumi.exe"
  File "..\dist\windows\lumi-hub.exe"
  File "..\dist\windows\lumi-agent.exe"
  File "..\dist\windows\ffmpeg.exe"
  File "..\dist\windows\COPYING.txt"
  File "..\dist\windows\NOTICE.txt"
  ${GetParameters} $0
  ClearErrors
  ${GetOptions} $0 "/EXTRACT" $1
  ${IfNot} ${Errors}
    Return
  ${EndIf}
  WriteUninstaller "$INSTDIR\Uninstall.exe"
  WriteRegStr HKCU "${AppKey}" "DisplayName" "LumiDock"
  WriteRegStr HKCU "${AppKey}" "DisplayVersion" "0.2.0"
  WriteRegStr HKCU "${AppKey}" "UninstallString" '"$INSTDIR\Uninstall.exe"'
  WriteRegStr HKCU "${AppKey}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\App Paths\lumi.exe" "" "$INSTDIR\lumi.exe"
  CreateShortcut "$SMPROGRAMS\LumiDock.lnk" "$INSTDIR\LumiDock.exe"
  CreateShortcut "$DESKTOP\LumiDock.lnk" "$INSTDIR\LumiDock.exe"
  ExecWait '"$INSTDIR\LumiDock.exe" --register-cli' $0
  SendMessage 0xFFFF 0x001A 0 "STR:Environment" /TIMEOUT=3000
  IfSilent +2
  Exec '"$INSTDIR\LumiDock.exe"'
SectionEnd
Section "Uninstall"
  SetOutPath "$INSTDIR"
  ExecWait '"$INSTDIR\LumiDock.exe" --unregister-cli' $0
  SendMessage 0xFFFF 0x001A 0 "STR:Environment" /TIMEOUT=3000
  DeleteRegKey HKCU "${AppKey}"
  DeleteRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\App Paths\lumi.exe"
  DeleteRegValue HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "LumiDock"
  Delete "$DESKTOP\LumiDock.lnk"
  Delete "$SMPROGRAMS\LumiDock.lnk"
  Delete "$INSTDIR\lumi-agent.exe"
  Delete "$INSTDIR\lumi-hub.exe"
  Delete "$INSTDIR\lumi.exe"
  Delete "$INSTDIR\LumiDock.exe"
  Delete "$INSTDIR\ffmpeg.exe"
  Delete "$INSTDIR\COPYING.txt"
  Delete "$INSTDIR\NOTICE.txt"
  Delete "$INSTDIR\Uninstall.exe"
  SetOutPath "$TEMP"
  RMDir "$INSTDIR"
SectionEnd
