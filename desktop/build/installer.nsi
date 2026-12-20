; Advanced Time Client — Windows installer (one file for x64 and ARM64 PCs).
; Built with native makensis (no wine):
;   makensis -DSRC_X64=..\dist\win-unpacked -DSRC_ARM64=..\dist\win-arm64-unpacked
;            -DVERSION=0.5.0 -DOUT=..\dist\advntp-setup.exe installer.nsi
; The installer detects the PC's processor and installs the matching build.
Unicode true
!include "MUI2.nsh"
!include "x64.nsh"
!include "LogicLib.nsh"

Name "Advanced Time Client"
OutFile "${OUT}"
InstallDir "$PROGRAMFILES64\Advanced Time Client"
RequestExecutionLevel admin
SetCompressor /SOLID lzma
BrandingText "Advanced Time Client ${VERSION}"

!define MUI_ICON "icon.ico"
!define MUI_UNICON "icon.ico"
!define MUI_FINISHPAGE_RUN "$INSTDIR\advntp.exe"
!define MUI_FINISHPAGE_RUN_TEXT "Open Advanced Time Client to register this PC"

!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"

!define UNINST "Software\Microsoft\Windows\CurrentVersion\Uninstall\advntp"

Var Arch

Function .onInit
  ${If} ${IsNativeARM64}
    StrCpy $Arch "ARM64"
  ${ElseIf} ${IsNativeAMD64}
    StrCpy $Arch "x64"
  ${Else}
    MessageBox MB_ICONSTOP "Advanced Time Client needs 64-bit Windows (x64 or ARM64)."
    Abort
  ${EndIf}
  SetRegView 64
FunctionEnd

Section "Advanced Time Client" SecApp
  SectionIn RO
  DetailPrint "This PC: $Arch — installing the $Arch build"
  nsExec::Exec 'taskkill /F /IM advntp.exe'
  nsExec::Exec 'schtasks /End /TN advntp-client'
  ; v0.2.x was called "ntpauth": uninstall it (its registration is migrated)
  IfFileExists "$PROGRAMFILES64\ntpauth app\Uninstall ntpauth.exe" 0 no_old_app
    DetailPrint "Removing the old ntpauth app..."
    nsExec::Exec 'taskkill /F /IM ntpauth.exe'
    ExecWait '"$PROGRAMFILES64\ntpauth app\Uninstall ntpauth.exe" /S _?=$PROGRAMFILES64\ntpauth app'
    RMDir /r "$PROGRAMFILES64\ntpauth app"
  no_old_app:
  ; before 1.0 the app was called "Advanced NTP Service"
  IfFileExists "$PROGRAMFILES64\Advanced NTP Service\Uninstall Advanced NTP Service.exe" 0 no_prev_name
    DetailPrint "Removing the app installed under its old name..."
    ExecWait '"$PROGRAMFILES64\Advanced NTP Service\Uninstall Advanced NTP Service.exe" /S _?=$PROGRAMFILES64\Advanced NTP Service'
    RMDir /r "$PROGRAMFILES64\Advanced NTP Service"
  no_prev_name:
  ; 1.0.0–1.0.3 installed the app as "Advanced Time Server": remove that copy
  ; (not with its uninstaller, which would also stop the system time client)
  IfFileExists "$PROGRAMFILES64\Advanced Time Server\advntp.exe" 0 no_server_name
    DetailPrint "Removing the app installed as Advanced Time Server..."
    RMDir /r "$PROGRAMFILES64\Advanced Time Server"
  no_server_name:
  Delete "$SMPROGRAMS\Advanced Time Server.lnk"
  Delete "$DESKTOP\Advanced Time Server.lnk"

  ; replace the program folder completely (don't mix builds)
  RMDir /r "$INSTDIR\resources"
  RMDir /r "$INSTDIR\locales"
  SetOutPath "$INSTDIR"
  ${If} $Arch == "ARM64"
    File /r "${SRC_ARM64}\*.*"
  ${Else}
    File /r "${SRC_X64}\*.*"
  ${EndIf}
  File "icon.ico"

  WriteUninstaller "$INSTDIR\Uninstall Advanced Time Client.exe"
  CreateShortcut "$SMPROGRAMS\Advanced Time Client.lnk" "$INSTDIR\advntp.exe" "" "$INSTDIR\icon.ico"
  CreateShortcut "$DESKTOP\Advanced Time Client.lnk" "$INSTDIR\advntp.exe" "" "$INSTDIR\icon.ico"
  WriteRegStr HKLM "${UNINST}" "DisplayName" "Advanced Time Client"
  WriteRegStr HKLM "${UNINST}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKLM "${UNINST}" "Publisher" "Advanced Time Client"
  WriteRegStr HKLM "${UNINST}" "DisplayIcon" "$INSTDIR\icon.ico"
  WriteRegStr HKLM "${UNINST}" "UninstallString" '"$INSTDIR\Uninstall Advanced Time Client.exe"'
  WriteRegDWORD HKLM "${UNINST}" "NoModify" 1
  WriteRegDWORD HKLM "${UNINST}" "NoRepair" 1

  ; Upgrade: if this PC already uses Advanced Time Client as its system time
  ; client, refresh that copy too. (A new install never turns it on: the app
  ; offers that only after the registration is successful.)
  nsExec::Exec 'schtasks /Query /TN advntp-client'
  Pop $0
  ${If} $0 == 0
    DetailPrint "Updating the system time client..."
    nsExec::ExecToLog '"$INSTDIR\resources\bin\advntp-client.exe" install-service'
  ${EndIf}
SectionEnd

Section "Uninstall"
  SetRegView 64
  nsExec::Exec 'taskkill /F /IM advntp.exe'
  DetailPrint "Giving time-keeping back to Windows Time..."
  nsExec::ExecToLog '"$INSTDIR\resources\bin\advntp-client.exe" uninstall-service'
  nsExec::Exec 'schtasks /Delete /F /TN advntp-client'
  RMDir /r "$PROGRAMFILES64\advntp"
  Delete "$SMPROGRAMS\Advanced Time Client.lnk"
  Delete "$DESKTOP\Advanced Time Client.lnk"
  RMDir /r "$INSTDIR"
  DeleteRegKey HKLM "${UNINST}"
SectionEnd
