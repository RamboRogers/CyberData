# CyberData

> **CyberData replaces brute-force document chunking with bounded, file-first indexing and live on-demand reading—unlocking massive local datasets for AI agents in a fraction of the time, with higher citation accuracy.**

[**Why we built CyberData** · Read the whitepaper](WHITEPAPER.md) — *Index to Locate, Read to Verify*

In the roof warranty demo, CyberData indexes the first three pages. **The phone number is on page four.** Ask Hermes who to call, and it finds the invoice, opens the original PDF and cites the warranty desk’s number on that fourth page.

Give Hermes Agent, Codex, Claude Code or Claude Desktop read-only search over the private files you choose. CyberData builds one local index on macOS, Linux or Windows. You can run search, embeddings and summaries on your own machine.

**[Download CyberData 2.2.6 for Mac](https://github.com/RamboRogers/CyberData/releases/download/v2.2.6/CyberData-2.2.6-macOS-arm64.dmg)** · Signed and notarized · Apple silicon · macOS 13 or later · [DMG checksum](https://github.com/RamboRogers/CyberData/releases/download/v2.2.6/CyberData-2.2.6-macOS-arm64.dmg.sha256)

**New in 2.2.6:** OneDrive, Google Drive and symlinked folders now list and resolve cleanly in **Add folder** (with macOS `CloudStorage` quick shortcuts); macOS folder permission loss and remounted drives now prompt to restore access or reconnect in place without re-adding folders; and the macOS app now autostarts its local service with **Start CyberData at Login** enabled by default.

**CyberData 2.2.4 for Linux and Windows** · [Linux x64](https://github.com/RamboRogers/CyberData/releases/download/v2.2.4/CyberData-linux-amd64.tar.gz) · [Linux ARM64](https://github.com/RamboRogers/CyberData/releases/download/v2.2.4/CyberData-linux-arm64.tar.gz) · [Windows x64](https://github.com/RamboRogers/CyberData/releases/download/v2.2.4/CyberData-windows-amd64.zip) · [Windows ARM64](https://github.com/RamboRogers/CyberData/releases/download/v2.2.4/CyberData-windows-arm64.zip) · [Archive checksums](https://github.com/RamboRogers/CyberData/releases/download/v2.2.4/SHA256SUMS)

[Omarchy one-liner](#omarchy) · [Linux](#linux) · [Remote MCP on a NAS](#remote-mcp-on-a-nas) · [Windows](#windows) · [macOS](#macos) · [Build from source](#install) · [Release notes](https://github.com/RamboRogers/CyberData/releases/tag/v2.2.6) · [Source archive](https://github.com/RamboRogers/CyberData/releases/download/v2.2.6/CyberData-2.2.6-source.tar.gz)

Built by **Matthew Rogers** · [@matthewrogers on X](https://x.com/matthewrogers) · [RamboRogers on GitHub](https://github.com/RamboRogers)

[![Watch CyberData and Hermes find a homeowner’s roof warranty and the number to call. A 60-second demo by Matthew Rogers.](docs/media/overview.png)](docs/media/cyberdata-overview.mp4)

[Watch the 60-second demo](docs/media/cyberdata-overview.mp4) · [Transcript](docs/overview.md) · [Try the sample PDF](#try-it-with-one-folder) · [Connect an agent](#built-in-agent-deployment) · [Run local models](#local-models-on-apple-silicon)

## Ask Hermes a question you actually have

> **You**
>
> What did I pay for my roof replacement, and who do I call for warranty service? Is it still covered?

> **Hermes Agent**
>
> You paid **Cedar Row Roofing $18,750** on May 15, 2024. Your workmanship warranty is still in effect through **May 14, 2034**. Call **(813) 555-0142** and give them invoice **RR-2418**.
>
> [Paid invoice, page 1](docs/demo/Roof%20Replacement%202024.pdf#page=1) · [Workmanship warranty, page 4](docs/demo/Roof%20Replacement%202024.pdf#page=4)

The useful detail is on the **first page CyberData didn’t preview**. The index covered pages 1–3. Hermes found the PDF, searched the original for “Warranty desk” and read pages 1 and 4. It could distinguish the paid amount from a quote and the warranty term from a promise to cover every repair.

![CyberData returns Roof Replacement 2024.pdf as the first match for roof replacement. The result shows preview coverage of pages 1–3 of 4.](docs/media/search.png)

*This December 2026 example uses fictional household records, a fictional contractor and a reserved example phone number. The installed Hermes Agent ran real CyberData MCP calls with scripted local model responses. The film restyles the exchange for readability. [See the retrieval steps](docs/overview.md#how-the-demo-was-verified).*

## Install

The Linux and Windows archives include the standalone service, browser dashboard, PDF reader, local MCP relay and sample invoice. They are unsigned. Verify your download against [SHA256SUMS](https://github.com/RamboRogers/CyberData/releases/download/v2.2.4/SHA256SUMS) before extracting it.

For Linux 2.2.4, [compare the executable with a fresh build of the pinned source](https://github.com/RamboRogers/omarchy-cyberdata#verify-the-cyberdata-224-companion). For Linux and Windows archives from the [attested workflow](docs/RELEASE.md#verify-standalone-build-provenance), check GitHub provenance before extracting. For example, run `gh attestation verify CyberData-linux-amd64.tar.gz --repo RamboRogers/CyberData`. The 2.2.4 downloads predate these attestations.

If you run the standalone service, start it as your regular user. Open [CyberData](http://127.0.0.1:8766/#folders) and leave the terminal open. **Ctrl+C** stops the service and keeps your index.

### Omarchy

Install CyberData 2.2.4 and the [Omarchy Quattro bar plugin](https://github.com/RamboRogers/omarchy-cyberdata) in one command. Review the plugin source before accepting Omarchy’s prompt.

```sh
omarchy pkg add go python && CGO_ENABLED=0 GOBIN="$HOME/.local/bin" go install -trimpath github.com/RamboRogers/cyberdata/v2/cmd/cyberdata@v2.2.4 && omarchy plugin add https://github.com/RamboRogers/omarchy-cyberdata.git --enable --section right
```

If you already have CyberData and Python 3, install just the widget.

```sh
omarchy plugin add https://github.com/RamboRogers/omarchy-cyberdata.git --enable --section right
```

Click the lens and choose **Folders** to select what to index. If the service is offline, choose **Start local service** first. Right-click the lens to search. The menu shows indexing progress and the next scan, with shortcuts to pause, resume, rescan and retry failed jobs.

Update the widget with `omarchy plugin update io.github.ramborogers.cyberdata` or remove it with `omarchy plugin remove io.github.ramborogers.cyberdata`. For a service-only installation, follow the Linux instructions below.

### Linux

Download the [x64](https://github.com/RamboRogers/CyberData/releases/download/v2.2.4/CyberData-linux-amd64.tar.gz) or [ARM64](https://github.com/RamboRogers/CyberData/releases/download/v2.2.4/CyberData-linux-arm64.tar.gz) tarball. Extract it to a permanent location, open a terminal in the extracted folder and run `./cyberdata serve`.

To build from source, install [Go 1.27.5 or newer](https://go.dev/doc/install) and run these commands.

```sh
CGO_ENABLED=0 GOBIN="$HOME/.local/bin" go install -trimpath github.com/RamboRogers/cyberdata/v2/cmd/cyberdata@v2.2.4
"$HOME/.local/bin/cyberdata" serve
```

For a local checkout, run `CGO_ENABLED=0 GOBIN="$HOME/.local/bin" go install -trimpath ./cmd/cyberdata` from the repository root instead of the first command. Linux stores the index in `~/.local/state/cyberdata`.

#### Linux system tray

From this checkout, build the Linux binary with the local command above. On desktops with a StatusNotifierItem host (including Waybar with its tray enabled), run the following in your graphical session.

```sh
"$HOME/.local/bin/cyberdata" tray --start
```

The tray attaches to a running local service or starts one and stops it when you quit. An independently started service stays running. Omit `--start` to connect without launching the service, or add `--port 9000` to use another local dashboard port. For automatic startup, add the command to your desktop’s login applications. The Quattro widget works on its own. The separate `tray` command requires a newer build than the 2.2.4 archives.

### Windows

Download the [x64](https://github.com/RamboRogers/CyberData/releases/download/v2.2.4/CyberData-windows-amd64.zip) or [ARM64](https://github.com/RamboRogers/CyberData/releases/download/v2.2.4/CyberData-windows-arm64.zip) ZIP. Extract it to a permanent location, open PowerShell in the folder containing `cyberdata.exe` and run `.\cyberdata.exe serve`.

To build from source, install [Go 1.27.5 or newer](https://go.dev/doc/install) for Windows. [Download the source ZIP](https://github.com/RamboRogers/CyberData/archive/refs/tags/v2.2.4.zip), extract it and open PowerShell in the folder containing `go.mod`.

```powershell
$env:CGO_ENABLED = '0'
go build -trimpath -o "$env:LOCALAPPDATA\Programs\CyberData\cyberdata.exe" ./cmd/cyberdata
if ($LASTEXITCODE -eq 0) { & "$env:LOCALAPPDATA\Programs\CyberData\cyberdata.exe" serve }
```

To restart the source build, run `& "$env:LOCALAPPDATA\Programs\CyberData\cyberdata.exe" serve`. The index lives in `%LOCALAPPDATA%\CyberData`. Choose a local drive folder such as `C:\Users\you\Documents\Invoices`. CyberData skips junctions and cloud placeholders and does not accept network shares or mapped network drives on Windows.

### macOS

On an Apple silicon Mac running macOS 13 or later, download the [signed and notarized DMG](https://github.com/RamboRogers/CyberData/releases/download/v2.2.6/CyberData-2.2.6-macOS-arm64.dmg) and [verify its separate checksum](docs/RELEASE.md#install-from-a-release). Open the DMG, drag CyberData into Applications and launch it. CyberData automatically starts its local service and enables **Start CyberData at Login** by default.

- **Cloud drives & symlinked folders:** OneDrive, Google Drive and other symlinked folders appear directly in **Add folder**, alongside quick shortcuts to macOS `~/Library/CloudStorage` drives.
- **No re-adding after macOS updates:** If a system update revokes folder permission or changes a cloud drive mount, CyberData prompts to grant access or reconnect in place while keeping your existing index.

To run the standalone service from source, use [Go 1.27.5 or newer](go.mod) from the repository root.

```sh
CGO_ENABLED=0 go build -trimpath -o bin/cyberdata ./cmd/cyberdata
./bin/cyberdata serve
```

To build the menu bar app from source, install Xcode Command Line Tools, run `./macos/build.sh`, then `open bin/CyberData.app`.

## Try it with one folder

1. Save [Roof Replacement 2024.pdf](https://raw.githubusercontent.com/RamboRogers/CyberData/v2.2.4/docs/demo/Roof%20Replacement%202024.pdf) in an empty folder, or use [`docs/demo`](docs/demo) from an extracted archive or checkout. Open the [local dashboard](http://127.0.0.1:8766/#folders) and add **only that folder**.
2. In **Search**, choose **Keyword** and search for `roof replacement`. Open the PDF and check the payment on page 1.
3. Choose **Find in File**, search for `Warranty desk` and open the hit on **page 4**. Select **View page** to compare the number and expiration date against the original.

You can repeat this dashboard walkthrough without an API key, model download or separate database.

## Built-in agent deployment

Open [**AI Connect**](http://127.0.0.1:8766/#connect) on the machine running CyberData. Pick a client and review the files CyberData proposes to change. **Install** adds the local Model Context Protocol (MCP) connection. The bundled [search skill](internal/agentsetup/cyberdata-search/SKILL.md) teaches the agent to check what was indexed, read the relevant passage and cite its location.

| Client | What AI Connect deploys |
| --- | --- |
| Codex | User search skill and local MCP entry |
| Claude Code | User search skill and local MCP entry |
| Hermes Agent | Search skill, MCP entry and a removable local-search rule for the selected profile |
| Claude Desktop on macOS or Windows | Local MCP entry. Download the skill ZIP for separate upload in Claude. |

![AI Connect shows the Hermes profile, search skill, MCP connection and local search rule before installation.](docs/media/ai-connect.png)

Choose **Test connection** to verify that the local relay reaches the index. Start a fresh conversation or restart the client to load the configuration. In Hermes, ask the roof question above and request a page citation. Other agents can use the same CyberData tools.

AI Connect preserves existing MCP entries. You can update the setup or uninstall the parts CyberData manages. [See exact paths, manual setup and the five search tools.](docs/GUIDE.md#search-with-an-agent)

## Remote MCP on a NAS

**New in 2.2.4.** Run CyberData where your documents live. From a browser, manage watched folders, exclusions, models, indexing and schedules on a headless host. Connect Hermes, Codex or another Streamable HTTP client with a separate key for each agent.

Use the [Linux standalone service](#linux) on your NAS. From the extracted folder, run the following as the service user, replacing `192.168.1.20` with your server’s address. If you already use HTTP MCP, [update your client settings](docs/REMOTE_MCP.md#upgrading-and-troubleshooting).

```sh
umask 077
mkdir -p "$HOME/.config/cyberdata"
keyfile="$HOME/.config/cyberdata/admin.key"
test -e "$keyfile" || ./cyberdata keygen > "$keyfile"
CYBERDATA_ADMIN_KEY="$(cat "$keyfile")" ./cyberdata serve --headless 192.168.1.20
```

1. [Transfer and verify the public CA](docs/REMOTE_MCP.md#headless-quickstart) before signing in at `https://192.168.1.20:8768/`. CyberData creates the CA and renews the server certificates automatically. Keep the administrator key private.
2. Add a server folder. Under **Remote access → New key**, choose the folders that agent can read. Save the key when it appears.
3. Copy the client setup for `https://192.168.1.20:8767/mcp`. You can rotate and revoke keys without restarting.

Both listeners are off by default. Headless mode disables the ordinary loopback dashboard and keeps local stdio available. Administration requires HTTPS. MCP also supports [your own certificate](docs/REMOTE_MCP.md#serve-https-directly), [HTTP over an encrypted VPN](docs/REMOTE_MCP.md#http-over-a-vpn) or [SSH forwarding](docs/REMOTE_MCP.md#start-with-an-ssh-tunnel).

### Search documents and diagrams

Find a chart by its title or a map by a label inside an SVG or compressed SVGZ. **Find in File** and **Read Source** return the text in drawing order. Graphics made only of paths and shapes have searchable file metadata. CyberData also reads [Office templates, PowerPoint shows, OpenDocument drawings and XHTML](docs/GUIDE.md#documents-and-diagrams).

### Search audio, videos and photos

CyberData reads audio, video and photo metadata locally. Search for an embedded title, a camera model, a codec or a resolution like `1920x1080`. A descriptive name or title usually gives CyberData enough information to skip visual analysis.

For an ambiguous file such as `VID_0001.mp4`, an approved vision model can describe up to three sampled frames in one preview. Video frames and HEIC or AVIF previews require an optional local FFmpeg installation. Most photo formats work with built-in readers. For selected JPEGs, CyberData skips large metadata blocks and sends a preview of up to 1,024 pixels on the long edge. [Set up media indexing and review privacy controls](docs/MEDIA.md).

## Local models on Apple silicon

Use [oMLX](https://github.com/jundot/omlx#api-compatibility) or [mlx-serve](https://mlxserve.com/api/) to run inference on your own Mac. Both publish OpenAI-compatible APIs. Other compatible servers work on all three platforms.

The dashboard accepts a server address or a full endpoint URL. These are example endpoints for each role.

| Role | oMLX example | mlx-serve example |
| --- | --- | --- |
| OpenAI embeddings | `http://127.0.0.1:8000/v1/embeddings` | `http://127.0.0.1:11234/v1/embeddings` |
| OpenAI chat | `http://127.0.0.1:8000/v1/chat/completions` | `http://127.0.0.1:11234/v1/chat/completions` |

- **Embeddings** let you search by meaning. CyberData embeds filenames and permitted summaries separately, so it can explain which one matched.
- **Summarizer** helps identify files with unhelpful names. Enable image support only for a vision-capable model if you want help reading scans.

Open [**Models & System**](http://127.0.0.1:8766/#system), choose **Add model** and enter your server URL, such as `http://127.0.0.1:8000`. If your server requires authentication, open **API key settings** and paste the key or enter an environment variable name. CyberData saves pasted keys in plain text in its local SQLite database without using Keychain. Choose **Find models** or enter the exact model ID. Use **Test connection** with synthetic input before saving your first **Primary** for either role.

Add optional fallbacks in the order you want to try them. **Each embedding fallback builds its own index**, so it can receive filenames and permitted summaries even when the primary is healthy. Review each destination in **Folders**. [Set up API keys, change priorities or remove models](docs/GUIDE.md#manage-models).

Use **Limits** to tune each model’s timeouts, output tokens, retries and image concurrency. [Model diagnostics](docs/GUIDE.md#troubleshoot-model-requests) shows which request failed, how long it took and what to try next.

## Security and privacy

You decide which files can be found, which models can process them and which agents you trust with the results.

| Boundary | What to know |
| --- | --- |
| Folders | Start with an empty index. Add only approved folders. Excluded subfolders are hidden from CyberData search and reads. Removing a folder leaves the originals on disk. |
| Indexing models | Primaries and fallbacks can receive names and metadata. Semantic and hybrid searches can send queries to selected embedding servers. Selected text or image previews and AI summaries require additional folder permissions. |
| Agent | The standard MCP tools find and read documents. They cannot write source files or run shell commands. A cloud-backed agent can send results, paths and excerpts to its provider. |

![Home documents with separate model permissions and exclusions for Personal and Taxes.](docs/media/folders.png)

**For an entirely local workflow, use local indexing models and a local agent model.** Keep the dashboard on its default loopback address. The local relay uses an owner-only Unix socket on macOS and Linux or a named pipe restricted to your Windows account. HTTP MCP is off by default. Treat the SQLite index and its backups as sensitive because they can contain text, paths and summaries.

### Excluding subfolders

CyberData automatically skips [temporary files](docs/GUIDE.md#temporary-files) such as Office owner files, editor swap files and incomplete downloads. Finished files become searchable under their saved names.

Use **Excluded subfolders** to keep a directory out of search and source reads. **Filenames only** stops automatic content processing and model calls for that folder. It still permits explicit source reads and does not erase earlier previews. For sensitive material, [configure exclusions before the first scan](docs/GUIDE.md#excluding-subfolders) or add a narrower folder.

## Under the hood

One Go service watches the filesystem, serves the dashboard and owns a local SQLite index. A save normally triggers a check of just the affected paths after two quiet seconds. By default, a 15-minute metadata check catches missed events and a full scan runs at 3 AM local time. Each folder can use its own [check frequency](docs/GUIDE.md#choosing-a-check-frequency).

Hybrid search combines SQLite FTS5 with exact cosine similarity. If no embedding model is available, hybrid search falls back to keywords. Agents can call `search_files`, `inspect_file`, `find_in_file`, `read_file` and `get_index_status`. Reads use a file ID and revision, so a changed file can be detected before the agent quotes it.

[Operating guide](docs/GUIDE.md) · [Architecture](docs/TECH.md) · [Index schema](docs/DATADICTIONARY.md) · [Extraction design](docs/EXTRACTION.md) · [Release checks](docs/RELEASE.md)

**What would you ask your files?** Tell [@matthewrogers on X](https://x.com/matthewrogers) or find [RamboRogers on GitHub](https://github.com/RamboRogers). A made-up example is enough. Keep your files private.

## License

Copyright © 2026 Matthew Rogers. CyberData is licensed under the [Apache License, Version 2.0](LICENSE). See [NOTICE](NOTICE) for attribution and [third-party notices](THIRD_PARTY_NOTICES.md) for the licenses of bundled components.
