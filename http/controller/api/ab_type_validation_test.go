package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
)

// setupAbTypeTestEnv 准备地址簿请求类型校验测试环境。
func setupAbTypeTestEnv(t *testing.T, dsn string) *model.User {
	t.Helper()
	setupSecurityTestEnv(t, dsn)
	if err := service.DB.AutoMigrate(
		&model.AddressBook{}, &model.Tag{},
		&model.AddressBookCollection{}, &model.AddressBookCollectionRule{},
	); err != nil {
		t.Fatal(err)
	}
	user := model.User{Username: "ab-user", AuthSource: model.AuthSourceLocal, GroupId: 1}
	if err := service.DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	return &user
}

func newAbEngine(user *model.User) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(gin.Recovery()) // panic 会被转为 500，测试以状态码断言"无 panic"
	withUser := func(c *gin.Context) {
		c.Set("curUser", user)
		c.Next()
	}
	engine.PUT("/ab/peer/update/:guid", withUser, (&Ab{}).PeerUpdate)
	engine.POST("/ab/peer/add/:guid", withUser, (&Ab{}).PeerAdd)
	engine.POST("/ab/tag/add/:guid", withUser, (&Ab{}).TagAdd)
	return engine
}

func doAbRequest(t *testing.T, engine *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

func guidOf(user *model.User, cid uint) string {
	return fmt.Sprintf("%d-%d-%d", user.GroupId, user.Id, cid)
}

// TestPeerUpdateRejectsNonStringId 回归 Issue #30 21：数字/对象/null 的 id
// 必须是参数错误（400），而不是裸类型断言触发的 panic/500。
func TestPeerUpdateRejectsNonStringId(t *testing.T) {
	user := setupAbTypeTestEnv(t, "file:ab_peer_update_id?mode=memory&cache=shared")
	engine := newAbEngine(user)
	for _, body := range []string{`{"id": 123}`, `{"id": null}`, `{"id": {"nested": true}}`} {
		w := doAbRequest(t, engine, http.MethodPut, "/ab/peer/update/"+guidOf(user, 0), body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("body %s returned %d (want 400, a panic would surface as 500): %s", body, w.Code, w.Body.String())
		}
	}
}

// TestPeerUpdateRejectsWrongFieldTypes 回归 Issue #30 21：更新字段的类型
// 必须严格校验——password/hash/alias 须为字符串、tags 须为数组。
func TestPeerUpdateRejectsWrongFieldTypes(t *testing.T) {
	user := setupAbTypeTestEnv(t, "file:ab_peer_update_types?mode=memory&cache=shared")
	if err := service.DB.Create(&model.AddressBook{Id: "ab-1", UserId: user.Id, CollectionId: 0}).Error; err != nil {
		t.Fatal(err)
	}
	engine := newAbEngine(user)
	for _, body := range []string{
		`{"id": "ab-1", "password": {"nested": true}}`,
		`{"id": "ab-1", "alias": 42}`,
		`{"id": "ab-1", "tags": "not-an-array"}`,
		`{"id": "ab-1", "tags": {"a": 1}}`,
	} {
		w := doAbRequest(t, engine, http.MethodPut, "/ab/peer/update/"+guidOf(user, 0), body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("body %s returned %d (want 400): %s", body, w.Code, w.Body.String())
		}
	}
	// 非法输入不得修改任何行。
	var stored model.AddressBook
	if err := service.DB.First(&stored, "id = ?", "ab-1").Error; err != nil {
		t.Fatal(err)
	}
	if stored.Alias != "" {
		t.Fatal("invalid update modified the row")
	}
}

// TestPeerUpdateValidUpdateStillWorks 验证合法更新不受严格校验影响。
func TestPeerUpdateValidUpdateStillWorks(t *testing.T) {
	user := setupAbTypeTestEnv(t, "file:ab_peer_update_valid?mode=memory&cache=shared")
	if err := service.DB.Create(&model.AddressBook{Id: "ab-1", UserId: user.Id, CollectionId: 0}).Error; err != nil {
		t.Fatal(err)
	}
	engine := newAbEngine(user)
	w := doAbRequest(t, engine, http.MethodPut, "/ab/peer/update/"+guidOf(user, 0),
		`{"id": "ab-1", "alias": "new-alias", "tags": ["t1", "t2"], "ignored": "dropped"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("valid update returned %d: %s", w.Code, w.Body.String())
	}
	var stored model.AddressBook
	if err := service.DB.First(&stored, "id = ?", "ab-1").Error; err != nil {
		t.Fatal(err)
	}
	if stored.Alias != "new-alias" {
		t.Fatalf("alias not updated: %+v", stored)
	}
	if !strings.Contains(string(stored.Tags), "t1") || !strings.Contains(string(stored.Tags), "t2") {
		t.Fatalf("tags not updated: %+v", stored)
	}
}

// TestTagAddIgnoresClientPrimaryKeyAndCollection 回归 Issue #30 21：
// 标签创建忽略客户端主键，且嵌套 collection 对象不得触发 GORM 关联
// upsert（否则可篡改他人集合）。
func TestTagAddIgnoresClientPrimaryKeyAndCollection(t *testing.T) {
	user := setupAbTypeTestEnv(t, "file:ab_tag_add?mode=memory&cache=shared")
	victim := model.AddressBookCollection{IdModel: model.IdModel{Id: 5}, UserId: user.Id, Name: "original"}
	if err := service.DB.Create(&victim).Error; err != nil {
		t.Fatal(err)
	}
	engine := newAbEngine(user)
	w := doAbRequest(t, engine, http.MethodPost, "/ab/tag/add/"+guidOf(user, 0),
		`{"id": 99, "name": "tagX", "color": 7, "collection": {"id": 5, "name": "hijacked"}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("tag add returned %d: %s", w.Code, w.Body.String())
	}
	var tag model.Tag
	if err := service.DB.First(&tag, "name = ?", "tagX").Error; err != nil {
		t.Fatal(err)
	}
	if tag.Id == 99 {
		t.Fatal("client-supplied primary key was honored")
	}
	var stored model.AddressBookCollection
	if err := service.DB.First(&stored, 5).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Name != "original" {
		t.Fatalf("nested collection object hijacked the collection: %+v", stored)
	}
	var collections int64
	if err := service.DB.Model(&model.AddressBookCollection{}).Count(&collections).Error; err != nil {
		t.Fatal(err)
	}
	if collections != 1 {
		t.Fatalf("nested collection object created an extra collection row: %d", collections)
	}
}

// TestPeerAddIgnoresClientRowId 回归 Issue #30 21：地址添加忽略客户端
// row_id，主键由服务端分配。
func TestPeerAddIgnoresClientRowId(t *testing.T) {
	user := setupAbTypeTestEnv(t, "file:ab_peer_add?mode=memory&cache=shared")
	engine := newAbEngine(user)
	w := doAbRequest(t, engine, http.MethodPost, "/ab/peer/add/"+guidOf(user, 0),
		`{"row_id": 777, "id": "new-peer", "username": "u", "hostname": "h", "platform": "Windows"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("peer add returned %d: %s", w.Code, w.Body.String())
	}
	var stored model.AddressBook
	if err := service.DB.First(&stored, "id = ?", "new-peer").Error; err != nil {
		t.Fatal(err)
	}
	if stored.RowId == 777 {
		t.Fatal("client-supplied row_id was honored")
	}
}
