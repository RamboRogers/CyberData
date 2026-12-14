# CyberData for Omarchy

Open document search from the bar and see what [CyberData](https://github.com/RamboRogers/CyberData) is indexing. Click the lens to see file and folder counts, running and failed jobs, and the next scan. Right-click it to jump straight to search when connected.

![CyberData indexing controls in the Omarchy bar](preview.png)

## Installation

Requires Omarchy Quattro with its Quickshell bar, Git, Python 3.10 or later (standard library only), a browser and CyberData 2.2.4. The widget connects to the local dashboard on `127.0.0.1:8766`. It works with a running service, including the [Linux release](https://github.com/RamboRogers/CyberData/releases/tag/v2.2.4).

If you need CyberData, follow the [Linux installation guide](https://github.com/RamboRogers/CyberData#linux). To let the widget start the service, put the extracted executable in `~/.local/bin` or on PATH. The plugin does not download or install software.

Review the plugin source before enabling it. Omarchy runs plugins inside your shell without a sandbox.

```sh
omarchy plugin add https://github.com/RamboRogers/omarchy-cyberdata.git --enable --section right
```

Click the lens and choose **Start local service** if offline. This starts `~/.local/bin/cyberdata` or the first `cyberdata` on PATH in the background. It persists when the widget closes or is removed. To manage its lifetime yourself, run `cyberdata serve` in a terminal before opening the widget and press Ctrl+C there to stop it. No login service is installed.

## Controls and privacy

- Choose **Folders** to add the directories you want indexed. The widget never selects folders.
- Pause indefinitely or for 15 minutes, 1 hour, 4 hours or 24 hours. Resume early, request a scan or retry failed jobs. These actions affect the connected index.
- The pause badge means indexing is paused. An exclamation mark signals an offline service, unavailable folder, failed job or request error.
- The Python helper reads local status on load, every 30 seconds in the background and every five seconds while open. It returns aggregate counts, times and state to the bar. Operator requests use a fresh local session and stay on loopback. The widget does not send data to a third party.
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
