package service

import (
	"strconv"
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

// TestOAuthRegistrationIsAtomic 回归 Issue #30 14：OAuth 注册的用户与绑定
// 必须同事务提交；绑定写入失败时整体回滚，不得留下无绑定的"半个账号"，
// 也不得把失败当成功返回。
func TestOAuthRegistrationIsAtomic(t *testing.T) {
	setupOAuthAutolinkEnv(t, "file:oauth_atomic_register?mode=memory&cache=shared")
	if err := DB.Exec(`CREATE TRIGGER reject_user_thirds BEFORE INSERT ON user_thirds BEGIN SELECT RAISE(ABORT, 'rejected'); END`).Error; err != nil {
		t.Fatal(err)
	}
	err, _ := (&UserService{}).RegisterByOauth(&model.OauthUser{OpenId: "sub-atomic", Username: "atomic-user"}, "google")
	if err == nil {
		t.Fatal("registration succeeded despite the binding write failure")
	}
	var count int64
	if err := DB.Model(&model.User{}).Where("username = ?", "atomic-user").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("partial registration committed: user without OAuth binding survived")
	}
}

// TestOAuthAutoLinkWriteFailureIsReported 回归 Issue #30 14：自动关联的
// 绑定写入失败时必须返回错误，而不是报告成功但缺少绑定。
func TestOAuthAutoLinkWriteFailureIsReported(t *testing.T) {
	setupOAuthAutolinkEnv(t, "file:oauth_autolink_write_failure?mode=memory&cache=shared")
	existing := model.User{Username: "bob", AuthSource: model.AuthSourceLocal, Email: "bob@example.test"}
	if err := DB.Create(&existing).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Exec(`CREATE TRIGGER reject_user_thirds BEFORE INSERT ON user_thirds BEGIN SELECT RAISE(ABORT, 'rejected'); END`).Error; err != nil {
		t.Fatal(err)
	}
	err, user := (&UserService{}).RegisterByOauth(&model.OauthUser{
		OpenId: "sub-fail", Username: "bob", Email: "bob@example.test", VerifiedEmail: true,
	}, "google")
	if err == nil {
		t.Fatal("auto-link reported success despite the binding write failure")
	}
	if user == nil || user.Id != existing.Id {
		t.Fatalf("unexpected user returned: %+v", user)
	}
	var links int64
	if err := DB.Model(&model.UserThird{}).Where("user_id = ?", existing.Id).Count(&links).Error; err != nil {
		t.Fatal(err)
	}
	if links != 0 {
		t.Fatal("a binding row survived the failed write")
	}
}

// TestDeleteCollectionIsAtomic 回归 Issue #30 14：删除集合同时清理规则与
// 地址簿，任何一步失败都必须整体回滚，不得留下部分删除的集合。
func TestDeleteCollectionIsAtomic(t *testing.T) {
	setupABSycTestEnv(t, "file:delete_collection_atomic?mode=memory&cache=shared")
	if err := DB.AutoMigrate(&model.AddressBookCollection{}, &model.AddressBookCollectionRule{}); err != nil {
		t.Fatal(err)
	}
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	coll := model.AddressBookCollection{UserId: user.Id, Name: "team"}
	if err := DB.Create(&coll).Error; err != nil {
		t.Fatal(err)
	}
	rule := model.AddressBookCollectionRule{UserId: user.Id, CollectionId: coll.Id, Rule: 1, Type: 1, ToId: user.Id}
	if err := DB.Create(&rule).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.AddressBook{Id: "p1", UserId: user.Id, CollectionId: coll.Id}).Error; err != nil {
		t.Fatal(err)
	}
	// 地址簿删除失败 → 整个删除事务必须回滚。
	if err := DB.Exec(`CREATE TRIGGER reject_ab_delete BEFORE DELETE ON address_books WHEN OLD.collection_id = ` +
		fmtUint(coll.Id) + ` BEGIN SELECT RAISE(ABORT, 'rejected'); END`).Error; err != nil {
		t.Fatal(err)
	}
	if err := (&AddressBookService{}).DeleteCollection(&coll); err == nil {
		t.Fatal("DeleteCollection succeeded despite the address book delete failure")
	}
	var collCount, ruleCount, abCount int64
	if err := DB.Model(&model.AddressBookCollection{}).Where("id = ?", coll.Id).Count(&collCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Model(&model.AddressBookCollectionRule{}).Where("collection_id = ?", coll.Id).Count(&ruleCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Model(&model.AddressBook{}).Where("collection_id = ?", coll.Id).Count(&abCount).Error; err != nil {
		t.Fatal(err)
	}
	if collCount != 1 || ruleCount != 1 || abCount != 1 {
		t.Fatalf("collection deletion was not atomic: collection=%d rules=%d books=%d", collCount, ruleCount, abCount)
	}
}

func fmtUint(v uint) string {
	return strconv.FormatUint(uint64(v), 10)
}
