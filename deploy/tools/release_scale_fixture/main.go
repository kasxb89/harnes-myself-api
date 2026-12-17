// Fresh CB4DCC synthetic-only scale seeder for release qualification on a newly
// initialized PG. Adapted from frozen seeder-r02/a6952a86; it never serves HTTP.
// Build separately against the frozen product module; no product file is changed.
package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	"github.com/QuantumNous/new-api/plugins"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"gorm.io/gorm"
)

type fixedSeedCheck string

const (
	productSource       = "df73a60b685e1af6d708a7a51cb0738028a7acec"
	baseSeederSHA256    = "a6952a8621a20631b3753654db30a63570b93187a0a84b10d0db177679430dbc"
	scalePurpose        = "synthetic_release_scale"
	scaleTaskPlatform   = constant.TaskPlatform("synthetic_release_scale")
	scaleSelectedRows   = 6000
	scaleUnselectedRows = 280000
	scaleIDBase         = int64(1000000)
	scaleUnselectedBase = int64(2000000)
	scaleBatchRows      = 500
)

type input struct {
	Schema        int    `json:"schema"`
	Scope         string `json:"scope"`
	Root          string `json:"root"`
	Mode          string `json:"mode"`
	DSN           string `json:"dsn"`
	SessionSecret string `json:"session_secret"`
	CryptoSecret  string `json:"crypto_secret"`
	SupplierBase  string `json:"supplier_base"`
	Output        string `json:"output"`
	UserID        int    `json:"user_id,omitempty"`
}

func need(ok bool, label string) {
	if !ok {
		panic(fixedSeedCheck(label))
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("random unavailable")
	}
	return hex.EncodeToString(b)
}

func privateFile(path string, v any) {
	b, err := common.Marshal(v)
	if err != nil {
		panic("private output serialization failed")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		panic("private output already exists or unavailable")
	}
	if _, err = f.Write(b); err != nil {
		_ = f.Close()
		panic("private output write failed")
	}
	if err = f.Sync(); err != nil {
		_ = f.Close()
		panic("private output sync failed")
	}
	if err = f.Close(); err != nil {
		panic("private output close failed")
	}
}

func load(path string) input {
	st, err := os.Lstat(path)
	need(err == nil && st.Mode().IsRegular() && st.Mode().Perm() == 0600 && st.Size() <= 16384, "private input boundary")
	f, err := os.Open(path)
	if err != nil {
		panic("input unavailable")
	}
	b, err := io.ReadAll(io.LimitReader(f, 16385))
	_ = f.Close()
	if err != nil {
		panic("input read failed")
	}
	var in input
	if err := common.Unmarshal(b, &in); err != nil {
		panic("input JSON failed")
	}
	need(in.Schema == 1 && regexp.MustCompile(`^harnes-cb-qual-4dcceb10-[a-f0-9]{32}$`).MatchString(in.Scope), "synthetic scope required")
	need(in.Root == "/root/"+in.Scope && filepath.Dir(path) == in.Root && filepath.Dir(in.Output) == in.Root, "owned root required")
	root, err := os.Lstat(in.Root)
	need(err == nil && root.IsDir() && root.Mode().Perm() == 0700 && root.Mode()&os.ModeSymlink == 0, "owned0700 root required")
	uri, err := url.Parse(in.DSN)
	need(err == nil && uri.Scheme == "postgres" && uri.User != nil && uri.User.Username() == "qual" && uri.Hostname() == "127.0.0.1" && uri.Port() == "5432" && uri.RawQuery == "sslmode=disable" && uri.Fragment == "", "only isolated literal PG endpoint")
	need(uri.Path == "/test_h3_q_"+strings.TrimPrefix(in.Scope, "harnes-cb-qual-4dcceb10-")[:12], "exact synthetic database required")
	base, err := url.Parse(in.SupplierBase)
	need(err == nil && base.Scheme == "http" && base.Hostname() == "127.0.0.1" && regexp.MustCompile(`^453(21|25|29|33)$`).MatchString(base.Port()) && base.Path == "" && base.RawQuery == "" && base.User == nil && base.Fragment == "", "only owned loopback supplier")
	need(len(in.SessionSecret) == 64 && len(in.CryptoSecret) == 64, "new synthetic secrets required")
	return in
}

func connect(in input) {
	// The helper is not an application master: no scheduler/migration loop. The
	// real old application must already have created its complete normal schema.
	_ = os.Setenv("SQL_DSN", in.DSN)
	_ = os.Setenv("LOG_SQL_DSN", "")
	_ = os.Setenv("SQL_MAX_OPEN_CONNS", "2")
	_ = os.Setenv("SQL_MAX_IDLE_CONNS", "1")
	common.IsMasterNode = false
	common.RedisEnabled = false
	common.SessionSecret, common.CryptoSecret = in.SessionSecret, in.CryptoSecret
	if err := model.InitDB(); err != nil {
		panic("synthetic DB connection failed")
	}
	if err := model.InitLogDB(); err != nil {
		panic("synthetic log DB connection failed")
	}
	var db string
	if err := model.DB.Raw("SELECT current_database()").Scan(&db).Error; err != nil {
		panic("database identity failed")
	}
	need(db == "test_h3_q_"+strings.TrimPrefix(in.Scope, "harnes-cb-qual-4dcceb10-")[:12], "connected database identity mismatch")
}

// This table is scheduler history, not the product tasks or dispatch queue.
// The old master creates the schema. Insert only terminal rows of a synthetic,
// unregistered type before the next old start. Never issue a plugin hook.
func seedSchedulerHistory() map[string]any {
	const rows, expired = 309609, 120248
	const kind = "rc52_synthetic_history"
	var before int64
	if err := model.DB.Raw("SELECT count(*) FROM public.system_tasks WHERE type = ?", kind).Scan(&before).Error; err != nil || before != 0 {
		panic("history seed already consumed or schema unavailable")
	}
	var indexes int64
	if err := model.DB.Raw(`SELECT count(*) FROM pg_catalog.pg_index i
	 JOIN pg_catalog.pg_attribute a ON a.attrelid=i.indrelid AND a.attnum=i.indkey[0]
	 JOIN pg_catalog.pg_attribute b ON b.attrelid=i.indrelid AND b.attnum=i.indkey[1]
	 WHERE i.indrelid='public.system_tasks'::regclass AND i.indisvalid AND i.indisready
	 AND i.indnkeyatts=2 AND i.indpred IS NULL AND a.attname='type' AND b.attname='id'`).Scan(&indexes).Error; err != nil || indexes != 1 {
		panic("current rc52 schema with exactly one type/id index required")
	}
	now := time.Now().Unix()
	query := `INSERT INTO public.system_tasks
       (task_id, type, status, active_key, payload, state, result, error, locked_by, created_at, updated_at)
       SELECT 'synth_'||lpad(i::text,32,'0'), ?, 'succeeded', NULL, '{}', '{"count":1}',
       '{"synthetic":true,"eligible_for_dispatch":false,"complete":true}', '', '', ts, ts
       FROM (SELECT i, ?::bigint - CASE WHEN i<=? THEN 31*86400 ELSE 7*86400 END
               - ((? - i) * 2) AS ts FROM generate_series(1, ?::integer) AS g(i)) AS history`
	result := model.DB.Exec(query, kind, now, expired, rows, rows)
	need(result.Error == nil && result.RowsAffected == rows, "incomplete synthetic scheduler history seed")
	var actual struct {
		Total         int64
		Older         int64
		Unsafe        int64
		RelationBytes int64
	}
	err := model.DB.Raw(`SELECT count(*) AS total, count(*) FILTER (WHERE updated_at < ?) AS older,
       count(*) FILTER (WHERE status IS DISTINCT FROM 'succeeded' OR active_key IS NOT NULL) AS unsafe,
       pg_total_relation_size('public.system_tasks') AS relation_bytes
       FROM public.system_tasks WHERE type=?`, now-30*86400, kind).Scan(&actual).Error
	need(err == nil && actual.Total == rows && actual.Older == expired && actual.Unsafe == 0 && actual.RelationBytes > 0, "synthetic scheduler history coverage")
	return map[string]any{"total": actual.Total, "older_than_30_days": actual.Older, "unsafe": actual.Unsafe, "relation_bytes": actual.RelationBytes, "type": kind, "old_type_id_indexes": indexes}
}

func scaleIdentity(requestID string) string {
	identity := sha256.Sum256([]byte(requestID + "\x00" + scalePurpose))
	return hex.EncodeToString(identity[:])
}

// These are explicitly artificial, already-terminal historical rows, not API
// submissions. Their zero-valued journals do not debit, credit, reserve or
// refund the normal synthetic user's gift wallet. No supplier key/receipt is
// invented. The two distinct target events are historical zero checkpoints.
func seedProtectionScale(in input, user model.User, channel model.Channel, modelName string) map[string]any {
	need(user.Id == 2 && strings.HasPrefix(user.Username, "qual_") && channel.Name == in.Scope, "exact synthetic scale owner required")
	var lot model.WalletFundingLot
	need(model.DB.Where("user_id = ? AND source = ? AND source_key = ?", user.Id, model.WalletFundingGift, "user-created").Take(&lot).Error == nil, "normal synthetic gift lot required")
	need(lot.CashKnown && lot.OriginalCashCNY == "0" && lot.RemainingCashCNY == "0" && lot.RemainingQuota == int64(user.Quota), "normal gift identity must remain")
	lotBefore, err := common.Marshal(lot)
	need(err == nil, "gift lot identity serialization")
	var existing int64
	need(model.DB.Model(&model.WalletFundingRequest{}).Where("purpose = ?", scalePurpose).Count(&existing).Error == nil && existing == 0, "scale seed already consumed")
	prefix := in.Scope + ":scale-selected:"
	unselectedPrefix := in.Scope + ":scale-unselected:"
	baseTime := time.Now().Unix() - 86400
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		for start := 0; start < scaleSelectedRows; start += scaleBatchRows {
			end := min(start+scaleBatchRows, scaleSelectedRows)
			requests := make([]model.WalletFundingRequest, 0, end-start)
			events := make([]model.WalletFundingEvent, 0, (end-start)*2)
			allocations := make([]model.WalletFundingAllocation, 0, end-start)
			tasks := make([]model.Task, 0, end-start)
			for i := start; i < end; i++ {
				id := scaleIDBase + int64(i)
				requestID := prefix + fmt.Sprintf("%06d", i)
				firstEvent, lastEvent := scaleIDBase+int64(i)*2, scaleIDBase+int64(i)*2+1
				at := baseTime + int64(i)*2
				requests = append(requests, model.WalletFundingRequest{ID: id, UserID: user.Id, IdentityHash: scaleIdentity(requestID), RequestID: requestID, Purpose: scalePurpose, ModelName: modelName, InitialModelName: modelName, ChannelID: channel.Id, Quota: 0, LastEventID: lastEvent, CreatedAt: at, UpdatedAt: at + 1})
				for checkpoint, eventID := range []int64{firstEvent, lastEvent} {
					events = append(events, model.WalletFundingEvent{ID: eventID, UserID: user.Id, FundingRequestID: id, RequestID: requestID, Purpose: scalePurpose, Operation: "target", KnownCashRevenueCNY: "0", CreatedAt: at + int64(checkpoint)})
				}
				allocations = append(allocations, model.WalletFundingAllocation{ID: id, FundingRequestID: id, LotID: lot.ID, Quota: 0, CashCNY: "0"})
				task := model.Task{ID: id, CreatedAt: at, UpdatedAt: at + 1, TaskID: "task_" + strings.TrimPrefix(in.Scope, "harnes-cb-qual-4dcceb10-") + fmt.Sprintf("_%06d", i), Platform: scaleTaskPlatform, UserId: user.Id, Group: "default", ChannelId: channel.Id, Action: "synthetic_history", Status: model.TaskStatusSuccess, SubmitTime: at, StartTime: at, FinishTime: at + 1, Progress: "100%", Properties: model.Properties{Input: fmt.Sprintf("Synthetic terminal release-scale history %06d; linkage only, no provider submission.", i), OriginModelName: modelName, UpstreamModelName: modelName}, PrivateData: model.TaskPrivateData{BillingSource: "wallet", FundingRequestId: requestID, NodeName: in.Scope, Execution: &model.TaskExecutionSnapshot{RequestID: requestID, ClientSource: "synthetic_release_scale_no_provider_submission"}}}
				task.SetData(map[string]any{"synthetic": true, "terminal": true, "provider_submitted": false, "scope": in.Scope})
				tasks = append(tasks, task)
			}
			if err := tx.CreateInBatches(&requests, scaleBatchRows).Error; err != nil {
				return err
			}
			if err := tx.CreateInBatches(&events, scaleBatchRows).Error; err != nil {
				return err
			}
			if err := tx.CreateInBatches(&allocations, scaleBatchRows).Error; err != nil {
				return err
			}
			if err := tx.CreateInBatches(&tasks, scaleBatchRows).Error; err != nil {
				return err
			}
		}
		// Keep 280k planner-only journal rows out of Go memory. These are the
		// exact WalletFundingRequest columns, all quota/cash effects zero. Hash
		// the same requestID + NUL + purpose bytes as the model implementation.
		query := `INSERT INTO public.wallet_funding_requests
 (id,user_id,identity_hash,request_id,purpose,model_name,initial_model_name,legacy_baseline_imported,channel_id,quota,last_event_id,created_at,updated_at)
 SELECT ?::bigint+i, ?::integer,
 encode(sha256(convert_to(request_id,'UTF8') || decode('00','hex') || convert_to(?,'UTF8')),'hex'),
 request_id, ?, ?, ?, false, ?::integer, 0, 0, ?::bigint, ?::bigint
 FROM (SELECT i, ? || lpad(i::text,6,'0') AS request_id FROM generate_series(0, ?::integer-1) g(i)) history`
		result := tx.Exec(query, scaleUnselectedBase, user.Id, scalePurpose, scalePurpose, modelName, modelName, channel.Id, baseTime, baseTime, unselectedPrefix, scaleUnselectedRows)
		if result.Error != nil {
			return result.Error
		}
		need(result.RowsAffected == scaleUnselectedRows, "incomplete unselected scale population")
		return nil
	})
	need(err == nil, "synthetic scale transaction failed")
	// Explicit synthetic IDs must not collide with the later normal accepted
	// qualifier request. This updates only sequences in this fresh test DB.
	sequenceLast := map[string]int64{}
	for _, relation := range []struct {
		name string
		last int64
	}{{"tasks", scaleIDBase + scaleSelectedRows - 1}, {"wallet_funding_requests", scaleUnselectedBase + scaleUnselectedRows - 1}, {"wallet_funding_events", scaleIDBase + scaleSelectedRows*2 - 1}, {"wallet_funding_allocations", scaleIDBase + scaleSelectedRows - 1}} {
		query := "SELECT setval(pg_get_serial_sequence('public." + relation.name + "','id'), (SELECT max(id) FROM public." + relation.name + "), true)"
		var last int64
		need(model.DB.Raw(query).Scan(&last).Error == nil && last == relation.last, "synthetic ID sequence advance failed")
		sequenceLast[relation.name] = last
	}
	var afterLot model.WalletFundingLot
	need(model.DB.First(&afterLot, lot.ID).Error == nil, "gift lot reread")
	lotAfter, err := common.Marshal(afterLot)
	need(err == nil && string(lotAfter) == string(lotBefore), "scale changed normal gift lot")
	var afterUser model.User
	need(model.DB.Select("id", "quota", "used_quota", "wallet_funding_initialized").First(&afterUser, user.Id).Error == nil && afterUser.Quota == user.Quota && afterUser.UsedQuota == user.UsedQuota && afterUser.WalletFundingInitialized, "scale changed normal user wallet")
	var counts struct {
		Tasks, Selected, Unselected, Events, Allocations, Unsafe, NonzeroFunding, NonzeroEvents, NonzeroAllocations, FixedSelectors, RelationBytes int64
	}
	query := `SELECT
 (SELECT count(*) FROM tasks WHERE id>=? AND id<?) AS tasks,
 (SELECT count(*) FROM wallet_funding_requests WHERE id>=? AND id<?) AS selected,
 (SELECT count(*) FROM wallet_funding_requests WHERE id>=? AND id<?) AS unselected,
 (SELECT count(*) FROM wallet_funding_events WHERE funding_request_id>=? AND funding_request_id<?) AS events,
 (SELECT count(*) FROM wallet_funding_allocations WHERE funding_request_id>=? AND funding_request_id<?) AS allocations,
 (SELECT count(*) FROM tasks WHERE id>=? AND id<? AND (status<>'SUCCESS' OR quota<>0 OR user_id<>2 OR task_id NOT LIKE 'task_%' OR coalesce(private_data::jsonb->>'key','')<>'' OR coalesce(private_data::jsonb->>'upstream_task_id','')<>'' OR coalesce(private_data::jsonb->>'funding_request_id','')='')) AS unsafe,
 (SELECT count(*) FROM wallet_funding_requests WHERE purpose='synthetic_release_scale' AND (quota<>0 OR user_id<>2)) AS nonzero_funding,
 (SELECT count(*) FROM wallet_funding_events WHERE purpose='synthetic_release_scale' AND (delta_quota<>0 OR paid_quota<>0 OR gift_quota<>0 OR unknown_quota<>0 OR cash_unknown_quota<>0 OR target_quota<>0 OR known_cash_revenue_cny<>'0' OR user_id<>2)) AS nonzero_events,
 (SELECT count(*) FROM wallet_funding_allocations a JOIN wallet_funding_requests f ON f.id=a.funding_request_id WHERE f.purpose='synthetic_release_scale' AND (a.quota<>0 OR a.cash_cny<>'0')) AS nonzero_allocations,
 ((SELECT count(*) FROM tasks WHERE id IN(4208,4209,4214,4215)) + (SELECT count(*) FROM wallet_funding_requests WHERE id IN(733227,733229,733435,733563))) AS fixed_selectors,
 (pg_total_relation_size('public.tasks')+pg_total_relation_size('public.wallet_funding_requests')+pg_total_relation_size('public.wallet_funding_events')+pg_total_relation_size('public.wallet_funding_allocations')) AS relation_bytes`
	limit := scaleIDBase + scaleSelectedRows
	err = model.DB.Raw(query, scaleIDBase, limit, scaleIDBase, limit, scaleUnselectedBase, scaleUnselectedBase+scaleUnselectedRows, scaleIDBase, limit, scaleIDBase, limit, scaleIDBase, limit).Scan(&counts).Error
	need(err == nil && counts.Tasks == scaleSelectedRows && counts.Selected == scaleSelectedRows && counts.Unselected == scaleUnselectedRows && counts.Events == scaleSelectedRows*2 && counts.Allocations == scaleSelectedRows && counts.Unsafe == 0 && counts.NonzeroFunding == 0 && counts.NonzeroEvents == 0 && counts.NonzeroAllocations == 0 && counts.FixedSelectors == 0, "scale coverage or zero-effect bounds failed")
	return map[string]any{"synthetic": true, "product_source": productSource, "base_seeder_sha256": baseSeederSHA256, "tasks": counts.Tasks, "selected_fundings": counts.Selected, "unselected_fundings": counts.Unselected, "events": counts.Events, "allocations": counts.Allocations, "zero_quota": true, "cash_mutation": false, "normal_gift_lot_unchanged": true, "has_provider_receipts": false, "unregistered_terminal_platform": scaleTaskPlatform, "uid277_fixed_selectors": counts.FixedSelectors, "first_task_id": scaleIDBase, "normal_sequence_last_values": sequenceLast, "batch_rows_maximum": scaleBatchRows, "unselected_insertion": "PG generate_series, no 280k Go slice", "relation_bytes": counts.RelationBytes, "protected_envelope_target_bytes": 10 << 20, "protected_envelope_bytes_actual": nil, "protected_envelope_measurement": "Root normal read-only full protection capture, not inferred from seed payload or relation size"}
}

func seed(in input) {
	for _, table := range []any{&model.Channel{}, &model.Task{}, &model.Token{}, &model.UserSession{}, &model.WalletFundingRequest{}} {
		var n int64
		if err := model.DB.Model(table).Count(&n).Error; err != nil {
			panic("normal migrated schema missing")
		}
		need(n == 0, "database is not fresh for one-shot seed")
	}
	var users int64
	if err := model.DB.Model(&model.User{}).Count(&users).Error; err != nil {
		panic("user count unavailable")
	}
	need(users == 1, "only ordinary old-main bootstrap account expected")
	var root model.User
	if err := model.DB.First(&root).Error; err != nil {
		panic("bootstrap root unavailable")
	}
	need(root.Username == "root" && root.Role == common.RoleRootUser, "unexpected bootstrap identity")

	password, err := common.Password2Hash(randomHex(24))
	if err != nil {
		panic("synthetic password hashing failed")
	}
	phone := "+15550001001"
	u := model.User{Username: "qual_" + randomHex(5), Password: password, DisplayName: "本地合成检查", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Quota: 2000000, Group: "default", AuthVersion: 1, AffCode: randomHex(6), PhoneE164: &phone}
	if err := model.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&u).Error; err != nil {
			return err
		}
		return model.InitializeUserWalletFundingWithTx(tx, &u, model.WalletFundingGift)
	}); err != nil {
		panic("normal synthetic wallet creation failed")
	}
	bundle, err := service.CreateLoginSessionAtAuthVersion(u.Id, 1, "synthetic_native_qualifier", "127.0.0.1", in.Scope)
	if err != nil {
		panic("normal synthetic session creation failed")
	}
	relayKey, tokenID, err := model.EnsureRelayToken(u.Id)
	if err != nil {
		panic("normal synthetic relay token failed")
	}

	pluginSource, err := plugins.Source("ycapi")
	if err != nil {
		panic("builtin YC source unavailable")
	}
	if _, err = jsplugin.DefaultRegistry.Register(pluginSource, jsplugin.Options{}); err != nil {
		panic("builtin YC registration failed")
	}
	catalogRaw, err := ycapi.Snapshot()
	if err != nil {
		panic("approved catalog unavailable")
	}
	var catalog ycapi.Catalog
	if err = common.Unmarshal(catalogRaw, &catalog); err != nil {
		panic("approved catalog decode failed")
	}
	var selected *ycapi.Model
	for i := range catalog.Models {
		if catalog.Models[i].Kind == "video" && len(catalog.Models[i].Offers) > 0 {
			selected = &catalog.Models[i]
			break
		}
	}
	need(selected != nil, "no known legacy video contract")
	channel := model.Channel{Type: constant.ChannelTypeTaskPlugin, Status: common.ChannelStatusEnabled, Name: in.Scope, Models: selected.ID, Group: "default", Key: "synthetic-" + randomHex(16), BaseURL: &in.SupplierBase}
	channel.SetSetting(kitdto.ChannelSettings{TaskPluginKey: "ycapi"})
	if err = channel.Insert(); err != nil {
		panic("synthetic channel creation failed")
	}
	model.InitChannelCache()
	model.InitOptionMap()
	snapshot, err := model.GetModelConfigurationSnapshot(selected.ID)
	if err != nil {
		panic("normal model snapshot failed")
	}
	need(len(snapshot.Entries) == 1 && snapshot.Entries[0].ModelName == selected.ID, "exact model snapshot required")
	definition := snapshot.Entries[0].Definition
	definition.Kind, definition.Enabled, definition.Source = "video", true, "NEW synthetic native runtime qualification only; no supplier price evidence"
	definition.Parameters = nil
	definition.MediaExecution = nil
	definition.TextCostPolicy = nil
	definition.SupplierLiabilityPolicy = nil
	definition.Routes = []model.ModelConfigurationRoute{{ChannelID: channel.Id, Group: "default", UpstreamModel: selected.ID, Enabled: true}}
	definition.Pricing = model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": `tier("synthetic", u("seconds") * 0.001)`}
	if err = model.SaveModelConfigurationDraft(snapshot.Revision, snapshot.Entries[0].BaseVersion, definition); err != nil {
		panic("normal synthetic model draft failed")
	}
	snapshot, err = model.GetModelConfigurationSnapshot(selected.ID)
	if err != nil {
		panic("synthetic draft reread failed")
	}
	if err = model.PublishModelConfigurations(snapshot.Revision, []string{selected.ID}, ""); err != nil {
		panic("normal synthetic model publish failed")
	}

	request := map[string]any{"model": selected.ID, "prompt": "NEW synthetic qualifier " + in.Scope}
	for k, v := range selected.Offers[0].Params {
		// This fixture is explicitly legacy T2V; mode is an internal catalog key.
		if k == "mode" {
			need(v == "text-to-video", "explicit synthetic legacy T2V only")
			continue
		}
		request[k] = v
	}
	history := seedSchedulerHistory()
	scale := seedProtectionScale(in, u, channel, selected.ID)
	privateFile(in.Output, map[string]any{"schema": 1, "scope": in.Scope, "scheduler_history": history, "protection_scale": scale, "mode": "NORMAL_SYNTHETIC_SEED_COMPLETE_NOT_TASK_SUBMITTED", "user_id": u.Id, "session_id": bundle.Session.SID, "auth_version": 1, "access_token": bundle.AccessToken, "access_expires_at": bundle.AccessExpiresAt, "refresh_token": bundle.RefreshToken, "relay_key": relayKey, "token_id": tokenID, "model": selected.ID, "request": request, "accepted_submit_path": "/v1/videos", "task_get_prefix": "/v1/videos/", "channel_id": channel.Id, "created_users": 1, "created_sessions": 1, "model_price_is_synthetic": true})
}

func cleanupRows(in input) {
	need(in.UserID > 1, "exact synthetic user required")
	var u model.User
	if err := model.DB.First(&u, in.UserID).Error; err != nil {
		panic("synthetic owner missing")
	}
	need(strings.HasPrefix(u.Username, "qual_") && u.Group == "default", "synthetic owner binding failed")
	var exists int64
	if err := model.DB.Model(&model.UserSession{}).Where("user_agent = ?", in.Scope+":cleanup-probe").Count(&exists).Error; err != nil {
		panic("cleanup seed count failed")
	}
	need(exists == 0, "cleanup probe already consumed")
	now := time.Now().Unix()
	rows := []model.UserSession{
		{SID: randomHex(16), UserID: u.Id, Version: 1, UserAuthVersion: 1, Status: model.UserSessionStatusActive, RefreshHash: randomHex(32), LoginMethod: "synthetic_cleanup", UserAgent: in.Scope + ":cleanup-probe", CreatedAt: now - 172800, LastActiveAt: now - 172800, ExpiresAt: now - 60},
		{SID: randomHex(16), UserID: u.Id, Version: 1, UserAuthVersion: 1, Status: model.UserSessionStatusRevoked, RefreshHash: randomHex(32), LoginMethod: "synthetic_cleanup", UserAgent: in.Scope + ":cleanup-probe", CreatedAt: now - 864000, LastActiveAt: now - 864000, ExpiresAt: now + 3600, RevokedAt: now - 691200, RevokedReason: "synthetic_owned_probe"},
	}
	if err := model.DB.Create(&rows).Error; err != nil {
		panic("synthetic cleanup fixture insertion failed")
	}
	privateFile(in.Output, map[string]any{"schema": 1, "scope": in.Scope, "mode": "SYNTHETIC_CLEANUP_PROBES_INSERTED_AFTER_OLD_START", "count": len(rows), "user_id": u.Id, "not_login_credentials": true, "before_candidate_start": true})
}

func run() {
	path := flag.String("input", "", "new private synthetic input")
	flag.Parse()
	need(os.Geteuid() == 0 && *path != "", "owned Linux root fixture execution required")
	in := load(*path)
	connect(in)
	switch in.Mode {
	case "seed":
		seed(in)
	case "append_cleanup_rows":
		cleanupRows(in)
	default:
		panic("unknown synthetic mode")
	}
	sql, err := model.DB.DB()
	if err == nil {
		_ = sql.Close()
	}
}

func main() {
	// Never print database errors, DSNs, credentials or raw task data.
	defer func() {
		if recovered := recover(); recovered != nil {
			label := "UNCLASSIFIED_REDACTED"
			if check, ok := recovered.(fixedSeedCheck); ok {
				switch string(check) {
				case "only owned loopback supplier":
					label = "INPUT_SUPPLIER_ENDPOINT"
				case "only isolated literal PG endpoint", "exact synthetic database required", "connected database identity mismatch":
					label = "INPUT_SYNTHETIC_DATABASE_IDENTITY"
				case "synthetic scope required", "owned root required", "owned0700 root required":
					label = "INPUT_SYNTHETIC_SCOPE"
				}
			}
			_, _ = fmt.Fprintln(os.Stderr, "SYNTHETIC_SEED_FAILED_CHECK_ORIGINAL_PRIVATE_INTENT_NO_REPLAY", label)
			os.Exit(1)
		}
	}()
	run()
}
