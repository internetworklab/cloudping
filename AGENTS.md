# CloudPing — Agent Instructions

## Project Overview

CloudPing is a distributed network diagnostic and looking-glass platform. It provides Ping (ICMP, UDP, and TCP SYN), Traceroute, DNS, HTTP, BGP MRT route lookup, and IP/GeoIP query through a hub-agent architecture.

- **Hub**: `globalping hub`; the only Web/API process. It serves embedded Web assets and SSO/visitor login, maintains the agent registry, exposes the public HTTP API, routes probes, and optionally proxies MRT/IPInfo services.
- **Agent**: `globalping agent`; executes measurements at remote locations and registers through outbound QUIC using JWT or mTLS, or through an explicit WebSocket control path. Probe requests/results use a WebRTC DataChannel negotiated over that control connection; agents do not expose HTTP(S) callback endpoints or perform rDNS/IPInfo enrichment.
- **IPInfo Provider**: `globalping ipinfo register`; independently scalable software provider using the same control transports and the `cloudping.ipinfo.v1` DataChannel. The hub balances connected instances and best-effort enriches returned probe events. `globalping ipinfo query` is the manual debugging path.
- **Web**: Next.js/React/TypeScript static export in `web/`, embedded into and served by `globalping hub`. There is no independent Web/gateway process or `globalping web` command.
- **Access adapters**: Telegram bot, TUI `/cli` and `/mail`, Hub-hosted MCP, and Cloudflare Email Worker.
- **MRT backend**: optional independent `mrtparse-stream` deployment with PostgreSQL and periodic ingestion; it is not an agent.
- **Metrics**: Prometheus.

## Session-note workflow for substantial work

Every substantial conversation must be completed end to end: create at most one session note for the entire conversation and finish by writing the outcome back to that same note. Simple conversations do not require a note; do not create one for a trivial or tightly scoped change. Once a note exists, every later request, follow-up, review, documentation pass, commit, and context-compacted continuation in that conversation belongs to it.

**One conversation = at most one note, not one note per task or request.** Never create multiple notes in the same conversation, even for a seemingly independent follow-up. A context checkpoint or compaction, automatic continuation, new development phase, review/fix cycle, test rerun, E2E acceptance, documentation update, commit, amend/squash, or file merge never resets this limit. Before creating a note, check whether this conversation already has one; if it does, update that note instead. Only a new conversation may start another note.

**No 流水账 and no micro-operation notes.** Never create a note for each event, small change, subtask, command, tool call, review round, failed attempt, retest, commit fix, file merge, or other micro-operation. The single conversation note is a concise decision and outcome summary, not an activity log; update it only with material decisions, final results, and unresolved risks.

The canonical location for all notes is **`.ai/memories/`**. Only when the conversation has no note and one is warranted, inspect the directory and choose a new numbered filename that does not collide with any existing note. The historical `.ai/memory/sessions/` notes were migrated into this directory, and their substantive content is now consolidated in the surviving notes. Do not recreate the old path or renumber surviving notes merely for consistency.

For substantial work:

1. **Start or update the conversation's single note.** Add `title`, `date`, and `status` frontmatter only when creating it. Record the request, scope, constraints, and current status; update this same note for all later work in the conversation, including after context compaction.
2. **Investigate before designing.** Read the relevant implementation, configuration, tests, and prior notes. Distinguish verified facts from assumptions and leads.
3. **Write a short plan before executing it.** Record only the intended behavior, essential constraints, and validation approach. Do not turn the plan into a chronological action list.
4. **Keep only material decisions and unresolved problems.** Do not keep chronological execution logs or record routine commands, routine validation, tool output, repeated reviews, or each intermediate action.
5. **Validate the result.** Run focused tests and appropriately broader build, lint, type, race, or integration checks. Never claim a check passed unless it was actually run and observed passing.
6. **Write back a concise outcome.** Finish with the final state, significant changes, an essential validation summary, and remaining risks. Do not list every command, file, or routine check by default. Mark the note `complete`, `in_progress`, or `blocked`.

Notes are decision and outcome summaries, not 流水账. Keep them short and delete anything that merely repeats `git status`, `git log`, `git diff`, CI output, or other readily available records. Do not record secret values, private keys, tokens, or sensitive environment contents in a note.

## Commit discipline

- Do not commit or create branches unless the user explicitly requests it.
- Keep commits focused on the requested task. Stage explicit paths and inspect `git status --short` and the staged diff; never blindly include unrelated work.
- **No pre-commit cosmetic busywork.** Do not waste time rewrapping prose, reformatting documentation, aligning Markdown table widths, normalizing harmless whitespace, reordering content, or cleaning unrelated auto-formatter noise merely to make a commit look nicer.
- Do not run a broad formatter just because a commit was requested. Necessary correctness fixes—such as a broken code fence, invalid configuration, or a relevant syntax error—are allowed; aesthetic rearrangement is not.
- Do not mix unrelated cleanup or fixes into a task commit. Preserve user work and leave unrelated existing changes alone.
- Run validation appropriate to the actual change. A documentation-only task does not need a full repository build, but its factual claims and relevant structural checks must be honest.
- Before committing, check the staged diff for secrets, credentials, private keys, generated artifacts, and unrelated files. Include the relevant `.ai/memories/` note in the same logical commit when a commit is requested.
- Use a concise commit message describing the actual change. After committing, verify the resulting commit and working-tree status.

## Code-review rules

1. Reviews must not be overly theoretical. Report issues only when they are reproducible or confirmed directly from code/configuration, with concrete evidence.
2. Make the first review round as comprehensive as practical. Minimize review rounds; seven is a hard maximum, not a target.
3. If issues remain after the seventh round, fix them directly instead of requesting another review cycle.
4. Record material review findings and corrections in the conversation's existing note; never create a review-specific note.

## Critical Architecture Rules

- QUIC is the default hub-agent, hub-provider, and hub-CLI signaling transport. Deployers can explicitly select WSS; do not introduce raw TCP control protocols or HTTP polling.
- Distinguish **JWT-over-QUIC** from **mTLS-over-QUIC**. The default JWT listener on `:18448` uses server TLS plus agent JWT, not mutual TLS. Listener ports are configurable.
- All WebRTC channels use Trickle ICE only; do not reintroduce a non-trickle compatibility path or REST candidate exchange. CLI Task SDP/candidate signaling uses JWT-over-QUIC by default and public WSS `/api/ws` when explicitly selected. Browser RTC stays on the main thread; a Dedicated Worker exchanges a browser session for `/api/login/wt-ticket`, tries `/api/wt` first, and falls back to `/api/ws`. Business requests/events stay on the negotiated DataChannel. Control-plane TLS uses the system CA store exclusively; do not add private-CA files, URLs, or CLI options. Explicit `--insecure` is for local testing only.
- The mTLS certificate pairs are dual-use (server-auth + client-auth). Do not generate separate client certs unless explicitly requested.
- All public dynamic routes live below `/api`: `/api/v1`, `/api/mcp`, `/api/ws`, `/api/wt`, `/api/login/*`, `/api/ip-query/*`, `/api/proxy/*`, `/api/version`, `/api/count`, and `/api/profile`. `/login` is only the static login page. Do not add bare `/v1`, `/mcp`, `/ws`, `/wt`, or other public API aliases. Clients may accept an origin-root or `/api` base URL, but documentation and deployment examples must show the real `/api/...` paths.
- The current `/api/v1` Task API retains **HTTP NDJSON streams** for CLI and non-browser clients, not WebSocket result emulation. Keep proxy buffering disabled on `/api` streaming routes; do not add polling fallbacks. Ping Tasks use `kind=ping` with `l4_packet_type=icmp|udp|tcp`; TCP targets include an explicit port, and CLI/TUI/Bot select them with `ping --tcp`. DNS Tasks use `kind=dns`, `target.kind=dns` and `spec.dns` with resolvers, `query_type` and `transport`; the Hub expands every query×resolver into immutable targets and emits final `probe.dns.result.v1` events. Web supports Ping/Traceroute/DNS Tasks, Source selection, WebRTC DataChannel cursor recovery with per-event commit/ACK, and explicit cancellation; browsers do not use NDJSON as an event-data fallback. HTTP creation remains hidden until its server-side Task capability is complete. IP/MRT queries remain independent. TUI/Bot have migrated, and Hub-hosted MCP uses the same Task service in process.
- MCP has no standalone `globalping mcp` command/process, dedicated listener, or upstream token. The Hub public listener serves `/api/mcp` inside the existing JWT/owner/rate-limit chain. A dedicated MCP edge hostname must expose only `/api/mcp`. Support only MCP `2026-07-28` over stateless Streamable HTTP with `server/discover` (`go-sdk` v1.9.1). Ping/traceroute/dns create bounded Tasks and wait for terminal state; keep the 4-source/4-target/45-second limits, with at most four DNS resolvers and five DNS rounds, explicitly cancel unfinished Tasks on timeout or internal failure, and use the Hub dynamic IPInfo provider registry. Early stop requires `task-cancel`: stateless transport does not reliably propagate client disconnects or `notifications/cancelled`, so never promise automatic disconnect cancellation.
- Legacy Hub `/ping` and `/conns` have been removed. New clients must target the `/api/v1` Task/Source APIs. Agent probes use only the `cloudping.backhaul.v1` WebRTC DataChannel; hub/agent NDJSON and reverse HTTP callback paths remain removed.
- MongoDB is a required Hub startup dependency. The configured URI must be nonempty and the replica set, indexes, and `/api/v1` initialization must succeed; do not introduce no-MongoDB deployment assumptions.
- DNS probes support UDP, TCP, DoT (RFC 7858), and DoH (RFC 8484). Prefer DoH only when the user explicitly asks for secure DNS.
- Hub serves embedded static assets on its Web catch-all and dynamic handlers below `/api`. Public plain HTTP, HTTPS/TCP, and HTTP/3/UDP use `--public-http-listen-address`, `--public-https-listen-address`, and `--public-http3-listen-address` (`host:port`, empty disabled). HTTPS and H3 share `--server-cert`/`--server-cert-key`, may share a numeric port across TCP/UDP, and have no ACME issuance. Ordinary H3 and WebTransport `/api/wt` share the public H3 socket. Public HTTPS/H3 and control QUIC/WSS use validated atomic certificate snapshots with dynamic `GetCertificate`; invalid reloads retain the last valid certificate and existing connections stay open. Keep these sockets independent from Agent/Provider control QUIC and WebRTC UDP mux.
- nginx/Caddy may remain the TLS/HTTP3/ACME or routing edge. They must forward `/api` without stripping the prefix, route the Web catch-all to Hub, and preserve unbuffered NDJSON. Do not recreate a separate gateway, Web static backend, or `cloudping-web` application image.
- Email flow is Cloudflare Email Routing → Email Worker → TUI `/mail` → hub. CloudPing does not run its own SMTP/IMAP server.
- MRT route lookup is hub → optional public `/api/proxy/mrt` → independent `mrtparse-stream` → PostgreSQL. Do not describe it as an agent-side probe.

## Code Conventions

### Go

- Use `github.com/alecthomas/kong` for CLI flag parsing.
- Preserve the existing `globalping_` Prometheus metric prefix; inspect `pkg/myprom/` before adding metrics.
- Wrap errors with `fmt.Errorf("...: %w", err)` where appropriate.
- Respect `ctx` cancellation in QUIC, WebSocket, HTTP, streaming, and background handlers.
- Keep stream responses incremental and flush events deliberately.

### Frontend (TypeScript)

- The frontend is Next.js static export with React, MUI, Emotion, and TanStack Query; it is not Vite.
- `NEXT_PUBLIC_*` values are build-time configuration. Embedded mode requires rebuilding the root `cloudping` image/binary; there is no separate `cloudping-web` application image.
- Keep latency visualization and report export consistent with the existing Canvas/SVG patterns in `web/`.
- The stargazer badge is fetched client-side from GitHub; cache aggressively.

## Security Constraints

- **NEVER** log or commit JWT signing keys, API tokens, OAuth secrets, Cloudflare credentials, or mTLS private keys.
- When inspecting a live or historical deployment, read only what is necessary. Redact environment values at the source and record variable names and purposes only.
- Scripts under `scripts/` and example certificate helpers generate throwaway development material; do not treat them as production PKI automation.
- `.env` files are gitignored. Inject runtime secrets explicitly and do not distribute Cloudflare management tokens or hub signing keys to untrusted agents.
- `docker/profile-*/` examples are not a production security baseline. Review anonymous access, visitor policy, target ranges, rate limits, secret separation, and public ingress before exposing them.

## 现实名称与隐私

- 禁止在仓库文件、提交说明、作者／提交者元数据或标签中出现任何现实名称，包括人名、公司名和商业产品名；开源项目或周知名称除外。
- 惩罚措施：如有再犯，则惩罚是必须无脚本手动核对过往提交的每一行文本，直到能百分百确保没有问题为止。

## Build, Testing & Debugging

- Run `./buildversion.sh` before a clean source build so `cmd/globalping/.version.txt` exists.
- For embedded Web assets, run `cd web && npm ci && npm run build` before `go build`, or use the root Dockerfile which performs both stages.
- `web/out/.gitkeep` permits Go compilation but is not a usable frontend; heed the runtime `no web assets embedded` warning.
- Use focused tests first, then broader checks as confidence requires. Existing Web integration coverage is under `scripts/integration/`.
- Debugging scripts may require JWT secrets/tokens and MaxMind MMDB files. Check the scripts rather than assuming a clean checkout is sufficient.
- For current architecture, deployment, and migration direction, see `docs/项目的功能和部署方式_基于v0.9.x.md`; source code remains authoritative.

## Formatting and efficiency

Avoid formatting busywork. Do not burn tokens on stylistic tweaks or clean up noisy diffs left by auto-formatters unless formatting correctness is the task itself.
