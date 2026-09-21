# Framework references and adoption decisions

Reviewed: **2026-09-21**. These are design decisions informed by the linked primary sources, not a certification of any framework or of this proposed system.
The requested names are normalized to AutoGen, PydanticAI, Pydantic, CrewAI, Agent Stack, BeeAI, LangGraph, and Google ADK.

## How references become components

**Adopt** means a selected implementation dependency behind a narrow interface. **Borrow** means independently implement an architectural idea. **Optional adapter** means support an existing agent when a concrete integration requires it.

The baseline uses Go for control and coordination, Python/Pydantic/PydanticAI for bounded model turns, and Rust for tool execution. Cross-language contracts are versioned JSON Schemas and Protobuf definitions.
Temporal is the default durable execution owner: it owns run progression, waits, timers, retries, and cancellation. Future registered backends retain the same one-owner-per-run rule; see [durable backends](durable-backends.md).
PostgreSQL owns control records, the tool effect ledger, and query views; it does not independently schedule the same run.
The MCP tool gateway owns tool admission, authorization, credential use, execution constraints, and effect reconciliation.
OpenTelemetry carries diagnostic traces and metrics; durable audit records have a separate persistence requirement.
The remaining frameworks influence component design or enter through optional isolated adapters.

| Reference | Selection | Component or pattern |
| --- | --- | --- |
| Pydantic | Adopt | Validated, versioned contracts at system boundaries |
| PydanticAI | Adopt bounded adapter | Model/provider integration and structured action proposals |
| AutoGen | Borrow; optional adapter | Message envelopes, explicit agent identity, runtime separation |
| CrewAI | Borrow; optional adapter | Role/task ergonomics, typed flows, human feedback routing |
| BeeAI Framework | Borrow; optional adapter | Declarative tool prerequisites and bounded execution |
| BeeAI Agent Stack | Borrow; optional service adapter | Agent packaging, A2A service interfaces, scoped runtime capabilities |
| agentstack-ai/AgentStack | Borrow developer tooling | Project templates and generated agent/tool configuration |
| LangGraph | Borrow; optional adapter | Explicit graph state, routing, checkpoints, interrupt semantics |
| Google ADK | Borrow; optional adapter | Agent composition, invocation events, session/artifact separation |

## Pydantic: contract foundation

Pydantic validates data; it does not provide a workflow scheduler or authorization engine.
Its strict mode reduces coercion, but JSON validation still permits selected representations such as date strings. Validation behavior must be tested for the actual ingress format. [Strict mode](https://pydantic.dev/docs/validation/latest/concepts/strict_mode/)

Adopt models for agent definitions, run requests, tool proposals, approval decisions, results, errors, and event envelopes.
Require schema versions and explicit migrations for records that outlive a deployment.
Reject unexpected fields in security-sensitive commands and use discriminated variants for different action types.
Validate again when crossing trust boundaries; a valid object from one process is not proof of an authorized request.
Keep stable public schemas separate from framework-specific Python classes and mutable in-process objects.

## PydanticAI: bounded model-turn adapter

The official version policy reports stable V2.0 on June 23, 2026. Select and lock a tested release; use V2-compatible documentation when implementing the adapter. [Version policy](https://pydantic.dev/docs/ai/project/version-policy/)
Deferred tools support returning pending tool requests to an outer caller, together with validated arguments and call identifiers. They also support inline handlers, which this design must configure deliberately. [Deferred tools](https://pydantic.dev/docs/ai/tools-toolsets/deferred-tools/)

Adopt provider integration and structured outputs behind the platform's `AgentAdapter`.
A turn returns a final answer or typed proposals; the adapter cannot directly invoke tools with external effects.
Use deferred tools or direct structured model output to hand proposals back to the Temporal workflow.
Bound model requests, repair attempts, wall time, response size, and token use for every turn.
Model-generated call identifiers are correlation data; server-generated effect identifiers govern deduplication.
An approval flag in framework state cannot substitute for the gateway's current authorization decision.

PydanticAI provides a Temporal integration, including `TemporalDurability`. That is an alternative integration shape to evaluate, not an additional durable loop to wrap around this design's existing run workflow. [Temporal integration](https://pydantic.dev/docs/ai/capabilities/durable_execution/temporal/)
The initial design uses bounded activities and explicit workflow transitions; any later adoption of framework durability must preserve a single execution owner.

## AutoGen: messages, agents, and runtime separation

AutoGen separates Core, AgentChat, and Extensions; Core provides message-oriented agents and runtimes, while AgentChat supplies common collaboration patterns. The repository now describes maintenance mode and directs new development toward Microsoft Agent Framework. [Official repository](https://github.com/microsoft/autogen)
Its distributed runtime is explicitly experimental and may introduce breaking changes. [Distributed runtime](https://microsoft.github.io/autogen/stable/user-guide/core-user-guide/framework/distributed-agent-runtime.html)

Borrow explicit agent identity, typed messages, correlation identifiers, and separation between an agent implementation and its runtime.
Represent delegation as a bounded child task with a parent, deadline, budget, and cancellation behavior.
Translate group discussion into explicit workflow work items when such a pattern is needed.
Do not make unbounded group chat the default business execution model.
Support existing AutoGen agents through an isolated adapter only when migration or reuse justifies it.
AutoGen Studio is a prototyping reference, not the production control plane; its own repository makes that distinction. [Studio notice](https://github.com/microsoft/autogen)

## CrewAI: task ergonomics and human feedback

CrewAI Flows support Pydantic state, event-driven transitions, and persistence; the documented default persistence backend is SQLite, with a replaceable persistence interface. [Flows](https://docs.crewai.com/v1.15.22/en/concepts/flows)
Human feedback flows expose pause/resume behavior and recommend idempotent resume handlers. [Human feedback](https://docs.crewai.com/v1.15.22/en/learn/human-feedback-in-flows)

Borrow the distinction between a specialist role, a task, its expected output, and its execution process.
Keep those concepts in versioned configuration so workflow authors need not construct framework objects directly.
Make human feedback an explicit persisted request with allowed decisions, expiry, and an authenticated reviewer.
A repeated approval submission must return the recorded decision without starting duplicate work.
Temporal owns the wait and continuation; a CrewAI flow cannot separately resume the same production run.
An optional CrewAI adapter returns validated results or proposals under the same gateway policy as native agents.

## BeeAI Framework: executable requirements

BeeAI's RequirementAgent supports tool prerequisites, ordering, invocation limits, and repeated-call detection. The framework can restrict which tools become available during a run. [RequirementAgent](https://framework.beeai.dev/modules/agents/requirement-agent)
BeeAI workflows use typed state and explicit next-step transitions, including nested workflows. [Workflows](https://framework.beeai.dev/modules/workflows)

Borrow these requirements as deterministic policy predicates: prerequisites satisfied, permitted target, remaining budget, and maximum attempts.
Separate business ordering from authorization; completing a validation step does not grant permission to issue a payment.
Evaluate tool policy at dispatch, including when an agent framework has already approved a proposal.
The current agent documentation deprecates ToolCallingAgent and describes ReAct as no longer actively supported. Use RequirementAgent as the relevant reference. [Agent lifecycle](https://framework.beeai.dev/modules/agents)
Verify individual Python and TypeScript capabilities instead of assuming parity; the requirement documentation marks `AskPermissionRequirement` as unavailable in TypeScript. [RequirementAgent](https://framework.beeai.dev/modules/agents/requirement-agent)
Serialized component snapshots can reconstruct objects, but do not themselves establish transactionally safe retries or effect reconciliation. Python examples on the serialization page remain incomplete. [Serialization](https://framework.beeai.dev/modules/serialization)

## Agent Stack: distinguish the two projects

**BeeAI Agent Stack** is the former BeeAI Platform, renamed in October 2025. It provides agent hosting and infrastructure independently of the framework used to implement an agent. [Rename announcement](https://beeai.dev/blog/introducing-agent-stack)
Its service model includes A2A exposure, configurable model access, files, embeddings, vectors, MCP integration, and deployment packaging. [Official repository](https://github.com/i-am-bee/agentstack)

Borrow packaged agent services, capability declarations, and scoped access to shared infrastructure.
Use A2A for an optional remote-agent boundary, with our own identity, deadlines, cancellation, and outcome mapping.
The current deployment guide restricts its intended use to trusted environments and explicitly excludes direct untrusted public exposure and hardened multitenant production use. Do not infer production readiness from the availability of a Helm chart. [Deployment guide](https://agentstack.beeai.dev/stable/deploy-agent-stack/deployment-guide)
Its context tokens are a useful security reference: resource association with a context is metadata, while local token permissions actually restrict access. Broader grants can access resources from other conversations. [Permissions and tokens](https://agentstack.beeai.dev/stable/custom-ui/permissions-and-tokens)
Conversation history requires explicit storage; the default is memory, while `PlatformContextStore` supplies persistence across restarts. This remains distinct from durable execution state. [Conversation history](https://agentstack.beeai.dev/stable/agent-integration/multi-turn)

**agentstack-ai/AgentStack** is a separate scaffolding CLI for projects using frameworks such as CrewAI and LangGraph, with code generation and a curated tool catalog. Its README describes production deployment support as forthcoming. [Official repository](https://github.com/agentstack-ai/AgentStack)
Borrow reproducible templates, tool registration ergonomics, and generated configuration validation.
Keep scaffolding outside the runtime and avoid adding it as a scheduling dependency.
Because the user supplied no project URL, both interpretations are recorded; neither is silently treated as the intended product.

## LangGraph: explicit control flow and recovery boundaries

LangGraph exposes graph state, persistence, and checkpoints, making it a strong reference for explicit workflow semantics. [Persistence](https://docs.langchain.com/oss/python/langgraph/persistence)
Its documented durability modes trade checkpoint frequency and latency: background writes, synchronous writes, or writes on exit. Deployment guarantees depend on configuration. [Durability modes](https://docs.langchain.com/oss/javascript/langgraph/thinking-in-langgraph)
Interrupt resumption can execute the interrupted node again, including code before the interrupt. This matters whenever a node can produce external effects. [Interrupt semantics](https://docs.langchain.com/oss/python/langgraph/interrupts)

Borrow graph definitions, explicit branching, bounded loops, and clear checkpoint boundaries.
Compile supported workflow definitions into our Temporal execution model instead of running two checkpoint authorities for the same run.
An optional LangGraph adapter is a bounded computation or an independently managed remote service with an explicit ownership boundary.
External effects always pass through the gateway and its stable effect identifier.
Checkpoint completion is not evidence that an external API call happened exactly once.

## Google ADK: composition and invocation events

Current ADK documentation includes graph workflows alongside dynamic workflows and sequential, parallel, and loop compositions. Graph nodes can combine agent reasoning and ordinary code. [Graph workflows](https://adk.dev/graphs/)
ADK events distinguish model output, tool requests/results, state or artifact changes, and control signals, with event and invocation identifiers. [Events](https://adk.dev/events/)

Borrow composition primitives and normalize adapter output into our event envelope with run, step, agent, tenant, and trace identifiers.
Separate conversation history, per-run state, retrieved memory, and artifact storage.
ADK resume documents at-least-once tool execution and requires application protection against harmful duplicate effects. [Resume behavior](https://adk.dev/runtime/resume/)
Tool confirmation is experimental; the documented limitations exclude `DatabaseSessionService` and `VertexAiSessionService`. Do not make that feature the sole durable approval mechanism. [Confirmation limitations](https://adk.dev/tools-custom/confirmation/)
Any optional ADK adapter uses our durable approval records and tool gateway, with resume ownership explicitly assigned.

## Corrections to the pasted Amazon Q architecture note

The note is useful inspiration, but its reverse-engineered statements are not a verified specification for this system.

| Pasted claim or implication | Design correction |
| --- | --- |
| The Rust CLI core also powers the VS Code extension | A shared Rust engine was not established by the reviewed primary sources. Treat CLI internals as a CLI reference. |
| The open-source CLI is a current product blueprint | AWS now limits it to critical security fixes and identifies Kiro CLI as its closed-source successor. [Repository notice](https://github.com/aws/amazon-q-developer-cli/blob/main/README.md) |
| IDE configuration lives under an `agents/default.json` path | Current IDE documentation specifies `~/.aws/amazonq/default.json` and `.amazonq/default.json`, plus legacy MCP locations. [IDE configuration](https://docs.aws.amazon.com/amazonq/latest/qdeveloper-ug/mcp-ide.html) |
| HTTP/SSE and stdio are the two current transport choices | Current MCP defines stdio and Streamable HTTP; older HTTP+SSE is compatibility behavior. Streamable HTTP may itself use SSE. [Transport specification](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports) |
| A deterministic state machine makes execution production-stable | Explicit transitions improve reasoning and tests; production recovery additionally needs persisted decisions, bounded retries, cancellation, and reconciliation. |
| Saving conversations and auth tokens in SQLite is sufficient resumability | Keep conversation storage separate from workflow history and the effect ledger; keep credentials in a managed secret system. |
| Environment substitution prevents secret exposure | It avoids literal configuration values but does not prevent leaks through arguments, logs, URLs, outputs, or child processes. |
| A skills file decides what may execute | Skills supply contextual instructions; executable authorization policy independently controls every capability. |
| Async telemetry never blocks, therefore it is sufficient | Bound diagnostic buffers and define overload behavior; persist required audit events independently of best-effort telemetry. |

These corrections are our engineering conclusions except where a primary source directly establishes product or protocol behavior.
Preserve the useful ideas: declarative agent definitions, explicit transitions, tool namespacing, progressive discovery, and a separate permission boundary.
Local stdio servers still execute code with real process privileges; locality is not a security guarantee.

## Acceptance rules for every optional adapter

1. Pin its package and protocol versions, publish supported capabilities, and map errors into stable system contracts.
2. Propagate tenant identity, deadlines, cancellation, trace context, and remaining budget without exposing broad credentials.
3. Route proposed effects through the gateway; deny tools that cannot honor the required policy boundary.
4. Declare the execution owner and prevent nested retry/resume loops from duplicating the same logical action.
5. Define what happens after an ambiguous timeout: reconcile, await evidence, or require review instead of blind re-execution.
6. Demonstrate restart recovery, duplicate-message handling, approval replay resistance, and isolation before production admission.

Framework feature lists inform this design; readiness depends on the implemented contracts, operational controls, and measured failure behavior.
