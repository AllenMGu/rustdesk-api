package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
)

// setupSharedProfilesEnv 准备 /ab/shared/profiles 测试环境：在安全测试环境之上
// 补齐地址簿集合与共享规则表（User 已由 setupSecurityTestEnv 迁移）。
func setupSharedProfilesEnv(t *testing.T, dsn string) {
	t.Helper()
	setupSecurityTestEnv(t, dsn)
	if err := service.DB.AutoMigrate(&model.AddressBookCollection{}, &model.AddressBookCollectionRule{}); err != nil {
		t.Fatal(err)
	}
}

func newSharedProfilesEngine(user *model.User) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.POST("/ab/shared/profiles", func(c *gin.Context) {
		c.Set("curUser", user)
		(&Ab{}).SharedProfiles(c)
	})
	return engine
}

func getSharedProfiles(t *testing.T, engine *gin.Engine) (int, []map[string]interface{}) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/ab/shared/profiles", nil)
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("shared-profiles returned %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Total int                      `json:"total"`
		Data  []map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp.Total, resp.Data
}

// TestSharedProfilesEnumeratesAllOwnedCollections 回归 Issue #30 re-review
// bc961bc6 P2-7 / 3d77c1f8 #19：/ab/shared/profiles 必须枚举用户的全部自有集合
// （键集分页，批 500），不得在单页处截断；total 必须等于返回条数。
func TestSharedProfilesEnumeratesAllOwnedCollections(t *testing.T) {
	setupSharedProfilesEnv(t, "file:shared_profiles_page?mode=memory&cache=shared")
	user := model.User{Username: "owner-account", AuthSource: model.AuthSourceLocal}
	if err := service.DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}

	const count = 1001 // 跨越多页（批 500）：500 + 500 + 1
	collections := make([]*model.AddressBookCollection, 0, count)
	for i := 0; i < count; i++ {
		collections = append(collections, &model.AddressBookCollection{
			UserId: user.Id,
			Name:   fmt.Sprintf("coll-%04d", i),
		})
	}
	if err := service.DB.CreateInBatches(collections, 500).Error; err != nil {
		t.Fatal(err)
	}

	total, data := getSharedProfiles(t, newSharedProfilesEngine(&user))
	if total != count {
		t.Fatalf("total mismatch: got %d, want %d", total, count)
	}
	if len(data) != count {
		t.Fatalf("data truncated: got %d entries, want %d", len(data), count)
	}
	// 末页（跨页边界）的集合必须出现，证明键集分页未提前终止。
	last := collections[count-1]
	lastGuid := fmt.Sprintf("%d-%d-%d", user.GroupId, user.Id, last.Id)
	for _, entry := range data {
		if entry["guid"] == lastGuid {
			return
		}
	}
	t.Fatalf("last-page collection %s missing (keyset pagination truncated)", lastGuid)
}

// TestSharedProfilesIncludesSharedCollections 验证他人共享给当前用户的集合同样出现
// （CollectionReadRules -> ListCollectionByIds -> 属主回填），total 反映全部条目。
func TestSharedProfilesIncludesSharedCollections(t *testing.T) {
	setupSharedProfilesEnv(t, "file:shared_profiles_shared?mode=memory&cache=shared")
	user := model.User{Username: "viewer", AuthSource: model.AuthSourceLocal}
	owner := model.User{Username: "sharer", AuthSource: model.AuthSourceLocal}
	if err := service.DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.DB.Create(&owner).Error; err != nil {
		t.Fatal(err)
	}
	ownColl := &model.AddressBookCollection{UserId: user.Id, Name: "own-coll"}
	sharedColl := &model.AddressBookCollection{UserId: owner.Id, Name: "shared-coll"}
	if err := service.DB.Create(ownColl).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.DB.Create(sharedColl).Error; err != nil {
		t.Fatal(err)
	}
	rule := &model.AddressBookCollectionRule{
		UserId:       owner.Id,
		CollectionId: sharedColl.Id,
		Rule:         model.ShareAddressBookRuleRuleRead,
		Type:         model.ShareAddressBookRuleTypePersonal,
		ToId:         user.Id,
	}
	if err := service.DB.Create(rule).Error; err != nil {
		t.Fatal(err)
	}

	total, data := getSharedProfiles(t, newSharedProfilesEngine(&user))
	if total != 2 || len(data) != 2 {
		t.Fatalf("expected 2 profiles (own + shared), got total=%d data=%d", total, len(data))
	}
	owners := map[string]bool{}
	names := map[string]bool{}
	for _, entry := range data {
		if o, ok := entry["owner"].(string); ok {
			owners[o] = true
		}
		if n, ok := entry["name"].(string); ok {
			names[n] = true
		}
	}
	if !owners["viewer"] || !owners["sharer"] {
		t.Fatalf("expected both owners in payload: %v", owners)
	}
	if !names["own-coll"] || !names["shared-coll"] {
		t.Fatalf("expected both collections in payload: %v", names)
	}
}

// TestSharedProfilesSkipsOrphanOwnerWithoutPanic 回归 Issue #30 re-review
// bc961bc6 P2-7：属主缺失（孤儿规则）时不得解引用 nil 而 panic，应安全跳过该条。
func TestSharedProfilesSkipsOrphanOwnerWithoutPanic(t *testing.T) {
	setupSharedProfilesEnv(t, "file:shared_profiles_orphan?mode=memory&cache=shared")
	user := model.User{Username: "viewer2", AuthSource: model.AuthSourceLocal}
	if err := service.DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	// 属主 ID 不存在于 users 表，模拟孤儿共享规则。
	const ghostUserId = 999999
	orphanColl := &model.AddressBookCollection{UserId: ghostUserId, Name: "orphan-coll"}
	if err := service.DB.Create(orphanColl).Error; err != nil {
		t.Fatal(err)
	}
	rule := &model.AddressBookCollectionRule{
		UserId:       ghostUserId,
		CollectionId: orphanColl.Id,
		Rule:         model.ShareAddressBookRuleRuleRead,
		Type:         model.ShareAddressBookRuleTypePersonal,
		ToId:         user.Id,
	}
	if err := service.DB.Create(rule).Error; err != nil {
		t.Fatal(err)
	}

	// 不应 panic；孤儿集合被跳过，total 反映有效条数（0）。
	total, data := getSharedProfiles(t, newSharedProfilesEngine(&user))
	if total != 0 || len(data) != 0 {
		t.Fatalf("orphan collection should be skipped: got total=%d data=%d", total, len(data))
	}
}