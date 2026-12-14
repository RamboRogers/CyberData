# The CyberData Whitepaper

## Index to Locate, Read to Verify: Bounded File-First Retrieval for Local AI Agents

| | |
| :--- | :--- |
| **Author** | Matthew Rogers ([@matthewrogers](https://x.com/matthewrogers) · [GitHub: RamboRogers](https://github.com/RamboRogers)) |
| **Published** | December 2026 |
| **Project** | [CyberData](https://github.com/RamboRogers/CyberData) |
| **License** | Apache License, Version 2.0 |

---

> **CyberData replaces brute-force document chunking with bounded, file-first indexing and live on-demand reading—unlocking massive local datasets for AI agents in a fraction of the time, with higher citation accuracy.**

---

## Executive Summary

Most AI document-search systems rely on a brute-force Retrieval-Augmented Generation (RAG) assumption: before an AI agent can answer a single question, every file must be opened, parsed in full, sliced into hundreds of overlapping text chunks, embedded into vectors, and loaded into a dedicated vector database. On real-world document collections, this creates a heavy front-end processing tax—slow ingestion, massive storage bloat, broken context across chunk boundaries, and stale answers whenever source files change.

**CyberData** introduces a different retrieval model built specifically for tool-using AI agents: **Index to Locate, Read to Verify**.

CyberData performs bounded front-end indexing to build a compact map of *what each file is*. Each embedding index stores **at most two vectors per file** in a single local SQLite database. When a user asks a question, CyberData locates candidate documents through explainable hybrid search. The agent can then search and read the *live original file* on demand, pinned to its exact revision.

The aim is to reduce indexing time and improve citation accuracy by giving the agent direct access to the evidence. The [verification walkthrough](#5-verification-walkthrough-finding-a-detail-beyond-the-preview) shows how this works for a warranty clause on a page that was never indexed.

---

## Key Talking Points

* **Bounded Upfront Work** — CyberData caps the work spent previewing each file. The defaults are an 8 MiB read budget per attempt (32 MiB for selected JPEG previews), an estimated 2,048 text tokens and three opening PDF pages. A 4,000-page PDF has the same preview budget as a four-page PDF.
* **Two Vector Fields Per Embedding Index** — CyberData stores filename and summary vectors alongside SQLite FTS5 lexical search. Each selected embedding fallback maintains its own index in the same local database.
* **Live Source Verification** — Once CyberData locates a document, the agent can run literal searches (`find_in_file`) and targeted reads (`read_file`) in native units such as pages, rows, slides, blocks or lines.
* **Revision-Pinned Citations:** Every agent read is bound to a `file_id` and live `file_revision`. If a file changes on disk before the agent quotes it, CyberData detects the revision mismatch and requires re-inspection—preventing answers built on stale cached excerpts.
* **Local-First, Private, and Read-Only by Design:** CyberData ships as a single CGO-free Go executable for macOS, Linux, and Windows. Users explicitly approve folders, exclude sensitive subfolders, control which models (including fully local models) receive content, and grant AI agents strictly read-only MCP access over an owner-restricted local transport.

---

## 1. The Problem: The Brute-Force RAG Tax

Conventional RAG pipelines were designed for stateless chatbots that could only receive a fixed prompt window of pre-retrieved text snippets. To bridge that limitation, ingestion pipelines pushed almost all computational cost to the front end:

1. **Unbounded ingestion overhead:** Every file in a repository or home directory is fully parsed, chunked, and embedded up front—even though the vast majority of archived files may never be queried.
2. **Vector explosion and chunk noise:** A single 200-page report can generate hundreds of overlapping chunk vectors, bloating index storage and allowing one long document to crowd out other relevant files in top-$K$ search results.
3. **Broken context at chunk seams:** Arbitrary token windows routinely split financial tables, contract clauses, headers, and warranty exclusions in half, forcing models to guess at missing context.
4. **Staleness and opaque citations:** Once text is copied into a vector store, edits to the underlying file leave cached chunks out of sync until a re-indexing pass completes.

Modern AI agents—such as Hermes Agent, Claude Code, Claude Desktop, and Codex—are no longer passive text receivers. They can inspect metadata, issue targeted searches inside a file, and read exact passages through the Model Context Protocol (MCP). CyberData’s architecture is designed from the ground up for how agents actually work.

---

## 2. The CyberData Paradigm: Index to Locate, Read to Verify

CyberData decouples **document discovery** from **evidence extraction** into two distinct phases:

```text
PHASE 1: BOUNDED FRONT-END INDEXING (Local SQLite)
┌─────────────────────────────────────────────────────────────────────────┐
│ Approved Folders                                                        │
│   └─► 1. Metadata & Filename Inventory (instant local search)           │
│   └─► 2. Folder-Level Curation (choose files for AI summaries)          │
│   └─► 3. Preview defaults (8 MiB, 32 MiB for JPEGs, 3 PDF pages)       │
│   └─► 4. Two vector fields per embedding index + SQLite FTS5            │
└───────────────────────────────────┬─────────────────────────────────────┘
                                    │
                                    ▼
PHASE 2: AGENTIC LIVE DRILL-DOWN (Exact, Revision-Pinned, Read-Only MCP)
┌─────────────────────────────────────────────────────────────────────────┐
│ AI Agent Query                                                          │
│   └─► search_files  ──► One ranked card per file + preview coverage     │
│   └─► inspect_file  ──► Check file_revision, coverage & native units    │
│   └─► find_in_file  ──► Bounded literal search in the source            │
│   └─► read_file     ──► Read minimal native range (pages/rows/slides)   │
│                                   │                                     │
│                                   ▼                                     │
│                  Verified Answer + Direct Source Citations              │
└─────────────────────────────────────────────────────────────────────────┘
```

In Phase 1, CyberData invests only the minimum compute required to make a file reliably discoverable. In Phase 2, once an agent identifies a candidate file, CyberData opens the authorized original directly on disk and serves exact, verifiable passages—whether the needed detail appears on page 1 or page 400.

---

## 3. Inside the Four-Stage Algorithm

### 3.1 Stage 1: Triage Before Parsing (Folder-Level Curation)

Inventorying a file in CyberData never automatically triggers heavy parsing or model inference. First, CyberData walks approved folders, enforces subfolder exclusions before entering denied subtrees, and publishes filenames and filesystem metadata immediately so filename search works right away.

An optional folder-level curation pass groups files by relative top-level folder and file family. It considers up to 24 groups per pass, sending up to 10 groups per request. The model sees group labels, counts and representative filenames. The file bodies and absolute host paths stay out of these requests. The curator recommends one of three strategies for each group.

* **`names_only`** — The filenames are descriptive enough to skip additional AI summaries.
* **`extract_titles`** — Local titles, headings or sheet names can help locate the file without a model-generated summary.
* **`label_selected`** — A bounded representative subset benefits from content summarization to make opaque filenames (such as `IMG_4821.jpg` or `scan_004.pdf`) semantically discoverable.

A curator recommendation can guide extra labeling. Local preview extraction can still run. The operator’s **Filenames only** override stops automatic file reads and model requests for that folder.

### 3.2 Stage 2: Bounded Sampling

When a file is selected for content preview, CyberData executes extraction inside a disposable, deadline-bounded helper process using a metered seekable reader that enforces strict per-file resource ceilings across all reads and random seeks:

* **Source read budget** — By default, each preview attempt may read up to **8 MiB** in aggregate. Selected JPEGs have a separate **32 MiB** allowance that includes the initial metadata read.
* **Text budget** — The default target is **2,048 estimated tokens** across the extracted preview.
* **PDF Preview Ceiling:** Maximum **3 opening pages** by default, rendered via embedded PDFium compiled to WebAssembly (`wazero`) with no host filesystem path access, no network access, and a 256 MiB linear memory ceiling. CyberData uses the embedded text layer whenever present and can send downscaled page images (≤ 1,280 px long edge, ≤ 2 MiB JPEG) to an authorized vision-language model (VLM) for sparse or scanned pages. A rejected image can be resubmitted once with adjusted dimensions. An authorized fallback may retry the document.
* **Structured Office formats** — Bounded ZIP/XML readers extract opening blocks from DOCX, sheet names and up to 16 rows with 32 nonempty cells each from the first XLSX sheet, and opening slides from PPTX. CyberData does not evaluate formulas or execute macros.

If a file exceeds the available budget, the agent can still find it by filename. The index reports preview coverage so the agent knows when it needs another source read.

### 3.3 Stage 3: Dual-Field Exact Hybrid Search

CyberData stores up to two independent, L2-normalized `float32` vectors per file **per embedding generation** in local SQLite. Each fallback model builds a separate generation so that query and document vectors always come from the same model.

1. **Filename Vector:** Derived strictly from the file’s basename and up to four trailing relative parent folder segments (never opening the file or exposing absolute host paths).
2. **Summary Vector:** Derived strictly from the bounded `content_summary` produced from the opening preview.

Separating these two fields provides two major engineering advantages:
* **Independent invalidation** — Refreshing a summary preserves the filename vector. Renames advance the file revision and invalidate stale derived data.
* **Explainable retrieval:** At query time, CyberData computes **exact cosine similarity** in Go over authorized candidate vectors (avoiding approximate-nearest-neighbor recall drift) and fuses semantic ranks with **SQLite FTS5 lexical search and exact-filename boosts** via vector-first Reciprocal Rank Fusion (RRF).

Each matching file is returned once—never duplicated across dozens of fragmented chunk hits—complete with explicit match provenance (`semantic_summary`, `semantic_filename`, `exact_filename`, `keyword`) and transparent preview coverage metadata (for example, *pages 1–3 of 4*).

### 3.4 Stage 4: Revision-Pinned Live Precision Drill-Down

When an AI agent needs to verify a fact, inspect a clause, or pull figures from deep inside a document, it uses CyberData’s read-only MCP workflow:

1. **`search_files`** locates the candidate document using hybrid, keyword, or semantic search.
2. **`inspect_file`** reveals the file’s current `file_revision`, preview coverage, and supported native read selectors (`pages`, `rows` + `sheet`, `slides`, `blocks`, or `lines`).
3. **`find_in_file`** performs bounded literal search and returns native locators. For PDFs, it searches up to the first 150 pages, including retained transcripts of indexed scans. An agent can request a known later page with `read_file` within the reader’s limits.
4. **`read_file`** fetches only the smallest relevant native range needed to verify the answer, pinned to the file’s `file_id` and `file_revision`.

If the source document is modified on disk between search and read, the revision check catches the change immediately and instructs the agent to re-inspect before citing.

---

## 4. How Source Verification Can Improve Citation Accuracy

The table compares a common chunk-based design with CyberData’s retrieval workflow. It explains the design tradeoffs. Actual indexing time and citation accuracy depend on the collection, model and task.

| Dimension | Traditional Brute-Force RAG | CyberData (*Index to Locate, Read to Verify*) |
| :--- | :--- | :--- |
| **Front-End Processing** | Parses, chunks, and embeds each page up front | Defaults to 8 MiB per preview attempt (32 MiB for selected JPEGs), ~2,048 text tokens and 3 opening PDF pages |
| **Vector Footprint** | Hundreds to thousands of overlapping chunk vectors per file | **Maximum 2 vectors per file per embedding generation** (filename + summary) in local SQLite |
| **Vector Math & Ranking** | Approximate nearest neighbor (ANN) over noisy chunk pools | **Exact cosine similarity** + SQLite FTS5 fused via vector-first RRF |
| **Buried Details** | Relies on a buried detail surviving arbitrary chunk splits and top-$K$ cutoffs | Locates the document once, then runs exact live `find_in_file` within supported source ranges |
| **Context Integrity** | Fixed token windows split tables, headers, and legal clauses mid-thought | Reads intact native document units (pages, sheets/rows, slides, blocks, lines) |
| **Data Freshness** | Serves stale cached chunks until background re-ingestion catches up | **Revision-pinned live reads** detect file edits before quoting |
| **Infrastructure** | External vector DB, chunking orchestration, heavy RAM/GPU ingest | **One CGO-free Go binary + one local SQLite file** |

A short preview can miss the only mention of a search term. Once the agent locates a likely file, a revision-pinned read lets it check the statement in context and cite the original page.

---

## 5. Verification Walkthrough: Finding a Detail Beyond the Preview

In the [reproducible demo](docs/overview.md#how-the-demo-was-verified), Hermes Agent used real local MCP calls with scripted model responses and a [fictional household invoice](docs/demo/Roof%20Replacement%202024.pdf). The example demonstrates the retrieval steps. It does not measure comparative speed or accuracy.

> **User Question:** *"What did I pay for my roof replacement, and who do I call for warranty service? Is it still covered?"*

Notably, the warranty phone number and coverage terms live on **page 4**—the exact page CyberData **did not** include in its 3-page upfront preview.

| Step | MCP tool call (illustrative arguments) | What happens |
| :--- | :--- | :--- |
| **1. Locate** | `search_files("roof replacement")` | Returns `Repairs/Roof Replacement 2024.pdf` as the top hit, transparently reporting preview coverage of **pages 1–3 of 4**. |
| **2. Inspect** | `inspect_file(file_id)` | Confirms `file_revision: 1`, pages 1–3 indexed in preview, and `pages` selector support. |
| **3. Locate Inside Source** | `find_in_file(file_id, file_revision, query="Warranty desk")` | Searches the live original PDF beyond the preview and returns an exact match on **page 4**. |
| **4. Verify & Cite** | `read_file(file_id, file_revision, kind="pages", start=1, count=1)` & `read_file(file_id, file_revision, kind="pages", start=4, count=1)` | Reads the paid invoice on page 1 ($18,750 paid May 15, 2024; invoice `RR-2418`; $0 balance) and the workmanship warranty on page 4 (active through May 14, 2034; phone `(813) 555-0142`). |

The agent never guessed from a truncated preview and never needed page 4 to be pre-chunked or embedded. It used the lightweight index to find the document, then verified every figure directly from the source pages.

---

## 6. Security, Privacy, and Local-First Engineering

Unlocking private datasets for AI agents requires strict guardrails alongside fast retrieval. CyberData enforces defense-in-depth across every layer of the stack:

* **Explicit Scope & Fail-Closed Exclusions:** CyberData begins with an empty index. Operators add only approved folders and can exclude sensitive subfolders (such as `Personal` or `Taxes`). A single shared policy layer enforces exclusions across directory walks, filesystem watches, extraction jobs, model dispatch, search, and source reads.
* **Granular Model Permissions:** Embedding and summarization models are configured independently with per-folder permission grants (`names_metadata` vs. `selected_content`) and ordered fallbacks. For a fully local workflow, use local indexing models and a local agent model. Each selected embedding provider can receive permitted indexing inputs even while the primary is healthy.
* **Read-Only Agent Surface:** Standard MCP tools can search and read authorized documents, but cannot modify source files, traverse arbitrary paths, or execute shell commands. Local MCP relays communicate over an owner-only Unix socket on macOS/Linux or a user-restricted named pipe on Windows.
* **Zero External Runtime Dependencies:** The entire service—filesystem watcher, SQLite WAL/FTS5 store, exact vector scorer, sandboxed WASM PDFium engine, embedded web dashboard, and MCP relay—ships in a single CGO-free Go binary for macOS, Linux, and Windows.

---

## 7. Conclusion

Scaling AI agents over large, messy, real-world document collections does not require turning every laptop into a vector-database cluster. The bottleneck was never storage or GPU throughput—it was the assumption that every byte of every file must be chunked and embedded before an agent is allowed to think.

CyberData’s **Index to Locate, Read to Verify** architecture proves that bounded front-end indexing paired with revision-pinned live retrieval gives teams the best of both worlds: rapid onboarding of large local datasets on everyday machines, dramatically smaller indexes, strict privacy control, and verifiable, page-accurate answers grounded in the original source.

---

## Availability & Attribution

* **Author:** Matthew Rogers — [@matthewrogers on X](https://x.com/matthewrogers) · [RamboRogers on GitHub](https://github.com/RamboRogers)
* **Source & Releases:** [https://github.com/RamboRogers/CyberData](https://github.com/RamboRogers/CyberData)
* **Platforms:** macOS (Apple silicon signed/notarized app & standalone CLI), Linux (x64, ARM64), and Windows (x64, ARM64)
* **License:** Open source under the [Apache License, Version 2.0](LICENSE)

*Copyright © 2026 Matthew Rogers. All rights reserved under the Apache License, Version 2.0.*
