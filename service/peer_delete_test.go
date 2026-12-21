package service

import (
	"testing"
	"time"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

func setupPeerTestEnv(t *testing.T, dsn string) {
	t.Helper()
	setupLoginTestEnv(t, dsn)
}

func makeDeviceToken(t *testing.T, userId uint, deviceUuid, token string) {
	t.Helper()
	if err := DB.Create(&model.UserToken{UserId: userId, DeviceUuid: deviceUuid, Token: token, ExpiredAt: time.Now().Add(time.Hour).Unix()}).Error; err != nil {
		t.Fatal(err)
	}
}

func tokenCount(t *testing.T, where string, args ...interface{}) int64 {
	t.Helper()
	var n int64
	tx := DB.Model(&model.UserToken{})
	if where != "" {
		tx = tx.Where(where, args...)
	}
	if err := tx.Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

// TestPeerDeleteRevokesOnlyItsOwnSession 回归 Issue #30 15：设备删除与
// 会话撤销同事务提交，且只撤销该设备 uuid 的会话；空 uuid 设备不得误删
// 其他 device_uuid 为空的会话。
func TestPeerDeleteRevokesOnlyItsOwnSession(t *testing.T) {
	setupPeerTestEnv(t, "file:peer_delete_session?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	peer := model.Peer{Id: "device-1", Uuid: "uuid-1", UserId: user.Id}
	if err := DB.Create(&peer).Error; err != nil {
		t.Fatal(err)
	}
	otherPeer := model.Peer{Id: "device-2", Uuid: "uuid-2", UserId: user.Id}
	if err := DB.Create(&otherPeer).Error; err != nil {
		t.Fatal(err)
	}
	blankPeer := model.Peer{Id: "device-3", Uuid: "", UserId: user.Id}
	if err := DB.Create(&blankPeer).Error; err != nil {
		t.Fatal(err)
	}
	makeDeviceToken(t, user.Id, "uuid-1", "token-1")
	makeDeviceToken(t, user.Id, "uuid-2", "token-2")
	makeDeviceToken(t, user.Id, "", "token-blank")

	// 删除带 uuid 的设备：只撤销它自己的会话。
	if err := (&PeerService{}).Delete(&peer); err != nil {
		t.Fatal(err)
	}
	if n := tokenCount(t, "token = ?", "token-1"); n != 0 {
		t.Fatal("deleted device kept a live session")
	}
	if n := tokenCount(t, "token = ?", "token-2"); n != 1 {
		t.Fatal("another device's session was revoked")
	}
	if n := tokenCount(t, "token = ?", "token-blank"); n != 1 {
		t.Fatal("blank-uuid session was revoked by a uuid-bearing delete")
	}

	// 删除空 uuid 设备：不得误删任何空 device_uuid 的会话。
	if err := (&PeerService{}).Delete(&blankPeer); err != nil {
		t.Fatal(err)
	}
	if n := tokenCount(t, "token = ?", "token-blank"); n != 1 {
		t.Fatal("blank-uuid device delete wiped unrelated blank-uuid sessions")
	}
}

// TestPeerDeleteRejectsInvalidIdentity 回归 Issue #30 15：无效设备身份
// （nil、零主键）必须被拒绝，而不是按空键删除。
func TestPeerDeleteRejectsInvalidIdentity(t *testing.T) {
	setupPeerTestEnv(t, "file:peer_delete_invalid?mode=memory&cache=shared")
	if err := (&PeerService{}).Delete(nil); err == nil {
		t.Fatal("nil device identity was accepted")
	}
	if err := (&PeerService{}).Delete(&model.Peer{}); err == nil {
		t.Fatal("zero-row device identity was accepted")
	}
	if err := (&PeerService{}).BatchDelete(nil); err == nil {
		t.Fatal("empty batch was accepted")
	}
	if err := (&PeerService{}).BatchDelete([]uint{0, 0}); err == nil {
		t.Fatal("all-zero batch was accepted")
	}
}

// TestPeerBatchDeleteIsAtomic 回归 Issue #30 15：批量删除的设备与会话
// 同事务提交；会话撤销失败时设备删除必须整体回滚。
func TestPeerBatchDeleteIsAtomic(t *testing.T) {
	setupPeerTestEnv(t, "file:peer_batch_delete_atomic?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	peer1 := model.Peer{Id: "batch-1", Uuid: "uuid-b1", UserId: user.Id}
	peer2 := model.Peer{Id: "batch-2", Uuid: "uuid-b2", UserId: user.Id}
	if err := DB.Create(&peer1).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&peer2).Error; err != nil {
		t.Fatal(err)
	}
	makeDeviceToken(t, user.Id, "uuid-b1", "batch-token-1")
	makeDeviceToken(t, user.Id, "uuid-b2", "batch-token-2")

	// 正常批量删除：设备与会话一起消失。
	if err := (&PeerService{}).BatchDelete([]uint{peer1.RowId, peer2.RowId, peer1.RowId}); err != nil {
		t.Fatal(err)
	}
	var peers int64
	if err := DB.Model(&model.Peer{}).Where("id in ?", []string{"batch-1", "batch-2"}).Count(&peers).Error; err != nil {
		t.Fatal(err)
	}
	if peers != 0 {
		t.Fatal("batch delete left device rows behind")
	}
	if n := tokenCount(t, "token in ?", []string{"batch-token-1", "batch-token-2"}); n != 0 {
		t.Fatal("batch delete left sessions behind")
	}
}

// TestPeerBatchDeleteRollsBackOnSessionFailure 用触发器让会话撤销失败，
// 验证设备删除整体回滚（不会出现"设备已删、会话仍活"）。
func TestPeerBatchDeleteRollsBackOnSessionFailure(t *testing.T) {
	setupPeerTestEnv(t, "file:peer_batch_delete_rollback?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	peer := model.Peer{Id: "rollback-1", Uuid: "uuid-rb", UserId: user.Id}
	if err := DB.Create(&peer).Error; err != nil {
		t.Fatal(err)
	}
	makeDeviceToken(t, user.Id, "uuid-rb", "rollback-token")
	if err := DB.Exec(`CREATE TRIGGER reject_token_delete BEFORE DELETE ON user_tokens WHEN OLD.device_uuid = 'uuid-rb' BEGIN SELECT RAISE(ABORT, 'rejected'); END`).Error; err != nil {
		t.Fatal(err)
	}
	if err := (&PeerService{}).BatchDelete([]uint{peer.RowId}); err == nil {
		t.Fatal("batch delete succeeded despite the session revocation failure")
	}
	var peers int64
	if err := DB.Model(&model.Peer{}).Where("id = ?", "rollback-1").Count(&peers).Error; err != nil {
		t.Fatal(err)
	}
	if peers != 1 {
		t.Fatal("device was deleted although the session revocation failed")
	}
	if n := tokenCount(t, "token = ?", "rollback-token"); n != 1 {
		t.Fatal("session row disappeared on the failed batch delete")
	}
}

// TestUserDeleteRevokesSessions 回归 Issue #30 15：用户删除事务内撤销其
// 全部会话，不留下孤儿 token 行。
func TestUserDeleteRevokesSessions(t *testing.T) {
	setupPeerTestEnv(t, "file:user_delete_sessions?mode=memory&cache=shared")
	if err := DB.AutoMigrate(&model.AddressBook{}, &model.AddressBookCollection{}, &model.AddressBookCollectionRule{}); err != nil {
		t.Fatal(err)
	}
	user := model.User{Username: "gone", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	other := model.User{Username: "stays", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	makeDeviceToken(t, user.Id, "uuid-gone", "gone-token")
	makeDeviceToken(t, other.Id, "uuid-stays", "stays-token")

	if err := (&UserService{}).Delete(&user); err != nil {
		t.Fatal(err)
	}
	if n := tokenCount(t, "token = ?", "gone-token"); n != 0 {
		t.Fatal("deleted user kept a live session")
	}
	if n := tokenCount(t, "token = ?", "stays-token"); n != 1 {
		t.Fatal("another user's session was revoked")
	}
}
