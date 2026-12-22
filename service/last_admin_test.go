package service

import (
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

// TestLastEnabledAdminCannotBeDeleted 回归 Issue #30 11：删除检查以"启用的
// 有效管理员"为基准且在事务内执行。禁用的管理员行不再计为有效覆盖。
func TestLastEnabledAdminCannotBeDeleted(t *testing.T) {
	setupLoginTestEnv(t, "file:last_admin_delete?mode=memory&cache=shared")
	// Delete 的事务会级联清理地址簿相关表。
	if err := DB.AutoMigrate(&model.AddressBook{}, &model.AddressBookCollection{}, &model.AddressBookCollectionRule{}); err != nil {
		t.Fatal(err)
	}
	us := &UserService{}
	admin := true
	primary := model.User{Username: "primary-admin", AuthSource: model.AuthSourceLocal, IsAdmin: &admin, Status: model.COMMON_STATUS_ENABLE}
	if err := DB.Create(&primary).Error; err != nil {
		t.Fatal(err)
	}
	// 禁用的管理员不计为覆盖：删除唯一启用的管理员必须被拒绝
	// （旧逻辑把禁用管理员也计入，会导致系统失去全部有效管理员）。
	disabledAdmin := model.User{Username: "disabled-admin", AuthSource: model.AuthSourceLocal, IsAdmin: &admin, Status: model.COMMON_STATUS_DISABLED}
	if err := DB.Create(&disabledAdmin).Error; err != nil {
		t.Fatal(err)
	}
	if err := us.Delete(&primary); err == nil {
		t.Fatal("last enabled admin was deleted while only a disabled admin remained")
	}
	var count int64
	if err := DB.Model(&model.User{}).Where("id = ?", primary.Id).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("primary admin was removed despite the last-admin guard")
	}

	// 存在另一个启用的管理员时，删除必须成功。
	second := model.User{Username: "second-admin", AuthSource: model.AuthSourceLocal, IsAdmin: &admin, Status: model.COMMON_STATUS_ENABLE}
	if err := DB.Create(&second).Error; err != nil {
		t.Fatal(err)
	}
	if err := us.Delete(&primary); err != nil {
		t.Fatalf("deletion with a second enabled admin failed: %v", err)
	}
	if err := DB.Model(&model.User{}).Where("id = ?", primary.Id).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("admin was not deleted when another enabled admin exists")
	}
}

// TestLastEnabledAdminCannotBeDemotedOrDisabled 回归 Issue #30 11：对最后
// 一个启用管理员的降权与禁用必须在事务内被拒绝；nil IsAdmin 表示"不变"，
// 不得误判为降权；存在其他启用管理员时操作必须放行。
func TestLastEnabledAdminCannotBeDemotedOrDisabled(t *testing.T) {
	setupLoginTestEnv(t, "file:last_admin_update?mode=memory&cache=shared")
	us := &UserService{}
	admin := true
	primary := model.User{Username: "primary-admin", AuthSource: model.AuthSourceLocal, IsAdmin: &admin, Status: model.COMMON_STATUS_ENABLE}
	if err := DB.Create(&primary).Error; err != nil {
		t.Fatal(err)
	}

	// 降权被拒绝。
	off := false
	if err := us.Update(&model.User{IdModel: model.IdModel{Id: primary.Id}, Username: "primary-admin", IsAdmin: &off}); err == nil {
		t.Fatal("last enabled admin was demoted")
	}
	// 禁用被拒绝。
	if err := us.Update(&model.User{IdModel: model.IdModel{Id: primary.Id}, Username: "primary-admin", Status: model.COMMON_STATUS_DISABLED}); err == nil {
		t.Fatal("last enabled admin was disabled")
	}
	// 状态枚举严格校验：非法状态被拒绝。
	if err := us.Update(&model.User{IdModel: model.IdModel{Id: primary.Id}, Username: "primary-admin", Status: model.StatusCode(9)}); err == nil {
		t.Fatal("invalid account status was accepted")
	}
	// nil IsAdmin 表示不变：编辑昵称不得触发降权保护。
	if err := us.Update(&model.User{IdModel: model.IdModel{Id: primary.Id}, Username: "primary-admin", Nickname: "Primary"}); err != nil {
		t.Fatalf("non-privileged edit of the last admin was rejected: %v", err)
	}

	// 存在另一个启用管理员时，降权与禁用放行。
	second := model.User{Username: "second-admin", AuthSource: model.AuthSourceLocal, IsAdmin: &admin, Status: model.COMMON_STATUS_ENABLE}
	if err := DB.Create(&second).Error; err != nil {
		t.Fatal(err)
	}
	if err := us.Update(&model.User{IdModel: model.IdModel{Id: primary.Id}, Username: "primary-admin", IsAdmin: &off}); err != nil {
		t.Fatalf("demotion with a second enabled admin failed: %v", err)
	}
	var stored model.User
	if err := DB.First(&stored, primary.Id).Error; err != nil {
		t.Fatal(err)
	}
	if stored.IsAdmin == nil || *stored.IsAdmin {
		t.Fatal("demotion did not persist")
	}
}

// TestCreateRejectsInvalidAccountStatus 回归 Issue #30 11：创建账户严格校验
// 状态枚举，避免产生既不算启用也不算禁用的"幽灵"账户。
func TestCreateRejectsInvalidAccountStatus(t *testing.T) {
	setupLoginTestEnv(t, "file:last_admin_create_status?mode=memory&cache=shared")
	us := &UserService{}
	if err := us.Create(&model.User{Username: "ghost", Status: model.StatusCode(0)}); err == nil {
		t.Fatal("zero status was accepted")
	}
	if err := us.Create(&model.User{Username: "ghost", Status: model.StatusCode(9)}); err == nil {
		t.Fatal("invalid status was accepted")
	}
	if err := us.Create(&model.User{Username: "ok-user", Status: model.COMMON_STATUS_ENABLE}); err != nil {
		t.Fatalf("valid status was rejected: %v", err)
	}
}
