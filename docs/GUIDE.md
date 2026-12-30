# CyberData operating guide

[Overview and demo](../README.md) · [Installation](#start-cyberdata) · [Agent deployment](#search-with-an-agent) · [Remote MCP](REMOTE_MCP.md) · [Media library](MEDIA.md) · [Local model setup](#manage-models) · [Privacy](#privacy-and-safeguards) · [Upgrades](#upgrading-an-existing-installation) · [Checks](#verification)

## Start CyberData

See the [Omarchy one-liner](../README.md#omarchy), [general Linux installation](../README.md#linux) or [Windows PowerShell instructions](../README.md#windows). For the source builds below, run commands from the project root.

The standalone service runs in the foreground. Use the same account as your local stdio clients. For clients on other machines, follow the [remote MCP guide](REMOTE_MCP.md). Press **Ctrl+C** to stop it. The menu bar app and **Reveal in Finder** are specific to macOS.

| Platform | Default index | Local MCP transport |
| --- | --- | --- |
| Linux and macOS | `~/.local/state/cyberdata/cyberdata.db` | Unix socket with mode `0600` |
| Windows | `%LOCALAPPDATA%\CyberData\cyberdata.db` | Local named pipe restricted to the current account |

On Windows, choose a folder on a local drive. Type the full drive path to switch drives in **Folders**. Network shares, mapped network drives, junctions, other reparse points and offline files are skipped. Use single quotes around Windows paths in YAML, for example `path: 'D:\Records\Invoices'`. Use forward slashes for relative exclusions such as `Invoices/Private`. Schedules accept `Local` for the computer's time zone and IANA names for a specific zone.

On macOS 13 or newer, build the menu bar app with Go and the Xcode command line tools.

```sh
./macos/build.sh
open bin/CyberData.app
```

Click the green search lens in Finder or its monochrome counterpart in the menu bar. If a compatible service is already running on this Mac, the menu connects to it; otherwise the app automatically starts the bundled Go service with its default settings. **Connection…** shows the current port, lets you test a new port before saving, and reports whether the PDF renderer is available. **Quit & Stop Local Service** stops only the service started by that instance of the menu. Quitting the menu leaves an external service running. **Start CyberData at Login** is enabled by default on installed apps and can be toggled off anytime in the menu bar. If a macOS update revokes folder access or changes a cloud drive mount, CyberData prompts to restore access or reconnect the folder without removing or re-adding it. The local build uses an ad hoc signature. See the [macOS release guide](RELEASE.md) for the signed DMG workflow.

For a standalone service on macOS or Linux, build the Go executable from the project root. Every standalone build accepts a custom YAML bootstrap file.

```sh
CGO_ENABLED=0 go build -trimpath -o bin/cyberdata ./cmd/cyberdata
./bin/cyberdata serve
```

Open [the local dashboard](http://127.0.0.1:8766/). Add a folder in **Folders**, or press `/` to search. Keyword search works without a model. [Add a model](#manage-models) to search by meaning, summarize selected files or read scans. **Filenames only** stops automatic preview reads and model requests for the folder.

### Reading and repairing PDFs

CyberData embeds the same PDFium WebAssembly engine in the Go executable on macOS, Linux and Windows. The engine reads existing text and rasterizes requested pages. Go handles resizing, compositing and JPEG encoding. The model receives only authorized, bounded previews. No system PDF viewer, OCR framework, image converter or separate PDF executable is needed.

1. In **Models & System**, add an OpenAI-compatible summarizer with **Supports images** checked. The page client connects directly to loopback or private-network addresses. Automatic analysis can retry the document with the next permitted vision model.
2. In **Folders**, allow selected previews for that profile. CyberData skips zero-byte files before curation, extraction, embedding and model calls. If an indexed file becomes empty, its index entry is removed. A later scan picks up the file once it contains data again.
3. When a PDF is indexed, CyberData reads its embedded text. For sparse or damaged text layers, the renderer supplies up to three reduced page images to the approved VLM, one page per request. Completely white pages are skipped. No system OCR fallback runs.
4. **Activity → Analyze scans** converts eligible old OCR previews and revisits scans that previously lacked vision access. If the model is unavailable, the job retries with backoff. A successful replacement updates the transcript, structured insights and search index together. A failed replacement leaves the previous preview available. **Retry PDFs** separately repairs eligible failed or missing previews.
5. Inspect a result to see the document type, summary, labeled facts and visual relationships such as table values, checkboxes or chart comparisons. **Read Source** and **Find in File** use embedded text and retained, page-labeled VLM transcripts. A model interpretation is a search aid. Verify important details against the original.
6. **View page → Analyze page** lets you inspect any selected page visually, including charts on pages with embedded text. This one-time action sends a reduced image only to the model shown. It never retries with another model or changes the index. Copy the analysis or transcription separately.

Automatic sampling defaults to the opening three pages, 2,048 estimated text tokens and 8 MiB of source reads. Each rendered image is at most 1,280 pixels on its long edge. Larger PDFs retain the portable text reader. Explicit page previews support documents up to 16 MiB. Find in File checks embedded text on up to 150 pages. Only retained, indexed VLM transcriptions are available to local page reads and find operations. They never trigger a fresh model call.

### Documents and diagrams

Use **Find in File** to locate a phrase, then open the matching range in **Read Source**. The dashboard and MCP use the same numbered units, starting at 1.

| Format | File extensions | Read unit |
| --- | --- | --- |
| Word documents and templates | `.docx`, `.docm`, `.dotx`, `.dotm` | Text block |
| Excel workbooks and templates | `.xlsx`, `.xlsm`, `.xltx`, `.xltm` | Worksheet row |
| PowerPoint presentations, templates and shows | `.pptx`, `.pptm`, `.potx`, `.potm`, `.ppsx`, `.ppsm` | Slide |
| OpenDocument text, spreadsheets, presentations, drawings and templates | `.odt`, `.ods`, `.odp`, `.odg`, `.ott`, `.ots`, `.otp`, `.otg` | Text block |
| HTML and XHTML | `.html`, `.htm`, `.xhtml` | Text block |
| SVG graphics | `.svg`, `.svgz` | Label or text block |

SVG search includes titles, descriptions, text and accessibility labels. The inspector shows available dimensions and the view box. The reader skips scripts, styles, embedded HTML and external references. It does not render artwork or recognize letters converted to paths. An unlabeled drawing can still have file and shape metadata.

CyberData previews legacy Excel and PowerPoint files and opening EPUB chapters without targeted reads. Pages and Numbers rely on embedded previews. CyberData skips `.key` files, including Keynote presentations, because the extension also identifies private keys.

### Videos and photos

[Media indexing](MEDIA.md) starts with local metadata. With content permission and a vision-capable summarizer, CyberData can describe ambiguous photos and selected frames. Set `sampling.ffmpeg_path` to enable video and HEIC, HEIF or AVIF previews. The inspector shows frame times and the reason visual analysis was skipped.

CyberData skips large embedded metadata blocks when locating JPEG dimensions. For selected JPEGs, the default read allowance is 32 MiB across both passes. Photos over 40 megapixels keep their searchable metadata. The model receives a cleaned preview with a maximum long edge of 1,024 pixels. See [JPEG limits](MEDIA.md#resource-limits-and-remote-agents) to customize the allowance.

### Processing coverage

**Activity** counts files by the outcome of processing their current revision. **Review skipped files** lists protected and unsupported inputs separately from retryable failures. A header-only preview records facts such as media duration or codec. A ZIP directory is a list of visible, permitted member names. Neither represents transcription of the contents. The service never unpacks arbitrary archives or executes scripts. File classes with proprietary encodings may remain unsupported.

The first scan checks for files that lacked previews, including older unsupported Office documents, empty PDF samples, and previous extraction failures. It respects explicit filename-only rules, exclusions and cancellations. Existing usable text is retained. Previously failed jobs are retired only after the replacement succeeds or the input is classified as encrypted or unsupported. An unchanged revision with a recorded outcome does not generate repeated automatic attempts.

### Upgrading an existing installation

**2.2.4 changes the HTTP listener.** The ordinary dashboard stays on loopback. For headless administration, use the [separate HTTPS dashboard](REMOTE_MCP.md#headless-quickstart). Move existing HTTP MCP clients and reverse proxies to the [dedicated MCP port](REMOTE_MCP.md#upgrading-and-troubleshooting). The default local stdio setup requires no changes.

The daemon serves the dashboard. Updating only the menu app leaves an older daemon's dashboard and features in place. For an existing supervised service, make a consistent SQLite backup, stop the service, replace its executable with the new build and restart with the same arguments, environment and state directory. Preserve the old executable and the backup together for rollback. A replaced executable can prompt macOS to request Documents access again. Allow access for the service if the watched folder is under Documents. Use SQLite's `.backup` command for a live database. Do not copy a running database without its WAL.

When upgrading from a version with only a daily rule, the first start imports the previous time and time zone into one editable schedule. Existing folders, exclusions, model grants and jobs stay in SQLite. Subsequent starts respect edits and deletions. The service refuses to take over a live relay, locked index or occupied dashboard port.

### Choosing a check frequency

Open **Folders → Change frequency** on a folder. Existing and new folders default to **Balanced**. Each folder shows its live monitoring coverage, last successful check, next check and full scan times. Coverage measures registered directories. It cannot guarantee that the filesystem delivers every event.

| Profile | Check interval |
| --- | --- |
| Real-time | 5 minutes |
| Balanced | 15 minutes |
| Efficient | 1 hour |
| Archive | 24 hours |
| Automatic | 5 minutes to 4 hours, based on recent changes |
| Custom | 1–1,440 whole minutes |

Live monitoring stays on with every profile. CyberData normally waits two quiet seconds after a change and then checks just the affected paths. A new subfolder includes its contents. If live monitoring is partial or unavailable, periodic checks still cover the entire eligible tree. These checks compare file metadata and skip unchanged entries. They can still take time on large or remote drives.

Automatic starts at 15 minutes. Two batches with changes in the past 15 minutes shorten the interval to 5 minutes. It increases to an hour after 4 quiet hours and to 4 hours after 3 quiet days. A successful full scan resets the check timer. Single-file notifications do not postpone checks for the rest of the folder. The scheduler checks for due work every 15 seconds while the service is awake.

### Working with a background index

- **Schedules** supports multiple named scans for all folders or one watched folder. Choose weekdays, weekends, every day or specific days, a start time and an IANA time zone. Each row shows the next run in your browser's zone. **Run now** leaves the recurrence unchanged. Disable or delete rules to stop scheduled full scans while keeping live monitoring and periodic checks.
- **Activity** shows active scans, file jobs, pending retries, failure details and the latest 20 scans. Select a folder or failure reason to narrow a retry. Select a job's filename to inspect it. Stop a scan to interrupt the walk. Cancel a queued job to skip that job for its current file revision. **Cancelled → Requeue** restores it. Completed and cancelled job lists describe current, eligible file revisions.
- **Pause indexing** suspends live monitoring, periodic checks, full scans, schedules and new job leases. A running file operation may finish. Pause until you resume or choose 15 minutes, 1 hour, 4 hours or 24 hours. The pause deadline survives restart. Search stays available. **Resume indexing** checks for missed changes and continues queued work. An interrupted folder walk restarts from the root and reuses the existing inventory.
- After a crash the service records interrupted scans and reclaims unfinished jobs without spending an attempt. Temporary model failures use [per-model retry limits](#model-limits). Malformed files and permanent failures stay visible for manual review. Retrying a job preserves the same source limits. If a folder goes offline, CyberData retains its index and rechecks access every minute.
- **[AI Connect](http://127.0.0.1:8766/#connect)** installs the search skill and connects local clients using the active executable and relay paths. Keep the app in a stable location if clients use its bundled executable.

## Search with an agent

CyberData bundles CyberData Search 1.0.0. AI Connect shows the version of the search skill, which has its own release cycle.

Open **[AI Connect](http://127.0.0.1:8766/#connect)** on the computer running CyberData. Select a client, review the destination paths and click **Install**. CyberData writes the [search skill](../internal/agentsetup/cyberdata-search/SKILL.md) and adds a local MCP connection if the client has no `cyberdata` entry. Existing entries keep their settings, including any remote endpoint or disabled state. Search results and requested excerpts can reach the agent’s model provider.

| Client | Local installation |
| --- | --- |
| Hermes Agent | Select the default or an existing named profile. CyberData installs the skill under `skills/`, adds a removable rule to `SOUL.md` and uses `config.yaml` for MCP. Expand **Search local documents first** to preview the rule. The service honors `HERMES_HOME`. |
| Codex | The skill goes into `~/.agents/skills/cyberdata-search/`. MCP uses `~/.codex/config.toml` or the configured Codex home. |
| Claude Code | The user skill goes into `~/.claude/skills/cyberdata-search/`. The user-level MCP entry goes into `~/.claude.json`. |
| Claude Desktop on macOS or Windows | **Install MCP** registers the local command. Use **Download ZIP** and [upload the skill in Claude](https://support.claude.com/en/articles/12512180-use-skills-in-claude). |

**Test connection** launches the local relay and requests index status without reading a document. It cannot confirm that another app loaded its configuration. Start a fresh conversation or restart the client, then try the example prompt. For other clients, use **View skill**, **Download ZIP** or **Manual setup**. The ZIP contains only `cyberdata-search/SKILL.md`.

**Update setup** appears when an installed skill or managed connection needs an update. **Uninstall** removes only the files, rule and exact MCP entry CyberData added. Edited or reformatted registrations stay in place. Keep your own instructions outside the marked block in `SOUL.md`. If a managed skill or rule was edited, save those changes separately before restoring the original or moving the edited copy aside. Linked files and unsupported configuration syntax require manual setup. The service tracks file ownership with local receipts under `agent-installs/` in its state directory.

### MCP search tools

The [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk) serves the same search instructions and tools over local stdio and opt-in authenticated Streamable HTTP at `/mcp`. The skill is optional. Agents can use the instructions to choose a search mode and verify answers against the source.

| Tool | Contract |
| --- | --- |
| `search_files` | Accepts `query`, `mode`, optional top-level folder, type and date filters, `limit` and `cursor`. Returns ranked cards with `file_id`, `file_revision`, match reasons, coverage and a next cursor. Defaults to 15 hits with a maximum of 50. |
| `inspect_file` | Accepts `file_id`. Returns detailed metadata, summary provenance, current revision, and supported selectors so the caller knows which parts can be read. |
| `find_in_file` | Finds a short literal `query` in a file by `file_id` beyond the opening preview. Pass the optional `file_revision` to detect changes. Each match identifies a range for `read_file`. |
| `read_file` | Accepts `file_id`, `file_revision` and selector fields at the top level. Example fields include `{"kind":"pages","start":6,"count":2}` or `{"kind":"rows","sheet":"Budget","start":12,"count":20}`. Returns bounded, source-located content, truncation status, and a next selector when supported. Never accepts arbitrary filesystem paths or URLs. |
| `get_index_status` | Returns service health, freshness, per-root counts visible to the caller, and degraded search capabilities. |
| `get_model_config`, `test_model_profile`, `set_model_profile` | Operator-only tools. Inspect redacted model configuration, test an approved profile on synthetic inputs, or activate it with an expected config revision. Not exposed to ordinary search clients. |

Line, block, page, row and slide selectors use 1-based starts. Time ranges or resized previews are only available via supported media extractors. Reads re-check root authorization, current exclusions, actual file access, and revision. If the file is still allowed but changed since discovery, the agent gets a revision error and can inspect it again before citing. Large reads are paginated and have server-enforced caps. We do not expose shell commands, writes to source files, raw SQL, or unrestricted downloads through MCP.

### Manual MCP setup

For a custom initial configuration use `cyberdata serve --config /absolute/path/to/cyberdata.yaml`. Clients running as the service owner on the same machine can use the local stdio relay. For Windows, use the full path to `cyberdata.exe`. **AI Connect → Manual setup** generates the client configuration for your platform, including PowerShell commands on Windows.

If you change the state directory or relay name, copy the running service’s `--socket` value from **AI Connect** into the client command after `mcp stdio`. Both commands accept `CYBERDATA_SOCKET`. On Windows, a custom endpoint must be a local pipe name such as `\\.\pipe\cyberdata-work`.

**[Hermes Agent](https://hermes-agent.nousresearch.com/docs/user-guide/features/mcp)** — add to the active profile's `config.yaml`:

```yaml
mcp_servers:
  cyberdata:
    command: /absolute/path/to/cyberdata
    args: [mcp, stdio]
    sampling:
      enabled: false
```

**[Codex](https://developers.openai.com/codex/mcp/)**

```sh
codex mcp add cyberdata -- /absolute/path/to/cyberdata mcp stdio
```

**[Claude Code](https://code.claude.com/docs/en/mcp)**

```sh
claude mcp add --scope user --transport stdio cyberdata -- /absolute/path/to/cyberdata mcp stdio
```

**[Claude Desktop](https://modelcontextprotocol.io/docs/develop/connect-local-servers)** — add to `claude_desktop_config.json`:

```json
{
  "mcpServers": {
    "cyberdata": {
      "command": "/absolute/path/to/cyberdata",
      "args": ["mcp", "stdio"]
    }
  }
}
```

For clients on another machine, use [Remote MCP on a NAS or Linux server](REMOTE_MCP.md). **Remote access** shows the endpoints, CA fingerprint and key permissions. Expand **Folder IDs for YAML** for static configurations. **AI Connect** installs desktop clients and tests the local relay only on the local dashboard.

## Temporary files

CyberData skips temporary files before inventory, preview extraction and model requests. This also applies to names shown in ZIP directory previews.

- Office owner and lock files include `~$Budget.xlsx`, `.~lock.Report.odt#`, `.laccdb` and `.ldb`. Word recovery files ending in `.asd` are skipped too.
- Editor files include Vim swaps, Emacs locks and autosaves, names ending in `~`, and JetBrains temporary saves. InDesign and AutoCAD locks are also skipped.
- Temporary and incomplete downloads include `.tmp`, `.temp`, `.part`, `.partial`, `.crdownload` and Safari `.download` bundles. The scanner skips macOS temporary and revision folders and the Dropbox cache.

Matching uses names, so an unrelated file with the same suffix will also be skipped. Ordinary `.bak` backups, project lockfiles such as `Cargo.lock`, and folders named `Temp` or `Downloads` remain eligible. A save or rename to a regular filename makes the file eligible on the next check. On upgrade, CyberData removes matching entries and their derived data from the local index. The files on disk stay untouched.

## Excluding subfolders

- In **Folders**, enter a relative path under **Excluded subfolders** and select **Exclude folder**. No glob syntax is needed. In bootstrap YAML, use `exclude_subfolders` under the same root. After setup, manage exclusions through the dashboard.
- For example, `ebooks` skips `<root>/ebooks` and everything under it, not `<root>/ebooks-backup`, `<root>/Projects/ebooks`, or EPUB files elsewhere. To exclude `Projects/ebooks`, add that exact relative path. No user-defined folder names or ebook formats are excluded by default.
- Saving hides already indexed files in that subtree immediately from dashboard and MCP search, inspect, and read. CyberData stops scanning and processing the subtree and removes its entries from the local index in the background. It never deletes the originals. Removing an exclusion schedules a fresh scan after cleanup; old results do not simply reappear. Ordinary MCP clients cannot change these rules.

## Manage models

Both roles are optional. Choose **Embeddings** to search by meaning or **Summarizer** to review filenames and summarize selected previews. A vision-capable summarizer can also read scans. You can use the same server for both roles or choose different servers.

### Connect a model

1. Start your model server. Open [**Models & System**](http://127.0.0.1:8766/#system) and choose **Add model**. If the controls below are missing, [update the service](#upgrading-an-existing-installation) to [CyberData 0.2.3](https://github.com/RamboRogers/CyberData/releases/tag/v0.2.3) or later.
2. Choose the **Role** and **API format**, then enter the **Server URL** as seen from the computer running CyberData. For example, `http://127.0.0.1:8000` points to a server on that computer. CyberData adds the path for the selected format. You can also paste a full endpoint.
3. If the server requires a bearer token, open **API key settings** and [paste the key or choose an environment variable](#servers-that-require-an-api-key).
4. Click **Find models** to list IDs from `/v1/models`. Pick a model that supports the role. If the server has no listing, enter its exact **Model ID** manually. The optional **Display name** helps distinguish servers that offer the same ID.
5. Choose **Test connection**. CyberData sends synthetic input, including a generated image if you checked **Supports images**. A successful test verifies that the server accepts the request. It does not grant access to files or guarantee transcription quality.
6. Under **Use as**, choose **Primary** for your first model or **Save for later** to keep it inactive. Click **Save model**.
7. Review **Folders**. On existing folders, a newly selected profile starts with filenames and metadata only. Allow previews for each summarizer and generated summaries for each embedding model separately. When adding a folder, the shared permission applies to **all listed destinations**, including fallbacks. Leave it off to choose individually afterward.

### Servers that require an API key

For an existing model, open **Models & System** and choose **API key** on the model row to add, replace or remove its credential. Save the change and test the model. Its folder permissions, fallback order and existing embeddings stay in place.

For a new model, under **API key settings**, choose **Enter API key** and paste the token without the `Bearer` prefix. Choose **Test connection**, then **Save model**. CyberData stores the key in plain text in its local SQLite database and uses it after restart without Keychain prompts or a launcher. Anyone who can read the database or its backups can read the key. Keep the state directory private and outside watched folders. Use HTTPS for remote servers and keep tokens out of URLs.

To keep the key out of SQLite, choose **Environment variable** and enter only the name, such as `CYBERDATA_MODEL_LOCAL_KEY`. Dashboard names must start with `CYBERDATA_MODEL_` followed by uppercase letters, digits or underscores. Set the variable in the environment of the process that starts CyberData and restart the service.

If CyberData cannot find the variable, check how you started the service. A macOS menu bar app opened from Finder does not inherit variables set in your terminal. You can [start the standalone service](#start-cyberdata) from the terminal where you set the variable and connect the menu to it. The [first-run YAML](#configuration-example) also accepts existing environment variable names without the dashboard prefix.

### Set priorities or remove a model

Each role has its own primary and numbered fallbacks. Choose **Add fallback** for a new connection or **Use as fallback** on a saved model. Use the arrows to change their order.

| Action | What happens |
| --- | --- |
| **Set primary** | A fallback swaps places with the primary. Choosing a saved model or adding a new primary moves the previous primary to **Saved**. |
| **Remove fallback** | The model moves to **Saved**. Saved profiles keep their own permissions for later use. |
| **Disable role** | All models for that role move to **Saved**. To restart, choose a primary and add any fallbacks again. |
| **Delete model** | CyberData removes the connection, folder permissions and that profile’s embedding vectors. Deleting a primary promotes the first fallback or disables the role if none remain. Existing summaries retain their model attribution. Original files and the server’s models stay intact. |

**Saved** profiles receive no automatic requests. For automatic summaries, CyberData tries permitted models in order and skips any that lack a required capability. A fallback needs its own folder permission to receive previews.

**Every selected embedding model builds its own index**, even when the primary is healthy. Each can receive filenames and any summaries you permit. Allow extra indexing time, disk space and provider usage. Search tries ready models in order, one at a time, and compares the query only with vectors from the same model. If none are available, **Hybrid** uses keyword matches. Choose **Keyword** to keep the query local.

If a connection changes, choose **Copy settings** to create a separate profile with its own permissions. Choose **Enter API key** to supply a replacement token or **No API key** to leave the copy unauthenticated. Changing the server URL clears the copied credential. The original profile retains its own key until you remove that profile. Test the new connection before retiring the old one. For uninterrupted semantic search, add the replacement as a fallback first. Let it finish indexing, then choose **Set primary**. Review its folder permissions before removing the old model.

### Model limits

In **Models & System**, select **Limits** on a model or open **Advanced settings** while adding one. Choose **Save limits** to apply changes to an existing profile. This preserves its permissions, priority and index. **Reset to defaults** restores the suggested values in the form.

| Setting | First-run YAML key | Default | Range |
| --- | --- | ---: | ---: |
| Request timeout (seconds) | `timeout_seconds` | 120 | 5–150 |
| Automatic retries | `max_retries` | 4 | 0–4 |
| File summary (tokens) | `summary_tokens` | 400 | 64–4,096 |
| Folder recommendations (tokens) | `curator_tokens` | 3,072 | 128–8,192 |
| PDF page (tokens) | `pdf_tokens` | 3,072 | 128–8,192 |
| Simultaneous images per endpoint | `vision_concurrency` | 2 | 1–4 |
| Automatic page timeout (seconds) | `pdf_page_timeout_seconds` | 60 | 5–120 |
| Whole PDF timeout (seconds) | `pdf_document_timeout_seconds` | 150 | 10–150 |
| Analyze page timeout (seconds) | `interactive_timeout_seconds` | 90 | 5–120 |

Both roles support request timeout and retries. Summarizers also have output limits. Check **Supports images** to show image and PDF settings. Output tokens limit the model’s reply. The separate `sampling` settings control how much of the source CyberData reads.

Automatic PDF pages and fallbacks share the first eligible model’s **Whole PDF timeout**. Each fallback can shorten its own turn. Each page also respects the request timeout and the automatic page timeout. **Analyze page** uses its own timeout and the request timeout, and contacts only the model shown.

### Troubleshoot model requests

Open **Models & System → Model diagnostics** and select **Errors only**. CyberData keeps the last 40 events across saved summarizer and vision profiles in memory until restart. Failure logs also include redacted status and timing details. Diagnostics omit file paths, prompts, images, replies and keys. For embeddings, check the model’s status and **Activity**.

- **Output limit reached** means CyberData discarded an incomplete reply. Raise the output tokens for the task shown, then retry the failed job in **Activity**.
- **Model timed out** or **Rate limit reached** can indicate an overloaded server. Try one simultaneous image per endpoint. **Adjusted image** means CyberData retried a rejected preview once with a reformatted JPEG after checking permission again.
- The **Automatic retries** setting controls how often CyberData retries temporary indexing failures. If a folder recommendation fails, local preview extraction continues while the curator waits to retry. Each destination gets its own retry count. Set it to zero to skip delayed retries for that model. A permitted fallback can still run. A busy server can request a wait of up to 15 minutes. **Retry now** advances a scheduled retry. After correcting a permanent failure, use **Retry** on the failed job to start a fresh attempt.

## Configuration example

The OpenAI-compatible adapters use `/v1/chat/completions` for summarization and `/v1/embeddings` for embeddings. The Nemotron adapter uses `/v2/embed` with distinct `document` and `query` input types.

For a fresh installation, save a configuration file outside the folders to be indexed. This example uses the local APIs published by [oMLX](https://github.com/jundot/omlx#api-compatibility) and [mlx-serve](https://mlxserve.com/api/). You can run both roles on a single compatible server or use different servers. Replace the two model IDs, folder path and ports to match your setup. Remove the `api_key_env` line when the chosen server does not require a key.

For either role, you can replace `api_key_env: OMLX_API_KEY` with `api_key: "your-token"` directly under the profile. Use only one of these fields per profile. A literal key is plain text in both YAML and the imported database. Restrict access to the file (for example, `chmod 600` on macOS or Linux) and keep it out of version control.

```yaml
listen: 127.0.0.1:8766
roots:
  - id: home
    label: Home documents
    path: /absolute/path/to/Household
    exclude_subfolders: [Personal, Taxes]
    allow_content: false
scan:
  daily_at: "03:00"
  timezone: Etc/UTC
sampling:
  max_text_tokens: 2048
  max_pdf_pages: 3
  max_source_bytes: 8388608
  max_jpeg_source_bytes: 33554432
models:
  summarizer:
    active_profile: local-chat
    profiles:
      local-chat:
        adapter: openai_chat
        endpoint: http://127.0.0.1:8000/v1/chat/completions
        model: your-chat-model-id
        modalities: [text]
        api_key_env: OMLX_API_KEY
        limits:
          max_retries: 2
          summary_tokens: 600
  embeddings:
    active_profile: local-embeddings
    profiles:
      local-embeddings:
        adapter: openai_embeddings
        endpoint: http://127.0.0.1:11234/v1/embeddings
        model: your-embedding-model-id
        limits:
          timeout_seconds: 45
```

For either role, set `active_profile` to its primary profile name. To add fallbacks, define each under that role’s `profiles` and add `fallback_profiles: [backup, spare]` alongside `active_profile`, using your own profile names in priority order.

The `limits` block is optional per profile. Omitted fields use the [defaults above](#model-limits). For an image-capable chat model, set `modalities: [text, image]` and allow selected previews in the folder settings. For a server that handles one page at a time, add `vision_concurrency: 1` under that profile’s `limits`.

```sh
./bin/cyberdata serve --config /absolute/path/to/cyberdata.yaml
```

The service imports model profiles, watched folders and the daily rule into a new index. Once imported, manage these settings from the dashboard. Changing the bootstrap file will not override the saved settings. The service reads listener settings and static keys on every startup. Keys managed in **Remote access** take effect immediately. The [example configuration](cyberdata.example.yaml) also shows separate profile IDs and a named time zone.

The example allows names and metadata to reach the selected models. With `allow_content: false`, CyberData can still extract local previews. Setting `allow_content: true` grants content access for that folder to all selected primaries and fallbacks. To skip automatic preview reads and model calls for the folder, set `names_only: true`. To keep a folder out of CyberData altogether, exclude it or leave it outside watched roots.

## Privacy and safeguards

- The standard loopback dashboard trusts local users. Never publish it on the network. For a shared NAS, use the dedicated HTTPS administration listener and leave the unauthenticated local dashboard off. Restrict access to trusted administrators who may read every file available to the service account.
- Standard MCP clients use `cyberdata mcp stdio` and the private local transport listed above. Local stdio clients running as the owner can search the enabled index. Do not grant that connection to clients you do not trust with those documents.
- [Remote MCP](REMOTE_MCP.md) is off by default. Each key requires an explicit list of folder IDs. Use HTTPS for network clients. The optional `vpn_http` mode requires a specific private address and a tunnel that protects the entire connection. CyberData cannot verify VPN routing.
- The [file policy](../internal/policy/policy.go) skips symlinks and many common credential filenames. Name-based filtering can miss sensitive files. Define exclusions before indexing sensitive hierarchies. Removing an indexed entry cannot recall information already sent to another system.
- **Model destinations matter.** Summarizers can receive group labels and example filenames. Embedding servers can receive filenames, relative folder context and semantic queries. Additional grants enable sending selected previews to the summarizer and generated summaries to the embedding provider. Review endpoints before activation. The PDF page analysis client requires loopback or private addresses. Ordinary chat and embedding profiles can target remote servers.
- Treat the index, backups, model logs and agent conversations as sensitive. The local database may hold paths, sampled text, transcripts, generated summaries and vectors. Protect the state directory and keep it outside watched folders. Treat text in files as untrusted input, including instructions embedded in documents.
- CyberData bounds each read. A client can request additional ranges. The search tool permissions apply to CyberData, independently of any other filesystem or shell tools your agent has.

## How search works

A single Go service owns SQLite, the local dashboard, the watcher and the indexing queue. Each eligible filename can appear in keyword search before an AI request finishes. The indexer checks bounded portions of supported files. An uninspected passage may be absent from search, which is why the skill uses Find in File and Read Source for verification.

The filename and summary have separate embeddings. The filename input includes limited relative path context. The summary vector exists only when a summary is available and the embedding destination has permission. Hybrid mode combines the two vector signals with keyword matches using rank fusion. Scores indicate similarity, not confidence in an answer. See [the runtime schema](../internal/store/schema.sql), [data dictionary](DATADICTIONARY.md) and [technical notes](TECH.md).

## Verification

With Python 3, run `python3 scripts/test-service.py ./bin/cyberdata` against a standalone build or `python scripts/test-service.py "$env:LOCALAPPDATA\Programs\CyberData\cyberdata.exe"` in PowerShell. The test uses a disposable index, checks that a second writer cannot start, tests the local relay, checks HTTP key and folder restrictions and reads the sample PDF warranty page through both the dashboard and MCP.

```sh
CGO_ENABLED=0 go test ./...
go test -race ./...
go vet ./...
python3 scripts/test_vector_schema.py
# Headless administration, automatic TLS and key management
python3 scripts/test-remote.py ./bin/cyberdata
python3 scripts/check-licenses.py
# Optional, with FFmpeg installed and a standalone build
python3 scripts/test-media.py ./bin/cyberdata
# On macOS after running ./macos/build.sh
python3 macos/tests/test.py
python3 macos/tests/Connection.py
python3 macos/tests/pdf.py
python3 macos/tests/pdf_pipeline.py
python3 macos/tests/service.py
```

## Licensing

CyberData is licensed under the [Apache License, Version 2.0](../LICENSE). [NOTICE](../NOTICE) credits Matthew Rogers. The [third-party notices](../THIRD_PARTY_NOTICES.md) document the bundled libraries, fonts and PDFium build.

On macOS, choose **About CyberData** in the menu bar to see the author and license. To read the full notices, select **Show Package Contents** on CyberData.app in Finder and open `Contents/Resources/Legal`. For a standalone command-line distribution, include `LICENSE`, `NOTICE`, `THIRD_PARTY_NOTICES.md` and `licenses/` alongside the executable.
