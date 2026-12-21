package service

import (
	"testing"
	"time"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

// TestInitialClaimIsAudited 回归 Issue #30 17：自动初始认领必须与所有权
// 转移一样留下审计记录（同事务），且未认领成功时不得产生记录。
func TestInitialClaimIsAudited(t *testing.T) {
	setupLoginTestEnv(t, "file:claim_audit?mode=memory&cache=shared")
	users, peers := &UserService{}, &PeerService{}
	user := model.User{Username: "claimer"}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	// 设备尚未登记：登录产生 pending claim 票据。
	session, err := users.Login(&user, &model.LoginLog{UserId: user.Id, DeviceId: "audited-device", Uuid: "audit-uuid"})
	if err != nil || session.PendingClaimUntil <= time.Now().Unix() {
		t.Fatalf("failed to create pending claim: %v", err)
	}
	// 设备登记（sysinfo 语义）：带登记 uuid 落库。
	if err := peers.Create(&model.Peer{Id: "audited-device", Uuid: "audit-uuid"}); err != nil {
		t.Fatal(err)
	}
	if err := peers.Create(&model.Peer{Id: "other-device", Uuid: "other-uuid"}); err != nil {
		t.Fatal(err)
	}

	// 身份不匹配的认领尝试不得产生审计记录。
	if err := peers.FinalizeInitialDeviceClaim("other-device", "mismatched-uuid"); err != nil {
		t.Fatal(err)
	}
	var mismatchEntries int64
	if err := DB.Model(&model.PeerOwnershipAudit{}).Where("device_id = ?", "other-device").Count(&mismatchEntries).Error; err != nil {
		t.Fatal(err)
	}
	if mismatchEntries != 0 {
		t.Fatal("a failed claim attempt produced an audit entry")
	}

	if err := peers.FinalizeInitialDeviceClaim("audited-device", "audit-uuid"); err != nil {
		t.Fatal(err)
	}
	if got := peers.FindById("audited-device").UserId; got != user.Id {
		t.Fatalf("claim did not assign the owner: %d", got)
	}
	var entry model.PeerOwnershipAudit
	if err := DB.Where("device_id = ? AND action = ?", "audited-device", "claim").First(&entry).Error; err != nil {
		t.Fatalf("successful claim produced no audit entry: %v", err)
	}
	if entry.ActorID != user.Id || entry.NewOwnerID != user.Id || entry.PreviousOwnerID != 0 || entry.Result != "success" {
		t.Fatalf("unexpected claim audit entry: %+v", entry)
	}
}

// TestClaimRollsBackWhenAuditWriteFails 验证审计写入失败时认领整体回滚：
// 所有权变更绝不可以在没有审计痕迹的情况下发生。
func TestClaimRollsBackWhenAuditWriteFails(t *testing.T) {
	setupLoginTestEnv(t, "file:claim_audit_rollback?mode=memory&cache=shared")
	users, peers := &UserService{}, &PeerService{}
	user := model.User{Username: "claimer2"}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	session, err := users.Login(&user, &model.LoginLog{UserId: user.Id, DeviceId: "rollback-device", Uuid: "rollback-uuid"})
	if err != nil || session.PendingClaimUntil <= time.Now().Unix() {
		t.Fatalf("failed to create pending claim: %v", err)
	}
	if err := peers.Create(&model.Peer{Id: "rollback-device", Uuid: "rollback-uuid"}); err != nil {
		t.Fatal(err)
	}
	if err := DB.Exec(`CREATE TRIGGER reject_ownership_audit BEFORE INSERT ON peer_ownership_audits BEGIN SELECT RAISE(FAIL, 'test fault'); END`).Error; err != nil {
		t.Fatal(err)
	}
	if err := peers.FinalizeInitialDeviceClaim("rollback-device", "rollback-uuid"); err == nil {
		t.Fatal("claim succeeded despite the audit write failure")
	}
	if stored := peers.FindById("rollback-device"); stored.UserId != 0 || stored.InitialClaimClosed {
		t.Fatalf("ownership changed without an audit trace: %+v", stored)
	}
}
