package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
)

// setupSharedPeerEnv 准备 SharedPeer 生命周期测试环境。
func setupSharedPeerEnv(t *testing.T, dsn string) *model.User {
	t.Helper()
	setupSecurityTestEnv(t, dsn)
	if err := service.DB.AutoMigrate(&model.ShareRecord{}, &model.AddressBook{}); err != nil {
		t.Fatal(err)
	}
	owner := model.User{
		Username:   "sharer",
		AuthSource: model.AuthSourceLocal,
		Status:     model.COMMON_STATUS_ENABLE,
	}
	if err := service.DB.Create(&owner).Error; err != nil {
		t.Fatal(err)
	}
	return &owner
}

func postSharedPeer(t *testing.T, engine *gin.Engine, token string) *httptest.ResponseRecorder {
	t.Helper()
	return postJSON(t, engine, "/api/shared-peer", `{"share_token": "`+token+`"}`)
}

func decodeSharedPeer(t *testing.T, w *httptest.ResponseRecorder) (int, string) {
	t.Helper()
	var resp struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp.Code, resp.Message
}

// TestSharedPeerRejectsDisabledOwner 回归 Issue #30 24：属主账户被禁用后，
// 其分享立即失效（撤销策略），即使分享尚未到期。
func TestSharedPeerRejectsDisabledOwner(t *testing.T) {
	owner := setupSharedPeerEnv(t, "file:shared_peer_disabled?mode=memory&cache=shared")
	share := model.ShareRecord{
		UserId:     owner.Id,
		PeerId:     "peer-1",
		ShareToken: "tok-disabled",
		Expire:     service.DefaultShareExpireSeconds,
	}
	if err := service.DB.Create(&share).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.DB.Create(&model.AddressBook{Id: "peer-1", UserId: owner.Id, CollectionId: 0}).Error; err != nil {
		t.Fatal(err)
	}
	// 禁用属主。
	if err := service.DB.Model(owner).Update("status", model.COMMON_STATUS_DISABLED).Error; err != nil {
		t.Fatal(err)
	}

	w := postSharedPeer(t, newSharedPeerEngine(), "tok-disabled")
	code, msg := decodeSharedPeer(t, w)
	if code == 0 {
		t.Fatal("share of a disabled owner was still served")
	}
	if !strings.Contains(msg, "share not found") {
		t.Fatalf("unexpected rejection message: %d %s", code, msg)
	}
}

// TestSharedPeerServesEnabledOwner 验证启用属主的未过期分享正常服务
// （撤销策略不影响合法分享）。
func TestSharedPeerServesEnabledOwner(t *testing.T) {
	owner := setupSharedPeerEnv(t, "file:shared_peer_enabled?mode=memory&cache=shared")
	share := model.ShareRecord{
		UserId:     owner.Id,
		PeerId:     "peer-1",
		ShareToken: "tok-enabled",
		Expire:     service.DefaultShareExpireSeconds,
	}
	if err := service.DB.Create(&share).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.DB.Create(&model.AddressBook{
		Id: "peer-1", UserId: owner.Id, CollectionId: 0,
		Username: "peer-user", Hostname: "peer-host",
	}).Error; err != nil {
		t.Fatal(err)
	}

	w := postSharedPeer(t, newSharedPeerEngine(), "tok-enabled")
	code, _ := decodeSharedPeer(t, w)
	if code != 0 {
		t.Fatalf("enabled owner's valid share was rejected: %d", code)
	}
}

// TestSharedPeerRejectsExpiredShare 验证过期分享被拒绝（默认过期语义）。
func TestSharedPeerRejectsExpiredShare(t *testing.T) {
	owner := setupSharedPeerEnv(t, "file:shared_peer_expired?mode=memory&cache=shared")
	share := model.ShareRecord{
		UserId:     owner.Id,
		PeerId:     "peer-1",
		ShareToken: "tok-expired",
		Expire:     3600, // 1 小时
	}
	if err := service.DB.Create(&share).Error; err != nil {
		t.Fatal(err)
	}
	// 把创建时间拨到 2 小时前 → 已过期。
	past := time.Now().Add(-2 * time.Hour)
	if err := service.DB.Exec("UPDATE share_records SET created_at = ? WHERE id = ?", past, share.Id).Error; err != nil {
		t.Fatal(err)
	}

	w := postSharedPeer(t, newSharedPeerEngine(), "tok-expired")
	code, msg := decodeSharedPeer(t, w)
	if code == 0 {
		t.Fatal("expired share was still served")
	}
	if !strings.Contains(msg, "expired") {
		t.Fatalf("unexpected rejection message: %d %s", code, msg)
	}
}
