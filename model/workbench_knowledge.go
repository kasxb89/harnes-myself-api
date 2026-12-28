package model

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrKnowledgeConflict = errors.New("knowledge revision or request changed")

type WorkbenchKnowledgeScope struct {
	SubjectType string `json:"subject_type"`
	SubjectID   string `json:"subject_id"`
	SceneID     string `json:"scene_id"`
}

type WorkbenchKnowledgeSpace struct {
	ID           string `gorm:"type:char(64);primaryKey" json:"space_id"`
	UserID       int    `gorm:"index" json:"-"`
	Module       string `gorm:"type:varchar(16)" json:"-"`
	SubjectType  string `gorm:"type:varchar(16)" json:"-"`
	SubjectID    string `gorm:"type:varchar(128)" json:"-"`
	SceneID      string `gorm:"type:varchar(32)" json:"-"`
	Revision     int    `json:"revision"`
	NextRevision int    `json:"-"`
	JobID        string `gorm:"type:char(32)" json:"-"`
}

type WorkbenchKnowledgeDocument struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Text   string `json:"text"`
	SHA256 string `json:"sha256"`
}

type WorkbenchKnowledgeVersion struct {
	ID             string   `gorm:"type:char(64);primaryKey" json:"-"`
	SpaceID        string   `gorm:"type:char(64);uniqueIndex:wcs_knowledge_version,priority:1" json:"-"`
	Revision       int      `gorm:"uniqueIndex:wcs_knowledge_version,priority:2" json:"revision"`
	Status         string   `gorm:"type:varchar(16)" json:"status"`
	ContentHash    string   `gorm:"type:char(64)" json:"content_hash"`
	EmbeddingModel string   `gorm:"type:varchar(200)" json:"embedding_model"`
	Documents      LongText `json:"-"`
	CreatedAt      int64    `json:"-"`
}

type WorkbenchKnowledgeChunk struct {
	ID         string `gorm:"type:char(64);primaryKey"`
	VersionID  string `gorm:"type:char(64);index"`
	DocumentID string `gorm:"type:char(64)"`
	Source     string `gorm:"type:varchar(255)"`
	Ordinal    int
	Text       LongText
	Vector     LongText
}

type WorkbenchKnowledgeJob struct {
	ID               string `gorm:"type:char(32);primaryKey" json:"id"`
	SpaceID          string `gorm:"type:char(64);uniqueIndex:wcs_knowledge_request,priority:1" json:"-"`
	RequestID        string `gorm:"type:char(64);uniqueIndex:wcs_knowledge_request,priority:2" json:"-"`
	Fingerprint      string `gorm:"type:char(64)" json:"-"`
	VersionID        string `gorm:"type:char(64)" json:"-"`
	ExpectedRevision int    `json:"-"`
	Status           string `gorm:"type:varchar(16);index" json:"status"`
	Completed        int    `json:"completed"`
	Total            int    `json:"total"`
	Error            string `gorm:"type:varchar(255)" json:"error"`
	LicenseID        int    `json:"-"`
	LicenseVersion   int64  `json:"-"`
	SessionID        string `gorm:"type:char(64)" json:"-"`
	UpdatedAt        int64  `json:"-"`
}

type WorkbenchKnowledgeSubject struct {
	SubjectType string `json:"subject_type"`
	SubjectID   string `json:"subject_id"`
	Label       string `json:"label"`
}

var knowledgeScene = regexp.MustCompile(`^(default|[a-f0-9]{32})$`)

func WorkbenchKnowledgeSubjects(userID int, module string) ([]WorkbenchKnowledgeSubject, error) {
	result := []WorkbenchKnowledgeSubject{}
	if err := RequireWorkbenchModule(DB, userID, module); err != nil {
		return nil, err
	}
	if module == "wechat" || module == "wecom" || module == "boss" {
		return result, nil
	}
	platform := map[string]string{"douyin": "1", "taobao": "2", "shipinhao": "3", "kuaishou": "4", "xiaohongshu": "5", "pinduoduo": "6", "jingdong": "8", "ali1688": "9"}[module]
	rows, err := ListXiaoshuDocuments(userID, "account")
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		var value map[string]any
		if common.UnmarshalJsonStr(row.Payload, &value) != nil || fmtAny(value["platformId"]) != platform {
			continue
		}
		shop, account := fmtAny(value["platformShopId"]), fmtAny(value["platformAccountId"])
		if shop == "" || account == "" {
			continue
		}
		code := map[string]string{"douyin": "dd", "taobao": "qn", "shipinhao": "wx", "kuaishou": "ks", "xiaohongshu": "xhs", "pinduoduo": "pdd", "jingdong": "jd", "ali1688": "ali1688"}[module]
		var count int64
		if err := DB.Model(&XiaoshuDocument{}).Where("company_id = ? AND kind = ? AND doc_key = ?", userID, "shop:"+code, shop).Count(&count).Error; err != nil {
			return nil, err
		}
		if count == 0 {
			continue
		}
		label := strings.TrimSpace(fmtAny(value["shopName"]) + " · " + fmtAny(value["accountName"]))
		result = append(result, WorkbenchKnowledgeSubject{"shop", strconv.Itoa(row.Id), label})
	}
	return result, nil
}

func WorkbenchKnowledgeSpaceID(userID int, module string, scope WorkbenchKnowledgeScope) (string, error) {
	if userID <= 0 || !WorkbenchModuleValid(module) || !knowledgeScene.MatchString(scope.SceneID) {
		return "", ErrWorkbenchDenied
	}
	if module == "wechat" || module == "wecom" || module == "boss" {
		if scope.SubjectType != "account" || !workbenchHex.MatchString(scope.SubjectID) {
			return "", ErrWorkbenchDenied
		}
	} else {
		if scope.SubjectType != "shop" {
			return "", ErrWorkbenchDenied
		}
		items, err := WorkbenchKnowledgeSubjects(userID, module)
		if err != nil {
			return "", err
		}
		if !slices.ContainsFunc(items, func(item WorkbenchKnowledgeSubject) bool { return item.SubjectID == scope.SubjectID }) {
			return "", ErrWorkbenchDenied
		}
	}
	return WorkbenchDigest(fmt.Sprintf("wcs-knowledge-v1\n%d\n%s\n%s\n%s\n%s", userID, module, scope.SubjectType, scope.SubjectID, scope.SceneID)), nil
}

func NormalizeWorkbenchKnowledgeDocuments(documents []WorkbenchKnowledgeDocument) ([]WorkbenchKnowledgeDocument, error) {
	if len(documents) > 100 {
		return nil, ErrWorkbenchDenied
	}
	result := make([]WorkbenchKnowledgeDocument, 0, len(documents))
	seen, total := map[string]bool{}, 0
	for _, doc := range documents {
		doc.Name = strings.TrimSpace(doc.Name)
		doc.Text = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(doc.Text, "\r\n", "\n"), "\r", "\n"))
		if !utf8.ValidString(doc.Name) || len(doc.Name) > 255 || doc.Name == "" || strings.ContainsAny(doc.Name, "/\\\r\n\x00") || !utf8.ValidString(doc.Text) || strings.ContainsRune(doc.Text, 0) || doc.Text == "" || utf8.RuneCountInString(doc.Text) > 200000 {
			return nil, ErrWorkbenchDenied
		}
		doc.ID = WorkbenchDigest(strings.ToLower(doc.Name))
		if seen[doc.ID] {
			return nil, ErrWorkbenchDenied
		}
		seen[doc.ID] = true
		doc.SHA256 = WorkbenchDigest(doc.Text)
		total += len(doc.Text)
		if total > 2_000_000 {
			return nil, ErrWorkbenchDenied
		}
		result = append(result, doc)
	}
	slices.SortFunc(result, func(a, b WorkbenchKnowledgeDocument) int { return strings.Compare(a.ID, b.ID) })
	return result, nil
}

// Access is rechecked for each paid batch. Only a database session identifier is
// durable; no request token or relay key is stored in the knowledge tables.
func AuthorizeWorkbenchKnowledge(job WorkbenchKnowledgeJob, space WorkbenchKnowledgeSpace, now int64) (*WorkbenchLicense, *Token, error) {
	var session WorkbenchSession
	if DB.Where("id = ? AND revoked_at = 0 AND expires_at > ?", job.SessionID, now).First(&session).Error != nil || session.UserID != space.UserID || session.LicenseID != job.LicenseID {
		return nil, nil, ErrWorkbenchDenied
	}
	var user User
	if DB.First(&user, space.UserID).Error != nil || user.Status != common.UserStatusEnabled || user.Role != common.RoleCommonUser || user.AuthVersion != session.UserAuthVersion {
		return nil, nil, ErrWorkbenchDenied
	}
	var parent UserSession
	if DB.Where("sid = ? AND user_id = ? AND status = ? AND revoked_at = 0 AND expires_at > ?", session.ParentSID, user.Id, UserSessionStatusActive, now).First(&parent).Error != nil || parent.UserAuthVersion != user.AuthVersion || WorkbenchPhoneAccountAllowed(DB, &user) != nil {
		return nil, nil, ErrWorkbenchDenied
	}
	var license WorkbenchLicense
	if DB.First(&license, job.LicenseID).Error != nil || license.UserID != user.Id || license.Version != job.LicenseVersion || session.Version != license.Version || license.Status != "enabled" || license.ExpiresAt != 0 && license.ExpiresAt <= now {
		return nil, nil, ErrWorkbenchDenied
	}
	if err := RequireWorkbenchModule(DB, user.Id, space.Module); err != nil {
		return nil, nil, err
	}
	if _, err := WorkbenchKnowledgeSpaceID(user.Id, space.Module, WorkbenchKnowledgeScope{space.SubjectType, space.SubjectID, space.SceneID}); err != nil {
		return nil, nil, err
	}
	var token Token
	if DB.Where("id = ? AND user_id = ? AND status = ?", license.TokenID, user.Id, common.TokenStatusEnabled).First(&token).Error != nil || token.ExpiredTime != -1 && token.ExpiredTime <= now {
		return nil, nil, ErrWorkbenchDenied
	}
	return &license, &token, nil
}

func CreateWorkbenchKnowledgeJob(space WorkbenchKnowledgeSpace, expected int, requestID, fingerprint, contentHash, embeddingModel string, documents []WorkbenchKnowledgeDocument, total int, license *WorkbenchLicense, session *WorkbenchSession) (*WorkbenchKnowledgeJob, bool, error) {
	raw, err := common.Marshal(documents)
	if err != nil {
		return nil, false, err
	}
	job := WorkbenchKnowledgeJob{}
	created := false
	err = DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&space).Error; err != nil {
			return err
		}
		var current WorkbenchKnowledgeSpace
		if err := lockForUpdate(tx).First(&current, "id = ?", space.ID).Error; err != nil {
			return err
		}
		if err := tx.Where("space_id = ? AND request_id = ?", space.ID, WorkbenchDigest(requestID)).First(&job).Error; err == nil {
			if job.Fingerprint != fingerprint {
				return ErrKnowledgeConflict
			}
			return nil
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if expected != current.Revision {
			return ErrKnowledgeConflict
		}
		if current.JobID != "" {
			var pending WorkbenchKnowledgeJob
			if tx.First(&pending, "id = ?", current.JobID).Error == nil && (pending.Status == "queued" || pending.Status == "running") {
				return ErrKnowledgeConflict
			}
		}
		id, err := workbenchRandom(16)
		if err != nil {
			return err
		}
		job = WorkbenchKnowledgeJob{ID: fmt.Sprintf("%x", id), SpaceID: space.ID, RequestID: WorkbenchDigest(requestID), Fingerprint: fingerprint, ExpectedRevision: expected, Status: "queued", Total: total, LicenseID: license.ID, LicenseVersion: license.Version, SessionID: session.ID, UpdatedAt: time.Now().Unix()}
		next := current.NextRevision + 1
		version := WorkbenchKnowledgeVersion{ID: WorkbenchDigest(fmt.Sprintf("%s\n%d", space.ID, next)), SpaceID: space.ID, Revision: next, Status: "building", ContentHash: contentHash, EmbeddingModel: embeddingModel, Documents: LongText(raw), CreatedAt: time.Now().Unix()}
		job.VersionID = version.ID
		if err := tx.Create(&version).Error; err != nil {
			return err
		}
		if err := tx.Create(&job).Error; err != nil {
			return err
		}
		created = true
		return tx.Model(&current).Updates(map[string]any{"next_revision": next, "job_id": job.ID}).Error
	})
	return &job, created, err
}

func CompleteWorkbenchKnowledgeJob(id string, chunks []WorkbenchKnowledgeChunk) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		var job WorkbenchKnowledgeJob
		if err := tx.First(&job, "id = ?", id).Error; err != nil {
			return err
		}
		var space WorkbenchKnowledgeSpace
		if err := lockForUpdate(tx).First(&space, "id = ?", job.SpaceID).Error; err != nil {
			return err
		}
		// All writers lock the space before its job, including rollback.
		if err := lockForUpdate(tx).First(&job, "id = ?", id).Error; err != nil {
			return err
		}
		if job.Status != "running" || space.JobID != id || space.Revision != job.ExpectedRevision {
			return ErrKnowledgeConflict
		}
		var version WorkbenchKnowledgeVersion
		if err := tx.First(&version, "id = ?", job.VersionID).Error; err != nil {
			return err
		}
		if len(chunks) > 0 {
			if err := tx.CreateInBatches(chunks, 64).Error; err != nil {
				return err
			}
		}
		if err := tx.Model(&version).Update("status", "ready").Error; err != nil {
			return err
		}
		if err := tx.Model(&job).Updates(map[string]any{"status": "ready", "completed": job.Total, "error": "", "updated_at": time.Now().Unix()}).Error; err != nil {
			return err
		}
		return tx.Model(&space).Update("revision", version.Revision).Error
	})
}

func InterruptWorkbenchKnowledgeJobs() error {
	return DB.Model(&WorkbenchKnowledgeJob{}).Where("status IN ?", []string{"queued", "running"}).Updates(map[string]any{"status": "interrupted", "error": "服务已重启，本次索引未继续；旧版本保持有效", "updated_at": time.Now().Unix()}).Error
}

func RollbackWorkbenchKnowledge(spaceID string, expected, target int) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		var space WorkbenchKnowledgeSpace
		if err := lockForUpdate(tx).First(&space, "id = ?", spaceID).Error; err != nil {
			return err
		}
		if space.Revision != expected {
			return ErrKnowledgeConflict
		}
		var version WorkbenchKnowledgeVersion
		if err := tx.Where("space_id = ? AND revision = ? AND status = ?", spaceID, target, "ready").First(&version).Error; err != nil {
			return ErrKnowledgeConflict
		}
		if space.JobID != "" {
			if err := tx.Model(&WorkbenchKnowledgeJob{}).Where("id = ? AND status IN ?", space.JobID, []string{"queued", "running"}).Updates(map[string]any{"status": "interrupted", "error": "已切换资料版本，本次索引停止", "updated_at": time.Now().Unix()}).Error; err != nil {
				return err
			}
		}
		return tx.Model(&space).Update("revision", target).Error
	})
}
