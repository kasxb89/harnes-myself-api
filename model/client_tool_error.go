package model

import (
	"bytes"
	"errors"
	"regexp"
	"slices"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const MaxClientToolErrorBodyBytes = 2048

var (
	ErrInvalidClientToolError = errors.New("Invalid parameters")
	ErrClientToolErrorStorage = errors.New("Failed to save")

	clientToolErrorModelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,254}$`)
)

// ClientToolErrorInput deliberately has no free text, account identity or clock.
// It describes failures reported by a client, not gateway-observed relay errors.
type ClientToolErrorInput struct {
	Tool  string `json:"tool"`
	Code  string `json:"code"`
	Stage string `json:"stage"`
	Model string `json:"model,omitempty"`
}

type clientToolErrorField struct {
	seen bool
	raw  common.RawMessage
}

func (field *clientToolErrorField) UnmarshalJSON(data []byte) error {
	if field.seen || bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return ErrInvalidClientToolError
	}
	field.seen, field.raw = true, slices.Clone(data)
	return nil
}

// ParseClientToolError rejects aliases, duplicate fields and trailing JSON using
// the same common codec as all other host requests.
func ParseClientToolError(data []byte) (ClientToolErrorInput, error) {
	var input ClientToolErrorInput
	if len(data) == 0 || len(data) > MaxClientToolErrorBodyBytes || !utf8.Valid(data) {
		return input, ErrInvalidClientToolError
	}
	var object map[string]common.RawMessage
	if err := common.Unmarshal(data, &object); err != nil || len(object) < 3 || len(object) > 4 {
		return input, ErrInvalidClientToolError
	}
	for key := range object {
		switch key {
		case "tool", "code", "stage", "model":
		default:
			return input, ErrInvalidClientToolError
		}
	}
	var wire struct {
		Tool  clientToolErrorField `json:"tool"`
		Code  clientToolErrorField `json:"code"`
		Stage clientToolErrorField `json:"stage"`
		Model clientToolErrorField `json:"model"`
	}
	if err := common.Unmarshal(data, &wire); err != nil || !wire.Tool.seen || !wire.Code.seen || !wire.Stage.seen {
		return input, ErrInvalidClientToolError
	}
	for _, field := range []struct {
		wire clientToolErrorField
		out  *string
	}{
		{wire.Tool, &input.Tool}, {wire.Code, &input.Code}, {wire.Stage, &input.Stage},
		{wire.Model, &input.Model},
	} {
		if field.wire.seen {
			if err := common.Unmarshal(field.wire.raw, field.out); err != nil || *field.out == "" {
				return ClientToolErrorInput{}, ErrInvalidClientToolError
			}
		}
	}
	return input, validateClientToolError(input)
}

var clientToolErrorStages = map[string][]string{
	"DURATION_NOT_SUPPORTED":            {"preflight"},
	"AUDIO_NOT_SUPPORTED":               {"preflight"},
	"SHOT_DURATION_UNSUPPORTED":         {"preflight"},
	"MODEL_NOT_AVAILABLE":               {"preflight"},
	"INVALID_ARGUMENT":                  {"preflight"},
	"CREATIVE_VIDEO_INTENT_UNAVAILABLE": {"preflight"},
	"CREATIVE_SUBMISSION_UNKNOWN":       {"submit"},
	"TRANSPORT_TIMEOUT":                 {"submit", "query"},
	"LOCAL_SAVE_FAILED":                 {"local-save"},
	"QUEUE_WAIT_TIMEOUT":                {"query"},
	"TASK_FAILED":                       {"query"},
}

func ValidClientToolErrorCode(code string) bool {
	_, ok := clientToolErrorStages[code]
	return ok
}

func ValidClientToolErrorStage(stage string) bool {
	return stage == "preflight" || stage == "submit" || stage == "query" || stage == "local-save"
}

func validateClientToolError(input ClientToolErrorInput) error {
	switch input.Tool {
	case "generate_video", "generate_video_project", "generate_image", "generate_image_project":
	default:
		return ErrInvalidClientToolError
	}
	validPair := slices.Contains(clientToolErrorStages[input.Code], input.Stage)
	if !validPair || (input.Model != "" && !clientToolErrorModelID.MatchString(input.Model)) {
		return ErrInvalidClientToolError
	}
	return nil
}

type clientToolErrorMetadata struct {
	Source string `json:"source"`
	Tool   string `json:"tool"`
	Stage  string `json:"stage"`
}

// ClientToolErrorView exposes only the structured allowlist. Never return a raw
// Log, whose other fields may hold gateway diagnostics or billing information.
type ClientToolErrorView struct {
	ID         int    `json:"id"`
	ReceivedAt int64  `json:"received_at"`
	Source     string `json:"source"`
	UserID     int    `json:"user_id"`
	Username   string `json:"username"`
	Tool       string `json:"tool"`
	Model      string `json:"model,omitempty"`
	Code       string `json:"code"`
	Stage      string `json:"stage"`
}

type ClientToolErrorFilter struct {
	Start, End                   int64
	Username, Model, Code, Stage string
}

// RecordClientToolError uses existing Log storage without invoking any billing
// or upstream path.
func RecordClientToolError(userID int, input ClientToolErrorInput) (*ClientToolErrorView, error) {
	if userID <= 0 || validateClientToolError(input) != nil {
		return nil, ErrInvalidClientToolError
	}
	if DB == nil || LOG_DB == nil {
		return nil, ErrClientToolErrorStorage
	}
	// Client diagnostics never print input fields, SQL parameters or raw driver
	// errors, including when a globally verbose database logger is enabled.
	db := DB.Session(&gorm.Session{Logger: logger.Discard})
	logDB := LOG_DB.Session(&gorm.Session{Logger: logger.Discard})
	var user User
	if err := db.Select("id", "username").First(&user, userID).Error; err != nil {
		return nil, ErrClientToolErrorStorage
	}
	if input.Model != "" {
		var candidates []string
		if err := db.Model(&Ability{}).Where("model = ?", input.Model).Pluck("model", &candidates).Error; err != nil {
			return nil, ErrClientToolErrorStorage
		}
		// MySQL's common text collations fold case. Compare the stored exact
		// identifier in Go instead of accepting a collation alias.
		if !slices.Contains(candidates, input.Model) {
			return nil, ErrInvalidClientToolError
		}
	}
	metadata := clientToolErrorMetadata{Source: "client", Tool: input.Tool, Stage: input.Stage}
	encoded, err := common.Marshal(metadata)
	if err != nil {
		return nil, ErrClientToolErrorStorage
	}
	row := Log{UserId: userID, Username: user.Username, CreatedAt: common.GetTimestamp(), Type: LogTypeClientError,
		Content: input.Code, ModelName: input.Model, Other: string(encoded)}
	// Preserve the normal log event identity and ClickHouse ordering even when
	// the client has no persisted relay request to correlate.
	ensureLogRequestId(&row)
	if err := logDB.Create(&row).Error; err != nil {
		return nil, ErrClientToolErrorStorage
	}
	return &ClientToolErrorView{ID: row.Id, ReceivedAt: row.CreatedAt, Source: "client", UserID: userID, Username: user.Username,
		Tool: input.Tool, Model: input.Model, Code: input.Code, Stage: input.Stage}, nil
}

func ListClientToolErrors(filter ClientToolErrorFilter, offset, limit int) ([]ClientToolErrorView, int64, error) {
	items := make([]ClientToolErrorView, 0)
	if LOG_DB == nil {
		return nil, 0, ErrClientToolErrorStorage
	}
	query := LOG_DB.Session(&gorm.Session{Logger: logger.Discard}).Model(&Log{}).Where("type = ? AND created_at >= ? AND created_at <= ?", LogTypeClientError, filter.Start, filter.End)
	if filter.Username != "" {
		query = query.Where("username = ?", filter.Username)
	}
	if filter.Model != "" {
		if common.UsingLogDatabase(common.DatabaseTypeMySQL) {
			query = query.Where("BINARY model_name = ?", filter.Model)
		} else {
			query = query.Where("model_name = ?", filter.Model)
		}
	}
	if filter.Code != "" {
		query = query.Where("content = ?", filter.Code)
	}
	if filter.Stage != "" {
		// Stage is a fixed enum, never arbitrary user input or a JSON SQL operator.
		if !ValidClientToolErrorStage(filter.Stage) {
			return nil, 0, ErrInvalidClientToolError
		}
		query = query.Where("other LIKE ?", `%"stage":"`+filter.Stage+`"%`)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, ErrClientToolErrorStorage
	}
	var rows []Log
	order := "created_at desc, id desc"
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		order = clickHouseLogOrder("")
	}
	if err := query.Order(order).Offset(offset).Limit(limit).Find(&rows).Error; err != nil {
		return nil, 0, ErrClientToolErrorStorage
	}
	for index, row := range rows {
		var metadata clientToolErrorMetadata
		if err := common.UnmarshalJsonStr(row.Other, &metadata); err != nil || metadata.Source != "client" ||
			validateClientToolError(ClientToolErrorInput{Tool: metadata.Tool, Code: row.Content, Stage: metadata.Stage, Model: row.ModelName}) != nil {
			return nil, 0, ErrClientToolErrorStorage
		}
		if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
			row.Id = offset + index + 1
		}
		items = append(items, ClientToolErrorView{ID: row.Id, ReceivedAt: row.CreatedAt, Source: "client", UserID: row.UserId,
			Username: row.Username, Tool: metadata.Tool, Model: row.ModelName, Code: row.Content, Stage: metadata.Stage})
	}
	return items, total, nil
}
