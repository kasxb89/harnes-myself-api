package router

// This opt-in test server is a fresh synthetic joint fixture. It never loads a
// production DB, credential, old scope/control or live supplier transport.
import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const jointSwitchScope = "e7687c97-1e20-47f4-994a-51f5b8b8426b"
const jointSwitchBase = "ca5ad0dc247a594b1ca0568b4efac44cc8e5526b"
const jointSwitchLogicalOrigin = "https://8.133.202.230"
const jointSwitchModel = "yunshu-flash"

// Names and arguments come only from the client owner's reviewed plan; no
// guessed tool is emitted. The corresponding tool must also be in the SDK body.
type jointSwitchToolStep struct {
	Label                  string         `json:"label"`
	TriggerContains        string         `json:"trigger_contains"`
	ToolName               string         `json:"tool_name"`
	Arguments              map[string]any `json:"arguments"`
	ExpectedResultContains string         `json:"expected_result_contains"`
	FinalText              string         `json:"final_text"`
}
type jointSwitchFault struct {
	TriggerContains string `json:"trigger_contains"`
	Kind            string `json:"kind"`
}
type jointSwitchPlan struct {
	HumanMarker    string                `json:"human_marker"`
	Faults         []jointSwitchFault    `json:"faults"`
	Steps          []jointSwitchToolStep `json:"steps"`
	HistoryMarkers []string              `json:"history_markers"`
}
type jointSwitchFixture struct {
	mu                               sync.Mutex
	modelMu                          sync.Mutex
	root, stage, version, controlKey string
	plan                             *jointSwitchPlan
	step                             int
	pending                          string
	activeModelRequestID             string
	turnSHA                          string
	turn                             int
	revision                         int
	auditFailed                      bool
	seq, requests, providerPosts     int
	f                                *h3RouterFixture
	stop                             context.CancelFunc
}

func jointSwitchSHA(raw []byte) string { d := sha256.Sum256(raw); return hex.EncodeToString(d[:]) }
func jointSwitchWrite(path string, value any) error {
	raw, err := common.Marshal(value)
	if err != nil {
		return err
	}
	fd, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err = fd.Write(append(raw, '\n')); err == nil {
		err = fd.Sync()
	}
	closeErr := fd.Close()
	if err == nil {
		err = closeErr
	}
	return err
}
func (s *jointSwitchFixture) event(name string, value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	return jointSwitchWrite(filepath.Join(s.root, "events", fmt.Sprintf("%06d-%s.json", s.seq, name)), map[string]any{"at": time.Now().UnixNano(), "scope": jointSwitchScope, "event": name, "detail": value, "synthetic_only": true})
}
func jointSwitchJSON(w http.ResponseWriter, status int, value any) {
	raw, err := common.Marshal(value)
	if err != nil {
		http.Error(w, "fixture serialization error", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
func (s *jointSwitchFixture) publish(stage string) (string, error) {
	snapshot, err := model.GetModelConfigurationSnapshot(jointSwitchModel)
	if err != nil {
		return "", err
	}
	if len(snapshot.Entries) != 1 {
		return "", fmt.Errorf("fixture model missing")
	}
	entry := snapshot.Entries[0]
	def := entry.Definition
	maximum, channel := 8192, 2201
	if stage != "A" {
		maximum, channel = 4096, 2202
	}
	def.Kind = "text"
	def.DisplayName = jointSwitchModel
	def.Enabled = true
	def.ContextWindow = common.GetPointer(131072)
	def.MaxOutputTokens = common.GetPointer(maximum)
	def.DefaultOutputTokens = common.GetPointer(maximum)
	def.BudgetField = "max_tokens"
	def.Parameters = nil
	routeStage := "A"
	if stage != "A" {
		routeStage = "B"
	}
	def.Routes = []model.ModelConfigurationRoute{{ChannelID: channel, Group: "default", UpstreamModel: "synthetic-flash-" + routeStage, Enabled: true, TextProtocol: "openai"}}
	if s.revision > 0 {
		def.Source = fmt.Sprintf("Synthetic joint revision %d", s.revision)
	}
	def.Pricing = model.PricingValues{"ModelPrice": float64(.01)}
	def.Source = fmt.Sprintf("Synthetic joint local fixture revision %d: declared test capacity/tariff, not supplier capabilities or prices", s.revision)
	if err = model.SaveModelConfigurationDraft(snapshot.Revision, entry.BaseVersion, def); err != nil {
		return "", err
	}
	snapshot, err = model.GetModelConfigurationSnapshot(jointSwitchModel)
	if err != nil {
		return "", err
	}
	if err = model.PublishModelConfigurations(snapshot.Revision, []string{jointSwitchModel}, ""); err != nil {
		return "", err
	}
	records, err := model.CurrentPublishedModelConfigurations()
	if err != nil {
		return "", err
	}
	version := model.ModelExecutionConfigurationVersion(jointSwitchModel, records[jointSwitchModel])
	if len(version) != 64 {
		return "", fmt.Errorf("fixture version unavailable")
	}
	return version, nil
}
func (s *jointSwitchFixture) finance(requestID string) (map[string]any, error) {
	var user model.User
	if err := s.f.db.First(&user, 792).Error; err != nil {
		return nil, err
	}
	var tokens []model.Token
	if err := s.f.db.Where("user_id = ?", 792).Order("id").Find(&tokens).Error; err != nil {
		return nil, err
	}
	tokenRows := make([]map[string]any, 0, len(tokens))
	for _, token := range tokens {
		tokenRows = append(tokenRows, map[string]any{"id": token.Id, "remain_quota": token.RemainQuota, "used_quota": token.UsedQuota, "unlimited": token.UnlimitedQuota, "status": token.Status})
	}
	var consumes []model.Log
	query := s.f.logDB.Where("user_id = ? AND type = ?", 792, model.LogTypeConsume)
	fundingQuery := s.f.db.Where("user_id = ? AND purpose = ?", 792, "relay")
	if requestID != "" {
		query = query.Where("request_id = ?", requestID)
		fundingQuery = fundingQuery.Where("request_id = ?", requestID)
	}
	if err := query.Order("id").Find(&consumes).Error; err != nil {
		return nil, err
	}
	receipts := make([]map[string]any, 0, len(consumes))
	total := 0
	for _, row := range consumes {
		total += row.Quota
		receipts = append(receipts, map[string]any{"id": row.Id, "request_id": row.RequestId, "token_id": row.TokenId, "quota": row.Quota, "channel_id": row.ChannelId, "model": row.ModelName, "input_tokens": row.PromptTokens, "output_tokens": row.CompletionTokens})
	}
	var funding []model.WalletFundingRequest
	if err := fundingQuery.Order("id").Find(&funding).Error; err != nil {
		return nil, err
	}
	funds := make([]map[string]any, 0, len(funding))
	eventRows := make([]map[string]any, 0)
	for _, row := range funding {
		funds = append(funds, map[string]any{"id": row.ID, "request_id": row.RequestID, "purpose": row.Purpose, "model": row.ModelName, "initial_model": row.InitialModelName, "channel_id": row.ChannelID, "quota": row.Quota, "last_event_id": row.LastEventID})
		var events []model.WalletFundingEvent
		if err := s.f.db.Where("funding_request_id = ?", row.ID).Order("id").Find(&events).Error; err != nil {
			return nil, err
		}
		for _, e := range events {
			eventRows = append(eventRows, map[string]any{"id": e.ID, "funding_request_id": e.FundingRequestID, "request_id": e.RequestID, "operation": e.Operation, "delta_quota": e.DeltaQuota, "target_quota": e.TargetQuota})
		}
	}
	return map[string]any{"user_quota": user.Quota, "user_used_quota": user.UsedQuota, "tokens": tokenRows, "token_count": len(tokens), "consume_count": len(consumes), "consume_quota": total, "consume_rows": receipts, "funding_requests": funds, "funding_events": eventRows}, nil
}
func (s *jointSwitchFixture) status() map[string]any {
	s.mu.Lock()
	v := map[string]any{"scope": jointSwitchScope, "stage": s.stage, "model": jointSwitchModel, "model_version": s.version, "plan_ready": s.plan != nil, "tool_step": s.step, "pending_tool_call_id": s.pending, "requests": s.requests, "provider_posts": s.providerPosts, "events": s.seq, "synthetic_only": true, "audit_failed": s.auditFailed}
	s.mu.Unlock()
	finance, err := s.finance("")
	if err != nil {
		v["finance_error"] = true
	} else {
		v["finance"] = finance
	}
	return v
}
func (s *jointSwitchFixture) control(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Joint-Fixture-Scope") != jointSwitchScope || !hmac.Equal([]byte(r.Header.Get("X-Joint-Fixture-Control")), []byte(s.controlKey)) {
		jointSwitchJSON(w, 403, map[string]any{"error": "fixture_owner_required"})
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/__joint/status" {
		jointSwitchJSON(w, 200, s.status())
		return
	}
	if r.Method != http.MethodPost {
		jointSwitchJSON(w, 405, map[string]any{"error": "fixture_method"})
		return
	}
	if !s.modelMu.TryLock() {
		jointSwitchJSON(w, 409, map[string]any{"error": "fixture_request_active", "admitted": false})
		return
	}
	defer s.modelMu.Unlock()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 32769))
	if err != nil || len(raw) > 32768 {
		jointSwitchJSON(w, 400, map[string]any{"error": "fixture_control_bounds"})
		return
	}
	var request struct {
		OperationKey       string           `json:"operation_key"`
		ExpectedStage      string           `json:"expected_stage"`
		ExpectedVersion    string           `json:"expected_version"`
		Plan               *jointSwitchPlan `json:"plan"`
		LogicalIdleSeconds int64            `json:"logical_idle_seconds"`
	}
	if common.Unmarshal(raw, &request) != nil || request.OperationKey == "" {
		jointSwitchJSON(w, 400, map[string]any{"error": "fixture_control_invalid"})
		return
	}
	if parsed, e := uuid.Parse(request.OperationKey); e != nil || parsed.String() != request.OperationKey {
		jointSwitchJSON(w, 400, map[string]any{"error": "fixture_operation_key"})
		return
	}
	s.mu.Lock()
	stage, version, planned := s.stage, s.version, s.plan != nil
	s.mu.Unlock()
	if request.ExpectedStage != stage || request.ExpectedVersion != "" && request.ExpectedVersion != version {
		jointSwitchJSON(w, 409, map[string]any{"error": "fixture_stage_changed", "admitted": false})
		return
	}
	switch r.URL.Path {
	case "/__joint/plan":
		if planned || stage != "A" || request.Plan == nil || len(request.Plan.Steps) < 1 || len(request.Plan.Steps) > 4 || len(request.Plan.HistoryMarkers) > 8 || len(request.Plan.Faults) > 4 || len(request.Plan.HumanMarker) < 1 || len(request.Plan.HumanMarker) > 256 {
			jointSwitchJSON(w, 400, map[string]any{"error": "fixture_plan_invalid"})
			return
		}
		for _, step := range request.Plan.Steps {
			args, e := common.Marshal(step.Arguments)
			if !regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`).MatchString(step.ToolName) || len(step.TriggerContains) < 1 || len(step.TriggerContains) > 256 || len(step.ExpectedResultContains) < 1 || len(step.ExpectedResultContains) > 256 || len(step.FinalText) > 2048 || step.Arguments == nil || e != nil || len(args) > 8192 {
				jointSwitchJSON(w, 400, map[string]any{"error": "fixture_tool_plan_bounds"})
				return
			}
		}
		for _, fault := range request.Plan.Faults {
			if len(fault.TriggerContains) < 1 || len(fault.TriggerContains) > 256 || fault.Kind != "partial_error" && fault.Kind != "accepted_eof" {
				jointSwitchJSON(w, 400, map[string]any{"error": "fixture_fault_plan_bounds"})
				return
			}
		}
		for _, marker := range request.Plan.HistoryMarkers {
			if len(marker) < 1 || len(marker) > 256 {
				jointSwitchJSON(w, 400, map[string]any{"error": "fixture_history_bounds"})
				return
			}
		}
	case "/__joint/switch":
		if stage != "A" || !planned || request.ExpectedVersion != version {
			jointSwitchJSON(w, 409, map[string]any{"error": "fixture_switch_not_ready", "admitted": false})
			return
		}
	case "/__joint/revision":
		if (stage != "B" && stage != "later") || request.ExpectedVersion != version || !planned {
			jointSwitchJSON(w, 409, map[string]any{"error": "fixture_revision_not_ready", "admitted": false})
			return
		}
	case "/__joint/later":
		if stage != "B" || request.LogicalIdleSeconds < 0 || request.LogicalIdleSeconds > 86400 {
			jointSwitchJSON(w, 409, map[string]any{"error": "fixture_later_not_ready", "admitted": false})
			return
		}
	case "/__joint/stop":
	default:
		jointSwitchJSON(w, 404, map[string]any{"error": "fixture_control_path"})
		return
	}
	intent := filepath.Join(s.root, "controls", request.OperationKey+".json")
	if err = jointSwitchWrite(intent, map[string]any{"scope": jointSwitchScope, "path": r.URL.Path, "body_sha256": jointSwitchSHA(raw), "stage_before": stage, "at": time.Now().UnixNano(), "never_auto_retry": true}); err != nil {
		jointSwitchJSON(w, 409, map[string]any{"error": "fixture_operation_consumed", "admitted": "unknown_query_status"})
		return
	}
	switch r.URL.Path {
	case "/__joint/plan":
		s.mu.Lock()
		s.plan = request.Plan
		s.mu.Unlock()
		err = jointSwitchWrite(filepath.Join(s.root, "TOOL-PLAN.private.json"), request.Plan)
	case "/__joint/switch":
		var v string
		v, err = s.publish("B")
		if err == nil {
			s.mu.Lock()
			s.stage, s.version = "B", v
			s.mu.Unlock()
		}
	case "/__joint/revision":
		s.revision++
		var v string
		v, err = s.publish("B")
		if err == nil {
			s.mu.Lock()
			s.version = v
			s.mu.Unlock()
		}
	case "/__joint/later":
		s.mu.Lock()
		s.stage = "later"
		s.mu.Unlock()
		err = s.event("logical-later", map[string]any{"logical_idle_seconds": request.LogicalIdleSeconds, "backend_time_changed": false, "actual_duration_qualification": false})
	case "/__joint/stop":
	}
	if err != nil {
		_ = s.event("control-unknown", map[string]any{"operation_key": request.OperationKey, "path": r.URL.Path, "error": "fixture action failed; query status, no replay"})
		jointSwitchJSON(w, 500, map[string]any{"error": "fixture_control_unknown", "query_original_status": true})
		return
	}
	_ = s.event("control-confirmed", map[string]any{"operation_key": request.OperationKey, "path": r.URL.Path, "stage_before": stage})
	jointSwitchJSON(w, 200, map[string]any{"success": true, "status": s.status()})
	if r.URL.Path == "/__joint/stop" {
		go s.stop()
	}
}

// jointSwitchHumanMessage selects only explicitly owner-marked human user
// messages. Framework runtime/time users do not create a new logical turn.
func jointSwitchHumanMessage(messages []any, plan *jointSwitchPlan) (last string, count int) {
	if plan == nil {
		return "", 0
	}
	for _, entry := range messages {
		m, _ := entry.(map[string]any)
		if m["role"] != "user" {
			continue
		}
		raw, _ := common.Marshal(m["content"])
		body := string(raw)
		matched := plan.HumanMarker != "" && strings.Contains(body, plan.HumanMarker)
		for _, fault := range plan.Faults {
			if strings.Contains(body, fault.TriggerContains) {
				matched = true
			}
		}
		if matched {
			count++
			last = body
		}
	}
	return last, count
}

func (s *jointSwitchFixture) provider(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodPost || r.URL.Scheme != "https" || r.URL.Path != "/v1/chat/completions" || r.URL.Host != "joint-flash-a.invalid" && r.URL.Host != "joint-flash-b.invalid" {
		_ = s.event("egress-denied", map[string]any{"method": r.Method, "host_sha256": jointSwitchSHA([]byte(r.URL.Host)), "path_sha256": jointSwitchSHA([]byte(r.URL.Path))})
		return nil, fmt.Errorf("all external egress denied by joint fixture")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024+1))
	if err != nil || len(raw) > 2*1024*1024 {
		return nil, fmt.Errorf("fixture provider body bounds")
	}
	var request map[string]any
	if common.Unmarshal(raw, &request) != nil {
		return nil, fmt.Errorf("fixture provider JSON")
	}
	route := "A"
	if r.URL.Host == "joint-flash-b.invalid" {
		route = "B"
	}
	if request["model"] != "synthetic-flash-"+route || r.Header.Get("Authorization") != "Bearer synthetic-provider-"+route {
		return nil, fmt.Errorf("fixture pinned route/model/key differs")
	}
	s.mu.Lock()
	s.providerPosts++
	index := s.providerPosts
	stage, plan := s.stage, s.plan
	s.mu.Unlock()
	if index > 64 {
		return nil, fmt.Errorf("fixture supplier POST bound exceeded")
	}
	messages, _ := request["messages"].([]any)
	messageRaw, _ := common.Marshal(messages)
	lastUser, userCount := jointSwitchHumanMessage(messages, plan)
	finish, text := "stop", "SYNTHETIC_"+route+"_REPLY"
	var toolCall map[string]any
	observation := map[string]any{"request_id": r.Header.Get(common.RequestIdKey), "route": route, "phase": stage, "body_sha256": jointSwitchSHA(raw), "message_count": len(messages), "messages_sha256": jointSwitchSHA(messageRaw), "requested_upstream_model": request["model"], "max_tokens": request["max_tokens"], "provider_post_index": index}
	if plan == nil {
		return nil, fmt.Errorf("owner tool plan must precede client start")
	}

	// Every observed vendor POST is durable before any scripted validation/fault.
	s.mu.Lock()
	requestID := s.activeModelRequestID
	s.mu.Unlock()
	if requestID == "" {
		return nil, fmt.Errorf("fixture Gin request identity missing")
	}
	observation["request_id"] = requestID
	observation["request_id_source"] = "actual_gin_request_id_private_capture"
	observation["matched_human_count"], observation["human_body_sha256"] = userCount, jointSwitchSHA([]byte(lastUser))
	if err = s.event("provider-post-started", observation); err != nil {
		return nil, err
	}
	if userCount == 0 {
		return nil, fmt.Errorf("owner reviewed human marker missing; setup invalid")
	}
	faultKind := ""
	for _, fault := range plan.Faults {
		if strings.Contains(lastUser, fault.TriggerContains) {
			faultKind = fault.Kind
		}
	}
	observation["fault_kind"] = faultKind
	if stage == "later" {
		markers := map[string]bool{}
		for _, marker := range plan.HistoryMarkers {
			markers[marker] = strings.Contains(string(messageRaw), marker)
		}
		observation["history_markers"] = markers // Observation, never rejects negative cases.
	}
	if faultKind == "" {
		turnKey, _ := common.Marshal(map[string]any{"matched_human_count": userCount, "last_user_body_sha256": jointSwitchSHA([]byte(lastUser))})
		turnSHA := jointSwitchSHA(turnKey)
		observation["turn_fingerprint"], observation["matched_human_count"] = turnSHA, userCount
		s.mu.Lock()
		if s.turnSHA != turnSHA {
			s.turnSHA = turnSHA
			s.turn++
			s.step = 0
			s.pending = ""
		}
		stepIndex, pending, turn := s.step, s.pending, s.turn
		s.mu.Unlock()
		if pending != "" {
			step := plan.Steps[stepIndex]
			result := ""
			for _, entry := range messages {
				m, _ := entry.(map[string]any)
				if m["role"] == "tool" && m["tool_call_id"] == pending {
					data, _ := common.Marshal(m["content"])
					result = string(data)
				}
			}
			matched := strings.Contains(result, step.ExpectedResultContains)
			observation["tool_result_sha256"], observation["tool_result_matched"], observation["tool_call_id"] = jointSwitchSHA([]byte(result)), matched, pending
			if !matched {
				return nil, fmt.Errorf("expected original client tool result not present")
			}
			stepIndex++
			s.mu.Lock()
			s.step = stepIndex
			s.pending = ""
			s.mu.Unlock()
			if stepIndex == len(plan.Steps) {
				text = step.FinalText
				if text == "" {
					text = "SYNTHETIC_ALL_TOOLS_ACK"
				}
			}
		}
		if stepIndex < len(plan.Steps) {
			step := plan.Steps[stepIndex]
			if stepIndex > 0 || strings.Contains(lastUser, step.TriggerContains) {
				offered := false
				tools, _ := request["tools"].([]any)
				for _, entry := range tools {
					tool, _ := entry.(map[string]any)
					fn, _ := tool["function"].(map[string]any)
					if fn["name"] == step.ToolName {
						offered = true
					}
				}
				if !offered {
					return nil, fmt.Errorf("owner planned tool is not offered by actual SDK")
				}
				args, _ := common.Marshal(step.Arguments)
				callID := fmt.Sprintf("call_joint_e768_%03d_%s_%02d", turn, turnSHA[:8], stepIndex)
				toolCall = map[string]any{"index": 0, "id": callID, "type": "function", "function": map[string]any{"name": step.ToolName, "arguments": string(args)}}
				finish = "tool_calls"
				text = ""
				s.mu.Lock()
				s.pending = callID
				s.mu.Unlock()
				observation["tool_call_id"], observation["tool_name"], observation["tool_arguments_sha256"] = callID, step.ToolName, jointSwitchSHA(args)
			}
		}
	} else if faultKind == "partial_error" {
		text = "SYNTHETIC_PARTIAL_OUTPUT"
	}
	if err = s.event("provider-post", observation); err != nil {
		return nil, err
	}
	usage := map[string]any{"prompt_tokens": 17, "completion_tokens": 11, "total_tokens": 28}
	id := fmt.Sprintf("joint-%s-%03d", route, index)
	header := http.Header{"Content-Type": []string{"application/json"}}
	var body []byte
	if request["stream"] == true {
		delta := map[string]any{"role": "assistant", "content": text}
		if toolCall != nil {
			delete(delta, "content")
			delta["tool_calls"] = []any{toolCall}
		}
		first, _ := common.Marshal(map[string]any{"id": id, "object": "chat.completion.chunk", "created": time.Now().Unix(), "model": request["model"], "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}}})
		last, _ := common.Marshal(map[string]any{"id": id, "object": "chat.completion.chunk", "created": time.Now().Unix(), "model": request["model"], "choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}}, "usage": usage})
		body = []byte("data: " + string(first) + "\n\ndata: " + string(last) + "\n\ndata: [DONE]\n\n")
		if faultKind == "partial_error" {
			failure, _ := common.Marshal(map[string]any{"error": map[string]any{"type": "server_error", "code": "server_error", "message": "Synthetic partial upstream failure"}})
			body = []byte("data: " + string(first) + "\n\ndata: " + string(failure) + "\n\n")
		}
		header.Set("Content-Type", "text/event-stream")
	} else {
		message := map[string]any{"role": "assistant", "content": text}
		if toolCall != nil {
			message["tool_calls"] = []any{toolCall}
		}
		body, _ = common.Marshal(map[string]any{"id": id, "object": "chat.completion", "created": time.Now().Unix(), "model": request["model"], "choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": finish}}, "usage": usage})
	}
	return &http.Response{StatusCode: 200, Header: header, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
}

type jointSwitchResponseWriter struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (w *jointSwitchResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
		w.ResponseWriter.WriteHeader(status)
	}
}
func (w *jointSwitchResponseWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	if w.body.Len()+len(data) <= 1024*1024 {
		_, _ = w.body.Write(data)
	}
	return w.ResponseWriter.Write(data)
}
func (w *jointSwitchResponseWriter) Flush() {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
func (s *jointSwitchFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		http.Error(w, "loopback fixture only", 403)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/__joint/") {
		s.control(w, r)
		return
	}
	modelRequest := r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions"
	var before map[string]any
	if modelRequest {
		s.modelMu.Lock()
		defer s.modelMu.Unlock()
		s.mu.Lock()
		ready := s.plan != nil
		s.mu.Unlock()
		if !ready {
			jointSwitchJSON(w, 503, map[string]any{"error": map[string]any{"code": "fixture_plan_pending"}})
			return
		}
		if r.Header.Get("X-Yunshu-Text-Reselection") != "1" {
			jointSwitchJSON(w, 400, map[string]any{"error": map[string]any{"code": "fixture_single_attempt_header_required"}})
			return
		}
		before, _ = s.finance("")
	}
	var body []byte
	if r.Body != nil {
		body, err = io.ReadAll(io.LimitReader(r.Body, 2*1024*1024+1))
		if err != nil || len(body) > 2*1024*1024 {
			jointSwitchJSON(w, 413, map[string]any{"error": "fixture_body_limit"})
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	s.mu.Lock()
	s.requests++
	requestIndex := s.requests
	postsBefore := s.providerPosts
	stage := s.stage
	s.mu.Unlock()
	faultKind := ""
	if modelRequest {
		s.mu.Lock()
		plan := s.plan
		s.mu.Unlock()
		if plan != nil {
			var req map[string]any
			_ = common.Unmarshal(body, &req)
			messages, _ := req["messages"].([]any)
			lastUser, _ := jointSwitchHumanMessage(messages, plan)
			for _, fault := range plan.Faults {
				if strings.Contains(lastUser, fault.TriggerContains) {
					faultKind = fault.Kind
				}
			}
		}
	}
	var target http.ResponseWriter = w
	if faultKind == "accepted_eof" {
		target = httptest.NewRecorder()
	}
	wrapped := &jointSwitchResponseWriter{ResponseWriter: target}
	s.f.engine.ServeHTTP(wrapped, r)
	s.mu.Lock()
	postsAfter := s.providerPosts
	s.mu.Unlock()
	detail := map[string]any{"index": requestIndex, "method": r.Method, "path": r.URL.Path, "request_id": wrapped.Header().Get(common.RequestIdKey), "phase": stage, "model_version_header": r.Header.Get(service.ModelConfigurationHeader), "single_attempt_header": r.Header.Get("X-Yunshu-Text-Reselection"), "request_body_sha256": jointSwitchSHA(body), "response_status": wrapped.status, "response_content_type": wrapped.Header().Get("Content-Type"), "response_body_sha256": jointSwitchSHA(wrapped.body.Bytes()), "response_bytes_captured": wrapped.body.Len(), "host_config_result": wrapped.Header().Get(service.ModelConfigurationResultHeader), "provider_post_delta": postsAfter - postsBefore, "delivery_fault": faultKind}
	if modelRequest {
		after, e := s.finance(wrapped.Header().Get(common.RequestIdKey))
		if e != nil {
			detail["finance_error"] = true
		} else {
			detail["finance_before"], detail["finance_after"] = before, after
		}
		detail["response_body"] = wrapped.body.String()
	}
	if err = s.event("gateway-request", detail); err != nil {
		s.mu.Lock()
		s.auditFailed = true
		s.mu.Unlock()
		return
	}
	if faultKind == "accepted_eof" {
		h, ok := w.(http.Hijacker)
		if !ok {
			s.mu.Lock()
			s.auditFailed = true
			s.mu.Unlock()
			return
		}
		conn, _, e := h.Hijack()
		if e == nil {
			_ = conn.Close()
		}
		_ = s.event("accepted-response-deliberately-undelivered", map[string]any{"request_id": wrapped.Header().Get(common.RequestIdKey), "actual_router_completed": true, "provider_post_delta": postsAfter - postsBefore, "response_body_sha256": jointSwitchSHA(wrapped.body.Bytes()), "hijack_succeeded": e == nil, "never_fixture_resubmit": true})
	}
}

// Compile this test normally, but start only this new scope after Root reviews
// the source/binary binding and explicitly supplies all CHANNEL_SWITCH_* values.
func TestChannelSwitchChatLocalFixtureServer(t *testing.T) {
	root := os.Getenv("CHANNEL_SWITCH_FIXTURE_OUTPUT")
	if root == "" {
		t.Skip("fresh explicit joint local fixture only")
	}
	require.Equal(t, jointSwitchScope, os.Getenv("CHANNEL_SWITCH_FIXTURE_SCOPE"))
	require.Equal(t, jointSwitchBase, os.Getenv("CHANNEL_SWITCH_FIXTURE_BASE"))
	require.True(t, filepath.IsAbs(root))
	require.Equal(t, "channel-switch-joint-local-20261129", filepath.Base(filepath.Dir(root)))
	require.NoError(t, os.Mkdir(root, 0700), "new unused runtime directory required; never replay a launch")
	for _, dir := range []string{"events", "controls"} {
		require.NoError(t, os.Mkdir(filepath.Join(root, dir), 0700))
	}
	require.NoError(t, jointSwitchWrite(filepath.Join(root, "LAUNCH-CONSUMED.json"), map[string]any{"scope": jointSwitchScope, "pid": os.Getpid(), "at": time.Now().UnixNano(), "never_replay": true}))
	executable, err := os.Executable()
	require.NoError(t, err)
	binary, err := os.ReadFile(executable)
	require.NoError(t, err)
	require.Equal(t, os.Getenv("CHANNEL_SWITCH_FIXTURE_BINARY_SHA256"), jointSwitchSHA(binary), "Root-reviewed fresh binary required")
	require.Regexp(t, `^[a-f0-9]{64}$`, os.Getenv("CHANNEL_SWITCH_FIXTURE_SOURCE_SHA256"))
	t.Setenv("SQL_DSN", "local")
	t.Setenv("LOG_SQL_DSN", "local")
	common.RedisEnabled, common.MemoryCacheEnabled, common.BatchUpdateEnabled, common.IsMasterNode = false, false, false, false
	common.LogConsumeEnabled = true
	common.RetryTimes = 4
	constant.StreamingTimeout = 30
	constant.Setup = true
	entropy := make([]byte, 32)
	_, err = rand.Read(entropy)
	require.NoError(t, err)
	common.SessionSecret = "synthetic-joint-session-" + hex.EncodeToString(entropy)
	common.CryptoSecret = "synthetic-joint-crypto-" + uuid.NewString()
	common.SessionCookieSecure = true
	common.SessionCookieTrustedURLs = []string{jointSwitchLogicalOrigin}
	mainPath := filepath.Join(root, "main.sqlite")
	logPath := filepath.Join(root, "logs.sqlite")
	common.SQLitePath = mainPath
	require.NoError(t, model.InitDB())
	common.SQLitePath = logPath
	require.NoError(t, model.InitLogDB())
	common.SQLitePath = mainPath
	f := &h3RouterFixture{db: model.DB, logDB: model.LOG_DB}
	models := []any{&model.User{}, &model.Token{}, &model.Channel{}, &model.Ability{}, &model.Task{}, &model.Option{}, &model.Model{}, &model.Vendor{}, &model.UserSession{}, &model.UserAccessToken{}, &model.AuthFlow{}, &model.UserSubscription{}, &model.SubscriptionPlan{}, &model.SubscriptionPreConsumeRecord{}, &model.H3Account{}}
	models = append(models, model.WalletFundingModels()...)
	require.NoError(t, f.db.AutoMigrate(models...))
	require.NoError(t, f.logDB.AutoMigrate(&model.Log{}, &model.AuditLog{}))
	defer func() {
		if db, e := f.logDB.DB(); e == nil {
			_ = db.Close()
		}
		if db, e := f.db.DB(); e == nil {
			_ = db.Close()
		}
	}()
	phone := "+15550007920"
	require.NoError(t, f.db.Create(&model.User{Id: 792, Username: "joint-local-owner", DisplayName: "Synthetic joint local owner", AffCode: "jointe768", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, Quota: 100000000, PhoneE164: &phone}).Error)
	var relayKey string
	var relayID int
	require.NoError(t, f.db.Transaction(func(tx *gorm.DB) error {
		var e error
		relayKey, relayID, e = model.EnsurePhoneRelayTokenWithTx(tx, 792)
		return e
	}))
	for index, stage := range []string{"A", "B"} {
		base := "https://joint-flash-" + strings.ToLower(stage) + ".invalid"
		ch := model.Channel{Id: 2201 + index, Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Name: "Synthetic upstream " + stage, Models: jointSwitchModel, Group: "default", Key: "synthetic-provider-" + stage, BaseURL: &base}
		require.NoError(t, ch.Insert())
	}
	settings := operation_setting.GetGeneralSetting()
	settings.PingIntervalEnabled = false
	operation_setting.GetModelFallbackSetting().ModelFallbackMap = ""
	service.InitHttpClient()
	service.GetHttpClient().Timeout = 20 * time.Second
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	state := &jointSwitchFixture{root: root, stage: "A", controlKey: uuid.NewString() + uuid.NewString(), f: f, stop: cancel}
	transport := imageUploadRoundTripper(state.provider)
	service.GetHttpClient().Transport = transport
	service.GetSSRFProtectedHTTPClient().Transport = transport
	// Deny any secondary default-client egress as well; provider traffic uses
	// the same strict synthetic handler and unknown targets always fail.
	http.DefaultTransport = transport
	common.OptionMap = map[string]string{}
	version, err := state.publish("A")
	require.NoError(t, err)
	state.version = version
	f.engine = gin.New()
	f.engine.Use(middleware.RequestId(), func(c *gin.Context) {
		if c.Request.Method == http.MethodPost && c.Request.URL.Path == "/v1/chat/completions" {
			state.mu.Lock()
			state.activeModelRequestID = c.GetString(common.RequestIdKey)
			state.mu.Unlock()
			defer func() { state.mu.Lock(); state.activeModelRequestID = ""; state.mu.Unlock() }()
		}
		c.Next()
	})
	SetRouter(f.engine, WebAssets{})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	physical := "http://" + listener.Addr().String()
	// Normal 15-minute access JWT plus normal refresh secret, issued once last.
	bundle, err := service.CreateLoginSession(792, "password", "127.0.0.1", "synthetic-joint-local")
	require.NoError(t, err)
	storedSession := map[string]any{"token": bundle.AccessToken, "backendBaseUrl": jointSwitchLogicalOrigin + "/harness", "upstream": map[string]any{"token": bundle.AccessToken, "refresh": bundle.RefreshToken, "expiresAt": time.Unix(bundle.AccessExpiresAt, 0).UTC().Format(time.RFC3339)}, "relay": map[string]any{"key": "sk-" + relayKey, "id": relayID}, "expiresAt": time.Unix(bundle.Session.ExpiresAt, 0).UTC().Format(time.RFC3339), "account": map[string]any{"id": "792", "phone": phone}}
	private := map[string]any{"storedSession": storedSession, "schema": 1, "scope": jointSwitchScope, "logical_origin": jointSwitchLogicalOrigin, "logical_backend_base": jointSwitchLogicalOrigin + "/harness", "physical_base": physical, "source_base": jointSwitchBase, "fixture_source_sha256": os.Getenv("CHANNEL_SWITCH_FIXTURE_SOURCE_SHA256"), "binary_sha256": jointSwitchSHA(binary), "owner": map[string]any{"user_id": 792, "phone_e164": phone, "group": "default", "access_token": bundle.AccessToken, "access_expires_at": bundle.AccessExpiresAt, "refresh_token": bundle.RefreshToken, "session": bundle.Session, "relay_key": "sk-" + relayKey, "relay_token_id": relayID}, "control_headers": map[string]any{"X-Joint-Fixture-Control": state.controlKey, "X-Joint-Fixture-Scope": jointSwitchScope}, "main_database_path": mainPath, "log_database_path": logPath, "synthetic_only": true, "actual_provider_paid": 0}
	require.NoError(t, jointSwitchWrite(filepath.Join(root, "FIXTURE.private.json"), private))
	require.NoError(t, jointSwitchWrite(filepath.Join(root, "API-FIXTURE-READY.json"), map[string]any{"schema": 1, "scope": jointSwitchScope, "status": "READY_PLAN_PENDING", "pid": os.Getpid(), "logical_origin": jointSwitchLogicalOrigin, "logical_backend_base": jointSwitchLogicalOrigin + "/harness", "physical_base": physical, "source_base": jointSwitchBase, "fixture_source_sha256": os.Getenv("CHANNEL_SWITCH_FIXTURE_SOURCE_SHA256"), "binary_sha256": jointSwitchSHA(binary), "model": jointSwitchModel, "stage": "A", "model_version_A": version, "default_max_tokens_A": 8192, "default_max_tokens_B": 4096, "private_manifest": filepath.Join(root, "FIXTURE.private.json"), "access_expires_at": bundle.AccessExpiresAt, "synthetic_only": true, "actual_provider_paid": 0, "outbound_egress_blocked": true, "plan_required_before_client": true}))
	server := &http.Server{Handler: state, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}
	defer server.Close()
	shutdownDone := make(chan error, 1)
	go func() {
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Hour):
			cancel()
		}
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		shutdownDone <- server.Shutdown(shutdown)
	}()
	err = server.Serve(listener)
	require.ErrorIs(t, err, http.ErrServerClosed)
	shutdownErr := <-shutdownDone
	if shutdownErr != nil {
		_ = jointSwitchWrite(filepath.Join(root, "API-FIXTURE-STOP-FAILED.json"), map[string]any{"scope": jointSwitchScope, "state": state.status(), "shutdown_completed": false, "error": "bounded graceful shutdown failed; no successful STOPPED receipt"})
	}
	require.NoError(t, shutdownErr, "graceful handlers must finish before STOPPED or DB close")
	require.NoError(t, jointSwitchWrite(filepath.Join(root, "API-FIXTURE-STOPPED.json"), state.status()))
}
