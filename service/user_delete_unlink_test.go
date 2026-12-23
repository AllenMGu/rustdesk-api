package service

import (
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

// TestDeleteUserUnlinksPeersAtomically 回归 Issue #30 复审 3d77c1f8 #14：删除
// 用户时解除设备归属已与删除处于**同一事务**。注入解除归属失败后，整笔删除必须
// 回滚——用户、设备、会话均保持删除前状态，不存在部分提交；修复后删除成功，
// 设备被解除归属（user_id=0）而设备本身保留。
func TestDeleteUserUnlinksPeersAtomically(t *testing.T) {
	setupLoginTestEnv(t, "file:delete_user_unlink?mode=memory&cache=shared")
	// Delete 的事务会级联清理地址簿相关表。
	if err := DB.AutoMigrate(&model.Tag{}, &model.AddressBook{}, &model.AddressBookCollection{}, &model.AddressBookCollectionRule{}); err != nil {
		t.Fatal(err)
	}
	us := &UserService{}
	user := model.User{Username: "regular-user", AuthSource: model.AuthSourceLocal, Status: model.COMMON_STATUS_ENABLE}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	// 该用户拥有的设备 + 会话。
	if err := DB.Create(&model.Peer{Id: "peer-owned", UserId: user.Id, Hostname: "h", Os: "Windows"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.UserToken{UserId: user.Id, Token: "tok-1"}).Error; err != nil {
		t.Fatal(err)
	}
	// 注入 peers UPDATE 失败，模拟解除设备归属出错。
	if err := DB.Exec("CREATE TRIGGER fail_peer_update BEFORE UPDATE ON peers BEGIN SELECT RAISE(ABORT, 'peer update blocked'); END").Error; err != nil {
		t.Fatal(err)
	}
	// 删除必须失败（解除归属错误向上传播）。
	if err := us.Delete(&user); err == nil {
		t.Fatal("Delete must fail when the peer unlink errors")
	}
	// 没有任何部分提交：用户仍在、设备仍指向该用户、会话未被撤销。
	var u model.User
	if err := DB.First(&u, user.Id).Error; err != nil {
		t.Fatalf("user must NOT be deleted after rollback: %v", err)
	}
	var p model.Peer
	if err := DB.Where("id = ?", "peer-owned").First(&p).Error; err != nil {
		t.Fatalf("peer must still exist: %v", err)
	}
	if p.UserId != user.Id {
		t.Fatalf("peer user_id = %d, want %d (unlink rolled back)", p.UserId, user.Id)
	}
	var tokens int64
	if err := DB.Model(&model.UserToken{}).Where("user_id = ?", user.Id).Count(&tokens).Error; err != nil {
		t.Fatal(err)
	}
	if tokens == 0 {
		t.Fatal("sessions must NOT be revoked after rollback")
	}
	// 修复 + 重试：移除触发器后删除成功，设备被解除归属、会话被撤销、用户被删除。
	if err := DB.Exec("DROP TRIGGER fail_peer_update").Error; err != nil {
		t.Fatal(err)
	}
	if err := us.Delete(&user); err != nil {
		t.Fatalf("Delete after repair: %v", err)
	}
	var count int64
	if err := DB.Model(&model.User{}).Where("id = ?", user.Id).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("user was not deleted after repair")
	}
	if err := DB.Where("id = ?", "peer-owned").First(&p).Error; err != nil {
		t.Fatalf("peer should still exist (unlinked, not deleted): %v", err)
	}
	if p.UserId != 0 {
		t.Fatalf("peer user_id = %d, want 0 (unlinked)", p.UserId)
	}
	var tokensAfter int64
	if err := DB.Model(&model.UserToken{}).Where("user_id = ?", user.Id).Count(&tokensAfter).Error; err != nil {
		t.Fatal(err)
	}
	if tokensAfter != 0 {
		t.Fatal("sessions must be revoked after a successful delete")
	}
}

// TestDeleteUserCleansTagsAndRecipientSharesAtomically 回归 Issue #30 复审
// d2d12332 #14：删除用户时，必须在**同一事务**内一并删除该用户的标签、以及
// 以该用户为**接收者**的个人共享规则（ToId），同时**保留** ToId 编号相同但
// 类型为群组的授权（区分个人与同编号群组）。新清理项失败时整笔删除回滚。
func TestDeleteUserCleansTagsAndRecipientSharesAtomically(t *testing.T) {
	setupLoginTestEnv(t, "file:delete_user_shares?mode=memory&cache=shared")
	if err := DB.AutoMigrate(&model.Tag{}, &model.AddressBook{}, &model.AddressBookCollection{}, &model.AddressBookCollectionRule{}); err != nil {
		t.Fatal(err)
	}
	us := &UserService{}
	owner := model.User{Username: "share-owner", AuthSource: model.AuthSourceLocal, Status: model.COMMON_STATUS_ENABLE}
	if err := DB.Create(&owner).Error; err != nil {
		t.Fatal(err)
	}
	user := model.User{Username: "recipient-user", AuthSource: model.AuthSourceLocal, Status: model.COMMON_STATUS_ENABLE}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	// 该用户自己的标签。
	if err := DB.Create(&model.Tag{Name: "t1", UserId: user.Id, CollectionId: 1}).Error; err != nil {
		t.Fatal(err)
	}
	// 以 user 为接收者的**个人**共享规则（拥有者是他人）。
	if err := DB.Create(&model.AddressBookCollectionRule{UserId: owner.Id, CollectionId: 1, Rule: 1, Type: model.ShareAddressBookRuleTypePersonal, ToId: user.Id}).Error; err != nil {
		t.Fatal(err)
	}
	// ToId 编号相同、类型为**群组**的授权——删除 user 后必须保留。
	if err := DB.Create(&model.AddressBookCollectionRule{UserId: owner.Id, CollectionId: 1, Rule: 1, Type: model.ShareAddressBookRuleTypeGroup, ToId: user.Id}).Error; err != nil {
		t.Fatal(err)
	}
	// 注入 tags DELETE 失败 → 整笔删除必须回滚。
	if err := DB.Exec("CREATE TRIGGER fail_tag_delete BEFORE DELETE ON tags BEGIN SELECT RAISE(ABORT, 'tag delete blocked'); END").Error; err != nil {
		t.Fatal(err)
	}
	if err := us.Delete(&user); err == nil {
		t.Fatal("Delete must fail when the tag cleanup errors")
	}
	// 回滚：用户、标签、接收者个人规则均仍在。
	var u model.User
	if err := DB.First(&u, user.Id).Error; err != nil {
		t.Fatalf("user must NOT be deleted after rollback: %v", err)
	}
	var tags int64
	if err := DB.Model(&model.Tag{}).Where("user_id = ?", user.Id).Count(&tags).Error; err != nil {
		t.Fatal(err)
	}
	if tags == 0 {
		t.Fatal("the user's tag must survive the rollback")
	}
	var personalRules int64
	if err := DB.Model(&model.AddressBookCollectionRule{}).Where("to_id = ? AND type = ?", user.Id, model.ShareAddressBookRuleTypePersonal).Count(&personalRules).Error; err != nil {
		t.Fatal(err)
	}
	if personalRules == 0 {
		t.Fatal("the recipient personal rule must survive the rollback")
	}
	// 修复 + 重试。
	if err := DB.Exec("DROP TRIGGER fail_tag_delete").Error; err != nil {
		t.Fatal(err)
	}
	if err := us.Delete(&user); err != nil {
		t.Fatalf("Delete after repair: %v", err)
	}
	var userCount int64
	if err := DB.Model(&model.User{}).Where("id = ?", user.Id).Count(&userCount).Error; err != nil {
		t.Fatal(err)
	}
	if userCount != 0 {
		t.Fatal("user was not deleted after repair")
	}
	if err := DB.Model(&model.Tag{}).Where("user_id = ?", user.Id).Count(&tags).Error; err != nil {
		t.Fatal(err)
	}
	if tags != 0 {
		t.Fatal("the user's tag must be deleted with the user")
	}
	if err := DB.Model(&model.AddressBookCollectionRule{}).Where("to_id = ? AND type = ?", user.Id, model.ShareAddressBookRuleTypePersonal).Count(&personalRules).Error; err != nil {
		t.Fatal(err)
	}
	if personalRules != 0 {
		t.Fatal("the recipient personal rule must be deleted with the user")
	}
	// 同编号的群组授权必须保留（不被误删）。
	var groupRules int64
	if err := DB.Model(&model.AddressBookCollectionRule{}).Where("to_id = ? AND type = ?", user.Id, model.ShareAddressBookRuleTypeGroup).Count(&groupRules).Error; err != nil {
		t.Fatal(err)
	}
	if groupRules != 1 {
		t.Fatalf("group rule with the same ToId must survive, got %d", groupRules)
	}
}
