# Bot architecture

Bot separates inbound work, model conversation, business execution and outbound
transport. They share identifiers, not state machines or interchangeable text.

```mermaid
flowchart TD
    Platform[QQ / NapCat event] --> Route[Activation and command routing]
    Route --> Job[Durable conversation job]
    Job --> Command[Direct command]
    Job --> Agent[LLM conversation]
    Agent -->|optional tool call| Capability[Bot command or MCP operation]
    Command --> Execution[Durable execution and authorization]
    Capability --> Execution
    Execution -->|structured tool result| Agent
    Command --> Output[User presentation]
    Agent --> Output
    Output --> Outbox[Durable outbox]
    Outbox --> Delivery[Platform delivery]
```

## Ownership

| Layer | Code | Responsibility |
| --- | --- | --- |
| Platform adapters | `internal/qqbot`, `internal/napcat`, `internal/message` | Actor, conversation, platform IDs, source time, receive time, attachment references and replies |
| Routing | `internal/routing` | Whether to respond and whether the accepted input is a command or an Agent turn |
| Coordinator | `internal/botapp` | FIFO jobs, leases, login and confirmation waits, atomic output commit |
| Business commands | `internal/commands`, `internal/life` | Canonical arguments, validation, domain data, privacy, effects and presentation |
| Model runtime | `internal/agent`, `internal/mcp`, `internal/toolresult` | Tool descriptions, optional discovery, model requests, JSON results and checkpoints |
| Persistence | `internal/store` | Jobs, exact conversation events, operation records, credentials and outbox |
| Delivery | `internal/delivery`, platform adapters | Send already-produced output and record platform acceptance |

Feature code does not depend on QQ or NapCat. Rendering does not execute
business operations. Delivery does not call the model or rerun commands.

## Private conversation

A recognized prefix alone does not select a command. In private chats,
questions, conversational requests and implicit Chinese task titles go to
the Agent with the original text. Explicit commands, short lookups, quoted
list selections, directory links and host controls stay local. Ambiguous
task writes from direct user input stay out of automatic command dispatch. Group activation and privacy rules are independent.

## Inbound jobs are not model history

There is no separate inbox table. `conversation_jobs` stores the accepted
inbound envelope, the routing decision and the normalized invocation. A source
event ID makes admission idempotent. A separate index maps each merged event
to its existing job. Agent messages can merge within the configured window
starting at the first event. The default window is three seconds.
Deferred media cannot merge and skip this wait. Unaddressed
ambient group messages are ignored before job persistence and network media
resolution.

QQ Webhook acknowledges dispatch only after admission succeeds. On admission
failure it returns a protocol-level failure response. QQ Gateway reconnects
from its last successfully handled sequence. The NapCat reverse reader keeps
reading action responses when the message queue is full and logs each inbound
message it cannot queue.

An actor identifies the user who made the request. A conversation identifies
where replies go. Group members can share a public conversation but never an
OAuth identity. Display names are presentation, not authorization.

A job moves through `queued`, `running`, `waiting_auth`,
`waiting_confirmation`, `retry_wait` and a terminal state. Every execution and
checkpoint write is fenced by the current job revision and lease. A stale
worker cannot finish a resumed job or execute an operation under a newer lease.
Running workers renew their leases and task expiry through heartbeats. The
lease measures worker liveness, not an execution deadline: a healthy long
conversation is not reclaimed or expired because of its elapsed runtime.

Confirmation replies are control input when a concrete operation is waiting.
They update that operation and requeue the original job. They are not new LLM
user turns, and the model cannot approve an operation by writing a flag.

## Media input

Inbound envelopes retain ordered media references and nested forwarded messages.
NapCat stores deferred media references with the accepted job. The job worker
expands forwards and resolves file IDs with a 12-second budget before an Agent
turn. Slow media lookups therefore do not delay admission of later events.
Plain text bursts can merge. Inputs with unresolved media keep separate jobs
and retain their actor-lane order. QQ reads recursive `msg_elements` and preserves its
nested attachments/authors without copying scene authentication tokens. Original outer text/mentions control routing; text or
mentions inside a forward cannot activate a group command. Forwarded speaker IDs
and original times travel with each nested node. Attachment-only private inputs
activate the agent; ambient group attachments remain ignored.

The model input layer normalizes images and stickers through the existing
vision path. The DeepSeek adapter selects Flash for images and live file
references in the full message list, including history, compaction and tool
continuations. Plain text uses the configured model. Flash runs with thinking
disabled so restored tool exchanges need no private reasoning blocks.

The official DeepSeek endpoint uses the configured chat key for media requests.
Source downloads carry no model credential. Provider requests reject redirects.
Each source file is bounded to 25 MiB. Local paths require the co-located
NapCat opt-in on both sides. The adapters reconcile duplicate recordings
before requesting audio. An existing QQ transcript takes priority. Otherwise
NapCat may request WAV through `get_record`. PCM WAV and Ogg Opus pass
through directly. For compressed recordings, a bounded child process
decodes QQ Silk with silk-wasm or a recognized container with FFmpeg.
Only M4A needs a private temporary file for seeking. The parser checks
source size (8 MiB) and duration (120 s) before calling
`/v1/tools/asr`. Transcripts are labelled as potentially inaccurate.
One standalone private voice message is a spoken request. Mixed and forwarded
recordings remain attachment evidence. A spoken request retains the attachment
write confirmation requirement and cannot confirm a pending action.

UTF-8 text is decoded locally. PDF and Word use `/v1/tools/ocr` with complete
page and finish checks. Slides use layout recognition and spreadsheets and
ebooks use user data through `/files`. New uploads omit both expiry fields.
Files remain at DeepSeek until deleted. Existing deadlines still apply.
The adapter translates only host-created metadata on user parts into native
file references. An expired reference becomes a request to resend the file.
Documents included in history count toward input tokens on each request.
Conversation history can retain text, images, transcripts and earlier answers.
Missing or unsupported material is
annotated in the user turn. GIF vision may use a single frame.

Prepared user events are persisted before model invocation. Recovery reuses
the same actor/job event without uploading its attachments again. Material
from attachments stays in the user role and cannot authorize writes. Raw
Inbox input and delivery records stay separate from this transcript.
Nested forwards have a structural recursion guard.

Usage records track the selected model per request. If no cost is reported,
the estimate uses [DeepSeek token rates](https://api-docs.deepseek.com/zh-cn/quick_start/pricing/)
with weekday peak hours in Beijing, plus OCR pages and ASR seconds. It
excludes public holiday adjustments, individual discounts and slide parsing
charges whose page count is unavailable in the upload response.

## Worker conversation adapter

With `BOT_AGENT_RUNTIME=worker`, Eino coordinates the durable job and hands each
model step to `POST /_internal/agent/qq` on the Life@USTC Worker. The Bot sends
the versioned message history, current tool names and command manual. The
Worker owns prompts, schemas, DeepSeek Flash, public campus reads and source
validation. It can return a complete reply with relative source paths, or
request specific host calls. A request has no authority to execute a command.
The adapter checks the current tool set and rejects malformed, repeated or
mixed replies before host dispatch. A host result resumes the same job and
is passed back as a tool message. The Bot returns a single validated result
to the existing outbox. The runner allows at most 16 iterations.

The HTTPS channel uses a dedicated `QQ_AGENT_SECRET`. Scope, conversation
and job headers use the conversation surface and opaque HMAC identifiers.
Group members share a lane. Direct lanes also bind the actor. A stable
speaker alias replaces the adapter-supplied user ID in new input, including
nested forwards. Display names, old text, uploaded materials and personal tool
results may contain identifying information. The host keeps OAuth and QQ
credentials, job leases, checkpoints, confirmation decisions and database
cursors local. The Worker keeps operational counters and usage. It receives
neither a Web account assertion nor permission to use a Web session.

Media preparation stays in the channel. The adapter sends verified bytes to
`/_internal/agent/qq/media` with a purpose and an extension. The Worker uses
a generated filename. Returned file references are signed for one lane and
become unusable across modes, on key rotation or outside that conversation.
A missing document can trigger one pre-execution retry with an explicit
placeholder. The adapter keeps at most 16 images within 14 MiB of encoded
image data and the latest 20 file references. The JSON envelope is capped at
16 MiB. Both summary and image review use separate tool-free requests. Image
review sees just the draft and intended result.

`BOT_AGENT_RUNTIME=server` retains the isolated public question protocol.
The default `local` mode uses the configured model directly. No remote failure
switches providers. Drain pending jobs before a mode change.

## Model conversation

The model context consists of a persisted historical summary, when one exists,
followed by exact role-bearing `conversation_events` after its coverage boundary.
Jobs, interaction logs, usage rows and the delivery outbox are not read as a chat
transcript. A summary is historical information, never a new user instruction,
an approval, or a fresh tool observation.

History is paged by event ID instead of capped at 80 messages. Retained messages
are replayed unchanged so ordinary follow-ups keep a stable cacheable prefix.
Compaction triggers at 96,000 estimated tokens, counting history, instructions
and tool schemas, to leave room for subsequent model and tool exchanges.
Near capacity, older history is semantically summarized; recent complete turns
and their assistant/tool pairs remain exact. The summary and its coverage
boundary are persisted together, and ordinary turns reuse them unchanged.
A failed summary must not advance the boundary or silently discard history.
The Bot preserves every event row. Separate operator maintenance may move the
content of large, old read results strictly before a committed boundary to a
verified private archive. Event identity, original inputs, summary, recent
context, quotes, delivery records and execution receipts remain in SQLite.
Restoration checks the original row binding and content marker in a single
transaction. A conflicting edit aborts the entire batch.
Eino's summarization middleware processes bounded prefixes of complete durable
turns, aiming to retain about 32,000 tokens of recent history. Internal event-ID
metadata identifies the covered prefix without entering provider requests.
The in-flight state remains authoritative: compaction preserves system messages
and all recent messages, including tool results not yet persisted by the event
consumer. An oversized current turn fails explicitly instead of being dropped.
Summary calls use the existing provider transport and usage accounting. Their
leases are renewed while generation is active; summarization does not consume
a fixed time allowance that prevents the main conversation from continuing.
Subscription mutations return facts about their targets and counts rather than
embedding the user's entire subscription list; that list is queried separately.

| Origin | Model representation |
| --- | --- |
| Accepted user input | User event with actor, original time, forwarded speakers, extracted file text and supported image parts |
| Model answer or tool call | Assistant event preserving text, tool name, arguments and call ID |
| Tool success, error or denial | Tool event containing the shared JSON result |
| Direct command | Real user event and an assistant event marked as command-origin JSON; no invented tool call |
| Login instructions, confirmation prompts, receipts | Host output only; the eventual tool outcome explains what happened |
| Notifications and platform events | Delivery/control only, unless the user explicitly refers to relevant content |

Historical time is stable: source time, receive time, model generation time,
operation observation time and platform acceptance time have distinct meanings.
History formatting does not relabel an old message with the current clock.
Business timestamps in returned data remain unchanged.

User messages carry JSON inside `<message_metadata>` for their original time,
speaker and default timezone (`Asia/Shanghai`), with RFC3339 local timestamps
including the `+08:00` offset to make date boundaries explicit. Assistant text and command JSON
remain exact: their original generation time is a separate host-authored system
message, `<assistant_message_metadata>`, appended after the assistant message.
For tool calls this metadata follows all matching results, never splitting the
call/result exchange. It contains no user-authored text and is not an assistant
output template. Compaction keeps these sidecars with the complete historical
turn while advancing only real event cursors. They are model context only and
never become Inbox/Outbox messages or platform replies.

The system instruction is clock-independent. Appending new history preserves
existing metadata bytes; the loop does not refresh old timestamps or prepend a
changing clock. Relative dates use the user's message time and timezone; actual
current-time questions and long-running time-sensitive work can use
`get_current_time` when needed. Old `observed_at` values do not make old tool data
fresh. Replies include dates when relevant, without an automatic timestamp header.

This follows [Anthropic's context engineering guidance](https://www.anthropic.com/engineering/effective-context-engineering-for-ai-agents)
on separating context sections and metadata, and [OpenAI's agent-loop guidance](https://openai.com/index/unrolling-the-codex-agent-loop/)
on stable prompt prefixes. The specific sidecar format is a Bot design choice,
not a standardized provider message field.

A reply reference is resolved only against an accepted Bot message in the same
conversation. Its `ResponseContext` carries the public command and arguments
for deterministic follow-ups such as “周日呢”. Quoted text is explicitly
identified as historical context, not a new tool result or fresh observation.

Summaries retain user goals and constraints, speaker identities and times,
exact business identifiers, observed execution outcomes and unfinished work.
Typed roles in recent history remain intact; host approval messages are not
manufactured into assistant or user evidence. Unsupported assistant image
modalities are not replayed to a provider that cannot encode them.

## One execution, two outputs

A command records its already-fetched domain value in `Response.Data` before
formatting a table, sentence or image. It does not parse rendered text back into
data and does not make a second network call to build model context.

Each visible response text part carries its author origin. The coordinator
preserves model-authored text when the output path supports it. Host responses
with a URL or an explicitly marked copyable action stay text when there is no
dedicated image. A direct command can also return a standalone status as
one plain line of up to 32 Unicode code points. Help, confirmation prompts,
multipart replies and dedicated cards keep their presentation. Delivery
validates the status policy and sends it without invoking the renderer.

- User output includes structured images, short statuses, copyable host links and actions, and allowed model-authored text.
- Model output: the `internal/toolresult` JSON envelope around domain data.

Bot commands and MCP use the same fields: `source`, `operation`, `status`,
`observed_at`, `result`, and optional `error` with `code` and `message`.
Success is `succeeded`; failures distinguish invalid input, authorization,
denial and an unknown external outcome. An empty domain result remains empty,
not an invented success explanation. Native JSON returned by MCP remains JSON;
a textual MCP result remains a string inside `result`.

A successful operation does not imply successful image rendering or platform
acceptance. The model never receives a false “delivered” claim because output
was merely queued. Operation results survive independently of presentation.
Outbox records contain image URLs, serialized card inputs and copyable text.
The delivery boundary renders every deferred card intent for each
attempt. A render failure retries that outbox record and never reruns the
operation that produced it.

## Commands and discovery

The command descriptor registry owns names, aliases, input normalization,
validation, effect, audience, examples and help. User help and the model's
complete command manual are generated from that registry.

The model uses `run_bot_command` with a full user command. It may optionally
use `search_bot_commands`, which returns multiple ranked candidates. MCP
`search_campus_tools` exposes exact server names, schemas, descriptions and
effects for the intersection of the caller's catalog and the exact names in
`internal/chataccess`. This policy applies to fresh discovery, cached catalogs,
direct calls and saved approvals. Generic GraphQL, resource and prompt tools
are excluded. Device login requests the tool permissions plus OIDC sign-in,
offline access and private calendar links. Updating the local policy preserves
existing grants and receipts. MCP setup remains lazy: normal
conversation and Bot commands do not require a working MCP connection.

There is no host rule requiring a tool call, a successful search, or an empty
Bot search before using MCP. A model answer is not discarded to force another
provider request. Tool failures are returned as evidence when recoverable.

Search covers names, descriptions, aliases, parameter fields and examples.
Location aliases normalize to canonical values before execution. Fuzzy search
is not group activation and never selects a destructive target without exact
validated arguments.

Private help uses local login state to show a copyable introduction, a pending sign-in hint or examples for returning users. Opening help never initiates OAuth. Shared chats and command-only deployments retain their command menus.
Internal system/health commands are not a user feature. The Agent answers capability questions using the available tool descriptions and optional discovery.

## Authorization and confirmation

Chat-supported MCP operations are available in private conversations within
the caller's actual server permissions. Directory browsing, search and detail
views for courses, sections, teachers and second-classroom activities stay on
the website. A caller with no login can discover and
query public MCP data. Failure of an existing grant is reported as an auth or
service failure, never silently substituted with another user's identity.

Direct commands and local model text mutations, including deletion, run
immediately by default. Worker-requested writes always require an explicit
per-operation decision, including writes through discovered MCP tools. A standalone
private message can opt into per-operation confirmation for Bot and MCP writes.
The setting is scoped by platform and external user in conversation_states.
Only the direct host route can change it. Batch preparation reads it once in
the same transaction as the executions. Replays retain the original state.
Login uses the browser authorization flow and reads never require approval.
A message containing multiple command lines cannot authorize the first one.
The coordinator checks the original input at admission and before executing a
saved command, including after login. An attachment caption cannot authorize a
write or decide a pending confirmation. The model can inspect attachments, but
any write it requests on that turn requires independent user confirmation.
Confirmation is bound to the saved operation and exact arguments. Todo and
homework targets are resolved to exact IDs before preparation, so list
reordering cannot change a pending operation; ambiguous titles are rejected.

Confirmation is per operation. The host displays one pending operation and
waits for its own confirmation; approval or denial cannot approve the rest of
a grouped request. Approval is bound to the saved confirmation output accepted
by the platform, not merely to a prepared execution. Recovery resumes the
checkpoint and preserves the remaining queue.
Consumed confirmation source events are unique per platform. Replaying a
confirmation returns its original outcome, and an event already accepted as an
ordinary conversation turn cannot later become an approval.

Each independently reversible mutation has a durable execution row. Preparation
is followed by a lease claim before external effects. Terminal outcomes are
`succeeded`, `failed`, `unknown`, `denied`, `cancelled` or `expired`. An
interrupted write that may have reached the server becomes `unknown` and is
never automatically replayed. Read recovery may safely query again.

Group execution remains limited to public Bot capabilities. Personal data and
MCP sessions are private. Asking how a command works is distinct from actually
reading personal data. Bare question marks and unknown slash words do not
activate an unaddressed group conversation. Explicit commands, mentions and
verified replies retain their intended activation rules.

## Command image references

Command execution returns formatted JSON business evidence with optional
`images: [{"id": "img_…"}]`. Image references are persisted independently of
Outbox delivery and retain immutable render inputs scoped to the exact actor
and conversation. A stable execution/image key reuses the same ID on recovery;
resolving an ID never reruns the business command. Direct command result events
also carry IDs, so the model can refer to their images in a later turn.

In private conversations with a configured renderer, the Agent can look up
local Typst examples and draft compositions. Only math
bodies use a validated Typst subset. Labels and table cells are literal data.
The Rust sidecar owns the white background, typography and layout. Each optional
visual review sends the draft PNG and intent to the configured
model in a separate request without tools or chat history. These checks incur
model usage and cannot establish mathematical correctness. Only drafts selected
in the final answer are promoted to actor-scoped images. Their exact PNGs
bypass delivery-time rendering. Discarded draft IDs expire with the run.
Flow, timeline and bar diagrams accept bounded literal pairs. Bar lengths
are computed from validated nonnegative decimal values.
The model chooses whether to render, inspect or retry. There is no per-turn
draft or review count limit. Repeated tool calls follow normal execution
semantics, including mutation idempotency. The host does not interpret a
finished response as a request for another model call.

Agent tool calls do not automatically deliver ordinary command images. The
model selects images using `![](img_…)` in its final answer. The agent resolves
these references in place and preserves the surrounding text, including
Markdown and links. This syntax cannot execute commands or fetch arbitrary URLs;
unknown or inaccessible references produce an explicit unavailable notice.
Authentication prompts and configured confirmations use a separate
host-controlled delivery path. Device login delivers the full authorization URL
and user code as copyable text. An explicit login or pending status check
finishes when the host commits that prompt to the outbox. The device session
publishes the terminal status once. A manual poll that completes the session
returns the result directly. Only work awaiting authorization resumes.
Login and status commands can pass an authorization wait while the lane
remains limited to one running job. Image IDs identify historical snapshots.

Direct shuttle queries produce a card without a duplicate text presentation.
Rendering failure is an output failure; no shuttle text fallback is generated.
The structured JSON business result remains separate from rendering success.
Completed Agent replies (including selected images and host presentations) are
saved separately from the model's interrupt checkpoint until Outbox commit is
acknowledged. Rendering or output-commit retries reuse that completed response
without another model invocation.

## Personal campus notifications

The [Server inbox](https://github.com/Life-USTC/server/blob/main/docs/design/user-notifications.md)
owns favorite membership, schedule and exam revisions, reminder windows,
expiry, recurring rules, weather subscriptions, channel settings and read state. The Bot consumes
`GET /api/workspace/notifications/qq` for every campus grant. PostgreSQL
selects due items. Server applies scope and QQ category filters before
pagination and returns the school exam ID as an exact string. A legacy
source grant exposes only the corresponding countdowns. The interactive
inbox requires `workspace.notification:read`. Only an explicit read command uses
`workspace.notification:write`. A receipt must confirm the requested ID.
Listing messages and sending them to QQ never acknowledge the inbox.

A complete, consistent set of pages is required before withdrawing queued
items. The Bot publishes changes oldest first. Classes and exams use the
inbox occurrence ID, which survives an end-time edit or replacement of an
exam source row. When moving from legacy grants, pending cards keep their
outbox row and terminal receipts suppress the matching inbox key until the
deadline. Only a new change or a different occurrence can deliver again
after acceptance. Before acceptance a new location or title can replace
a pending card without resetting its retry deadline. A renderer that started
on the previous version retries the updated payload. Logout, a different
binding or a disabled channel invalidates pending work. A token refresh keeps
the original consent window. Each poll checks its binding when reconciling
and enqueuing. A delayed delivery, a retry or the first delivery after restart
refreshes the feed for its private target. Concurrent reads for that target
share one request. The worker rechecks the claim after rendering and before
calling the adapter.

A class or exam occupies one outbox record. It carries the full timetable,
the published room list and optional room codes. Only the rendering step
looks up those codes, within a shared five-second budget. It can consult
up to eight codes and include up to four labeled panels. Rooms with the same
verified floor plan share a diagram. An overview is marked explicitly.
Only public PNGs from the catalog's static origin are eligible. Typst receives
bounded bytes in memory and has no access to a token, network or file path.

A diagram rejected by the renderer falls back to the schedule card. A linked
venue change keeps its full comparison and can include a single image of the
new arrangement. When no diagram is available it still sends the linked text.
The QQ guild direct-message adapter supports text in that thread, so it gets
the complete linked notice without a media upload. Ordinary QQ private
messages and NapCat can carry the combined card.

The QQ projection exposes the channel settings only with
`workspace.notification-preference:read` or its write grant. SQLite caches
the last confirmed QQ version. For version zero and a write grant, import
non-default local switches and the original change opt-in timestamp.
A concurrent web save wins the version check. Later consent windows start
on Server. Rebinding invalidates the cache. A fully muted account still
checks for changes on the web. Server hides covered countdowns only when
a change fell inside the applicable consent window. The Bot checks the
binding again for old grants that lack access to preferences.

Private rules require `workspace.reminder:read` or its write grant, and their
QQ projection also requires inbox access and explicit opt-in. A rule keeps
its time zone and inclusive end date across partial edits. Prepared actions
pin the OAuth device client, storage location, ID and revision. A refresh
keeps the client ID. A new login requires fresh confirmation. An explicit
transfer uses an idempotent creation ID and removes the local rule only
after verifying both the remote receipt and the local revision.

The generated client requests `application/vnd.life-ustc.reminders+json`
for daily, weekly and cron rules. The chat parser separates a five-field
expression from the content. Server validates the calendar and calculates
all occurrences. Bot displays the full expression and the returned next
instant. It omits the projected clock on cron writes and verifies that
the receipt preserves the expression, including across pause and resume.

Server returns the earliest check time across personal reminders, forecasts
and rain observations. The Bot checks for due reads every 15 seconds.
A transient failure retries after 30 seconds. Each personal or weather item
is revalidated against the current feed before delivery. A schedule change,
a read receipt, channel withdrawal or an expired deadline stops a pending send.

The QQ client requests `application/vnd.life-ustc.qq-notifications+json` so the
daily chart uses the same forecast snapshots as the inbox entry. A partial
forecast can still deliver one chart or the linked summary. Rain changes are
short linked messages. Only the platform evaluates weather and clocks.
The unversioned JSON feed remains compatible with earlier clients.

SQLite retains the v15 weather tables for rollback and legacy private notes
for explicit, owner-only transfer or deletion. Nothing schedules those rows.
Opening the outbox expires pending local weather, rain and recurring messages
and retired scope prompts. The six-hour administrator heartbeat continues to
probe the delivery path independently of user rules and OAuth.

## Reliability and outbox

`outgoing_messages` contains output intent, reply routing,
platform receipts and delivery state. Final job state, pending outputs and
operation receipt state are committed atomically. A delivery retry only sends
that output; it cannot repeat a capability or an LLM turn.

Output content is an ordered list of image parts, explicit model replies,
short statuses, copyable actions and clickable host links. The coordinator
combines nested command responses, leading text and the final operation
receipt. Other host text becomes a generic rich-text card. NapCat sends
one multi-segment message; QQ's current rich-media adapter groups text with each
image and persists each required send separately. Every resulting message has
its own sequence, dedupe key and acceptance state. Confirmation prompts remain
separate from each other. Stored image metadata survives terminal byte pruning.

The host records a receipt for each visible invocation. A standalone logout
uses the success or cancellation reply itself as the visible receipt.
Common Bot and campus operations use Chinese labels with the target and status. For unfamiliar
tools or fields the receipt preserves the tool name and redacted arguments.
The host renders those arguments once and ignores the legacy MCP copy in the
receipt subject. Direct list replies show the quoted position while the saved
execution retains the exact target ID. The confirmation prompt follows the
target. A failed model response cannot establish whether a write occurred, so
uncertain writes direct the user to check their state before trying again.
Durable execution records preserve receipts across confirmation waits and
process recovery.

Platform acceptance means the platform accepted a message, not that a human
read it. The worker delivers to different conversations concurrently. A
pending or retrying record keeps later records for its conversation in order.
Ambiguous sends and workers lost during sending become `unknown` and
are not blindly resent. Definite transient failures use bounded delivery retry.
Terminal attachment bytes are pruned; pending/retry attachments are retained.
Terminal outbox rows keep reply context for 30 days. If a reminder remains
valid longer, a compact key survives until its business deadline. Hourly
activity counters retain stage and feature totals independently of payloads.

QQ Gateway retains session and sequence for RESUME after reconnect. Invalid
sessions clear the resume point. Ordinary failures downloading individual
images do not discard usable text or other images; the model receives a clear
notice about missing inputs. Hard input limits and cancellation still stop work.

The agent has no application quota on total runtime, cumulative tokens, tool
calls or model iterations. Usage remains measured and persisted. Caller
cancellation and shutdown still stop work, and individual failed provider
requests use bounded network retries. Context compaction handles growing
history separately from execution lifetime.
Exhausted model transport retries have a distinct `upstream_transport` failure
class and a connection-failure reply. They do not imply a domain API failure
or that earlier business operations were rolled back.
Execution identity and configured confirmations remain enforced;
removing runtime quotas does not authorize duplicate side effects.

Model generation uses SSE with incremental transport consumption and final
provider usage capture. Complete assistant messages and tool arguments are
assembled before persistence/execution; a truncated stream fails explicitly.
Completion logs separate first assistant text, model headers/body and history
compaction. These nested durations must not be added to model request time.
QQ/NapCat delivery remains a complete durable response, not token-by-token
posting. The C2C-only native streaming endpoint is documented separately in
[the latency investigation](docs/agent-latency.md).

## Verification and deployment

Regression coverage must exercise activation, structured domain results,
actor/time replay, dangerous-operation approval and denial, unknown-write
recovery, gateway RESUME and terminal attachment cleanup. Scripted provider
fixtures verify that ordinary answers and direct tool choices are accepted
without mandatory search or semantic retry.

`scripts/deploy-mac.sh` builds one committed revision on the macOS deployment
host. It validates the logged-in user's LaunchAgents and active writer, checks
the current schema and idle queues before and after stopping the writer,
and verifies both QQ channels after starting the renderer and Bot. Runtime
configuration and the SQLite store stay private to the service owner. Use the binary's `version` command and the running service endpoints to verify
a deployment. Stop the Bot writer and take a validated SQLite backup before
running `BOT_DB_PATH=/path/to/database life-ustc-bot migrate` with the new
binary. Schema 14 adds the cached preference version and a separate
platform reminder switch, initially off. The maintenance transaction
preserves legacy channel choices, consent dates, credentials, reminders
and outbox receipts. Upgrades from pre-13 databases also retire obsolete
standalone classroom maps. Deploy the Server projection first.
Same-schema rollback restores the previous binaries and configured version,
preserving current receipts. Database recovery is a separate operation. Use `make build` from a checked-out revision. Build the Docker image from
committed source and pass that revision as `BOT_BUILD_VERSION`.

The private health listener serves `/live` for process health, `/channels`
for OneBot delivery readiness, and `/activity?hours=24` for hourly message
counts. Monitor `/channels` separately from container liveness. Outbox
transitions and their counters commit together. Inbound and OneBot status
samples are flushed every 15 seconds and can lag during interruptions. A gap
with no channel samples denotes unknown availability. The counts start when
instrumentation is deployed and cover events the Bot observed.

Before switching the OneBot implementation, use a separate QQ test account to
verify unmentioned public group commands, quoted replies, files and forwards,
image delivery, private reminders from the platform inbox, and reconnect after
the QQ session logs in again.
