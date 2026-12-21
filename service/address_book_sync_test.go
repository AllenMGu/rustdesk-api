package service

import (
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

func setupABSycTestEnv(t *testing.T, dsn string) {
	t.Helper()
	setupLoginTestEnv(t, dsn)
	if err := DB.AutoMigrate(&model.AddressBook{}, &model.Tag{}); err != nil {
		t.Fatal(err)
	}
}

// TestLegacyAddressBookSyncIsolatedToDefaultCollection 回归 Issue #30 12：
// 旧版 /ab 同步只允许作用于默认集合（cid=0）；自定义集合的设备与标签
// 不得被读取、修改、移动或删除；客户端载荷中的 collection_id 与 row_id
// 不得越权生效。
func TestLegacyAddressBookSyncIsolatedToDefaultCollection(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_isolation?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	// 默认集合：peer-a、peer-b
	if err := DB.Create(&model.AddressBook{Id: "peer-a", UserId: user.Id, CollectionId: 0, Username: "old-a", Hostname: "host-a", Platform: "Windows"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.AddressBook{Id: "peer-b", UserId: user.Id, CollectionId: 0, Username: "old-b", Hostname: "host-b", Platform: "Windows"}).Error; err != nil {
		t.Fatal(err)
	}
	// 自定义集合：peer-c（不得受旧版同步影响）
	if err := DB.Create(&model.AddressBook{Id: "peer-c", UserId: user.Id, CollectionId: 7, Username: "custom-c", Hostname: "host-c", Platform: "Linux"}).Error; err != nil {
		t.Fatal(err)
	}
	// 标签：默认集合 tag1/tag2，自定义集合 tagX
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 0, Name: "tag1", Color: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 0, Name: "tag2", Color: 2}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 7, Name: "tagX", Color: 9}).Error; err != nil {
		t.Fatal(err)
	}

	// 载荷：仅默认集合的 peer-a（更新）+ peer-new（新增，携带越权的
	// collection_id=99 与 row_id=777）。
	payload := []*model.AddressBook{
		{Id: "peer-a", Username: "new-a", Hostname: "host-a", Platform: "Windows", CollectionId: 99},
		{Id: "peer-new", Username: "new-n", Hostname: "host-n", Platform: "Windows", CollectionId: 99, RowId: 777},
	}
	if err := (&AddressBookService{}).UpdateAddressBook(payload, user.Id); err != nil {
		t.Fatal(err)
	}
	if err := (&TagService{}).UpdateTags(user.Id, map[string]uint{"tag1": 5, "tag-new": 6}); err != nil {
		t.Fatal(err)
	}

	// 地址簿：peer-a 更新且被强制回默认集合；peer-b 被删除；
	// peer-c 原封不动；peer-new 落在默认集合且 row_id 由服务端分配。
	var books []model.AddressBook
	if err := DB.Where("user_id = ?", user.Id).Order("id").Find(&books).Error; err != nil {
		t.Fatal(err)
	}
	byID := map[string]model.AddressBook{}
	for _, b := range books {
		byID[b.Id] = b
	}
	if len(books) != 3 {
		t.Fatalf("expected 3 address book rows (peer-a, peer-new, peer-c), got %d: %+v", len(books), books)
	}
	if b := byID["peer-a"]; b.Username != "new-a" || b.CollectionId != 0 {
		t.Fatalf("peer-a not correctly synced into the default collection: %+v", b)
	}
	if _, ok := byID["peer-b"]; ok {
		t.Fatal("peer-b should have been deleted from the default collection")
	}
	if b := byID["peer-c"]; b.Username != "custom-c" || b.CollectionId != 7 {
		t.Fatalf("custom collection row was modified by the legacy sync: %+v", b)
	}
	if b := byID["peer-new"]; b.CollectionId != 0 || b.RowId == 777 {
		t.Fatalf("peer-new not isolated to the default collection or kept the client row_id: %+v", b)
	}

	// 标签：默认集合只剩 tag1(color=5) 与 tag-new；tag2 被删除；
	// 自定义集合的 tagX 原封不动。
	var tags []model.Tag
	if err := DB.Where("user_id = ?", user.Id).Order("id").Find(&tags).Error; err != nil {
		t.Fatal(err)
	}
	if len(tags) != 3 {
		t.Fatalf("expected 3 tag rows, got %d: %+v", len(tags), tags)
	}
	for _, tag := range tags {
		switch tag.Name {
		case "tag1":
			if tag.Color != 5 || tag.CollectionId != 0 {
				t.Fatalf("tag1 not synced correctly: %+v", tag)
			}
		case "tag-new":
			if tag.Color != 6 || tag.CollectionId != 0 {
				t.Fatalf("tag-new not created in the default collection: %+v", tag)
			}
		case "tagX":
			if tag.Color != 9 || tag.CollectionId != 7 {
				t.Fatalf("custom collection tag was modified by the legacy sync: %+v", tag)
			}
		default:
			t.Fatalf("unexpected tag survived the sync: %+v", tag)
		}
	}
}

// TestLegacyAddressBookSyncDoesNotTouchOtherUsers 验证集合同步按用户隔离：
// 其他用户的默认集合行不受影响。
func TestLegacyAddressBookSyncDoesNotTouchOtherUsers(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_user_isolation?mode=memory&cache=shared")
	alice := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	bob := model.User{Username: "bob", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&alice).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&bob).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.AddressBook{Id: "bob-peer", UserId: bob.Id, CollectionId: 0, Username: "b", Hostname: "h", Platform: "Windows"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := (&AddressBookService{}).UpdateAddressBook(nil, alice.Id); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := DB.Model(&model.AddressBook{}).Where("id = ?", "bob-peer").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("another user's address book row was affected by the sync")
	}
}
