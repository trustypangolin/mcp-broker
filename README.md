# mcp-broker

One MCP endpoint for every agent on the host. mcp-broker sits between agents (Claude Desktop,
Claude Code, VS Code, WSL, wslc containers) and your local MCP servers, exposes a handful of
meta-tools, lazy-loads downstream servers on demand, and decides per agent which servers and
tools are visible and which calls need approval. A Windows tray app hosts the broker and its
settings.

- Permissions, agents and roles: [docs/PERMISSIONS.md](docs/PERMISSIONS.md)
- Original design brief, and where the build departs from it: [docs/SPEC.md](docs/SPEC.md)

Status: stable on a single machine since v1.0.0. Sharing one broker across an office
network works, but read [Known limits](#known-limits) first. Website:
https://mcpbroker.aimodel.au. License: Business Source License 1.1, free for use on a single
machine (see [License](#license)).

## Quick start (Windows)

1. Put `mcp-broker.exe` and `mcp-broker-tray.exe` in a folder that will not move, such as
   `C:\Tools\mcp-broker`.
2. Run `mcp-broker-tray.exe`. On first run it creates `%APPDATA%\mcp-broker\broker.yaml`
   with the default agents and roles and no connectors, and listens on `127.0.0.1:8765`.
3. Click the tray icon to open the dashboard (signed in automatically):
   - **Connectors**: add your MCP servers (command and arguments, or a URL). Secrets go in
     an env file, not in `broker.yaml`.
   - **Agents**: create a token for each client with *Save it for the local shim* ticked.
     The agent's card shows the command to put in the client config.
4. Point each client at the shim instead of at the servers themselves:
   - Claude Code: `claude mcp add -s user broker -- C:\Tools\mcp-broker\mcp-broker.exe connect --agent claude-code`
   - Claude Desktop (`%APPDATA%\Claude\claude_desktop_config.json`; the Microsoft Store
     build reads `%LOCALAPPDATA%\Packages\Claude_*\LocalCache\Roaming\Claude\` instead):
     `"broker": {"command": "C:\\Tools\\mcp-broker\\mcp-broker.exe", "args": ["connect", "--agent", "claude-desktop"]}`
   - VS Code (`mcp.json`):
     `"broker": {"type": "stdio", "command": "C:\\Tools\\mcp-broker\\mcp-broker.exe", "args": ["connect", "--agent", "vscode"]}`

   Remove the servers you moved behind the broker from the client's own config, or their
   tools appear twice.

### What an agent sees

An agent starts with only the broker's own tools, and only those its role lets it use:

- the connector tools if it can see any connector;
- `list_profiles` and `profile` if it can use any profile;
- `approval_status` if its approvals can be answered outside its client.

When a reload changes this, connected clients are told (`tools/list_changed`) and refresh.

To use a connector, an agent calls:

1. `list_connectors`, which lists connectors under their groups (each group with its
   description), each with its description and aliases (see
   [Helping agents pick the right connector](#helping-agents-pick-the-right-connector));
2. `load_connector`, which by default returns one line per tool: name, first sentence,
   required argument names, class, and whether it needs approval;
3. `describe_tool` for the tool it wants, to get that tool's full description and input
   schema;
4. `call_tool`. If a connector rejects the arguments as not matching its schema, the
   broker adds a hint to call `describe_tool`.

A 120-tool server costs a few thousand tokens to list this way, instead of about 20K with
every schema. `load_connector` with `detail: "full"` still returns everything at once.

Approvals pop up as a notification from the tray (click it to approve or deny). Claude Code
and Claude Desktop can also ask in the app. Pending approvals are on the dashboard's
Approvals page, which also works from a phone once LAN access is on. Each one counts down
to its expiry, the browser tab's title shows how many are waiting, and **Alert me in this
browser** adds a system notification that stays until you dismiss it.

**Timing and reminders** on the Approvals page sets, with a timeline of what happens:

| Setting (`approvals:`) | Default | What it does |
|---|---|---|
| `timeout` | 120s | How long an approval waits for you; then the call is denied |
| `wait` | 25s | How long one agent call holds on for your answer before it returns `pending_approval`. Keep it under the agent app's own tool-call timeout |
| `check_every` | 15s | How long agents are told to pause between checks (`retry_after_seconds`, and `Retry-After` over HTTP), so they don't call again in a loop |
| `remind` | off | Shows the tray notification again this often while an approval waits |

A pending result tells the agent to call `approval_status` with `wait`, which returns as
soon as you answer. Changes apply at once, without a restart.

**Roles** on the dashboard shows each role's connectors as a tree under their groups: tick
connectors, or a whole group, on or off, and set Allow / Ask / Deny for each class of call
and each profile action. Saving keeps any selectors you wrote by hand (such as
`!tag:mail`) and adds only the differences; a whole group becomes `group:<name>`, so
connectors added to it later follow. Agent cards show what each agent sees, by group.

From the tray menu: **Allow LAN and WSL access** (asks for administrator rights once to add
Private-network and WSL firewall rules, then listens on all interfaces), **Start with
Windows**, reload, restart and the log folders. Edits to `broker.yaml` in any editor apply
on save.

Already have servers set up in other clients? **Connectors → Import…** on the dashboard
takes client configs: upload or paste `.mcp.json`, `claude_desktop_config.json`,
`~/.claude.json` (including each project's servers), VS Code `mcp.json` or `settings.json`,
Codex `config.toml`, or Cursor, Gemini CLI and Windsurf configs. You can also tick **scan
this computer**. The preview sorts every server into one of four groups:

- **already here:** the same command and arguments or URL, with no env or header the
  broker's connector doesn't already have. These are left alone.
- **variant:** the same server with a different env value, header or option value (for
  example `--profile prod` next to an existing `--profile dev`). It's imported under a name
  taken from the difference (`aws-prod`) and put in the same group as the original.
- **new:** imported with suggested tags (so the default roles pick it up), group and name.
  A name that a different connector already has gets the project or client name added.
- **skipped:** SSE servers and the broker's own shim. Servers the client has disabled are
  listed but unticked.

Edit the name, tags, group or description of any row, then click **Import selected**.
Imports no longer write an "Imported from …" placeholder description: write what the
server is for, or leave it empty and agents see one made from the server's own info. Secret values stay
on the broker: the preview shows only their names, and they're written to
`secrets\<name>.env`.

`mcp-broker import` does the same from the command line. It shows what it would bring over (secrets go to `secrets\<name>.env`, never `broker.yaml`;
Windows location variables such as `${LOCALAPPDATA}` are written in as plain paths;
`npx mcp-remote` bridges become direct HTTP connectors). Use `--from PATH` to read any
other file with an `mcpServers` block. Add `--apply` to import, and
`--switch` to also point those clients at the broker (each original is kept as
`.bak-<time>`; for Claude Code it prints the `claude mcp` commands instead).

The dashboard's Connectors and Profiles pages fold: click a card or group heading to
collapse it (remembered per browser). **New group**, **Group…** on a card, and a group's
**Rename** and **Ungroup** write a `group:` line on each member in `broker.yaml`, and a
`group:` you type into the file shows up as a heading on the next reload. Groups don't
change which connectors an agent can use (use `tags` and roles for that), but
`list_connectors` lists connectors under them. Regrouping a running connector doesn't
restart it.

```yaml
connectors:
  cadcraft:
    group: ArtCraft MCPs
    command: C:\Program Files\CADCraft\cadcraft-cli.exe
    args: [mcp]
```

### Three ways to use the broker

| | How the agent connects | Needs on the agent's computer | Policy, approvals, audit |
|---|---|---|---|
| **1. MCP** | `broker` in the client's MCP config (above) | the stdio shim, or HTTP | yes |
| **2. HTTP API + skills** | the `mcp-broker-api` skill (and per-connector skills) calling `/api/v1` | `curl` (or PowerShell) and a token; a broker running here or reachable | yes |
| **3. Skills straight to each server** | per-connector skills with a bundled client | each server installed or reachable; Python 3.8+ or Windows PowerShell 5.1 | no: there's no broker |

2 is for clients where MCP isn't possible or isn't allowed (an enterprise Claude with
controlled MCP, a sandbox that only has `curl`, a script or CI job). The same token works
for MCP and the API at once, so 1 and 2 can be mixed. 3 is for locked-down computers where
the broker can't be installed: copy or email them the skill files.

#### 2. The HTTP API

The API at `/api/v1` offers the same meta-tools as plain HTTP + JSON, with the same agent
token. Policy, approvals, redaction and the audit log are identical (audit lines show the
client as `http-api (<User-Agent>)`). It can't change config, rules or tokens.

```bash
H="Authorization: Bearer $MCP_BROKER_TOKEN"
curl -s -H "$H" http://127.0.0.1:8765/api/v1/connectors
curl -s -H "$H" http://127.0.0.1:8765/api/v1/connectors/imap/tools
curl -s -H "$H" -d '{"arguments":{"query":"invoice"}}' \
  http://127.0.0.1:8765/api/v1/connectors/imap/tools/search_emails/call
```

Connectors start on the first call, so they don't need to be running. A call that needs
approval waits about 25 s, then returns **202** with an `approval_id`. Poll
`GET /api/v1/approvals/{id}?wait=60` until it's approved, then repeat the call with
`"approval_id"` in the body. `POST /api/v1/rpc/{meta_tool}` takes any meta-tool's MCP
arguments verbatim.

**The meta-skill.** `mcp-broker-api`
([skills/mcp-broker-api/SKILL.md](skills/mcp-broker-api/SKILL.md)) teaches an agent the
whole API: finding the broker and token, listing and calling tools, approvals, app
profiles, PowerShell. With it alone an agent can use every connector. To get it:
- **API skill…** on the dashboard's Agents page, in any agent layout and pointed at any
  broker address;
- `mcp-broker skill -o <project> -format cursor -base https://broker.corp:8765/api/v1`,
  which needs no running broker;
- `GET /api/v1/skill.md` from the running broker (no token needed).

Give an API-only agent its own entry under `agents:` and a token from
`mcp-broker token create <agent>`. A `match.process` written for a desktop client usually
won't match a script. To refuse an agent on MCP altogether, untick **MCP endpoint** under its
**Edit** (`mcp: false`). It keeps working on the API. Give it `tray` or `dashboard`
approvals, since elicitation needs MCP.

#### Per-connector skills, and 3: skills without a broker

**Agents → Skills…** (or `mcp-broker skill --agent NAME -o <project> -format F -target T`)
writes one skill per connector the agent can see. The broker starts each one to read its
tools. Options:

- **Agent type** (`-format`):
  - `claude` (`.claude/skills/`);
  - `claude-upload` (one zip per skill, for claude.ai and Claude Desktop);
  - `codex` (`.codex/skills/`);
  - `cursor` (`.cursor/rules/*.mdc`);
  - `windsurf` (`.windsurf/rules/`);
  - `copilot` (`.github/instructions/`);
  - `agents-md` (an `AGENTS.md` index);
  - `gemini` (a `GEMINI.md` index).

  Files an agent reads on every request (AGENTS.md, GEMINI.md, Copilot instructions) hold
  only a short index pointing at `mcp-broker/<skill>/SKILL.md`. Large tool tables move out
  of rule files into `TOOLS.md`.
- **Calls go to** (`-target`):
  - `broker` (case 2): calls go to the broker address you give, which can be a central
    one. Tick **For another computer** (`-portable`) to leave out this computer's token
    file path; the agent then reads `MCP_BROKER_TOKEN`.
  - `direct` (case 3): each skill carries a `server.json` (command and arguments, or URL)
    and `scripts/mcp_call.py` / `mcp_call.ps1`, a small MCP client with nothing to
    install. Secrets are never included. A secret-named `env` value, a header or an
    `env_file` entry becomes a `${VAR}` that the skill tells the user to set on that
    computer. A shared env file contributes only the names this connector references.
    Each run starts the server and stops it again; `--steps` runs several calls on one
    server for stateful work. The broker's policy and approvals don't apply. Tools that
    would need approval are marked, and the skill tells the agent to ask the user first.
    OAuth servers can't be reached this way.

Each skill's `SKILL.md` has a description that triggers on the connector's name,
description, aliases and tool names, says how to call it, and has a table of the tools the
agent's policy allows. `tools/<tool>.md` gives each tool's description, an example and its
input schema. A connector that won't start gets a skill from the tool list it last had,
without schemas. The zip's README says how to install it for the chosen agent type and how
each connector went. An agent can fetch its own skills with `POST /api/v1/skills` (same
options as query parameters). Regenerate after adding connectors or when tools change.

## Helping agents pick the right connector

An agent picks a connector from what `list_connectors` returns, so that has to match the
words you use. Several things help:

- **Descriptions.** Say what the connector reaches and what it's for ("Strapi CMS for the
  Parklands body corporate site"), not where it came from. A connector with no
  description, or the old "Imported from claude-code" placeholder, gets a **no description**
  flag on the dashboard and a `mcp-broker check` warning. Until you write one, agents see a
  description made from the server's own info (its `serverInfo` description or title, or
  the first sentence of its instructions) and its tool names, as last seen in
  `tools-cache.json`.
- **Aliases** are other names for what a connector reaches: an account number, a
  nickname, a site's name. They're shown to agents and have no effect on policy.
- **Group descriptions.** **Describe** on a connector group heading writes a description
  that `list_connectors` shows above the group's connectors: what they have in common and
  how to tell them apart.

```yaml
groups:
  AWS:
    description: One connector per AWS account; pick by account number or profile name.

connectors:
  aws-luton-shared:
    group: AWS
    description: AWS account 123456789012 (role Admin, region ap-southeast-2) as profile luton-shared (process)
    aliases: [123456789012, shared services]
```

`list_connectors` then returns:

```json
{"groups": [{"group": "AWS", "description": "One connector per AWS account; …",
             "connectors": [{"name": "aws-luton-shared", "description": "AWS account 123456789012 …",
                             "aliases": ["123456789012", "shared services"], "loaded": false}]}],
 "connectors": [ … the ungrouped ones … ]}
```

The **Tools** page is a tree per agent: group → connector → tool. Each tool shows what a
call does right now (**Allow**, **Ask** or **Deny**), the reason, and how often the agent
was asked about it. Tools that keep asking are listed at the top under **Asking you every
time**. Each tool and connector has an **Inherit / Allow / Ask / Deny** switch. The switch
writes a rule to the agent's role, so agents that share the role get the same rule:

```yaml
roles:
  owner:
    rules:
      - match: aws-shared-readonly/aws___run_script   # one tool: goes first
        action: allow
      - match: excel-live/*                                  # a whole connector: goes last
        action: approve
```

**Inherit** removes the rule. Global `policy.floors` still win, and the switch shows them
as locked. **Approve + always allow** on an approval card approves the call and writes the
same allow rule for that tool.

The tree also estimates **context cost** in tokens (JSON bytes divided by 4). Different
models tokenize differently, so the figures are rough. It shows:

- the **broker context**: the meta-tools and instructions the selected agent starts with;
- for each connector, what one `load_connector` adds for that agent (its default summary,
  with the `full` size next to it), and the total for each group;
- for each tool, what `describe_tool` returns for it.

Connectors and groups are marked **light** (under 2K), **medium** (2K–10K) or **heavy** (over
10K), with the level written out as well as coloured. A denied tool is left out of that
agent's `load_connector` and `describe_tool`, so it costs nothing. Setting **Deny** on tools
an agent doesn't need shrinks its context too. A "+" means some tool sizes aren't known yet: **Refresh tools**
measures them.

The tree reads each connector's tools from the running instance. When a connector isn't
running, it uses the list saved the last time it ran (`tools-cache.json`). **Load tools**
starts a connector that has never run.

## AWS accounts

**Connectors → AWS profiles…** lists the profiles in `~/.aws/config` and attaches any of
them as a connector (`aws-<profile>`, group AWS, tag `aws`, the account number as an
alias, and a description naming the account, role and region, so an agent can tell the
accounts apart). The account and role come from `sso_account_id`/`sso_role_name`,
`role_arn`, or the `--role-arn` of a Roles Anywhere `credential_process`; nothing else on
that command line is read. **Update** on an attached profile rewrites it but keeps a
description, aliases and group you set. Each one runs AWS's signing
proxy (`uvx mcp-proxy-for-aws`) as that profile against the managed AWS MCP server, so
roles and approvals apply per account and no keys go into `broker.yaml`. Tick
**read-only role** only when the IAM role itself can't write: `run_script` then runs
without approval, since AWS refuses anything else. Certificate (IAM Roles Anywhere) and
key profiles work unattended; SSO profiles stop working when the session lapses until you
run `aws sso login --profile <name>`.

## Remote servers that need a sign-in (OAuth)

Hosted MCP servers want a person to sign in. Most, such as Atlassian's, let the broker
register itself (dynamic client registration), so the URL is all you add:

```yaml
connectors:
  atlassian:
    url: https://mcp.atlassian.com/v1/mcp
```

The first time an agent loads it, the broker registers a client with the server, and
`load_connector` answers at once with the sign-in link (the tray offers it too). The
connector's card on the dashboard has a **Sign in** button that does the same. After you
approve access in the browser, the next `load_connector` lists the tools. The registration
is kept in `oauth\atlassian.client.json` and reused, including after a sign-out. The broker
registers again only when the redirect URL changes or the server no longer recognizes the
client. To limit what the broker asks for, add `oauth: {scopes: [...]}`. A connector that
sends its own `Authorization` header never signs in.

Some servers, such as Xero's, don't offer registration. For those, register an app with the
service (a PKCE or "native" app; add `http://localhost:8765/oauth/callback` as its redirect
URI), then:

```yaml
connectors:
  xero:
    url: https://api.xero.com/mcp/v1
    oauth:
      client_id: YOUR_CLIENT_ID
      # client_secret: ${XERO_CLIENT_SECRET}   # confidential clients only, from env_file
      scopes: [openid, offline_access, accounting.invoices.read, accounting.contacts.read]
```

`scopes` replaces what the server advertises, which is usually everything it can do, writes
included. Run `mcp-broker signin xero`: the broker finds the endpoints from the server's
metadata, opens the sign-in page, and saves the token in `oauth\xero.json` next to the
config, refreshing it from then on. If an agent gets there first, `load_connector` answers
at once with the sign-in link and the tray offers it as a notification. `mcp-broker status`
shows connectors still waiting for a sign-in; `mcp-broker signout xero` forgets the token.

Servers on a private network, such as a self-hosted GitLab reached over a VPN or
Tailscale, need one more line. The MCP SDK refuses to fetch sign-in metadata from private,
link-local and CGNAT addresses, so that a server can't point the broker at your local
network. Sign-in then fails with `non-public ip address`. If you trust the server, opt
that connector in:

```yaml
connectors:
  gitlab:
    url: https://gitlab.example.internal/api/v4/mcp
    oauth:
      private_network: true
      scopes: [mcp]
```

Reach the server by host name. The SDK refuses a private IP address written into a URL even
with this option set.

## Profiles: long-running apps

A profile is an app the broker runs for agents and for you, such as ComfyUI:

```yaml
profiles:
  comfyui:
    description: ComfyUI on port 8188
    cwd: G:\ComfyUI\ComfyUI
    command: G:\ComfyUI\ComfyUI\venv\Scripts\python.exe
    args: [main.py, --listen, 127.0.0.1, --port, "8188"]
    path_prepend: [G:\ComfyUI\ComfyUI\venv\Scripts]
    ports: [8188]
    health: {http: "http://127.0.0.1:8188/system_stats", start_timeout: 10m}
    stop: {timeout: 20s}         # CTRL_BREAK (SIGTERM elsewhere), then kill the tree
    update:
      - [git, -C, G:\ComfyUI\ComfyUI, pull]
```

Agents get two tools: `list_profiles`, and `profile` with `status`, `logs`, `plan`,
`start`, `stop` and `update`. `start` returns at once with state `starting` and the health
check moves it to `ready`. Every start shows the exact plan (command, arguments,
environment names, ports, bind address) and checks first for a missing command or a port
already taken (naming the process holding it, or the other profile using it: setups of
one app on the same port never run together). `requires_paths` lists folders that must
exist first, for drives that are not always mounted. `mcp-broker plan <profile>` shows the
plan without doing anything. What each role may do is under
`roles.<role>.profiles`; starting anything that listens beyond this PC always needs
approval, and so does killing a process the broker did not start (`kill_foreign`).

The broker owns every process it starts, children included, and stops them all when it
exits. You can start and stop profiles from the tray's Profiles menu, the dashboard's
Profiles page (with live logs), or `mcp-broker ps | start | stop | update | logs`.

The Profiles page also adds, edits, duplicates and removes profiles (**Add profile**,
**Edit**, **Duplicate**, **Remove**), so you don't have to edit `broker.yaml` by hand. The
form shows each entry as the file has it, with `${NAME}` unexpanded and defaults not filled
in, and a save rewrites only that entry: comments, quoting and key order are kept, and the
previous file is kept as `broker.yaml.bak`. Update steps are one command per line; quote an
argument that contains spaces. A running profile keeps its old settings until its next
start, and it can't be removed until it is stopped. Values from `env_file` are read again on
every start and update, so pinning a version there (`git reset --hard ${COMFYUI_VERSION}`)
takes effect at the next **Update…** without touching the profile.

Without the tray: `mcp-broker init`, `mcp-broker token create <agent> --save`,
`mcp-broker serve`, and `mcp-broker dashboard` to open the settings.

## Updates

The tray checks GitHub for a newer release (pre-releases included) 30 seconds after it
starts and every 6 hours after that. It never installs one by itself: a new release shows
a notification, an **Update to vX…** item at the top of the tray menu, and an **Update to
vX** button next to the version in the dashboard. **Check for updates…** in the menu checks
now.

Updating downloads the release zip for this PC and checks it against the release's
`checksums.txt`. It then renames the running `mcp-broker.exe` and `mcp-broker-tray.exe` to
`*.old-<version>.exe`, puts the new ones in their place and restarts the tray. Running
profiles stop, and agents reconnect on their own. Leftover `*.old-*` files are removed at
the next start once nothing runs them. A client's shim keeps running its old copy until the
client restarts it. The checksum catches a corrupt download; it is not a signature.

Builds labelled `dev` (plain `go build`) can't compare versions, so they never offer
updates. Without the tray, `mcp-broker self-update` installs the newest release over the
programs it runs from (`-check` only reports; `-stable` skips pre-releases). Then restart
`mcp-broker serve`.

## Commands

| Command | |
|---|---|
| `mcp-broker serve` | run the broker in a terminal (the tray does this for you) |
| `mcp-broker connect --agent NAME` | stdio shim for clients; finds the broker and token itself |
| `mcp-broker dashboard` | open the dashboard in a browser, signed in |
| `mcp-broker status` | the running broker, its agents and connectors |
| `mcp-broker ps` / `plan` / `start` / `stop` / `update` / `logs` | profiles |
| `mcp-broker reload` | re-read the config now |
| `mcp-broker approvals [approve\|deny ID]` | list or decide pending approvals |
| `mcp-broker token create\|list\|revoke` | agent tokens |
| `mcp-broker import [--apply] [--switch]` | bring servers over from client configs |
| `mcp-broker client-config <harness\|all\|list> [--agent NAME] [--http] [--wsl]` | print the snippet a client needs |
| `mcp-broker signin NAME` / `signout NAME` | sign in to an OAuth connector, or forget its token |
| `mcp-broker init` / `validate` | create a starter config / check one |
| `mcp-broker self-update [-check] [-stable]` | install the newest release over these programs |
| `mcp-broker skill [-o DIR] [-format F] [-base URL]` | print, or write in an agent type's layout, the `mcp-broker-api` skill (no broker needed) |
| `mcp-broker skill --agent NAME -o DIR [-format F] [-target broker\|direct] [-portable]` | write per-connector skills from the running broker (`-formats` lists the layouts) |

`client-config` prints a snippet to paste into a client's config. The clients are
`claude-code`, `claude-desktop`, `vscode`, `codex`, `cursor`, `gemini` and `windsurf`. It
uses the stdio shim by default. `--http` gives the Streamable HTTP form instead, which reads
the token from `$MCP_BROKER_TOKEN`; in VS Code, a password prompt replaces the variable. Snippets never contain a token, and the command never writes
to a file. **Client config…** on each agent card in the dashboard shows the same snippets,
with a Copy button.

```
mcp-broker client-config codex                 # ~/.codex/config.toml, agent codex
mcp-broker client-config vscode --http         # .vscode/mcp.json over HTTP
mcp-broker client-config claude-code --agent wsl --wsl   # Claude Code inside WSL
```

## Known limits

These are true of the current release (v1.5.0).

- **No TLS unless you set it up.** With LAN access on and no `server.tls` certificate,
  agent tokens and the dashboard sign-in cross the network unencrypted. Use it on a network
  you trust, or put certificates in `server.tls`.
- **One admin token, no user accounts.** People who sign in to the dashboard share one
  admin token. Agents whose role is in `dashboard.admin_roles` (none by default) can also
  sign in with their own token, and the audit log names them. Settings pages are limited to `dashboard.admin_from` (this PC by
  default); approvals can be answered from any allowed address. The audit log records the
  channel that answered an approval (tray, dashboard, the app), not a person.
- **Settings changes are audited without a name.** Each change from the dashboard, the
  admin API, the command line or the tray menu writes an `admin` line with the action,
  target, channel and source address, but not a person, since people share the one admin
  token. Hand edits to `broker.yaml` show only as a reload.
- **The audit log grows without limit** and is not rotated. If it cannot be written, the
  broker refuses agents' tool calls and profile actions, and settings changes, until it
  can (`audit.on_error: continue` runs them unaudited instead). The dashboard header and
  `mcp-broker status` show it.
- **Tool classes are a guess from the tool's name.** Names such as `run_script` or `bash`
  are classed `exec` and `pay_invoice` is `spend`, but a tool that runs code or moves money
  under a plain name is classed `write`, which the `owner` role allows without asking. Check
  the **Tools** page for each connector and set `tool_classes` or a rule where the guess is
  wrong.
- **Local connectors inherit the broker's environment variables**, as well as their own
  `env` and `env_file`. Don't start the broker from a shell that holds secrets a connector
  shouldn't see.
- **`match.process` works on Windows only**, and only for agents on the same PC. Agents
  elsewhere are checked by token and `match.from`.
- **Shared connectors share one login.** Every agent that uses a connector acts as the
  account that connector is signed in to.
- **Only tools are passed through.** A server's MCP resources and prompts are not, and SSE
  servers aren't supported.
- **Release files are not code-signed.** Windows may warn on first run, and the updater's
  checksum is not a signature (see [Updates](#updates)).
- **`approvals.notify: [ntfy]` is accepted but does nothing yet.**

## Building

```
go build ./cmd/mcp-broker
go build -ldflags "-H windowsgui" ./cmd/mcp-broker-tray
go test ./...
bash scripts/package.sh v1.3.1   # release archives into ./release
```

Pushing a `v*` tag runs the same script in GitHub Actions and publishes a release.

## License

mcp-broker is source-available under the [Business Source License 1.1](LICENSE).

- **Free:** production use on a single machine, including WSL, virtual machines and
  containers on that machine, as long as the broker only accepts connections from that
  machine. You can install it on as many machines as you like, each on its own.
- **Commercial license needed:** when the broker accepts connections from other machines,
  such as office PCs, laptops or phones over a LAN, VPN or the internet. See
  [pricing](https://mcpbroker.aimodel.au/pricing) or email contact@aimodel.au.
- **Becomes open source:** each version converts to the Apache License 2.0 four years after
  it is published.

Copying, modifying and non-production use are always allowed.
