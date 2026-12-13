# CyberData operating guide

[Overview and demo](../README.md) · [Installation](#start-cyberdata) · [Agent deployment](#search-with-an-agent) · [Local model setup](#configuration-example) · [Privacy](#privacy-and-safeguards) · [Upgrades](#upgrading-an-existing-installation) · [Checks](#verification)

## Start CyberData

See the [Omarchy one-liner](../README.md#omarchy), [general Linux installation](../README.md#linux) or [Windows PowerShell instructions](../README.md#windows). For the source builds below, run commands from the project root.

The standalone service runs in the foreground. Start it using the same account as your agent clients. Press **Ctrl+C** to stop it. The menu bar app and **Reveal in Finder** are specific to macOS.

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

Click the green search lens in Finder or its monochrome counterpart in the menu bar. If a compatible service is already running on this Mac, the menu connects to it. **Connection…** shows the current port, lets you test a new port before saving, and reports whether the PDF renderer is available. Otherwise choose **Start Local Service…** and review the index directory before starting. This launches the bundled Go service with its default settings and opens the dashboard. **Quit & Stop Local Service** stops only the service started by that instance of the menu. Quitting the menu leaves an external service running. **Open Menu Bar at Login** is optional and only starts the menu. The local build uses an ad hoc signature. See the [macOS release guide](RELEASE.md) for the signed DMG workflow.

For a standalone service on macOS or Linux, build the Go executable from the project root. Every standalone build accepts a custom YAML bootstrap file.

```sh
CGO_ENABLED=0 go build -trimpath -o bin/cyberdata ./cmd/cyberdata
./bin/cyberdata serve
```

Open [the local dashboard](http://127.0.0.1:8766/). Add a folder in **Folders**, or press `/` to search. Filenames work without a model. To enable semantic search, configure an embedding profile in **Models & System**. A separate summarizer can curate using filenames. Sending previews to a summarizer or summaries to an embedding model requires folder permission. New model destinations start with names and metadata only. **Filenames only** also stops automatic preview reads and model requests for the folder.

### Reading and repairing PDFs

CyberData embeds the same PDFium WebAssembly engine in the Go executable on macOS, Linux and Windows. The engine reads existing text and rasterizes requested pages. Go handles resizing, compositing and JPEG encoding. The model receives only authorized, bounded previews. No system PDF viewer, OCR framework, image converter or separate PDF executable is needed.

1. In **Models & System**, select an approved, image-capable summarizer that supports the OpenAI chat completions format. CyberData uses the active profile, so you can switch VLMs without changing the application. The page client connects directly to loopback or private-network addresses.
2. In **Folders**, allow selected previews for that profile. CyberData skips zero-byte files before curation, extraction, embedding and model calls. If an indexed file becomes empty, its index entry is removed. A later scan picks up the file once it contains data again.
3. When a PDF is indexed, CyberData reads its embedded text. For sparse or damaged text layers, the renderer supplies up to three reduced page images to the approved VLM, one page per request. Completely white pages are skipped. No system OCR fallback runs.
4. **Activity → Analyze scans** converts eligible old OCR previews and revisits scans that previously lacked vision access. If the model is unavailable, the job retries with backoff. A successful replacement updates the transcript, structured insights and search index together. A failed replacement leaves the previous preview available. **Retry PDFs** separately repairs eligible failed or missing previews.
5. Inspect a result to see the document type, summary, labeled facts and visual relationships such as table values, checkboxes or chart comparisons. **Read Source** and **Find in File** use embedded text and retained, page-labeled VLM transcripts. A model interpretation is a search aid. Verify important details against the original.
6. **View page → Analyze page** lets you inspect any selected page visually, including charts on pages with embedded text. This one-time action sends a reduced image of that page to the selected private VLM. Copy its analysis or transcription separately. The action does not change the index.

Automatic sampling defaults to the opening three pages, 2,048 estimated text tokens and 8 MiB of source reads. Each rendered image is at most 1,280 pixels on its long edge. Larger PDFs retain the portable text reader. Explicit page previews support documents up to 16 MiB. Find in File checks embedded text on up to 150 pages. Only retained, indexed VLM transcriptions are available to local page reads and find operations. They never trigger a fresh model call.

### Processing coverage

**Activity** counts files by the outcome of processing their current revision. **Review skipped files** lists protected and unsupported inputs separately from retryable failures. A header-only preview records facts such as media duration or codec. A ZIP directory is a list of visible, permitted member names. Neither represents transcription of the contents. The service never unpacks arbitrary archives or executes scripts. File classes with proprietary encodings may remain unsupported.

The first scan checks for files that lacked previews, including older unsupported Office documents, empty PDF samples, and previous extraction failures. It respects explicit filename-only rules, exclusions and cancellations. Existing usable text is retained. Previously failed jobs are retired only after the replacement succeeds or the input is classified as encrypted or unsupported. An unchanged revision with a recorded outcome does not generate repeated automatic attempts.

### Upgrading an existing installation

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
- After a crash the service records interrupted scans and reclaims unfinished jobs without spending an attempt. Temporary failures back off for up to five attempts. Malformed files and permanent failures stay visible for manual review. Retrying a job preserves the same source limits. If a folder goes offline, CyberData retains its index and rechecks access every minute.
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

Line, page, row, and slide selectors use 1-based starts. Time ranges or resized previews are only available via supported media extractors. Reads re-check root authorization, current exclusions, actual file access, and revision. If the file is still allowed but changed since discovery, the agent gets a revision error and can inspect it again before citing. Large reads are paginated and have server-enforced caps. We do not expose shell commands, writes to source files, raw SQL, or unrestricted downloads through MCP.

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

For a client on another host, review [Privacy and safeguards](#privacy-and-safeguards) before using the optional HTTP transport.

## Excluding subfolders

- In **Folders**, enter a relative path under **Excluded subfolders** and select **Exclude folder**. No glob syntax is needed. In bootstrap YAML, use `exclude_subfolders` under the same root. After setup, manage exclusions through the dashboard.
- For example, `ebooks` skips `<root>/ebooks` and everything under it, not `<root>/ebooks-backup`, `<root>/Projects/ebooks`, or EPUB files elsewhere. To exclude `Projects/ebooks`, add that exact relative path. No user-defined folder names or ebook formats are excluded by default.
- Saving hides already indexed files in that subtree immediately from dashboard and MCP search, inspect, and read. CyberData stops scanning and processing the subtree and removes its entries from the local index in the background. It never deletes the originals. Removing an exclusion schedules a fresh scan after cleanup; old results do not simply reappear. Ordinary MCP clients cannot change these rules.

## Configuration example

Folder curation needs one OpenAI-compatible chat endpoint (`/v1/chat/completions`, with image inputs only where supported and allowed). The existing `summarizer` chat profile also serves the folder curator. Add a separate embedding model only for semantic search. The generic embedding adapter uses `/v1/embeddings`; the optional Nemotron adapter uses `/v2/embed` with distinct `document` and `query` input types. No specific model, host, or document collection is required.

For a fresh installation, save a configuration file outside the folders to be indexed. This example uses the local APIs published by [oMLX](https://github.com/jundot/omlx#api-compatibility) and [mlx-serve](https://mlxserve.com/api/). You can run both roles on a single compatible server or use different servers. Replace the two model IDs, folder path and ports to match your setup. Remove the `api_key_env` line when the chosen server does not require a key.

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
  embeddings:
    active_profile: local-embeddings
    profiles:
      local-embeddings:
        adapter: openai_embeddings
        endpoint: http://127.0.0.1:11234/v1/embeddings
        model: your-embedding-model-id
```

Supply the named environment variable to the **service process** if the server requires a bearer token. Keep credentials out of the YAML and URLs. Check the model names with your server's `/v1/models` endpoint. For an image-capable chat model, set `modalities: [text, image]` and allow the selected previews in the folder settings.

```sh
./bin/cyberdata serve --config /absolute/path/to/cyberdata.yaml
```

The service imports model profiles, watched folders and the daily rule into a new index. Once imported, manage these settings from the dashboard. Changing the bootstrap file will not override the saved settings. The [example configuration](cyberdata.example.yaml) also shows separate profile IDs and a named time zone.

The example allows names and metadata to reach the active models. With `allow_content: false`, CyberData can still extract local previews. To skip automatic preview reads and model calls for the folder, set `names_only: true`. To keep a folder out of CyberData altogether, exclude it or leave it outside watched roots.

## Privacy and safeguards

- Keep the dashboard on `127.0.0.1` on a trusted machine. The web interface checks the operator session and CSRF token for changes. Its local read APIs do not require an MCP bearer token. Never expose the entire dashboard as an MCP gateway.
- Standard MCP clients use `cyberdata mcp stdio` and the private local transport listed above. Local stdio clients running as the owner can search the enabled index. Do not grant that connection to clients you do not trust with those documents.
- HTTP MCP is off by default. To use it, configure `http_mcp.enabled`, a nonempty `auth_token` and an explicit `allowed_roots` list. An empty list allows all eligible folders. A separate `operator_token` enables additional model management tools. For off-host use, put only `/mcp` behind authenticated TLS with origin checks. Review the [MCP transport security guidance](https://modelcontextprotocol.io/specification/2025-06-18/basic/transports#streamable-http).
- The [file policy](../internal/policy/policy.go) skips symlinks and many common credential filenames. Name-based filtering can miss sensitive files. Define exclusions before indexing sensitive hierarchies. Removing an indexed entry cannot recall information already sent to another system.
- **Model destinations matter.** Summarizers can receive group labels and example filenames. Embedding servers can receive filenames, relative folder context and semantic queries. Additional grants enable sending selected previews to the summarizer and generated summaries to the embedding provider. Review endpoints before activation. The PDF page analysis client requires loopback or private addresses. Ordinary chat and embedding profiles can target remote servers.
- Treat the index, backups, model logs and agent conversations as sensitive. The local database may hold paths, sampled text, transcripts, generated summaries and vectors. Protect the state directory and keep it outside watched folders. Treat text in files as untrusted input, including instructions embedded in documents.
- CyberData bounds each read. A client can request additional ranges. The search tool permissions apply to CyberData, independently of any other filesystem or shell tools your agent has.

## How search works

A single Go service owns SQLite, the local dashboard, the watcher and the indexing queue. Each eligible filename can appear in keyword search before an AI request finishes. The indexer checks bounded portions of supported files. An uninspected passage may be absent from search, which is why the skill uses Find in File and Read Source for verification.

The filename and summary have separate embeddings. The filename input includes limited relative path context. The summary vector exists only when a summary is available and the embedding destination has permission. Hybrid mode combines the two vector signals with keyword matches using rank fusion. Scores indicate similarity, not confidence in an answer. See [the runtime schema](../internal/store/schema.sql), [data dictionary](DATADICTIONARY.md) and [technical notes](TECH.md).

## Verification

With Python 3, run `python3 scripts/test-service.py ./bin/cyberdata` against a standalone build or `python scripts/test-service.py "$env:LOCALAPPDATA\Programs\CyberData\cyberdata.exe"` in PowerShell. The test uses a disposable index, checks that a second writer cannot start, tests the local agent connection and reads the warranty page from the sample PDF.

```sh
CGO_ENABLED=0 go test ./...
go test -race ./...
go vet ./...
python3 scripts/test_vector_schema.py
python3 scripts/check-licenses.py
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
