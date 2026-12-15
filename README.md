# TakLan

![TakLan Banner](taklan.png)

A modern, cross-platform messaging and file sharing ecosystem built with **Go**, **Wails v2**, **React**, **Tailwind CSS**, and **React Native (Expo)** for high-speed communication across Local Area Networks (LAN).

---

## 📸 Preview

![TakLan Desktop Screenshot](ss.png)

---

## Architecture Overview

- **Portable Per-User Background Agent (`taklan-agent.exe` + `taklan.exe`)**:
  - `taklan.exe` embeds a lightweight headless background agent (`taklan-agent.exe`), keeping distribution as a single portable executable that can be placed anywhere (including shared all-users folders like `C:\TakLan` or `C:\Program Files\TakLan`).
  - Every time `taklan.exe` launches, it idempotently verifies the current Windows user's `%LocalAppData%\TakLan\agent\taklan-agent.exe` version/hash, registers `HKCU\...\Run\TakLanAgent` for user logon startup, starts the agent if not running, and connects over an authenticated per-user loopback IPC socket.
  - `taklan-agent.exe` owns the LAN connection, system tray, file streams, and per-user SQLite history (`%AppData%\taklan\history.db`), automatically launching or focusing `taklan.exe` when incoming chats, pings, or file offers arrive—even if the chat window is closed.
- **Auto-Server Election & Hybrid LAN Discovery**:
  - The first desktop node launched on a LAN binds TCP/WebSocket port `25252` and becomes the **Host Server**, serving `/discover` probes and broadcasting heartbeats over UDP port `25253` on the primary physical LAN interface.
  - Subsequent desktop clients auto-discover the host using **known-peer priority probing**, **UDP port `25253` beacons**, and an **outbound TCP `/24` subnet scan fallback** on port `25252` (so standard non-admin Windows users connect even when inbound UDP is blocked by Windows Firewall), alongside manual **Join Host IP** and **Rescan LAN** controls.
  - Mobile clients auto-discover the host by scanning the local `/24` subnet over WebSocket (`ws://<ip>:25252/ws`) or via manual host IP entry.
- **Auto-Reconnect & Lonely-Host Resolution**:
  - Desktop and mobile clients automatically reconnect if disconnected, and an isolated desktop host with no other connected peers automatically switches to an active LAN host when discovered.
- **Real-Time P2P Chat, Persistence & File Streaming**:
  - Supports General broadcast channel, 1-on-1 private messaging with replies, and per-user SQLite history persistence.
  - Efficient chunked file transfer streams directly between desktop and mobile devices.
- **Multiline Text & Monospace ASCII Art**:
  - Preserves exact spaces, line breaks, and monospace character alignment for ASCII art and code snippets.
- **Audio Chime & Buzz Alerts**:
  - Web Audio API synth chimes and ping alerts notify users across connected network devices.

---

## Repository Structure

- **[`desktop/`](./desktop)**: Desktop app built with **Go**, **Wails v2**, **React**, and **Tailwind CSS**.
- **[`mobile/`](./mobile)**: Mobile app built with **React Native**, **TypeScript**, and **Expo (SDK 54)**.

---

## Live Development

### Desktop App
```bash
cd desktop
wails dev
```
*Starts Vite dev server with hot-reloading for React frontend and Go backend bindings.*

### Android App
```bash
cd android
npm run start
```
*Launches Expo SDK 54 bundler. Scan the QR code using the **Expo Go** app on your Android phone.*

---

## Production Build Instructions

### 1. Build Desktop Executable (`TakLan.exe`) & Release Package

#### Automated Release Build (Recommended)
Run the automated PowerShell release script from either the root folder or `desktop/`:
```powershell
.\build.ps1
```
This script dynamically extracts the version from `wails.json`, builds `taklan-agent.exe` into `desktop/pkg/agentmgr/bin/taklan-agent.exe`, runs `wails build`, and packages `taklan.exe`, `uninstall.ps1`, `uninstall.cmd`, `LICENSE`, `README.md`, and `TakLan.png` into:
- **Release Directory**: `release/TakLan-win-v<version>/`
- **ZIP Archive**: `release/TakLan-win-v<version>.zip`

#### Manual Wails CLI Build
```powershell
cd desktop
go build -ldflags "-H=windowsgui -s -w -X main.Version=1.3.0" -o pkg\agentmgr\bin\taklan-agent.exe ./cmd/taklan-agent
wails build
```
The compiled executable will be placed in `desktop/build/bin/taklan.exe`.

#### Uninstalling the Portable Background Agent
- **Double-click `uninstall.cmd`** (or run `powershell -ExecutionPolicy Bypass -File .\uninstall.ps1`) to stop the current user's `taklan-agent.exe`, remove the `HKCU\...\Run\TakLanAgent` startup entry, and clean `%LocalAppData%\TakLan\agent\`.
  - Pass `-PurgeData` to also remove chat history (`history.db`).
  - Pass `-AllUsers` from an Administrator PowerShell prompt to clean all Windows user profiles on a shared PC.
  - Or run `taklan.exe --uninstall-agent` directly without any script.

---

### 📱 Mobile App (React Native / Expo)

1. Navigate to the mobile directory:
   ```bash
   cd mobile
   ```

2. Install dependencies:
   ```bash
   npm install
   ```

3. Build & Run:

> **⚠️ SQLite Requirement**: The app uses `expo-sqlite` for local chat history, which is a **native module** and requires a **native build**. It will not work with plain Expo Go.

#### Option A: Local Native Build — SQLite Enabled ✅ (Recommended)
Generates native Android project from Expo config, then builds and installs on your connected device/emulator:
```bash
cd mobile

# Step 1 — Generate native Android project:
npx expo prebuild --platform android --clean

# Step 2 — Build release APK and install on device:
cd android
./gradlew installRelease --no-daemon
```
> Requires Android Studio with a connected device or running emulator. Run `npx expo prebuild` again whenever you add new native dependencies.

#### Option B: Debug Build with Metro Hot-Reload
For active development with live code reload:
```bash
cd mobile

# Step 1 — Generate native Android project (first time or after native dep changes):
npx expo prebuild --platform android

# Step 2 — Start Metro bundler (Terminal 1):
npm run start

# Step 3 — Build & install debug APK (Terminal 2):
cd android && ./gradlew installDebug --no-daemon
```

#### Option C: Expo Go — SQLite Disabled ⚠️
For quick UI preview only (chat/file transfer works, history does not persist):
```bash
cd mobile
npm run start
# Scan QR code with Expo Go app
```

#### Option D: Standalone Release APK (via Gradle, no device)
```bash
cd mobile/android
./gradlew assembleRelease --no-daemon
```
*Output*: `mobile/android/app/build/outputs/apk/release/app-release.apk`

#### Option E: EAS Cloud Build
```bash
cd mobile
npx eas build -p android --profile preview
```

---

## License

Distributed under the [MIT License](LICENSE).  
Copyright (c) 2026 bhu1st.
