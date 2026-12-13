# Ask Hermes about your roof warranty

[Watch the 60-second CyberData film](media/cyberdata-overview.mp4) · [Open the sample PDF](demo/Roof%20Replacement%202024.pdf) · [Try it yourself](../README.md#try-it-with-one-folder)

By **Matthew Rogers** · [@matthewrogers on X](https://x.com/matthewrogers) · [RamboRogers on GitHub](https://github.com/RamboRogers)

The film uses a synthetic household, a fictional contractor and a reserved example phone number. The reply is illustrated using results from a real Hermes Agent session with a scripted model. English subtitles are included.

## Transcript

**00:00 · You ask Hermes**

“What did I pay for my roof replacement, and who do I call for warranty service? Is it still covered?”

**00:06 · Hermes searches CyberData**

A search for “roof replacement” returns `Roof Replacement 2024.pdf` in Home documents → Repairs. The result shows that the preview covered pages 1–3 of 4.

**00:11 · Paid in full**

The [paid invoice on page 1](demo/Roof%20Replacement%202024.pdf#page=1) names Cedar Row Roofing. It records a payment of $18,750 on May 15, 2024 for invoice RR-2418. The balance due is $0.

**00:15 · Beyond the preview**

Hermes looks for “Warranty desk” inside the original PDF. It finds a match on [page 4](demo/Roof%20Replacement%202024.pdf#page=4) and reads the workmanship warranty.

**00:20 · Hermes replies**

> You paid $18,750 to Cedar Row Roofing. Your 10-year workmanship warranty is still valid through May 14, 2034.
>
> Call **(813) 555-0142**. Give them invoice **RR-2418**.

![Illustrated Hermes answer beside the source document with the phone number, invoice reference and expiration date.](media/hermes-answer.png)

The warranty term is active as of the December 2026 demo. The sample covers installation defects. It excludes storm damage, ordinary wear and work by other contractors.

**00:30 · Give Hermes access**

AI Connect installs the search skill and configures the local Model Context Protocol connection for the selected Hermes profile.

**00:34 · Test the connection**

The local relay reaches the index. CyberData also supports Codex, Claude Code and Claude Desktop. See [what each client installs](../README.md#built-in-agent-deployment).

**00:38 · Choose what it can find**

The homeowner includes repair records and excludes the Personal and Taxes subfolders from search and reads.

**00:43 · Run models on your Mac**

Connect oMLX or mlx-serve for local summaries and semantic search. The displayed profiles use simulated model responses.

**00:48 · Keep the whole workflow local**

Choose local models for indexing and for the agent. A cloud agent can send retrieved excerpts to its provider.

**00:55 · CyberData**

Ask your files a question. Built by Matthew Rogers · X @matthewrogers · GitHub RamboRogers.

## How the demo was verified

CyberData indexed ten synthetic files with a separate database, a private local socket and a disposable home directory. All screenshots come from that environment. AI Connect installed the Hermes integration in a temporary profile and the connection test reached the index.

In an isolated run, the installed Hermes Agent called CyberData through MCP. A scripted local model chose the tool sequence and constructed the answer from the returned text. The model checked the dates against the demo date. The table records what the tools returned.

| Tool | Input | Result |
| --- | --- | --- |
| `search_files` | `roof replacement` | First result was `Repairs/Roof Replacement 2024.pdf` |
| `inspect_file` | File ID from the result | Revision 1, pages 1–3 of 4 in the preview |
| `find_in_file` | `Warranty desk`, same file and revision | Page 4, outside the preview |
| `read_file` | Page 1, count 1 | Contractor, invoice reference, paid amount, payment date and zero balance |
| `read_file` | Page 4, count 1 | Warranty desk, phone number, coverage dates and exclusions |

Local test servers supplied synthetic summaries and embeddings. The connection indicators, timing and similarity scores in the screenshots reflect the demo fixtures. No benchmark of oMLX or mlx-serve is implied.

[Back to CyberData](../README.md)
