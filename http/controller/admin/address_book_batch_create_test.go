package admin

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/sirupsen/logrus"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// setupBatchCreateTestEnv prepares the minimal runtime for the BatchCreate
// interface regression: in-memory SQLite (User/AddressBook/Collection/Tag), the
// AddressBookService, and the i18n/validator stubs the handler uses. It restores
// the swapped globals on cleanup.
func setupBatchCreateTestEnv(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:ab_batch_create?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&model.User{}, &model.AddressBook{}, &model.AddressBookCollection{}, &model.Tag{}); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	oldService, oldDB, oldGlobalLogger, oldLocalizer, oldValidator :=
		service.AllService, service.DB, global.Logger, global.Localizer, global.Validator
	t.Cleanup(func() {
		service.AllService, service.DB = oldService, oldDB
		global.Logger, global.Localizer, global.Validator = oldGlobalLogger, oldLocalizer, oldValidator
		_ = sqlDB.Close()
	})
	service.DB = db
	service.AllService = &service.Service{AddressBookService: &service.AddressBookService{}}
	global.Logger = logrus.New()
	global.Logger.SetOutput(io.Discard)
	bundle := i18n.NewBundle(language.English)
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
	global.ApiInitValidator()
	return db
}

func newBatchCreateEngine() *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.POST("/api/admin/address_book/batchCreate", (&AddressBook{}).BatchCreate)
	return engine
}

func postBatchCreate(t *testing.T, engine *gin.Engine, payload map[string]interface{}) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/admin/address_book/batchCreate", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

func decodeBatchCreateResp(t *testing.T, w *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode response: %v (body=%s)", err, w.Body.String())
	}
	return m
}

// TestBatchCreateRejectsZeroUserIds is the interface regression for Issue #30
// re-review 9ce416e7 P2-2: a mixed list [valid, 0] and a zero-only list [0] must
// both FAIL with zero writes. Previously the length-only check let [valid, 0]
// pass, trigger the multi-user tag/collection clearing, and partially succeed
// (writing only the valid user); [0] reported success with zero writes.
func TestBatchCreateRejectsZeroUserIds(t *testing.T) {
	db := setupBatchCreateTestEnv(t)
	user := model.User{Username: "bc-user", AuthSource: model.AuthSourceLocal}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	engine := newBatchCreateEngine()

	// [valid, 0]: must fail (code 101), zero writes.
	w := postBatchCreate(t, engine, map[string]interface{}{
		"id": "bc-mixed", "user_ids": []uint{user.Id, 0}, "tags": []string{},
	})
	if code := decodeBatchCreateResp(t, w)["code"]; code != float64(101) {
		t.Fatalf("mixed [valid,0]: code = %v, want 101", code)
	}
	// [0]: must fail (code 101), zero writes.
	w = postBatchCreate(t, engine, map[string]interface{}{
		"id": "bc-zero", "user_ids": []uint{0}, "tags": []string{},
	})
	if code := decodeBatchCreateResp(t, w)["code"]; code != float64(101) {
		t.Fatalf("[0]: code = %v, want 101", code)
	}
	var cnt int64
	if err := db.Model(&model.AddressBook{}).Count(&cnt).Error; err != nil {
		t.Fatal(err)
	}
	if cnt != 0 {
		t.Fatalf("invalid batch wrote %d rows, want 0", cnt)
	}
}

// TestBatchCreateRepeatedSingleIdKeepsTagsAndCollection is the interface
// regression for Issue #30 re-review 9ce416e7 P2-2: repeating the SAME valid id
// ([5, 5]) dedupes to one user — it must NOT be treated as multi-user, so the
// request's tags and collection are preserved. Previously ul=2 (length including
// the duplicate) wrongly cleared the tags and reset the collection to 0.
func TestBatchCreateRepeatedSingleIdKeepsTagsAndCollection(t *testing.T) {
	db := setupBatchCreateTestEnv(t)
	user := model.User{Username: "bc-dup-user", AuthSource: model.AuthSourceLocal}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	coll := model.AddressBookCollection{UserId: user.Id, Name: "bc-coll"}
	if err := db.Create(&coll).Error; err != nil {
		t.Fatal(err)
	}
	engine := newBatchCreateEngine()
	w := postBatchCreate(t, engine, map[string]interface{}{
		"id": "bc-dup", "user_ids": []uint{user.Id, user.Id},
		"tags": []string{"keep-me"}, "collection_id": coll.Id,
	})
	if code := decodeBatchCreateResp(t, w)["code"]; code != float64(0) {
		t.Fatalf("repeated single id: code = %v, want 0 (success); body=%s", code, w.Body.String())
	}
	var stored model.AddressBook
	if err := db.First(&stored, "id = ? AND user_id = ?", "bc-dup", user.Id).Error; err != nil {
		t.Fatalf("entry not created: %v", err)
	}
	// Collection preserved (not reset to 0 by the multi-user logic).
	if stored.CollectionId != coll.Id {
		t.Fatalf("collection_id = %d, want %d (multi-user logic wrongly reset it)", stored.CollectionId, coll.Id)
	}
	// Tags preserved (not cleared to an empty list).
	if got := string(stored.Tags); got == "" || got == "[]" || got == "null" {
		t.Fatalf("tags cleared for repeated single id: %q", got)
	}
}
