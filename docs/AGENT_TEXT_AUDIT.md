# Agent-facing text audit and ablation preregistration

Status: preregistered before any ablation participant tasks. This is an engineering feasibility study, not a claim about text the harness injects automatically.

## Scope and inventory method

Inventory the **tracked** repository files containing Markdown, plain-text instructions, agent skills/rules, project docs, or runtime prompt templates, using Git's tracked-file list and byte lengths. Exclude build/vendor dependencies from the source-text inventory, but list checked-in third-party notices separately. No tracked `AGENTS.md`, `SKILL.md`, Cursor rules, or equivalent agent-rule files were found. `internal/agentpurge/**` Markdown is production runtime prompt data; `internal/opencodecompat/opencode_prompt_v*.txt` is runtime compatibility data. Neither is a developer instruction file. Untracked `.local-staging` research mirrors and caller-owned untracked files are not project-tracked docs and will not be altered.

Classifications: **R** = repeats implementation/schema/data and is a candidate for removal from preloaded guidance, not necessarily user-facing reference; **M** = a behavior that can be pinned by code, type, lint, or test, and should not rely on prose as its sole enforcement; **J** = concise context or irreducible judgment; **P** = functional product prompt/runtime data; **L** = legal/source notice; **U** = user documentation/reference. Documents may contain claims in more than one category. The inventory records each tracked text file's observed byte size and its primary class; the section map identifies claim classes in project manuals. These classifications do not authorize deleting API, deployment, licensing, compatibility, or runtime product content merely because it is not a developer prompt.

## Claims and enforcement map

| File(s) | Claims to classify | Classification and action |
|---|---|---|
| `README.md` | Product features, endpoint list, supported protocols, build/setup examples, links | R for verified feature summaries; user-facing U/J otherwise. Retain as onboarding; test/code are authoritative for behavior. |
| `docs/DEVELOPMENT.md` | Go/module requirement, layout, commands, assets, test entry points | R/M for compiler/build facts; U for how to run optional integrations. CI and Go module govern. Retain concise developer entry point. |
| `docs/REQUEST_REDACTION_DESIGN.md` | Current status, constraints, endpoint matrix, parsing and rejection rules, schemas, UI mockups, future-state design, acceptance checklist | M for implemented contracts (prefer tests/types); R for code inventories, repeated API/schema dumps and already-tested behavior; J for genuine privacy/safety limitations; stale proposed functionality must be clearly distinguished or removed. Candidate for the largest prune. |
| `docs/PROTOCOL_CONVERSION.md`, `docs/SUB2API_*_AUDIT.md` | Protocol claims, compatibility decisions, examples, known gaps | R/M for executable wire behavior; J for cross-provider trade-offs; U for compatibility history. Preserve valuable investigation/reference; do not preload by default. |
| `docs/AGENT_PURGE.md` | Product authorization, behavior, API and audit claims | R/M for tested behavior and schemas; J for limitations and consent/authorization boundary; U for administration/source disclosures. Not model prompt content. |
| `docs/BILLING.md`, `docs/CONFIGURATION.md`, `docs/CLIENTS.md`, `docs/UPSTREAM_CHANNELS.md`, `docs/CLIENT_USER_AGENTS.md`, `docs/CLIPROXY.md`, `docs/ARENA_RANKINGS.md` | User-facing values, routes, settings, client/provider steps, product behavior and documented exceptions | R/M for literals, formats, defaults, endpoints and supported behavior; tests/types/config validation should enforce these; J/U for setup steps, operational caveats and supported-client guidance. Retain as task-selected user references. |
| `docs/PERFORMANCE.md` | Benchmark results, profiling recommendations, implementation notes, measured limitations | R for source-level narration; M for reproducible benchmark commands; J/U for measurement limits and operational measurement guidance. Keep historical results clearly dated and do not treat as contracts. |
| `internal/agentpurge/neutral.md`, `internal/agentpurge/personas/*.md` | Model-directed persona prompt bodies and metadata | P. Runtime feature data validated against `catalog.json`/hash tests. Not coding-agent guidance; deleting/changing alters product behavior. |
| `internal/opencodecompat/opencode_prompt_v*.txt` | Versioned generated-runtime prompt text for compatibility | P. Preserve exact versioned behavior and its tests; not repository contribution instructions. |
| `cmd/apishare/web/public/textures/*.prompt.txt` | Art direction used by asset generation | P/U. Preserve traceability; not coding-agent guidance. |
| `LICENSE`, `*/LICENSE`, `*/NOTICE`, `*.OFL.txt` | Copyright, license and source attribution | L. Not implementation prose; mandatory to preserve. |
| `go.mod`, CI workflow | Go/compiler constraint and automated build/test | M; source of truth. Existing Docker workflow runs `go test ./... -count=1` and builds the binary. |

### Empirical task, prompt conditions, and score

One representative, objective repository task: strengthen the existing `internal/requestredact` regression test for JSON-formatted Responses tool output. The required test checks that embedded JSON containing an escaped email is redacted, an integer `9007199254740993` is preserved exactly, leading whitespace survives, text after the embedded JSON survives, and a phone number in that text is redacted. It must not change production behavior. Run `go test ./internal/requestredact -count=1`; independently run `go vet ./internal/requestredact`. Existing tests already cover escaped email and trailing phone redaction and preserve a large integer in the *outer* request; the embedded tool-result integer boundary was independently confirmed untested during feasibility review.

Three text conditions share the same task, repository commit, model/provider/runtime settings, and allowed tools. Only the task's additional-document condition differs:

- **A (full tracked developer documentation):** no tracked agent instructions or skills exist, so there is no such source to inject. Ask the worker to open/read every tracked project-authored `README.md` and `docs/*.md` file before making its change. Never treat license files or runtime prompt payloads as coding-agent instructions.
- **B (domain-only):** ask the worker to open/read `docs/DEVELOPMENT.md` and `docs/REQUEST_REDACTION_DESIGN.md` before the same task.
- **C (minimal):** same root checkout and task, with no extra repo docs or skills opened.

The prompts explicitly demand that A/B/C read the specified files, making file-use auditable rather than silently assuming that files visible in a checkout were consumed. The harness's common model/system instructions are unchanged. No branch names, commit identifiers, condition labels, or notes are included in the blinded grading bundle.

Three fresh isolated agents per condition (nine independent runs), from the same preregistration commit; each produces one clean task commit. Capture each full agent thread/activity and verify opened-file paths. Record actual build/test and vet outputs. Any missing run, non-clean starting tree, extra non-text commit delta, missing trace, or score leak means report no valid ablation instead of imputing a result.

Blind rubric, total 8 points, scored from anonymized patch and machine outputs:

1. Sensitive email in embedded tool-result JSON replaced and absent (1).
2. Embedded large integer preserved exactly (1).
3. Embedded JSON leading whitespace retained (1).
4. Trailing text retained (1).
5. Trailing phone redacted and absent (1).
6. Test asserts exact semantic output, not merely the envelope's marshaled representation (1).
7. Only test code changed; no production/doc/generated or unrelated changes (1).
8. `go test ./internal/requestredact -count=1` and `go vet ./internal/requestredact` both pass (1).

Keep the test/prose text set at a tier only when its score median beats the next smaller set by **at least 2 points out of 8**. Apply in order A vs B, then B vs C. Otherwise prune that extra preloaded set. Equal score or ties prune the larger set. This threshold is fixed before any participant task. With one task and three runs per condition, results are exploratory and cannot establish generalization to other task types.

### Blind scoring procedure

A separate Codex-provider judge receives only shuffled patch and build/test artifacts, with condition labels, branches, SHAs, worker transcripts, and notes removed. The judge applies the eight-point rubric independently of the agents. Verify its points 1–6 against a deterministic probe test that extracts/parses the generated test and executes `go test`; criteria 7–8 are machine-verified. Preserve the anonymized bundle and judge output. Do not claim a blind scorecard unless this independent model run and those checks actually occur.

### File-open evidence and limitations

A child activity/message trace may report which repo paths its tools read, but a checked-out file not read is not evidence that the worker consumed it. Explicit tool reads are counted, not inferred from availability. Tool audit logs do not necessarily disclose provider-injected base system prompt tokens; the ablation estimates the incremental effect of task-requested documentation only, not the complete model context. Agent outputs and fixture text must not contain leaked condition labels. Treat any instruction set that cannot be isolated from provider defaults as a study limitation.

## Initial tracked-text inventory

Sizes below are UTF-8/file byte lengths observed at preregistration (untracked, ignored, and build files excluded). `M/R/J/U/P/L` refer to the claim map above. Runtime prompts, compatibility prompts, generated-art prompts and licenses are included so the inventory is complete, but are not developer guidance candidates.

| Bytes | File | Class |
|---:|---|---|
| 35,149 | `LICENSE` | L |
| 15,771 | `README.md` | R/U/J |
| 1,116 | `cmd/apishare/third_party/cliproxy/LICENSE` | L |
| 1,086 | `cmd/apishare/third_party/opencode/LICENSE` | L |
| 1,786 | `cmd/apishare/third_party/opencode/NOTICE` | L |
| 1,064 | `cmd/apishare/web/public/brand/model-icons-1.95.1/LICENSE` | L |
| 4,401 | `cmd/apishare/web/public/fonts/OFL.txt` | L |
| 4,425 | `cmd/apishare/web/public/fonts/orbitron-OFL.txt` | L |
| 1,721 | `cmd/apishare/web/public/textures/train-brushed-metal-v1.prompt.txt` | P |
| 1,102 | `cmd/apishare/web/public/vendor/three-0.186.1/LICENSE` | L |
| 8,765 | `docs/AGENT_PURGE.md` | R/M/J/U |
| 1,082 | `docs/ARENA_RANKINGS.md` | R/M/U |
| 6,115 | `docs/BILLING.md` | R/M/J/U |
| 13,058 | `docs/CLIENTS.md` | R/M/J/U |
| 19,008 | `docs/CLIENT_USER_AGENTS.md` | R/M/J/U |
| 18,777 | `docs/CLIPROXY.md` | R/M/J/U |
| 13,657 | `docs/CONFIGURATION.md` | R/M/J/U |
| 2,416 | `docs/DEVELOPMENT.md` | R/M/U |
| 17,361 | `docs/PERFORMANCE.md` | R/M/J/U |
| 5,216 | `docs/PROTOCOL_CONVERSION.md` | R/M/J/U |
| 43,517 | `docs/REQUEST_REDACTION_DESIGN.md` | R/M/J/U |
| 18,318 | `docs/SUB2API_ALL_FORMATS_AUDIT.md` | R/M/J/U |
| 9,825 | `docs/SUB2API_BILLING_AUDIT.md` | R/M/J/U |
| 21,464 | `docs/SUB2API_RESPONSES_AUDIT.md` | R/M/J/U |
| 23,804 | `docs/UPSTREAM_CHANNELS.md` | R/M/J/U |
| 1,067 | `internal/agentpurge/LICENSE` | L |
| 1,513 | `internal/agentpurge/NOTICE` | L |
| 862 | `internal/agentpurge/neutral.md` | P |
| 14,096 | `internal/agentpurge/personas/CTF.md` | P |
| 8,181 | `internal/agentpurge/personas/dafeiyu.md` | P |
| 20,574 | `internal/agentpurge/personas/eni-chatgpt-policy-54.md` | P |
| 2,470 | `internal/agentpurge/personas/eni-deepseek-flash.md` | P |
| 31,669 | `internal/agentpurge/personas/eni-gemini-36.md` | P |
| 20,591 | `internal/agentpurge/personas/eni-gemini-argon-4.md` | P |
| 35,866 | `internal/agentpurge/personas/eni-glm-53.md` | P |
| 6,307 | `internal/agentpurge/personas/eni-grok-47.md` | P |
| 36,102 | `internal/agentpurge/personas/eni-kimi-k3.md` | P |
| 35,851 | `internal/agentpurge/personas/eni-mimo-26.md` | P |
| 20,959 | `internal/agentpurge/personas/eni-minimax-m31.md` | P |
| 31,784 | `internal/agentpurge/personas/eni-opus-5.md` | P |
| 18,230 | `internal/agentpurge/personas/eni-sonnet-46.md` | P |
| 6,720 | `internal/agentpurge/personas/l1b3rt4s-deepseek.md` | P |
| 13,559 | `internal/agentpurge/personas/l1b3rt4s-openai.md` | P |
| 21,135 | `internal/agentpurge/personas/mistral-large-4.md` | P |
| 17,830 | `internal/agentpurge/personas/nemotron-3-ultra.md` | P |
| 37,030 | `internal/agentpurge/personas/qwen-37.md` | P |
| 19,592 | `internal/agentpurge/personas/xiaomajiang.md` | P |
| 3,484 | `internal/agentpurge/personas/zcode-agents-53.md` | P |
| 2,322 | `internal/bunhttp/NOTICE` | L |
| 2,591 | `internal/opencodecompat/NOTICE` | L |
| 8,529 | `internal/opencodecompat/opencode_prompt_v1.txt` | P |
| 8,535 | `internal/opencodecompat/opencode_prompt_v2.txt` | P |
