# CyberData for Omarchy

Open document search from the bar and see what [CyberData](https://github.com/RamboRogers/CyberData) is indexing. Click the lens to see file and folder counts, running and failed jobs, and the next scan. Right-click it to jump straight to search when connected.

![CyberData indexing controls in the Omarchy bar](preview.png)

## Installation

Requires Omarchy Quattro with its Quickshell bar, Git, Python 3.10 or later (standard library only), a browser and a separately installed CyberData service. The plugin does not download or install software. It connects to the dashboard at `127.0.0.1:8766`.

### Verify the CyberData 2.2.4 companion

Before starting a downloaded service, verify it against the [pinned CyberData source](https://github.com/RamboRogers/CyberData/tree/de8a0a341536850f8071d479b65165e875e83684). The following SHA-256 values cover the **extracted executables**. Both were independently reproduced from that commit with Go 1.27.5.

| Linux | Executable SHA-256 |
| --- | --- |
| amd64 | `925531b41fd239fa5fa396c1eced2ce0bb4d2eb6319287c4d3375eb6b97605ff` |
| arm64 | `4503a345ae93a670af4eb6935f598a33dd78431e23ae10c26cc79adec332e358` |

Save [verify-linux.sh](verify-linux.sh) from this reviewed plugin revision in a fresh directory and inspect it before use. You need Bash, curl, coreutils, tar, Git and Go. Change `amd64` to `arm64` on ARM64. The archive digests here also let you check the download before extraction, independently of the release's checksum file.

```bash
set -e
arch=amd64
archive="CyberData-linux-$arch.tar.gz"
case "$arch" in
  amd64) digest=134fe41c69ca0a00dbf427f24869b81c16d47a8f757a7e72be122ff6ebbffcbe ;;
  arm64) digest=46c68625cee8276ef3c2a7553434f1b30d1d983e1036eaa428dcd267e84b99dc ;;
esac
curl -fL -o "$archive" "https://github.com/RamboRogers/CyberData/releases/download/v2.2.4/$archive"
printf '%s  %s\n' "$digest" "$archive" | sha256sum -c -
tar -xzf "$archive"
bash ./verify-linux.sh "$arch" "CyberData-linux-$arch/cyberdata"
```

The verifier checks the executable digest, fetches only commit `de8a0a341536850f8071d479b65165e875e83684` without tags, builds into a temporary directory, verifies Go module contents and compares the bytes. The original build preceded tagging, so fetching the tag would change Go's embedded module version. Go may fetch the exact toolchain and dependencies. The verifier never runs the downloaded executable.

Only proceed after `Verified`. Keep the extracted folder and run its `./cyberdata serve` in a terminal. For widget startup, place the verified executable in `~/.local/bin` or on PATH. To check an existing installation, pass the actual executable path as the second argument. These pins apply only to the official 2.2.4 Linux builds. The widget does not check binaries at runtime.

### Install the widget

Review the plugin source before enabling it. Omarchy runs plugins inside your shell without a sandbox.

```sh
omarchy plugin add https://github.com/RamboRogers/omarchy-cyberdata.git --enable --section right
```

Click the lens and choose **Start local service** if offline. This starts `~/.local/bin/cyberdata` or the first `cyberdata` on PATH in the background. It persists when the widget closes or is removed. To manage its lifetime yourself, run `cyberdata serve` in a terminal before opening the widget and press Ctrl+C there to stop it. No login service is installed.

## Controls and privacy

- Choose **Folders** to add the directories you want indexed. The widget never selects folders.
- Pause indefinitely or for 15 minutes, 1 hour, 4 hours or 24 hours. Resume early, request a scan or retry failed jobs. These actions affect the connected index.
- The pause badge means indexing is paused. An exclamation mark signals an offline service, unavailable folder, failed job or request error.
- The Python helper reads local status on load, every 30 seconds in the background and every five seconds while open. It returns aggregate counts, times and state to the bar. Each helper invocation has a ten-second deadline, including follow-up requests. Operator requests use a fresh local session and stay on loopback. The widget does not send data to a third party.
- Use a different local port or turn off background polling with the following commands. Replace `9000` with your dashboard port. Set `poll` to `true` to restore periodic updates.

```sh
omarchy bar set io.github.ramborogers.cyberdata port 9000 --json
omarchy bar set io.github.ramborogers.cyberdata poll false --json
```

## Update or remove

```sh
omarchy plugin update io.github.ramborogers.cyberdata
omarchy plugin remove io.github.ramborogers.cyberdata
```

Removal leaves CyberData, its settings and your index intact.

## License

Copyright 2026 Matthew Rogers. Licensed under [Apache 2.0](LICENSE).
