package main

import (
	"crypto/rand"
	"encoding/base64"
	"log"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// An administrator plan lives only in the bounded process-local preparation
// store. Revision and ParamsHash may incorporate secrets and are NEVER public.
// Domain Plan must perform reads only and return a sanitized public summary.
// Domain Execute MUST verify revision and mutate the resource under the same
// domain lock/transaction. An early framework revision check is not sufficient.
type agentMCPAdminPlan struct {
	Revision      string
	PublicSummary map[string]any
}

func agentMCPAdminCall(c *gin.Context, tool agentMCPTool, args map[string]any) agentMCPResult {
	agentKeySensitiveResponse(c)
	// Defense in depth for internal callers too; no cookie/inference-key adapter.
	if !agentMCPCurrentScope(c, tool.Scope) {
		return agentMCPFailure("insufficient_scope")
	}
	if strings.HasSuffix(tool.Name, "_prepare") {
		return agentMCPAdminPrepare(c, tool, args)
	}
	if strings.HasSuffix(tool.Name, "_execute") {
		return agentMCPAdminExecute(c, tool, args)
	}
	if strings.HasPrefix(tool.Name, "admin_upstreams_") {
		return agentMCPUpstreamRead(c, tool.Name, args)
	}
	if strings.HasPrefix(tool.Name, "admin_keys_") {
		return agentMCPKeyRead(c, tool.Name, args)
	}
	return agentMCPFailure("unknown_tool")
}

func agentMCPCurrentScope(c *gin.Context, scope string) bool {
	actor, digest := agentMCPActor(c)
	if actor <= 0 || db == nil {
		return false
	}
	current, err := scanAgentKey(db.QueryRow(`SELECT `+agentKeyMetadataColumns+` FROM agent_management_keys WHERE id=? AND token_hash=? AND enabled=1`, actor, digest))
	return err == nil && current.HasScope(scope)
}

// Freeze recursively without a JSON round-trip: IDs must stay exact int64,
// not lose precision via float64. Validation limits depth/size before this.
func agentMCPCloneValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			out[k] = agentMCPCloneValue(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = agentMCPCloneValue(item)
		}
		return out
	default:
		return value
	}
}

func agentMCPAdminPrepare(c *gin.Context, tool agentMCPTool, args map[string]any) agentMCPResult {
	actor, digest := agentMCPActor(c)
	// Separate quota from transport's burst allowance. Even prepares that fail
	// domain planning consume this finite global/actor rate budget (12/6 per minute).
	if !agentMCPAdminPrepareQuota.allow(actor, time.Now(), 12, 6) {
		failure := agentMCPFailure("preparation_rate_limited")
		failure.StructuredContent["retry_after_seconds"] = 60
		return agentMCPResultData(failure.StructuredContent, true)
	}
	action := strings.TrimSuffix(tool.Name, "_prepare")
	params := agentMCPCloneValue(args).(map[string]any)
	var revision string
	var summary map[string]any
	var failure *agentMCPResult
	if strings.HasPrefix(action, "admin_upstreams_") {
		revision, summary, failure = agentMCPUpstreamPlan(c, action, params)
	} else if strings.HasPrefix(action, "admin_keys_") {
		revision, summary, failure = agentMCPKeyPlan(c, action, params)
	} else {
		return agentMCPFailure("unknown_tool")
	}
	if failure != nil {
		return *failure
	}
	if summary == nil {
		summary = map[string]any{}
	}
	if revision == "" {
		return agentMCPFailure("preparation_unavailable")
	}
	var entropy [32]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return agentMCPFailure("preparation_unavailable")
	}
	id := base64.RawURLEncoding.EncodeToString(entropy[:])
	now := time.Now()
	// Public hash is deliberately over only the sanitized plan, not credentials
	// or the secret-bearing resource revision/parameter fingerprint.
	public := agentMCPCloneValue(summary)
	p := &agentMCPPreparation{ActorID: actor, ActorDigest: digest, Action: action, Params: params, ParamsHash: agentMCPHash(params), Expires: now.Add(agentMCPPreparationTTL), State: "prepared", AdminPlan: &agentMCPAdminPlan{Revision: revision, PublicSummary: public.(map[string]any)}}
	s := &agentMCPPreparations
	s.Lock()
	s.cleanup(now)
	count := 0
	for _, entry := range s.entries {
		if entry.ActorDigest == digest {
			count++
		}
	}
	if len(s.entries) >= agentMCPPreparationCapacity || count >= agentMCPActorPreparationCapacity {
		s.Unlock()
		return agentMCPFailure("preparation_capacity")
	}
	s.entries[id] = p
	s.Unlock()
	return agentMCPResultData(map[string]any{"ok": true, "preparation_id": id, "parameters_hash": agentMCPHash(map[string]any{"action": action, "summary": public}), "expires_at": p.Expires.UTC().Format(time.RFC3339), "summary": public, "execution_tool": action + "_execute", "notice": "Prepare has no business side effects and is NOT human approval. Process-local bounded state: expires in 5 minutes, terminal retries retained 24 hours, lost on restart/replicas. Retry only the same preparation_id and idempotency_key. New inference keys may be returned by execute and its authorized replay; keep them secret and do not log responses."}, false)
}

// A fixed one-minute global 12 / per-actor 6 quota, separate from transport.
var agentMCPAdminPrepareQuota agentOpsQuota

// Controlled application audit, not a durable ledger or approval record.
// No caller-controlled strings, secrets, parameters or raw results are logged.
func agentMCPAdminAudit(actor int64, action string, result agentMCPResult) {
	tool, ok := agentMCPFindTool(action + "_execute")
	if !ok || (!strings.HasPrefix(tool.Name, "admin_upstreams_") && !strings.HasPrefix(tool.Name, "admin_keys_")) {
		action = "unknown_admin_action"
	}
	status := "ok"
	if result.IsError {
		status = "failed"
		if code, ok := result.StructuredContent["code"].(string); ok && len(code) <= 64 {
			valid := true
			for _, r := range code {
				if (r < 'a' || r > 'z') && r != '_' {
					valid = false
					break
				}
			}
			if valid && code != "" {
				status = code
			}
		}
	}
	log.Printf("agent_mcp_admin_audit action=%s actor_id=%d result=%s", action, actor, status)
}

func agentMCPAdminExecute(c *gin.Context, tool agentMCPTool, args map[string]any) (result agentMCPResult) {
	actor, digest := agentMCPActor(c)
	id, key := args["preparation_id"].(string), args["idempotency_key"].(string)
	s := &agentMCPPreparations
	now := time.Now()
	s.Lock()
	p, ok := s.entries[id]
	if !ok || p.AdminPlan == nil || p.ActorID != actor || p.ActorDigest != digest || p.Action != strings.TrimSuffix(tool.Name, "_execute") {
		s.Unlock()
		return agentMCPFailure("preparation_invalid")
	}
	if (p.State == "prepared" && !now.Before(p.Expires)) || (p.State == "done" && !now.Before(p.RetainUntil)) {
		s.Unlock()
		return agentMCPFailure("preparation_expired")
	}
	if p.Key != "" {
		if p.Key != key {
			s.Unlock()
			return agentMCPFailure("idempotency_conflict")
		}
		if p.State == "running" {
			s.Unlock()
			return agentMCPFailure("execution_in_progress")
		}
		cached := p.Result
		s.Unlock()
		return cached
	}
	if other, exists := s.keys[digest+":"+key]; exists && other != id {
		s.Unlock()
		return agentMCPFailure("idempotency_conflict")
	}
	p.Key = key
	p.State = "running"
	p.RetainUntil = now.Add(agentMCPReplayTTL)
	s.keys[digest+":"+key] = id
	s.Unlock()
	// Claim is atomic across old ops and administrator actions. All outcomes,
	// including failure/panic/uncertainty, consume this record forever until TTL.
	result = agentMCPFailure("execution_outcome_unknown")
	defer func() {
		agentMCPAdminAudit(actor, p.Action, result)
		s.Lock()
		p.Result = result
		p.State = "done"
		p.Params = nil // Secrets are no longer needed for an authorized replay.
		p.RetainUntil = time.Now().Add(agentMCPReplayTTL)
		s.Unlock()
	}()
	if !agentMCPCurrentScope(c, tool.Scope) {
		return agentMCPFailure("insufficient_scope")
	}
	if agentMCPHash(p.Params) != p.ParamsHash {
		return agentMCPFailure("configuration_changed")
	}
	// NO separate revision read here. The domain owns the atomic conditional
	// write. Give it a private copy so it cannot mutate the cached plan binding.
	params := agentMCPCloneValue(p.Params).(map[string]any)
	if strings.HasPrefix(p.Action, "admin_upstreams_") {
		return agentMCPUpstreamExecute(c, p.Action, params, p.AdminPlan.Revision)
	}
	if strings.HasPrefix(p.Action, "admin_keys_") {
		return agentMCPKeyExecute(c, p.Action, params, p.AdminPlan.Revision)
	}
	return agentMCPFailure("unknown_tool")
}
