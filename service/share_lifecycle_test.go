package service

import (
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

// TestNormalizeShareExpiry 回归 Issue #30 24：分享默认过期；永久分享需要
// 显式授权；负数过期与"永久+显式过期"组合都是参数错误。
func TestNormalizeShareExpiry(t *testing.T) {
	for _, test := range []struct {
		name      string
		permanent bool
		expire    int64
		want      int64
		wantErr   bool
	}{
		{"omitted expires by default", false, 0, DefaultShareExpireSeconds, false},
		{"explicit expire honored", false, 3600, 3600, false},
		{"explicit permanent", true, 0, PermanentShareExpire, false},
		{"permanent with explicit expire rejected", true, 3600, 0, true},
		{"negative expire rejected", false, -1, 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := NormalizeShareExpiry(test.permanent, test.expire)
			if (err != nil) != test.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, test.wantErr)
			}
			if !test.wantErr && got != test.want {
				t.Fatalf("expire = %d, want %d", got, test.want)
			}
		})
	}
}

// TestUserDeleteRevokesShares 回归 Issue #30 24：用户删除事务内撤销其全部
// 分享记录，不留下可访问的孤儿分享。
func TestUserDeleteRevokesShares(t *testing.T) {
	setupLoginTestEnv(t, "file:share_user_delete?mode=memory&cache=shared")
	if err := DB.AutoMigrate(
		&model.ShareRecord{}, &model.AddressBook{},
		&model.AddressBookCollection{}, &model.AddressBookCollectionRule{},
	); err != nil {
		t.Fatal(err)
	}
	user := model.User{Username: "sharer", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	share := model.ShareRecord{UserId: user.Id, PeerId: "peer-1", ShareToken: "tok-1", Expire: DefaultShareExpireSeconds}
	if err := DB.Create(&share).Error; err != nil {
		t.Fatal(err)
	}
	if err := (&UserService{}).Delete(&user); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := DB.Model(&model.ShareRecord{}).Where("user_id = ?", user.Id).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("deleted user left a reachable share behind")
	}
}

// TestTransferDeviceOwnerRevokesOldOwnerShares 回归 Issue #30 24：设备所有
// 权转移后，原属主对该设备的分享在同一事务内撤销。
func TestTransferDeviceOwnerRevokesOldOwnerShares(t *testing.T) {
	setupLoginTestEnv(t, "file:share_transfer_revoke?mode=memory&cache=shared")
	if err := DB.AutoMigrate(&model.ShareRecord{}); err != nil {
		t.Fatal(err)
	}
	admin := true
	operator := model.User{Username: "operator", IsAdmin: &admin}
	owner := model.User{Username: "owner"}
	target := model.User{Username: "target"}
	for _, u := range []*model.User{&operator, &owner, &target} {
		if err := DB.Create(u).Error; err != nil {
			t.Fatal(err)
		}
	}
	device := model.Peer{Id: "device-1", Uuid: "uuid-1", UserId: owner.Id}
	if err := DB.Create(&device).Error; err != nil {
		t.Fatal(err)
	}
	oldShare := model.ShareRecord{UserId: owner.Id, PeerId: "device-1", ShareToken: "tok-old", Expire: DefaultShareExpireSeconds}
	if err := DB.Create(&oldShare).Error; err != nil {
		t.Fatal(err)
	}
	// 目标用户在另一设备上的分享不受影响。
	otherShare := model.ShareRecord{UserId: target.Id, PeerId: "device-2", ShareToken: "tok-other", Expire: DefaultShareExpireSeconds}
	if err := DB.Create(&otherShare).Error; err != nil {
		t.Fatal(err)
	}

	peers := &PeerService{}
	changed, err := peers.TransferDeviceOwner(&operator, "device-1", "uuid-1", owner.Id, target.Id)
	if err != nil || !changed {
		t.Fatalf("transfer failed: changed=%v err=%v", changed, err)
	}
	var oldCount int64
	if err := DB.Model(&model.ShareRecord{}).Where("user_id = ? AND peer_id = ?", owner.Id, "device-1").Count(&oldCount).Error; err != nil {
		t.Fatal(err)
	}
	if oldCount != 0 {
		t.Fatal("transfer left the old owner's device share reachable")
	}
	var otherCount int64
	if err := DB.Model(&model.ShareRecord{}).Where("user_id = ?", target.Id).Count(&otherCount).Error; err != nil {
		t.Fatal(err)
	}
	if otherCount != 1 {
		t.Fatal("transfer revoked unrelated shares of the target user")
	}
}
