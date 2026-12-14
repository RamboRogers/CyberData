# Remote MCP and headless administration

Run CyberData next to the files on your NAS. An administrator can manage the index in a browser. Agents need only a [Streamable HTTP](https://modelcontextprotocol.io/specification/latest/basic/transports) URL and their own bearer key. They do not need a mounted share or a copy of CyberData.

| Use case | Connection |
| --- | --- |
| Headless NAS with no existing certificates | [Automatic HTTPS](#headless-quickstart) for administration and MCP |
| Existing PKI or NAS certificates | [Custom HTTPS](#serve-https-directly) |
| WireGuard or another end-to-end encrypted VPN | [Optional HTTP for MCP](#http-over-a-vpn) and HTTPS for administration |
| One workstation or an existing HTTPS proxy | [Loopback MCP](#start-with-an-ssh-tunnel) through SSH or a same-host proxy |

## Headless quickstart

Use the 2.2.4 standalone binary or build this checkout with `CGO_ENABLED=0 go build -trimpath -o cyberdata ./cmd/cyberdata`. Run under an unprivileged service account with a persistent home. Keep the index on local storage. Keep the state directory, configuration and secrets outside watched folders.

### 1. Start the server

On the NAS, in the directory containing `cyberdata`, replace `192.168.1.20` with the NAS interface IP. Restrict TCP port **8768** to trusted administrators and **8767** to intended agent clients. The following commands preserve an existing key.

```sh
umask 077
mkdir -p "$HOME/.config/cyberdata"
keyfile="$HOME/.config/cyberdata/admin.key"
test -e "$keyfile" || ./cyberdata keygen > "$keyfile"
CYBERDATA_ADMIN_KEY="$(cat "$keyfile")" ./cyberdata serve --headless 192.168.1.20
```

Keep this process running. For unattended startup, supply the same command, account, state directory and environment through your service manager. Use a trusted password manager to transfer the value of `admin.key` to the administrator. Never give it to an agent.

| Endpoint in this example | Credential |
| --- | --- |
| `https://192.168.1.20:8768/` | Administrator key |
| `https://192.168.1.20:8767/mcp` | A separate read-only key for each agent |

The service prints the public CA path and SHA-256 fingerprint at startup. The first launch creates the CA. An empty managed key list denies all MCP requests. Local stdio continues working. Remote administration disables the unauthenticated loopback dashboard on port 8766 by default.

### 2. Verify the server before entering a key

On the administrator's workstation, use an SSH connection whose host key you have verified. Replace `user` with the service account and use the actual CA path from the startup log if you changed the state directory.

```sh
umask 077
mkdir -p "$HOME/.config/cyberdata"
ca="$HOME/.config/cyberdata/CyberData-CA.pem"
scp user@192.168.1.20:.local/state/cyberdata/tls/ca.pem "$ca"
openssl x509 -in "$ca" -noout -fingerprint -sha256 | cut -d= -f2 | tr -d ':'
```

Compare this [certificate fingerprint](https://docs.openssl.org/3.6/man1/openssl-x509/#options) with the startup fingerprint obtained independently from the NAS console or trusted service logs. If they differ, stop and verify the host and state directory. **Only distribute the public `ca.pem`. Keep `ca.key` on the server.**

Trust the verified CA for this browser or profile where possible. A system-wide CA affects other services, too. Open `https://192.168.1.20:8768/` with the same address used at startup. Resolve any certificate warning before signing in. Once connected, **Remote access** offers the public CA download and fingerprint for additional clients.

### 3. Share a folder

1. Sign in with the **Administrator key**. Under **Folders**, add a directory on the NAS. Set exclusions before sharing. For a first test, start with a folder containing only a sample document.
2. Open **Remote access → New key**. Give it a recognizable name, select the folders this agent may read and save. Copy the generated key into the agent's secret manager. CyberData shows it once.
3. [Connect the agent](#connect-an-agent) and verify its visible folders. A new folder stays private until a key includes its ID. Removing an ID blocks subsequent requests for that folder.

Remote administrators can browse server folders, control indexing, manage schedules and configure models. Trust them with all files accessible to the service account. Installing an agent into the server user's home and revealing files in Finder are local desktop actions. Sign out when finished. Sessions expire after eight hours or on service restart.

**Protect the state directory.** Automatic TLS uses one private CA per index under `state_dir/tls/`. Each listener gets a fresh 90-day certificate at startup and renews it on a TLS handshake in its final 30 days. Keep the CA pair across restarts and plan to replace the CA and redistribute trust before its ten-year expiry. On Windows the private key uses the service account's DPAPI protection.

## Connect an agent

Use the **MCP** URL and an agent key. Keep keys out of chat, URLs, command arguments, YAML and version control. For example, after saving the key to a private file on the workstation, start the agent from a shell with this variable set.

```sh
export CYBERDATA_MCP_KEY="$(cat "$HOME/.config/cyberdata/mcp.key")"
```

For [Hermes Agent](https://hermes-agent.nousresearch.com/docs/user-guide/features/mcp), merge the following into the active profile's `config.yaml`. Replace the CA path with the absolute path to the verified public certificate **on the agent machine**. Omit `ssl_verify` if the client already trusts the issuer or if connecting over an SSH tunnel or VPN using HTTP.

```yaml
mcp_servers:
  cyberdata_nas:
    url: https://192.168.1.20:8767/mcp
    ssl_verify: /absolute/path/CyberData-CA.pem
    headers:
      Authorization: "Bearer ${CYBERDATA_MCP_KEY}"
```

Run `hermes mcp test cyberdata_nas`. A search key should discover five tools.

For [Codex](https://developers.openai.com/codex/mcp/), make sure the issuer is trusted by the client and add the following to `~/.codex/config.toml`.

```toml
[mcp_servers.cyberdata_nas]
url = "https://192.168.1.20:8767/mcp"
bearer_token_env_var = "CYBERDATA_MCP_KEY"
```

Other native MCP clients must support Streamable HTTP and send `Authorization: Bearer <key>` on every request. These are pre-shared keys. No OAuth sign-in is involved.

In a fresh session, call `get_index_status` to check the visible folders and `search_files` in keyword mode for a known file. Verify that a private folder is absent. The other tools are `inspect_file`, `find_in_file` and `read_file`. [Media indexing](MEDIA.md) explains video and photo metadata.

**Anyone holding an agent key can read permitted documents through repeated requests.** Results may include full paths. Model permissions and filenames-only indexing do not block explicit reads. Use folder exclusions or a narrower key scope to withhold files.

## Configure listeners in YAML

For custom ports, TLS names, VPN mode or static keys, replace `--headless` with `--config`. Merge the desired sections into `~/.config/cyberdata/cyberdata.yaml`. The equivalent of the quickstart is below.

```yaml
remote_admin:
  enabled: true
  listen: 192.168.1.20:8768
  tls_mode: auto
  auth_token_env: CYBERDATA_ADMIN_KEY
http_mcp:
  enabled: true
  listen: 192.168.1.20:8767
  tls_mode: auto
  managed_keys: true
```

```sh
CYBERDATA_ADMIN_KEY="$(cat "$HOME/.config/cyberdata/admin.key")" \
  ./cyberdata serve --config "$HOME/.config/cyberdata/cyberdata.yaml"
```

Enable either listener independently. Set `server_name: nas.example.net` under each automatic listener if clients use that DNS name for this IP. Use a bare hostname without a URL scheme, path or port. Keep top-level `listen` and `--listen` on loopback. Only set `remote_admin.keep_local_dashboard: true` on a trusted single-user machine where you also need local dashboard access without a login.

Restart the daemon after changing listener settings, static keys or environment variables. Only a fresh index imports folder definitions, exclusions and models from YAML. Manage those settings from the dashboard thereafter.

### Serve HTTPS directly

For existing certificates, replace the `http_mcp` section with this example. Use the same `tls_mode`, `server_name` and certificate fields under `remote_admin` to use your certificate for the dashboard too. Retain the administrator key setting and the distinct admin port.

```yaml
http_mcp:
  enabled: true
  listen: 192.168.1.20:8767
  tls_mode: custom
  server_name: nas.example.net
  tls_cert_file: /etc/cyberdata/fullchain.pem
  tls_key_file: /etc/cyberdata/privkey.pem
  managed_keys: true
```

Connect to `https://nas.example.net:8767/mcp`. The DNS name must resolve to the NAS and match the certificate. Ensure the service account can read the PEM pair and restart after renewal. With both PEM paths present, omitting `tls_mode` also selects custom TLS. HTTPS requires TLS 1.2 or newer.

### HTTP over a VPN

Use this only when an encrypted tunnel protects the **entire** path to the NAS. Replace the MCP section with the following, using the address assigned to the NAS by the VPN. Administration still requires HTTPS.

```yaml
http_mcp:
  enabled: true
  listen: 100.90.80.70:8767
  tls_mode: vpn_http
  managed_keys: true
```

The URL is `http://100.90.80.70:8767/mcp`. This mode requires a specific private IPv4, private IPv6 or `100.64.0.0/10` address. Hostnames, wildcard binds and `server_name` are rejected. Restrict the port to authorized VPN peers with your firewall. **CyberData cannot verify the tunnel.** HTTP exposes the [bearer key](https://www.rfc-editor.org/rfc/rfc6750.html#section-5), queries and results on any unencrypted hop. Use HTTPS if the VPN ends at a router and traffic continues across a LAN.

### Start with an SSH tunnel

For a same-host SSH tunnel or proxy, use this MCP listener. The default MCP mode without certificate settings is loopback HTTP.

```yaml
http_mcp:
  enabled: true
  listen: 127.0.0.1:8767
  tls_mode: loopback
  managed_keys: true
```

On the workstation, replace `user@nas` with your SSH destination and keep the tunnel open.

```sh
ssh -N -o ExitOnForwardFailure=yes -L 127.0.0.1:8767:127.0.0.1:8767 user@nas
```

Use `http://127.0.0.1:8767/mcp` with a bearer key. For a setup without a remote admin listener, you can administer the local dashboard through a separate private SSH tunnel. Run `ssh -N -o ExitOnForwardFailure=yes -L 127.0.0.1:18766:127.0.0.1:8766 user@nas`, then open [the forwarded dashboard](http://127.0.0.1:18766/). Anyone able to connect to that tunnel can administer the server.

### Use an existing HTTPS proxy

Forward only `/mcp` to `http://127.0.0.1:8767/mcp` on the same host. Set upstream `Host` to `127.0.0.1:8767` for the SDK's loopback checks. Preserve `Authorization`, MCP headers and any `Origin` header. Disable caching and avoid logging credentials or request bodies. Give clients the proxy's HTTPS URL. Never expose the local dashboard through a proxy.

## Separate keys and rotation

- **Managed keys** — In **Remote access**, choose **Edit folders**, **Rotate** or **Revoke**. Changes apply to subsequent requests immediately. Rotation replaces the old value. For a staged switch, create another key, switch the client and revoke the old key. CyberData stores SHA-256 digests and access settings in `state_dir/mcp-keys.json`. Restoring an older backup can restore old access.
- **Administrator key** — Generate a fresh value with `cyberdata keygen`, update its protected source and restart the daemon. Keep it separate from all MCP and model credentials. The `CYBERDATA_MODEL_` prefix is reserved for model keys.
- **YAML keys** — The dashboard lists these as read-only configuration. Change their values or folder IDs in the service environment and YAML, then restart. Set `http_mcp.enabled: false` in a YAML deployment and restart to close the MCP port. Disabling `managed_keys` leaves saved keys on disk.

For one static key, use `auth_token_env: CYBERDATA_MCP_KEY` and `allowed_roots: [invoices]` under `http_mcp`. For multiple static keys, use `clients` as shown below. Use actual folder IDs from the dashboard and distinct secret variables set on the NAS. You can also enable `managed_keys` alongside these entries.

```yaml
http_mcp:
  enabled: true
  listen: 192.168.1.20:8767
  tls_mode: auto
  clients:
    - auth_token_env: CYBERDATA_MCP_LAPTOP
      allowed_roots: [invoices, manuals]
    - auth_token_env: CYBERDATA_MCP_ASSISTANT
      allowed_roots: [manuals]
```

## Upgrading and troubleshooting

- **From 0.2.3** — Move HTTP clients and proxies from the local dashboard's old `/mcp` route to the dedicated MCP listener. Existing stdio commands stay the same.
- **Startup refused** — Use `cyberdata keygen` for each key. Each static key needs a nonempty folder list and 32–1024 bearer characters. Inline `auth_token` remains supported for migration. Supply just one source per credential. Check missing variables, duplicate keys, occupied ports, TLS file permissions and the selected interface.
- **Operator access** — Leave `operator_token` and `operator_token_env` unset for read-only installations. An operator key uses `http_mcp.allowed_roots` and adds service-wide model inspection, tests and activation. It cannot sign in to the dashboard.
- **Certificate error** — Check the hostname, issuer, clock and CA fingerprint. If the saved pair is damaged, restore both CA files from a trusted backup. Keep certificate verification enabled.
- **MCP errors** — For 401, check the bearer key. For 403, check the upstream Host and use a native client without browser Origin headers. For 404, verify the port and exact `/mcp` path. A 405 on GET is expected because MCP uses stateless POST requests.

Run `python3 scripts/test-remote.py ./cyberdata` from a source checkout to check a standalone binary against a disposable index, including HTTPS trust, administrator login, key permissions and persistence across restart.
