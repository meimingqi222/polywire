Unicode true

!ifndef VERSION
  !define VERSION "0.1.0"
!endif
!ifndef SRC
  !define SRC "../dist/polywire-desktop-windows-amd64.exe"
!endif
!ifndef ICON
  !define ICON "../cmd/polywire-desktop/icons/polywire.ico"
!endif
!ifndef OUT
  !define OUT "../dist/Polywire-Setup-${VERSION}-windows-amd64.exe"
!endif

!define APP_NAME "Polywire"
!define APP_EXE "polywire-desktop.exe"
!define APP_PUBLISHER "Polywire"
!define APP_URL "https://github.com/meimingqi222/polywire"
!define UNINST_KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\Polywire"

Name "${APP_NAME} ${VERSION}"
OutFile "${OUT}"
InstallDir "$LOCALAPPDATA\Programs\Polywire"
InstallDirRegKey HKCU "${UNINST_KEY}" "InstallLocation"
RequestExecutionLevel user
SetCompressor /SOLID lzma

!include "MUI2.nsh"
!define MUI_ICON "${ICON}"
!define MUI_UNICON "${ICON}"
!define MUI_FINISHPAGE_RUN "$INSTDIR\${APP_EXE}"
!define MUI_FINISHPAGE_RUN_TEXT "启动 Polywire"
!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "SimpChinese"
!insertmacro MUI_LANGUAGE "English"

Section "Polywire" SecMain
  SectionIn RO
  SetOutPath "$INSTDIR"
  File /oname=${APP_EXE} "${SRC}"
  File "${ICON}"
  WriteUninstaller "$INSTDIR\uninstall.exe"
  CreateDirectory "$SMPROGRAMS\Polywire"
  CreateShortcut "$SMPROGRAMS\Polywire\Polywire.lnk" "$INSTDIR\${APP_EXE}" "" "$INSTDIR\polywire.ico" 0
  CreateShortcut "$DESKTOP\Polywire.lnk" "$INSTDIR\${APP_EXE}" "" "$INSTDIR\polywire.ico" 0
  WriteRegStr HKCU "${UNINST_KEY}" "DisplayName" "${APP_NAME}"
  WriteRegStr HKCU "${UNINST_KEY}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "${UNINST_KEY}" "Publisher" "${APP_PUBLISHER}"
  WriteRegStr HKCU "${UNINST_KEY}" "DisplayIcon" "$INSTDIR\polywire.ico"
  WriteRegStr HKCU "${UNINST_KEY}" "UninstallString" "$\"$INSTDIR\uninstall.exe$\""
  WriteRegStr HKCU "${UNINST_KEY}" "InstallLocation" "$INSTDIR"
  WriteRegDWORD HKCU "${UNINST_KEY}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINST_KEY}" "NoRepair" 1
  WriteRegStr HKCU "${UNINST_KEY}" "URLInfoAbout" "${APP_URL}"
SectionEnd

Section "Uninstall"
  Delete "$INSTDIR\${APP_EXE}"
  Delete "$INSTDIR\polywire.ico"
  Delete "$INSTDIR\uninstall.exe"
  RMDir "$INSTDIR"
  Delete "$SMPROGRAMS\Polywire\Polywire.lnk"
  RMDir "$SMPROGRAMS\Polywire"
  Delete "$DESKTOP\Polywire.lnk"
  DeleteRegKey HKCU "${UNINST_KEY}"
SectionEnd
