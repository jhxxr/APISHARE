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

## Inventory artifact

See [agent-text-inventory.json](agent-text-inventory.json): 52 tracked prose/prompt/legal files, 717,453 observed worktree bytes before audit edits. This is a file-level inventory and category map, **not a completed claim-by-claim audit**. Checkout line endings affect these byte sizes.

## Outcome: pilot invalidated; no ablation scorecard

The protocol above was committed at bcd10eafbe2ad0773f222cffd2cd97d190c21d26 before launching nine pilot workers. No valid A/B/C ablation was completed, no independent blind judge was run, and no instruction set has earned retention or deletion through this study.

Reasons the pilot was invalidated:

1. The A documentation glob included this preregistration/rubric, a contamination risk. The rubric and condition key must be outside every participant checkout.
2. Workers used the same base commit with different task-level reading directives, not three commits differing only in treatment text as requested.
3. The task prompt itself specified nearly every desired assertion. This makes it a weak, ceiling-prone test of domain documentation, not representative evidence for general guidance value.
4. The registered judge provider was also used for workers. A second model would still have been necessary for independent judging.

All nine pilot tasks were stopped or already completed when cancellation was requested. Their changes were not merged. Partial transcript exports are under ignored local output/agent-text-audit/; they are not a complete audit artifact. In one fully inspected pilot activity trace, the minimal worker opened only the redaction implementation/test and no repository docs. Other worker self-reports are not substituted for transcript verification. No repository-wide never-opened list or text-helped/text-hurt inference is justified.

No original operator guides, runtime prompts, compatibility payloads, or licenses were deleted based on these invalid runs. A proposed wholesale redaction-design prune was restored. The root still has no added agent instruction file or skills. Development documentation was shortened only where the new executable check command replaces repeated build/test/layout facts; this is an engineering deduplication, not an ablation result.

### Verified enforcement changes

- scripts/check.sh is the shared local/CI entry point: full Go suite, vet, 34 existing frontend Node tests, ablation-gate Python tests, and a no-CGO binary build. A pull-request workflow now runs these checks, rather than relying only on release-time builds.
- The existing tool-output regression now checks exact decoded output, including embedded integer 9007199254740993, escaped email replacement, leading whitespace and trailing redacted diagnostics.
- A temporary isolated mutation experiment removed only the embedded decoder's UseNumber call. The strengthened test failed with 9007199254740992 instead of 9007199254740993. Production source was never mutated.
- scripts/ablation_gate.py rejects same-commit treatments, source drift outside declared text paths, private rubric files in participant trees, missing replicate/evidence metadata, missing leak audits and non-independent judge model declarations. Its input declarations still require external verification: it does not authenticate transcripts or run agents/judges. It cannot establish context-window value by itself.

### Remaining work

Read every in-scope document and classify individual claims with concrete source/test anchors; this pass does not claim that work complete. Freeze a new preregistration outside worker trees, choose a less prescribed task with held-out probes/stress cases, create three immutable text-only condition commits, verify participant prompt/skill loading, collect nine complete fresh transcripts and actual artifacts, grade anonymized artifacts with a distinct model plus probes, and only then apply the retention threshold. Do not reuse pilot outputs as confirmatory data.
