; Copyright (C) 2026 Plypad LLC
; SPDX-License-Identifier: AGPL-3.0-only
; Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

; Plypad Files - Windows installer (Inno Setup 6), per-user, no admin.
; Built by build.ps1: iscc installer.iss -> Output\PlypadFiles-Setup.exe

#define AppName "Plypad Files"
; Keep in sync with APP_VERSION in launcher/web/index.html.
#define AppVersion "1.2.4"
#define AppPublisher "Plypad"

[Setup]
AppId={{7C3B9A2E-5F41-4C8D-9A10-D0C5F11E5A20}
AppName={#AppName}
AppVersion={#AppVersion}
AppPublisher={#AppPublisher}
DefaultDirName={localappdata}\Programs\Plypad Files
DefaultGroupName={#AppName}
DisableProgramGroupPage=yes
PrivilegesRequired=lowest
OutputBaseFilename=PlypadFiles-Setup
Compression=lzma2
SolidCompression=yes
WizardStyle=modern
UninstallDisplayName={#AppName}
SetupIconFile=favicon-multi.ico
UninstallDisplayIcon={app}\launcher.exe
WizardImageFile=setup\wizard-large.bmp
WizardSmallImageFile=setup\wizard-small.bmp
AppCopyright=PLYPAD, LLC 2026
VersionInfoVersion={#AppVersion}
VersionInfoCompany=PLYPAD, LLC
VersionInfoProductName={#AppName}
VersionInfoDescription={#AppName} Setup

[Files]
Source: "dist\launcher.exe";       DestDir: "{app}"; Flags: ignoreversion
Source: "dist\plypod_agent.exe";   DestDir: "{app}"; Flags: ignoreversion

[InstallDelete]
; Removes obsolete files on upgrade.
Type: files; Name: "{app}\PlypadChat.exe"
Type: files; Name: "{autoprograms}\Plypad Chat.lnk"

[Tasks]
Name: "desktopicon"; Description: "Create a desktop shortcut"; Flags: unchecked

[Icons]
; Shortcuts open the folder UI in the browser.
Name: "{autoprograms}\Plypad Files";  Filename: "{app}\launcher.exe"; Parameters: "--open"
Name: "{autodesktop}\Plypad Files";   Filename: "{app}\launcher.exe"; Parameters: "--open"; Tasks: desktopicon

[Registry]
; Per-user autostart at logon.
Root: HKCU; Subkey: "Software\Microsoft\Windows\CurrentVersion\Run"; \
  ValueType: string; ValueName: "PlypadFiles"; ValueData: """{app}\launcher.exe"""; \
  Flags: uninsdeletevalue

[Run]
; Creates the device identity, saves the chosen folder and registers the device.
Filename: "{app}\launcher.exe"; Parameters: "--provision --dir ""{code:GetDataDir}"""; \
  StatusMsg: "Registering this PC and preparing your folder..."; \
  Flags: runhidden waituntilterminated

; Starts the launcher now.
Filename: "{app}\launcher.exe"; \
  Flags: nowait postinstall runhidden

; Opens the folder UI in the browser.
Filename: "{app}\launcher.exe"; Parameters: "--open"; \
  Description: "Open Plypad Files now"; \
  Flags: nowait postinstall skipifsilent runhidden

[UninstallRun]
; Stops the launcher and the agent before removing files.
Filename: "{sys}\taskkill.exe"; Parameters: "/f /im launcher.exe";     Flags: runhidden; RunOnceId: "KillLauncher"
Filename: "{sys}\taskkill.exe"; Parameters: "/f /im plypod_agent.exe"; Flags: runhidden; RunOnceId: "KillAgent"
Filename: "{sys}\taskkill.exe"; Parameters: "/f /im PlypadChat.exe";   Flags: runhidden; RunOnceId: "KillChat"

[UninstallDelete]
; Keeps the device identity, the chosen folder and saved chats; removes only transient files.
Type: files; Name: "{localappdata}\plypad-files\launcher.log"
Type: files; Name: "{localappdata}\plypad-files\agent.log"
Type: files; Name: "{localappdata}\plypad-files\paused"
Type: files; Name: "{localappdata}\plypad-files\port.txt"
Type: files; Name: "{localappdata}\plypad-files\plypad.ico"

[Code]
var
  DataDirPage: TInputDirWizardPage;
  HintLabel: TNewStaticText;

procedure InitializeWizard;
var
  DefaultDir: String;
  Prev: AnsiString;
begin
  DefaultDir := AddBackslash(GetEnv('USERPROFILE')) + 'Plypad';
  // On reinstall, preselect the folder chosen last time.
  if LoadStringFromFile(ExpandConstant('{localappdata}\plypad-files\folder.txt'), Prev) then
    if Trim(String(Prev)) <> '' then
      DefaultDir := Trim(String(Prev));
  DataDirPage := CreateInputDirPage(wpSelectDir,
    'Choose your Plypad folder',
    'Where should Plypad Files keep the folder you share?',
    'Anything you drop into this folder becomes reachable from your account, from any device, while this PC is on. Use the default or pick another location.',
    False, '');
  DataDirPage.Add('');
  DataDirPage.Values[0] := DefaultDir;
end;

function GetDataDir(Param: String): String;
begin
  Result := DataDirPage.Values[0];
end;

// Stops the running launcher and agent before files are replaced.
function PrepareToInstall(var NeedsRestart: Boolean): String;
var
  ResultCode: Integer;
begin
  Exec(ExpandConstant('{sys}\taskkill.exe'), '/f /im launcher.exe',     '', SW_HIDE, ewWaitUntilTerminated, ResultCode);
  Exec(ExpandConstant('{sys}\taskkill.exe'), '/f /im plypod_agent.exe', '', SW_HIDE, ewWaitUntilTerminated, ResultCode);
  Exec(ExpandConstant('{sys}\taskkill.exe'), '/f /im PlypadChat.exe',   '', SW_HIDE, ewWaitUntilTerminated, ResultCode);
  Result := '';
end;

// Finish page: how to link this PC.
procedure CurPageChanged(CurPageID: Integer);
begin
  if CurPageID <> wpFinished then Exit;
  HintLabel := TNewStaticText.Create(WizardForm);
  HintLabel.Parent := WizardForm.FinishedPage;
  HintLabel.Left := WizardForm.FinishedLabel.Left;
  HintLabel.Top := WizardForm.FinishedLabel.Top + WizardForm.FinishedLabel.Height + ScaleY(20);
  HintLabel.Width := WizardForm.FinishedLabel.Width;
  HintLabel.AutoSize := False;
  HintLabel.WordWrap := True;
  HintLabel.Height := WizardForm.FinishedPage.ClientHeight - HintLabel.Top - ScaleY(8);
  HintLabel.Caption :=
    'To reach this folder from anywhere:' + #13#10 +
    '1. Plypad Files opens in your browser (click Settings, the gear icon).' + #13#10 +
    '2. Press "Generate code".' + #13#10 +
    '3. On plypad.com, sign in, open My Folder and enter the code under "Link a PC".';
end;
