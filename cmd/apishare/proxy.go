package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"apishare/internal/agentpurge"
	"apishare/internal/cliproxy"
	"apishare/internal/opencodecompat"
	"apishare/internal/requestredact"
	"github.com/gin-gonic/gin"
)

const maxBodyBytes = 32 << 20 // 32MB

var errDownstreamWrite = errors.New("writing client response failed")

const maxFirstOutputTimeoutSwitches = 1

type protocolConversionError struct{ cause error }

func (e *protocolConversionError) Error() string { return e.cause.Error() }
func (e *protocolConversionError) Unwrap() error { return e.cause }

// errAgentPurgeModelDenied means the persona-enabled request reached a channel
// the administrator did not authorize for that model. It only guards the
// authorized path; models with no authorization at all are relayed unchanged.
var errAgentPurgeModelDenied = errors.New("model is not authorized for personalized prompts")

var relayNetwork = loadRelayNetworkConfig()
var upstreamHTTPClient = newRelayHTTPClient(relayNetwork)

func isRetryableStatus(code int) bool {
	switch code {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusRequestTimeout,
		http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable,
		http.StatusGatewayTimeout, 529:
		return true
	}
	return code >= 500
}

type relayInfo struct {
	UpstreamID        int64
	UpstreamName      string
	UpstreamModel     string
	failureReply      failureReply
	failureHTTPStatus int
	failureSecrets    []string
	Status            int
	PromptTok         int
	CompletionTok     int
	InKnown           bool
	OutKnown          bool
	Usage             upstreamUsage
	OutputText        strings.Builder
	LatencyMS         int64 // 上游响应头到达耗时
	FirstTokenMS      int64 // 首字延迟：请求开始到首个输出增量的耗时
	DurationMS        int64 // 总耗时：请求开始到转发结束的耗时
	startedAt         time.Time
	firstTokenSet     bool
	firstOutputGuard  *firstOutputDeadlineBody
	agentPurge        *agentPurgeReceipt
	finalBody         []byte
	finalFormat       clientFormat
	requestRedaction  *requestRedactionReceipt
}

// markFirstToken 记录首个输出增量的到达时刻，只生效一次。
func (i *relayInfo) markFirstToken() {
	if i.firstTokenSet || i.startedAt.IsZero() {
		return
	}
	i.firstTokenSet = true
	i.FirstTokenMS = time.Since(i.startedAt).Milliseconds()
}

func (i *relayInfo) markFirstOutput() {
	if i.firstOutputGuard != nil {
		i.firstOutputGuard.MarkOutput()
	}
}

func normalizePreOutputTimeout(err error, info *relayInfo) error {
	if err == nil || info == nil || info.firstOutputGuard == nil || info.firstOutputGuard.outputObserved() {
		return err
	}
	if errors.Is(err, errUpstreamIdleTimeout) {
		return fmt.Errorf("%w: %v", errUpstreamFirstOutputTimeout, err)
	}
	return err
}

// elapsedMS 返回本次尝试已消耗的毫秒数；从未发起请求时返回 0。
func (i *relayInfo) elapsedMS() int64 {
	if i.startedAt.IsZero() {
		return 0
	}
	return time.Since(i.startedAt).Milliseconds()
}

func (i *relayInfo) mergeUsage(u upstreamUsage) {
	i.mergeUsagePtr(&u)
}

func (i *relayInfo) mergeUsagePtr(u *upstreamUsage) {
	i.Usage.merge(*u)
	if u.InKnown {
		i.PromptTok = u.Prompt
		i.InKnown = true
	}
	if u.OutKnown {
		i.CompletionTok = u.Completion
		i.OutKnown = true
	}
}

func (i *relayInfo) protocolUsage() upstreamUsage {
	u := i.Usage
	u.Prompt, u.Completion, u.InKnown, u.OutKnown = i.PromptTok, i.CompletionTok, i.InKnown, i.OutKnown
	return u
}

// relayTask 一次转发所需的全部上下文。
type relayTask struct {
	sessionKey                string
	client                    *requestClientState
	traceID                   string
	failureBody               []byte
	failureBodyBytes          int
	failureStartedAt          time.Time
	format                    clientFormat
	endpoint                  string    // 原生透传时的上游路径
	body                      []byte    // 客户端原始请求体（原生透传用）
	canon                     *canonReq // 规范化请求（转换用）
	model                     string    // 客户端请求的模型
	stream                    bool
	nativeOnly                bool // 只允许原生类型的上游（如 embeddings），禁止跨格式转换
	apiKeyID                  int64
	userSub                   string // Authenticated personal-console identity, empty for ordinary API keys.
	agentPurgeState           *agentPurgeRequestState
	requestRedaction          *requestRedactionSnapshot
	requestRedactionReceipt   requestRedactionReceipt
	wantUsageChunk            bool   // openai chat 流式：客户端是否要求 include_usage
	openCodeSession           string // Reused across retries and protocol conversions.
	openCodeRequest           string
	openCodeReasoningRepaired bool

	requestedModel string
}

func pickSessionModelUpstream(format clientFormat, model string, skey string, tried map[int64]bool, triedKeys map[string]bool, nativeOnly bool, cr *canonReq) (*Upstream, error) {
	up, err := pickSessionUpstream(format, model, skey, tried, triedKeys, nativeOnly, cr)
	if err == nil && up != nil {
		return up, nil
	}
	spec := parseModelRequestSpec(model)
	if spec.BaseModel != "" && !strings.EqualFold(spec.BaseModel, model) {
		if up2, err2 := pickSessionUpstream(format, spec.BaseModel, skey, tried, triedKeys, nativeOnly, cr); err2 == nil && up2 != nil {
			return up2, nil
		}
	}
	return up, err
}

// Either spelling can grant access, but neither can bypass an exhausted quota.
func relayModelStatus(ak ApiKey, requested, base string) int {
	if !ak.allowsModel(requested) && (base == requested || !ak.allowsModel(base)) {
		return http.StatusForbidden
	}
	if ak.quotaExhausted(requested) || (base != requested && ak.quotaExhausted(base)) {
		return http.StatusPaymentRequired
	}
	return http.StatusOK
}

// relayHandler 返回转发处理器（一种客户端格式一个实例）。
func relayHandler(format clientFormat, nativeOnly bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ak := c.MustGet("apiKey").(ApiKey)

		body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxBodyBytes))
		if err != nil {
			writeFormatError(c, format, http.StatusRequestEntityTooLarge, "request body too large or unreadable")
			return
		}

		pathModel := ""
		if format == FormatGemini {
			var ok bool
			pathModel, _, ok = parseGeminiAction(c.Param("action"))
			if !ok {
				writeFormatError(c, format, http.StatusNotFound, "unsupported Gemini method, use :generateContent or :streamGenerateContent")
				return
			}
		}

		cr, perr := parseClientRequest(format, body, pathModel)
		if perr != nil || cr.Model == "" {
			writeFormatError(c, format, http.StatusBadRequest, "missing or invalid 'model' in request")
			return
		}
		requestClientFor(c).model = cr.Model
		if format == FormatGemini {
			_, method, _ := parseGeminiAction(c.Param("action"))
			cr.Stream = method == "streamGenerateContent"
		}

		requestedModel := cr.Model
		spec := parseModelRequestSpec(requestedModel)
		switch relayModelStatus(ak, requestedModel, spec.BaseModel) {
		case http.StatusForbidden:
			writeFormatError(c, format, http.StatusForbidden, "model is not allowed for this API key")
			return
		case http.StatusPaymentRequired:
			writeFormatError(c, format, http.StatusPaymentRequired, "quota exhausted for model "+cr.Model)
			return
		}
		if spec.BaseModel != "" {
			cr.Model = spec.BaseModel
		}
		requestClientFor(c).model = cr.Model
		userSub := userSubForKey(ak)
		agentPurgeState := loadAgentPurgeRequestState(userSub)
		redaction, redactionErr := resolveRequestRedaction(ak, requestedModel)
		task := &relayTask{
			client: requestClientFor(c), format: format, model: cr.Model, requestedModel: requestedModel,
			nativeOnly: nativeOnly, apiKeyID: ak.ID, userSub: userSub, agentPurgeState: agentPurgeState,
			requestRedaction: redaction, requestRedactionReceipt: redaction.makeReceipt(),
		}
		task.initFailureLog(c, body)
		if redactionErr != nil {
			finishRedactionRejection(c, ak, task, relayInfo{}, "policy", &requestredact.Error{Kind: "unavailable"})
			return
		}
		redactionReceipt := task.requestRedactionReceipt
		if redaction != nil {
			if redaction.Config.Mode != requestredact.ModeOff {
				compactEndpoint := c.Request.URL.Path == "/v1/responses/compact" || c.Request.URL.Path == "/v1/embeddings"
				if compactEndpoint && redaction.Config.Mode == requestredact.ModeEnforce && redaction.Config.Coverage == requestredact.CoverageStrict {
					rejectErr := &requestredact.Error{Kind: "unsupported"}
					finishRedactionRejection(c, ak, task, relayInfo{}, "ingress", rejectErr)
					return
				}
				processed, receipt, processErr := redaction.processStage(format, body, 0, "ingress")
				if processErr != nil {
					finalizeCall(c, ak, task, relayInfo{requestRedaction: &receipt}, false, processErr, -1)
					return
				}
				redactionReceipt = receipt
				if compactEndpoint {
					redactionReceipt.Unchecked = appendUnique(redactionReceipt.Unchecked, "unsupported_operation")
				}
				if processed.Changed {
					body = processed.Body
					cr, perr = parseClientRequest(format, body, pathModel)
					if perr != nil || cr.Model == "" || relayModelStatus(ak, cr.Model, parseModelRequestSpec(cr.Model).BaseModel) != http.StatusOK {
						writeFormatError(c, format, http.StatusBadRequest, "redacted request could not be safely validated")
						return
					}
					if spec.BaseModel != "" {
						cr.Model = spec.BaseModel
					}
					if format == FormatGemini {
						_, method, _ := parseGeminiAction(c.Param("action"))
						cr.Stream = method == "streamGenerateContent"
					}
				}
				if len(redactionReceipt.Unchecked) > 0 && redactionReceipt.Status == "checked" {
					redactionReceipt.Status = "unchecked"
				}
			}
			redaction.Receipt = redactionReceipt
		}

		// OpenAI chat 流式注入 include_usage，尽量拿到真实用量计费
		wantUsageChunk := false
		if format == FormatOpenAIChat && cr.Stream {
			wantUsageChunk = hasIncludeUsage(body)
			body = injectStreamUsage(body)
		}

		s := getSettings()
		normalAttempts := 1 + s.Retry
		var info relayInfo
		var attemptErr error
		wrote := false
		firstOutputTimeouts := 0
		firstOutputFallbackPending := false

		endpoint := nativeEndpoint(format, cr)
		if nativeOnly {
			endpoint = c.Request.URL.Path
		}
		if format != FormatGemini && cr.Model != requestedModel {
			body = replaceModelInBody(body, cr.Model)
		}
		task.endpoint, task.body, task.canon = endpoint, body, cr
		task.stream, task.wantUsageChunk = cr.Stream, wantUsageChunk
		task.requestRedactionReceipt = redactionReceipt
		// Routing affinity is also scoped by gateway key: identical opening
		// messages from different users must not share an upstream, its key,
		// or its proxy egress.
		skey := scopedSessionKey(ak.ID, sessionKeyFromCanon(endpoint, c.Request.Header, cr))
		task.sessionKey = skey

		tried := map[int64]bool{}
		triedKeys := map[string]bool{}
		var conversionErr error
		upstreamAttempted := false
		attempts := normalAttempts
		capacityReroutes := 0

		for i := 0; i < attempts; i++ {
			if err := c.Request.Context().Err(); err != nil {
				attemptErr = err
				break
			}
			up, err := task.pickUpstream(skey, tried, triedKeys)
			if err != nil {
				if errors.Is(attemptErr, errUpstreamAtCapacity) || errors.Is(err, errUpstreamAtCapacity) {
					attemptErr = errUpstreamAtCapacity
					break
				}
				if attemptErr != nil && upstreamAttempted {
					attemptErr = fmt.Errorf("%w; failover unavailable: %v", attemptErr, err)
				} else if conversionErr != nil && !upstreamAttempted {
					attemptErr = conversionErr
				} else {
					attemptErr = err
				}
				break // Finalize once so unavailable models also contribute a failed request.
			}

			attemptWasFirstOutputFallback := firstOutputFallbackPending
			previousInfo, previousErr := info, attemptErr
			info, wrote, attemptErr = doRelay(c, up, task)
			if errors.Is(attemptErr, errUpstreamAtCapacity) {
				if up.selectedKeyID != "" {
					triedKeys[up.triedKey()] = true
				} else {
					tried[up.ID] = true
				}
				// Bounded local capacity reroutes per network-attempt round. Routing
				// also records tried suppliers/credentials, so none can repeat.
				if capacityReroutes >= maxLocalCapacityReroutes {
					break
				}
				capacityReroutes++
				i--
				continue
			}
			var clientErr *upstreamClientError
			if errors.As(attemptErr, &clientErr) {
				break
			}
			var redactErr *requestredact.Error
			if errors.As(attemptErr, &redactErr) {
				break
			}
			var conversion *protocolConversionError
			if errors.As(attemptErr, &conversion) {
				tried[up.ID] = true
				conversionErr = attemptErr
				if upstreamAttempted {
					// A later local capability rejection must not replace the
					// actual upstream failure, its usage or the last attempted ID.
					info, attemptErr = previousInfo, previousErr
				}
				// A local conversion rejection made no upstream request. Try other
				// eligible protocols without spending a network retry or breaking affinity.
				i--
				continue
			}
			if attemptWasFirstOutputFallback {
				firstOutputFallbackPending = false
			}
			capacityReroutes = 0
			upstreamAttempted = true
			var toolLimit *upstreamToolLimitError
			if errors.As(attemptErr, &toolLimit) {
				if attemptWasFirstOutputFallback {
					break
				}
				// This endpoint rejected the request before generation. Try
				// another channel/protocol for the SAME model first; never retry
				// the rejecting channel or discard any tool definitions.
				tried[up.ID] = true
				i--
				continue
			}
			if errors.Is(attemptErr, errUpstreamFirstOutputTimeout) {
				if firstOutputTimeouts >= maxFirstOutputTimeoutSwitches {
					log.Printf("[failover] key=%s model=%s exhausted first-output timeout switch budget", ak.Name, cr.Model)
					break
				}
				firstOutputTimeouts++
				firstOutputFallbackPending = true
				// Switch immediately and spend exactly one next attempt, even when
				// Retry is zero. Do not continue walking the pool on the normal
				// retry budget after a first-output timeout.
				attempts = i + 2
			}
			if wrote || errors.Is(attemptErr, errDownstreamWrite) {
				break
			}
			if attemptErr != nil {
				log.Printf("[failover] key=%s model=%s upstream=%s attempt=%d kind=%s upstream_status=%d",
					ak.Name, cr.Model, up.Name, i+1, relayFailureKind(info, attemptErr), info.Status)
			}
			if attemptWasFirstOutputFallback {
				break
			}
		}

		// Only fall back after exhausting local protocol candidates. Never send
		// the query to a third party after a native provider has been contacted.
		if !upstreamAttempted && errors.Is(attemptErr, errResponsesWebSearch) && c.Request.Context().Err() == nil {
			if settings, search := task.responsesSearchFallback(); search != nil {
				info, wrote, attemptErr = relayResponsesSearchFallback(c, task, settings, search)
			}
		}
		finalizeCall(c, ak, task, info, wrote, attemptErr, -1)
	}
}

// nativeEndpoint 原生透传时各客户端格式对应的上游路径。
func nativeEndpoint(format clientFormat, cr *canonReq) string {
	switch format {
	case FormatAnthropic:
		return "/v1/messages"
	case FormatOpenAIResponse:
		return "/v1/responses"
	case FormatGemini:
		method := "generateContent"
		if cr.Stream {
			method = "streamGenerateContent"
		}
		return geminiEndpoint(cr.Model, method)
	default:
		return "/v1/chat/completions"
	}
}

func writeProtocolClientError(c *gin.Context, format clientFormat, err *upstreamClientError) {
	status := http.StatusBadRequest
	message := err.Error()
	var body any
	switch format {
	case FormatAnthropic:
		typ := err.Type
		if typ == "" {
			typ = err.Code
		}
		if typ == "" {
			typ = "invalid_request_error"
		}
		body = gin.H{"type": "error", "error": gin.H{"type": typ, "message": message}}
	case FormatGemini:
		body = gin.H{"error": gin.H{"code": status, "message": message, "status": "INVALID_ARGUMENT"}}
	case FormatOpenAIResponse:
		errorBody := gin.H{"message": message, "code": err.Code}
		if err.Type != "" {
			errorBody["type"] = err.Type
		}
		body = gin.H{"error": errorBody}
	default:
		errorBody := gin.H{"message": message, "type": err.Type, "code": err.Code}
		body = gin.H{"error": errorBody}
	}
	c.JSON(status, body)
}

func finalizeCall(c *gin.Context, ak ApiKey, task *relayTask, info relayInfo, wrote bool, lastErr error, inputTokensEst int) {
	if task.client == nil {
		task.client = requestClientFor(c)
	}
	task.markClientRecorded()
	recordFailure := func(status int, originalErr error) {
		recordRelayFailure(c, task, info, status, originalErr, ak.Key)
		summary := relayFailureSummary(info, relayFailureKind(info, originalErr))
		if info.requestRedaction != nil && info.requestRedaction.Rejection != nil {
			summary = info.requestRedaction.Rejection.Reason
		}
		insertFailureLog(ak, info, task, status, summary)
	}
	if !wrote {
		var clientErr *upstreamClientError
		if errors.As(lastErr, &clientErr) {
			writeProtocolClientError(c, task.format, clientErr)
			return
		}
		if errors.Is(lastErr, errUpstreamAtCapacity) {
			writeUpstreamCapacity(c, task.format)
			return
		}
		if (c.Request != nil && c.Request.Context().Err() != nil) || errors.Is(lastErr, errDownstreamWrite) {
			recordFailure(http.StatusBadGateway, context.Canceled)
			return
		}
		var conversion *protocolConversionError
		if errors.As(lastErr, &conversion) {
			writeRelayError(c, task.format, http.StatusBadRequest, conversion.Error())
			recordFailure(http.StatusBadRequest, lastErr)
			return
		}
		if errors.Is(lastErr, errAgentPurgeModelDenied) {
			writeRelayError(c, task.format, http.StatusForbidden, lastErr.Error())
			recordFailure(http.StatusForbidden, lastErr)
			return
		}
		var redactionErr *requestredact.Error
		if errors.As(lastErr, &redactionErr) {
			status, _ := requestRedactionErrorStatus(redactionErr)
			handleRequestRedactionError(c, task.format, redactionErr)
			recordFailure(status, lastErr)
			return
		}
		var toolLimit *upstreamToolLimitError
		if errors.As(lastErr, &toolLimit) {
			writeRelayError(c, task.format, http.StatusBadRequest, toolLimit.Error())
			recordFailure(http.StatusBadRequest, lastErr)
			return
		}
		var rateLimit *openCodeRateLimitError
		if errors.As(lastErr, &rateLimit) {
			c.Header("Retry-After", rateLimit.retryAfter())
			c.Header("X-APISHARE-RateLimit-Source", "upstream")
			writeRelayError(c, task.format, rateLimit.statusCode(), rateLimit.Error())
			recordFailure(rateLimit.statusCode(), lastErr)
			return
		}
		// 所有上游都失败且未给客户端写出任何内容
		msg := "all upstream attempts failed"
		if lastErr != nil {
			msg += ": " + lastErr.Error()
		}
		writeRelayError(c, task.format, http.StatusBadGateway, msg)
		recordFailure(http.StatusBadGateway, lastErr)
		return
	}

	success := info.Status >= 200 && info.Status < 300
	prompt, completion := info.PromptTok, info.CompletionTok
	if success {
		if !info.InKnown {
			prompt = inputTokensEst
			if prompt < 0 {
				if len(info.finalBody) > 0 {
					if forwarded, err := parseClientRequest(info.finalFormat, info.finalBody, info.UpstreamModel); err == nil {
						copyTask := *task
						copyTask.canon = forwarded
						prompt = estimatePromptTokens(&copyTask)
					}
				}
				if prompt < 0 {
					prompt = estimatePromptTokens(task)
				}
			}
		}
		if !info.OutKnown {
			completion = estimateTokensModel(task.model, info.OutputText.String())
		}
		reported := info.protocolUsage()
		usage := reported
		usage.Prompt, usage.Completion = prompt, completion
		counts := normalizeBillingUsage(usage)
		if limit, ok := c.Get("keyLimit"); ok {
			limit.(*keyLimit).chargeTokens(counts.inputTotal() + counts.outputTotal())
		}
		price, priceSource, pricingModel := lookupRelayPrice(task.model, info.UpstreamModel)
		cost := costForUsage(counts, price)
		_, independent := ak.ModelQuotas[task.model]
		quotaPool := "shared"
		if independent {
			quotaPool = "independent"
		}
		logStatus := info.Status
		logError := ""
		if lastErr != nil {
			// An interrupted stream is a failed call even after its HTTP 200 headers.
			logStatus = http.StatusBadGateway
			logError = "stream interrupted: " + relayFailureKind(info, lastErr)
			recordRelayFailure(c, task, info, logStatus, lastErr, ak.Key)
		}
		entry := &CallLog{
			Client:  task.clientIdentity(),
			TraceID: task.traceID,
			KeyID:   ak.ID, KeyName: ak.Name,
			UpstreamID: info.UpstreamID, UpstreamName: info.UpstreamName,
			Model: task.model, Endpoint: string(task.format),
			PromptTokens: counts.inputTotal(), CompletionTokens: counts.outputTotal(),
			CostUSD: cost.Total, Status: logStatus, LatencyMS: info.LatencyMS, Error: logError,
			FirstTokenMS: info.FirstTokenMS, DurationMS: info.DurationMS,
			Billing: &billingDetails{Source: usage.Source, Reported: reported, Usage: counts, Cost: cost, Price: price, PriceSource: priceSource, PricingModel: pricingModel, UpstreamModel: info.UpstreamModel, QuotaPool: quotaPool, AgentPurge: info.agentPurge, RequestRedaction: info.requestRedaction},
		}
		if err := dbRecordBilledCall(entry, independent); err != nil {
			log.Printf("[billing] key_id=%d model=%s: receipt and debit rolled back: %v", ak.ID, task.model, err)
		}
		if lastErr != nil {
			log.Printf("[relay] key=%s model=%s upstream=%s finished with error: %s",
				ak.Name, task.model, info.UpstreamName, relayFailureKind(info, lastErr))
		}
		return
	}

	// 非重试类上游错误（如 400），响应已透传，这里只记录
	recordFailure(info.Status, lastErr)
}

func insertFailureLog(ak ApiKey, info relayInfo, task *relayTask, status int, errMsg string) {
	task.markClientRecorded()
	var billing *billingDetails
	if info.agentPurge != nil || info.requestRedaction != nil {
		billing = &billingDetails{Source: task.format, AgentPurge: info.agentPurge, RequestRedaction: info.requestRedaction}
	}
	dbInsertLog(&CallLog{
		Client:  task.clientIdentity(),
		TraceID: task.traceID,
		KeyID:   ak.ID, KeyName: ak.Name,
		UpstreamID: info.UpstreamID, UpstreamName: info.UpstreamName,
		Model: task.model, Endpoint: string(task.format),
		Status: status, LatencyMS: info.LatencyMS, FirstTokenMS: info.FirstTokenMS, DurationMS: info.DurationMS, Error: errMsg,
		Billing: billing,
	})
}

// ---------- 实际转发 ----------

func doRelay(c *gin.Context, up *Upstream, task *relayTask) (info relayInfo, wrote bool, err error) {
	info = relayInfo{UpstreamID: up.ID, UpstreamName: up.Name}
	if task.requestRedaction != nil && task.requestRedaction.Config.Mode != requestredact.ModeOff {
		receipt := task.requestRedactionReceipt
		info.requestRedaction = &receipt
	}
	upModel := up.mapModel(resolveModelRequest(up, task.modelRequest()))
	info.UpstreamModel = upModel
	if limit := up.openCodeRateLimit(upModel); limit != nil {
		info.Status = limit.statusCode()
		return info, false, limit
	}
	replayScope := responseReplayScope{task.apiKeyID, up.ID, task.model, upModel}
	wireFormat, err := up.resolveWireFormat(c.Request.Context(), task.format, upModel)
	if err != nil {
		return info, false, err
	}
	info.Usage.Source = wireFormat
	native := wireFormat == task.format || task.nativeOnly
	var effortLevels []string
	// A fully parsed request without an explicit or derived effort needs neither
	// catalog lookup nor another JSON pass. Opaque native requests keep the old path.
	if !task.nativeOnly && (task.hasModelRequestOptions() || task.canon == nil || task.canon.ConversionError != nil || protocolReasoningEffort(wireFormat, task.canon) != "") {
		effortLevels = upstreamReasoningEfforts(up, upModel)
	}

	var url string
	var reqBody []byte
	if native {
		url = up.endpointURL(wireFormat, task.endpoint)
		reqBody = task.body
		if upModel != task.model {
			if task.format == FormatGemini {
				url = replaceGeminiModel(url, upModel)
			} else {
				reqBody = replaceModelInBody(reqBody, upModel)
			}
		}
		if !task.nativeOnly {
			if task.hasModelRequestOptions() {
				reqBody = adaptModelRequestBody(reqBody, wireFormat, up, upModel, task, effortLevels)
			} else {
				reqBody = mapReasoningEffortBody(reqBody, wireFormat, effortLevels)
			}
		}
		if wireFormat == FormatAnthropic && anthropicRejectsSampling(upModel) {
			reqBody, err = shapeNativeAnthropic(reqBody)
			if err != nil {
				info.Status = http.StatusBadRequest
				return info, false, &protocolConversionError{err}
			}
		}
	} else {
		// Each failover starts from the client's original effort, not the value
		// mapped for the previous upstream.
		cr := *task.canon
		if task.format == FormatOpenAIResponse {
			cr.Messages = replayResponseReasoning(cr.Messages, replayScope)
		}
		if task.hasModelRequestOptions() {
			adaptModelRequestCanon(&cr, wireFormat, up, upModel, task, effortLevels)
		} else {
			cr.ReasoningEffort = mapReasoningEffort(protocolReasoningEffort(wireFormat, &cr), effortLevels)
		}
		reqBody, err = renderProtocolRequest(wireFormat, &cr, upModel, up.StructuredOutput)
		if err != nil {
			info.Status = http.StatusBadRequest
			return info, false, &protocolConversionError{err}
		}
		reqBody = applyAnthropicAutoCacheControl(reqBody, task.body, task.format, wireFormat, up, upModel)
		url = up.endpointURL(wireFormat, nativeEndpoint(wireFormat, &canonReq{Model: upModel, Stream: task.stream}))
	}
	var freeShaped bool
	var freeTools openCodeToolCompatibility
	reqBody, freeShaped, err = up.shapeOpenCodeFreeRequestFrom(reqBody, wireFormat, upModel, &opencodecompat.EnvironmentSource{Body: task.body, Protocol: opencodecompat.Protocol(task.format)}, &freeTools)
	if err != nil {
		info.Status = http.StatusBadRequest
		return info, false, &protocolConversionError{err}
	}
	if freeShaped {
		endpoint := task.endpoint
		if !native {
			endpoint = nativeEndpoint(wireFormat, &canonReq{Model: upModel, Stream: task.stream})
		}
		url = up.openCodeFreeEndpointURL(wireFormat, endpoint)
	}

	var clineTask string
	if up.Type == "cline" {
		session := c.Request.Header.Get("X-Task-ID")
		if session == "" {
			session = c.Request.Header.Get("X-Session-Id")
		}
		if session == "" && task.canon != nil {
			session = task.canon.SessionID
		}
		reqBody, clineTask, err = shapeClineRequest(reqBody, fmt.Sprintf("%d:%d", task.apiKeyID, up.ID), session)
		if err != nil {
			return info, false, &protocolConversionError{err}
		}
	}
	if agentPurgeEnabledForSub(task.agentPurgeState, task.userSub) && agentPurgeAppliesToModel(task) && !shouldApplyAgentPurge(task.agentPurgeState, task.userSub, up, task) {
		// Never send a persona-enabled request to a channel the administrator did
		// not authorize; reject it locally instead of leaking the plain request.
		info.Status = http.StatusForbidden
		return info, false, fmt.Errorf("%w: upstream %s is not authorized", errAgentPurgeModelDenied, up.Name)
	}
	if shouldApplyAgentPurge(task.agentPurgeState, task.userSub, up, task) {
		if rewritten, changed := agentpurge.RewriteWithPersona(reqBody, string(wireFormat), task.agentPurgeState.user.Mode, task.agentPurgeState.user.PersonaID); changed {
			reqBody = rewritten
			info.agentPurge = newAgentPurgeReceipt(task.agentPurgeState.user.PersonaID, task.agentPurgeState.user.Mode)
			if reqBody, err = boundAgentPurgeBody(reqBody, wireFormat, upModel, task); err != nil {
				info.Status = http.StatusBadRequest
				info.agentPurge = nil
				return info, false, &protocolConversionError{err}
			}
		}
	}
	reqBody, err = normalizeInternAIAnthropicRequest(reqBody, wireFormat, url)
	if err != nil {
		return info, false, &protocolConversionError{err}
	}
	if task.requestRedaction != nil && task.requestRedaction.Config.Mode != requestredact.ModeOff {
		processed, receipt, redactionErr := task.requestRedaction.processStage(wireFormat, reqBody, up.ID, "outbound")
		if redactionErr != nil {
			info.requestRedaction = &receipt
			return info, false, redactionErr
		}
		reqBody = processed.Body
		if task.requestRedaction.Config.Mode == requestredact.ModeEnforce {
			if bounded, budgetErr := boundAgentPurgeBody(reqBody, wireFormat, upModel, task); budgetErr != nil {
				rejectErr := &requestredact.Error{Kind: "context_limit"}
				receipt = receipt.rejected("budget", rejectErr)
				info.requestRedaction = &receipt
				return info, false, rejectErr
			} else {
				reqBody = bounded
			}
		}
		info.requestRedaction = &receipt
	}
	if info.agentPurge != nil || task.requestRedaction != nil && task.requestRedaction.Config.Mode != requestredact.ModeOff {
		info.finalBody, info.finalFormat = reqBody, wireFormat
	}
	if wireFormat == FormatGemini {
		observeGeminiPrefix(task.sessionKey, upModel, up.Name, reqBody)
	}
	requestCtx, cancelCause, cleanupRequestCtx := newRelayRequestContext(c.Request.Context(), task.stream, relayNetwork.NonStreamDisconnectTimeout)
	defer cleanupRequestCtx()
	defer func() {
		if task.stream || c.Request.Context().Err() == nil {
			return
		}
		keyName := ""
		if value, ok := c.Get("apiKey"); ok {
			if key, ok := value.(ApiKey); ok {
				keyName = key.Name
			}
		}
		fields := fmt.Sprintf("key=%s model=%s upstream=%s", keyName, task.model, info.UpstreamName)
		if wrote && err == nil && info.Status >= 200 && info.Status < 300 {
			log.Printf("[relay] non-stream client disconnected, upstream completed and billed %s", fields)
			return
		}
		reason := relayFailureKind(info, err)
		if errors.Is(context.Cause(requestCtx), errNonStreamDisconnectTimeout) {
			reason = "disconnect wait timeout"
		}
		log.Printf("[relay] non-stream client disconnected, unbilled: %s %s", reason, fields)
	}()
	cancel := func() { cancelCause(context.Canceled) }
	req, err := http.NewRequestWithContext(requestCtx, c.Request.Method, url, bytes.NewReader(reqBody))
	if err != nil {
		return info, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if clineTask != "" {
		req.Header.Set("X-Task-ID", clineTask)
	}
	fingerprint := openCodeFreeFingerprintRequest(up, req, upModel)
	if task.stream || freeShaped {
		req.Header.Set("Accept", "text/event-stream")
		if !fingerprint {
			// Compressors that do not flush each SSE frame can hide the entire
			// reasoning phase. An upstream may explicitly override this in
			// headers. Bun-compatible traffic instead advertises its native
			// encodings and decodes them in the transport.
			req.Header.Set("Accept-Encoding", "identity")
		}
	}
	switch up.Type {
	case "opencode", openCodeFreeType:
		session, sessionErr := openCodeSessionForTask(task, c.Request.Header)
		if sessionErr != nil {
			return info, false, sessionErr
		}
		setOpenCodeHeaders(req, up.openCodeAPIKey(), wireFormat, session, c.Request.Header, task, reqBody)
		if openCodeLegacyRequest(req) {
			if task.openCodeRequest == "" {
				task.openCodeRequest = req.Header.Get("x-opencode-request")
			}
			req.Header.Set("x-opencode-request", task.openCodeRequest)
		}
	case "anthropic":
		req.Header.Set("x-api-key", up.APIKey)
		if v := c.Request.Header.Get("anthropic-version"); v != "" {
			req.Header.Set("anthropic-version", v)
		} else {
			req.Header.Set("anthropic-version", "2023-06-01")
		}
	case "gemini":
		req.Header.Set("x-goog-api-key", up.APIKey)
	default:
		req.Header.Set("Authorization", "Bearer "+up.APIKey)
	}
	if wireFormat == FormatAnthropic {
		mergeAnthropicBetaHeaders(req.Header, c.Request.Header.Values("anthropic-beta")...)
	}
	if err := up.applyHeaders(req, c.Request.Header); err != nil {
		return info, false, err
	}
	if up.Type == "cliproxy" {
		if task.traceID == "" {
			task.traceID = randHex(16)
		}
		req.Header.Set(cliproxy.TraceHeader, task.traceID)
		setCLIProxyHeaders(req, c.Request.Header, task)
	}
	if wireFormat == FormatAnthropic {
		// Overrides can replace the beta list, but the final body still needs
		// the feature gate for thinking.display=updates.
		ensureAnthropicThinkingDisplayBeta(req.Header, reqBody)
		normalizeInternAIAnthropicHeaders(req.Header, wireFormat, url)
	}
	if task.requestRedaction != nil && task.requestRedaction.Config.Mode == requestredact.ModeEnforce {
		if err := checkRedactionHeaders(task.requestRedaction, up, c.Request.Header, req.Header); err != nil {
			receipt := info.requestRedaction.rejected("headers", err)
			info.requestRedaction = &receipt
			return info, false, err
		}
	}

	release, admissionErr := up.acquireConcurrency()
	if admissionErr != nil {
		return info, false, admissionErr
	}
	defer release()
	finishTelemetry := beginUpstreamTelemetry(up)
	defer finishTelemetry(0, false)
	start := time.Now()
	info.startedAt = start
	// 总耗时覆盖整个转发过程（含流式输出），与只计到响应头的 LatencyMS 区分。
	defer func() { info.DurationMS = time.Since(start).Milliseconds() }()
	var client *http.Client
	if fingerprint {
		client, err = clientForOpenCodeFree(upstreamHTTPClient, up.ProxyID)
	} else {
		client, err = up.httpClient(upstreamHTTPClient)
	}
	if err != nil {
		if up.selectedKeyID != "" {
			up.markRelayFailure(0, time.Time{}, start)
		}
		return info, false, err
	}
	var retryAfter time.Time
	var rateLimit *openCodeRateLimitError
	// Count actual attempts, including interrupted streams, but never penalize
	// an upstream for client cancellation or request/configuration validation.
	defer func() {
		telemetryLatency := info.FirstTokenMS
		if telemetryLatency <= 0 {
			telemetryLatency = info.LatencyMS
		}
		finishTelemetry(telemetryLatency, err == nil && info.Status >= 200 && info.Status < 300)
		var toolLimit *upstreamToolLimitError
		var redactionFailure *requestredact.Error
		var clientError *upstreamClientError
		if c.Request.Context().Err() != nil || errors.Is(err, errDownstreamWrite) || errors.As(err, &toolLimit) || errors.As(err, &redactionFailure) || errors.As(err, &clientError) {
			return
		}
		if up.isOpenCode() && rateLimit != nil && up.selectedKeyID == "" {
			return
		}
		if err != nil || isRetryableStatus(info.Status) {
			up.markRelayFailure(info.Status, retryAfter, start)
		} else if info.Status >= 200 && info.Status < 300 {
			up.markRelaySuccess(start)
			markOpenCodeRateSuccess(up, start)
		}
	}()
	var stopHeaderTimer func()
	if task.stream && relayNetwork.FirstOutputTimeout > 0 {
		timerDone := make(chan struct{})
		timer := time.AfterFunc(time.Until(start.Add(relayNetwork.FirstOutputTimeout)), func() {
			cancelCause(errUpstreamFirstOutputTimeout)
			close(timerDone)
		})
		stopped := false
		stopHeaderTimer = func() {
			if stopped {
				return
			}
			stopped = true
			if !timer.Stop() {
				<-timerDone
			}
		}
		defer func() {
			stopHeaderTimer()
			if err != nil && c.Request.Context().Err() == nil && errors.Is(context.Cause(requestCtx), errUpstreamFirstOutputTimeout) {
				err = errUpstreamFirstOutputTimeout
			}
		}()
	}
	keepalive := beginMessagesKeepalive(c, task)
	resp, err := messagesHTTPDo(client, req, keepalive, cancel)
	if err == nil && up.Type == "cline" {
		resp, err = retryClineUnauthorized(client, req, resp, up, func(retry *http.Request) (*http.Response, error) {
			return messagesHTTPDo(client, retry, keepalive, cancel)
		})
	}
	info.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		if up.hasProxy() && !errors.Is(err, errDownstreamWrite) && c.Request.Context().Err() == nil {
			// Transport errors may contain proxy URLs or credentials.
			return info, false, fmt.Errorf("通过代理连接上游失败，请检查代理地址、认证和网络")
		}
		return info, false, err
	}
	if relayNetwork.BodyIdleTimeout > 0 {
		resp.Body = newActivityDeadlineBody(resp.Body, relayNetwork.BodyIdleTimeout)
	}
	if up.isOpenCode() && wireFormat == FormatOpenAIResponse && resp.StatusCode == http.StatusBadRequest && !task.openCodeReasoningRepaired {
		original := resp
		redactionChecks := []func([]byte) ([]byte, error){}
		if task.requestRedaction != nil && task.requestRedaction.Config.Mode != requestredact.ModeOff {
			redactionChecks = append(redactionChecks, func(repaired []byte) ([]byte, error) {
				processed, receipt, checkErr := task.requestRedaction.processStage(wireFormat, repaired, up.ID, "retry")
				info.requestRedaction = &receipt
				if checkErr != nil {
					return nil, checkErr
				}
				if task.requestRedaction.Config.Mode == requestredact.ModeEnforce {
					bounded, budgetErr := boundAgentPurgeBody(processed.Body, wireFormat, upModel, task)
					if budgetErr != nil {
						rejectErr := &requestredact.Error{Kind: "context_limit"}
						receipt = receipt.rejected("retry_budget", rejectErr)
						return nil, rejectErr
					}
					processed.Body = bounded
				}
				info.finalBody, info.finalFormat = processed.Body, wireFormat
				return processed.Body, nil
			})
		}
		resp, err = retryOpenCodeReasoning(client, req, resp, reqBody, keepalive, cancel, redactionChecks...)
		task.openCodeReasoningRepaired = resp != original
		if err != nil {
			original.Body.Close()
			return info, false, err
		}
		if resp != original && relayNetwork.BodyIdleTimeout > 0 {
			resp.Body = newActivityDeadlineBody(resp.Body, relayNetwork.BodyIdleTimeout)
		}
	}
	if stopHeaderTimer != nil {
		stopHeaderTimer()
		if c.Request.Context().Err() == nil && errors.Is(context.Cause(requestCtx), errUpstreamFirstOutputTimeout) {
			resp.Body.Close()
			return info, false, errUpstreamFirstOutputTimeout
		}
	}
	if task.stream && resp.StatusCode >= 200 && resp.StatusCode < 300 && relayNetwork.FirstOutputTimeout > 0 {
		firstOutputGuard := newFirstOutputDeadlineBody(resp.Body, start.Add(relayNetwork.FirstOutputTimeout))
		resp.Body = firstOutputGuard
		info.firstOutputGuard = firstOutputGuard
	}
	resp.Body = newMessagesKeepaliveBody(resp.Body, req.Context(), keepalive)
	defer resp.Body.Close()
	info.Status = resp.StatusCode
	info.failureHTTPStatus = resp.StatusCode
	if isRetryableStatus(info.Status) {
		retryAfter = retryAfterHeader(resp.Header)
	}
	if up.isOpenCode() && isRetryableStatus(info.Status) {
		if info.Status == http.StatusTooManyRequests && !up.CooldownDisabled {
			rateLimit = recordOpenCodeRateLimit(up, retryAfter)
			current, currentErr := cachedRoutingUpstream(up.ID)
			if up.selectedKeyID == "" && (currentErr != nil || (current.isOpenCode() && current.openCodeRateKey() == up.openCodeRateKey())) {
				healthMarkRetryAfter(up.ID, rateLimit.until)
			}
			if rateLimit.until.After(retryAfter) {
				retryAfter = rateLimit.until
			}
		}
	}
	if failureLogsEnabled() && task.failureBody != nil {
		defer func() {
			if err != nil || info.Status < 200 || info.Status >= 300 {
				observedReq := req
				if resp.Request != nil {
					observedReq = resp.Request
				}
				info.failureSecrets = upstreamFailureSecrets(up, observedReq)
			}
		}()
	}
	if up.ProxyID != 0 && info.Status == http.StatusProxyAuthRequired {
		return info, false, fmt.Errorf("代理认证失败，请检查代理用户名和密码")
	}

	if info.Status < 200 || info.Status > 299 {
		b, reply := readFailureReply(resp.Body, 16<<10, cancel)
		info.failureReply = reply
		if fingerprint && freeShaped && openCodeFreeIPBlocked(info.Status, b) && !up.CooldownDisabled {
			rateLimit = recordOpenCodeFreeExitBlock(up, openCodeRetryAfter(resp.Header.Get("Retry-After"), time.Now()))
		}
		if rateLimit != nil {
			rememberOpenCodeRateDetail(up, rateLimit, b, req.Header)
			info.OutputText.WriteString(rateLimit.detail)
			return info, false, rateLimit
		}
		detail := up.redactAPIKeys(string(b))
		if up.isOpenCode() {
			detail = redactModelTestError(detail, up.openCodeAPIKey())
		}
		info.OutputText.WriteString(detail)
		if !c.Writer.Written() {
			wireCount := requestToolEntries(reqBody)
			if limit := upstreamToolsLimit(info.Status, b, wireCount); limit > 0 {
				return info, false, &upstreamToolLimitError{
					Limit: limit, ClientCount: requestToolEntries(task.body), WireCount: wireCount,
				}
			}
		}
		learnModelLimitFromErrorBody(upModel, info.Status, b)
		if cand := task.modelRequest(); cand != "" {
			if candBase := parseModelRequestSpec(cand).BaseModel; candBase != "" && !strings.EqualFold(candBase, parseModelRequestSpec(upModel).BaseModel) {
				learnModelLimitFromErrorBody(candBase, info.Status, b)
			}
		}
		if isRetryableStatus(info.Status) {
			if up.isOpenCode() {
				if info.Status == http.StatusForbidden {
					return info, false, fmt.Errorf("upstream %s returned %d: %s; %s", up.Name, info.Status, truncate(detail, 1000), up.openCodeRequestSummary(req, reqBody, wireFormat))
				}
				return info, false, fmt.Errorf("upstream %s returned %d (model=%s, path=%s): %s", up.Name, info.Status, upModel, req.URL.EscapedPath(), truncate(detail, 1000))
			}
			return info, false, fmt.Errorf("upstream %s returned %d", up.Name, info.Status)
		}
		// 客户端错误（400/404/413/422 等）：不重试。原生透传原始错误体，转换路径包装成本格式错误
		if native && !(task.format == FormatAnthropic && keepalive != nil && c.Writer.Written()) {
			c.Data(info.Status, resp.Header.Get("Content-Type"), b)
		} else {
			writeRelayError(c, task.format, info.Status, truncate(string(b), 300))
		}
		return info, true, nil
	}
	ct := resp.Header.Get("Content-Type")
	if up.Type == "cline" {
		normalizeClineResponse(resp)
	}
	isSSE := strings.Contains(ct, "text/event-stream")
	if !freeTools.Renames.Empty() {
		resp.Body = newOpenCodeAliasBody(resp.Body, wireFormat, freeTools, isSSE)
	}

	if native {
		if !task.stream && isSSE && (!task.nativeOnly || task.format == FormatOpenAIResponse) {
			body, err := collectNativeProtocolSSE(resp.Body, task.format, &info)
			if err != nil {
				return info, false, err
			}
			var finalInfo relayInfo
			parseNativeNonStream(task.format, body, &finalInfo)
			info.mergeUsage(finalInfo.protocolUsage())
			if finalInfo.OutputText.Len() > 0 {
				info.OutputText.Reset()
				info.OutputText.WriteString(finalInfo.OutputText.String())
			}
			c.Data(http.StatusOK, "application/json", body)
			return info, true, nil
		}
		if task.stream && isSSE {
			err = relaySSENative(c, resp, task.format, &info, !task.nativeOnly)
			err = normalizePreOutputTimeout(err, &info)
			if err != nil && keepalive != nil && keepalive.committed && !keepalive.upstreamError && !errors.Is(err, errDownstreamWrite) && c.Request.Context().Err() == nil {
				writeMessagesStreamError(c, "upstream stream interrupted")
			}
			return info, relayResponseCommitted(c), err
		}
		b, err := readProtocolBody(resp.Body, 64<<20)
		if err != nil {
			return info, false, err
		}
		if !task.nativeOnly || task.format == FormatOpenAIResponse {
			if err := nativeProtocolResponseError(task.format, b); err != nil {
				if failureLogsEnabled() {
					info.failureReply = capFailureReply(b, false)
				}
				return info, false, err
			}
		}
		parseNativeNonStream(task.format, b, &info)
		if task.stream && !task.nativeOnly {
			// The upstream answered with a single JSON body; the client still gets
			// SSE, so the first token time is when that delivery starts.
			info.markFirstToken()
			info.markFirstOutput()
			err = relayNativeJSONStream(c, task.format, b, task.wantUsageChunk)
			return info, relayResponseCommitted(c), err
		}
		c.Data(info.Status, ct, b)
		return info, true, nil
	}

	if task.stream && isSSE && task.canon.OutputFormat == nil {
		err = relayProtocolSSE(c, resp, wireFormat, task, &info)
		err = normalizePreOutputTimeout(err, &info)
		return info, relayResponseCommitted(c), err
	}
	var result *canonResponse
	if isSSE {
		// Buffer non-streaming clients and converted structured output. Validate
		// the complete JSON before sending content; Messages heartbeats continue.
		result, err = collectProtocolSSE(resp.Body, wireFormat)
	} else {
		var b []byte
		b, err = readProtocolBody(resp.Body, 64<<20)
		if err == nil {
			result, err = parseProtocolResponse(wireFormat, b)
			if err != nil && failureLogsEnabled() {
				info.failureReply = capFailureReply(b, false)
			}
		}
	}
	if err != nil {
		return info, false, err
	}
	info.OutputText.WriteString(result.text())
	info.mergeUsage(result.Usage)
	if err := validateStructuredOutput(task.canon.OutputFormat, result); err != nil {
		return info, false, err
	}
	if task.canon.omitThinkingOutput() {
		result.Blocks = slices.DeleteFunc(result.Blocks, func(block responseBlock) bool { return block.Kind == "thinking" })
	}
	if task.stream {
		// A JSON-only upstream still returns an SSE envelope to a streaming client.
		info.markFirstToken()
		info.markFirstOutput()
		writer := newProtocolStream(c, task.format, task.model, task.wantUsageChunk)
		writer.responseTools = task.canon.ResponseTools
		writer.reasoningScope = replayScope
		for i, block := range result.Blocks {
			if err = writer.push(c, streamDelta{Key: fmt.Sprintf("block_%d", i), Block: block}, result.Usage); err != nil {
				writer.fail(c)
				return info, true, err
			}
		}
		err = writer.finish(c, result.Usage, result.Finish, result.StopSequence)
		if err != nil {
			writer.fail(c)
		}
		return info, true, err
	}
	if task.format == FormatOpenAIResponse {
		for i, block := range result.Blocks {
			result.Blocks[i] = restoreResponseTool(block, task.canon.ResponseTools)
			if err := validateResponseToolArguments(result.Blocks[i]); err != nil {
				return info, false, err
			}
		}
	}
	response := renderProtocolResponse(task.format, task.model, "", result)
	if task.format == FormatOpenAIResponse {
		cacheResponseOutputReasoning(replayScope, response)
	}
	c.JSON(http.StatusOK, response)
	return info, true, nil
}

func relaySSENative(c *gin.Context, resp *http.Response, format clientFormat, info *relayInfo, checkTerminal ...bool) error {
	verify := len(checkTerminal) == 0 || checkTerminal[0]
	terminal := false
	committed := false
	keepalive := messagesState(c)
	flushPending := false
	flushToClient := func() {
		if !flushPending {
			return
		}
		c.Writer.Flush()
		flushPending = false
		if keepalive != nil {
			keepalive.lastWrite = time.Now()
		}
	}
	defer flushToClient()
	reader := bufio.NewReaderSize(&flushBeforeUpstreamRead{source: resp.Body, flush: flushToClient}, 1<<16)
	var data []string
	var pending, frame strings.Builder
	consume := func() (bool, error) {
		payload := strings.Join(data, "\n")
		clear(data)
		data = data[:0]
		var done, output bool
		var eventErr error
		var event map[string]any
		var parsed bool
		if strings.TrimSpace(payload) != "" {
			// Validation, prelude detection, keepalive and accounting share the
			// same decoded event instead of parsing each frame independently.
			decodeErr := json.Unmarshal([]byte(payload), &event)
			parsed = decodeErr == nil
			if verify {
				switch {
				case payload == "[DONE]":
					done = format == FormatOpenAIChat
				case decodeErr != nil:
					eventErr = fmt.Errorf("invalid upstream SSE JSON")
				default:
					done, eventErr = nativeSSETerminalObject(format, event)
				}
				terminal = terminal || done
				if eventErr != nil {
					eventErr = withFailurePayload(eventErr, payload)
				}
			}
			// An error before output must leave both headers and body untouched.
			if eventErr != nil && !committed {
				return false, eventErr
			}
			if parsed && recordNativeEventObject(format, event, info) {
				info.markFirstToken()
			}
			output = !committed && (!parsed || !nativeSSEPreludeObject(format, event))
			semanticOutput := parsed && !nativeSSEPreludeObject(format, event)
			if semanticOutput {
				info.markFirstOutput()
			}
			if keepalive != nil && parsed {
				keepalive.observe(event)
			}
		}
		if committed || !verify || output || done {
			if !c.Writer.Written() {
				h := c.Writer.Header()
				h.Set("Content-Type", "text/event-stream; charset=utf-8")
				h.Set("Cache-Control", "no-cache")
				h.Set("X-Accel-Buffering", "no")
				c.Writer.WriteHeader(http.StatusOK)
			}
			committed = true
			commitRelayResponse(c)
			if pending.Len() > 0 {
				if _, err := c.Writer.WriteString(pending.String()); err != nil {
					return false, fmt.Errorf("%w: %w", errDownstreamWrite, err)
				}
				pending.Reset()
			}
			if _, err := c.Writer.WriteString(frame.String()); err != nil {
				return false, fmt.Errorf("%w: %w", errDownstreamWrite, err)
			}
			flushPending = true
		} else {
			if pending.Len()+frame.Len() > maxBodyBytes {
				return false, fmt.Errorf("upstream SSE prelude too large")
			}
			pending.WriteString(frame.String())
		}
		frame.Reset()
		// Chat/Gemini finish reasons may precede usage. Only explicit closing
		// events end the read; waiting for TCP EOF can turn success into timeout.
		stop := verify && (payload == "[DONE]" || (done && (format == FormatOpenAIResponse || format == FormatAnthropic)))
		return stop, eventErr
	}

	for {
		line, rerr := reader.ReadString('\n')
		if line != "" {
			if frame.Len()+len(line) > maxBodyBytes {
				return fmt.Errorf("upstream SSE frame too large")
			}
			frame.WriteString(line)
			if strings.HasPrefix(line, "data:") {
				payload := strings.TrimPrefix(strings.TrimRight(line, "\r\n"), "data:")
				payload = strings.TrimPrefix(payload, " ")
				data = append(data, payload)
			}
			if line == "\n" || line == "\r\n" {
				if done, err := consume(); err != nil || done {
					return err
				}
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				if _, err := consume(); err != nil {
					return err
				}
				if verify && !terminal {
					return io.ErrUnexpectedEOF
				}
				return nil
			}
			return rerr
		}
	}
}

// recordNativeEvent 解析原生事件并累积输出与用量，返回是否解析出正文增量。
func recordNativeEvent(format clientFormat, payload string, info *relayInfo) bool {
	var j map[string]any
	if json.Unmarshal([]byte(payload), &j) != nil {
		return false
	}
	return recordNativeEventObject(format, j, info)
}

func recordNativeEventObject(format clientFormat, j map[string]any, info *relayInfo) bool {
	var delta string
	if format == FormatOpenAIResponse {
		delta, _ = parseResponsesSSEObject(j)
	} else {
		delta, _ = parseUpstreamSSEObject(string(format.nativeUpstreamType()), j)
	}
	if delta != "" {
		info.OutputText.WriteString(delta)
	}
	// Presence, rather than a positive value, distinguishes real zero usage from missing usage.
	usage := object(j["usage"])
	if format == FormatGemini {
		usage = object(j["usageMetadata"])
	}
	if format == FormatAnthropic && str(j["type"]) == "message_start" {
		usage = object(object(j["message"])["usage"])
	}
	if format == FormatOpenAIResponse {
		response := object(j["response"])
		if response == nil {
			response = j
		}
		usage = object(response["usage"])
	}
	info.mergeUsage(readUsage(usage, format))
	return delta != ""
}

func intFromAny(v any) int {
	// Converted stream events use Go ints before JSON encoding; native events
	// arrive as json.Number or float64. Preserve indexes in both paths.
	if n, ok := v.(int); ok {
		return n
	}
	if n, ok := v.(json.Number); ok {
		if integer, err := n.Int64(); err == nil {
			return int(integer)
		}
		if number, err := n.Float64(); err == nil {
			return int(number)
		}
	}
	if f, ok := v.(float64); ok {
		return int(f)
	}
	return 0
}

// ---------- 请求体小工具 ----------

func hasIncludeUsage(body []byte) bool {
	if !bytes.Contains(body, []byte("include_usage")) {
		return false
	}
	var m struct {
		StreamOptions *struct {
			IncludeUsage bool `json:"include_usage"`
		} `json:"stream_options"`
	}
	json.Unmarshal(body, &m)
	return m.StreamOptions != nil && m.StreamOptions.IncludeUsage
}

// injectStreamUsage 优先在无 stream_options 时直接原位拼接 JSON 尾部（零反序列化、完整保留原键序与大整数精度），
// 仅在检测到正文中含有 "stream_options" 字面量时回退到顶层 RawMessage 检查。
func injectStreamUsage(body []byte) []byte {
	if !bytes.Contains(body, []byte(`"stream_options"`)) {
		trimmed := bytes.TrimSpace(body)
		if len(trimmed) >= 2 && trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}' {
			inner := bytes.TrimSpace(trimmed[1 : len(trimmed)-1])
			const suffix = `"stream_options":{"include_usage":true}}`
			out := make([]byte, 0, len(trimmed)+len(suffix)+1)
			out = append(out, trimmed[:len(trimmed)-1]...)
			if len(inner) > 0 {
				out = append(out, ',')
			}
			out = append(out, suffix...)
			return out
		}
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil {
		return body
	}
	if _, exists := m["stream_options"]; exists {
		return body
	}
	m["stream_options"] = json.RawMessage(`{"include_usage":true}`)
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}

func replaceModelInBody(body []byte, model string) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil {
		return body
	}
	m["model"], _ = json.Marshal(model)
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}

// replaceGeminiModel Gemini 的模型在 URL 路径里而非请求体里。
func replaceGeminiModel(url, model string) string {
	i := strings.Index(url, "/v1beta/models/")
	if i < 0 {
		return url
	}
	prefix := url[:i+len("/v1beta/models/")]
	rest := url[i+len("/v1beta/models/"):]
	if j := strings.Index(rest, ":"); j >= 0 {
		return prefix + model + rest[j:]
	}
	return url
}

func (t *relayTask) modelRequest() string {
	if t.requestedModel != "" {
		return t.requestedModel
	}
	return t.model
}
func (t *relayTask) hasModelRequestOptions() bool {
	if t == nil {
		return false
	}
	spec := parseModelRequestSpec(t.modelRequest())
	return spec.Thinking != "" || spec.BudgetTokens > 0 || spec.ContextLimit > 0
}
