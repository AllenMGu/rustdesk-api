package service

import (
	"errors"
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

// TestCreateAddressBooksInTxReverifiesOwnership is a regression for Issue #30
// re-review bc961bc6 P2-5: the batch import re-verifies, INSIDE the write
// transaction, that the collection (when set) still belongs to the target user
// and — for the personal import — that each device still belongs to the target
// user. A device transferred away, or a collection deleted/reassigned, between
// the controller's read and the write is rejected (whole batch rolls back)
// instead of being imported from stale data. The admin import
// (requirePeerOwnership=false) may still import devices owned by other users.
func TestCreateAddressBooksInTxReverifiesOwnership(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_create_reverify?mode=memory&cache=shared")
	if err := DB.AutoMigrate(&model.AddressBookCollection{}); err != nil {
		t.Fatal(err)
	}
	alice := model.User{Username: "reverify-alice", AuthSource: model.AuthSourceLocal, Status: model.COMMON_STATUS_ENABLE}
	if err := DB.Create(&alice).Error; err != nil {
		t.Fatal(err)
	}
	bob := model.User{Username: "reverify-bob", AuthSource: model.AuthSourceLocal, Status: model.COMMON_STATUS_ENABLE}
	if err := DB.Create(&bob).Error; err != nil {
		t.Fatal(err)
	}
	as := &AddressBookService{}
	countAB := func(devId string) int64 {
		var cnt int64
		if err := DB.Model(&model.AddressBook{}).Where("id = ?", devId).Count(&cnt).Error; err != nil {
			t.Fatal(err)
		}
		return cnt
	}

	// (1) Personal import: a device transferred to another user between the read
	// and the write is rejected, and nothing is written.
	if err := DB.Create(&model.Peer{Id: "dev-1", UserId: alice.Id}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Model(&model.Peer{}).Where("id = ?", "dev-1").Update("user_id", bob.Id).Error; err != nil {
		t.Fatal(err)
	}
	ab1 := &model.AddressBook{Id: "dev-1", UserId: alice.Id, CollectionId: 0}
	if err := as.CreateAddressBooksInTx([]*model.AddressBook{ab1}, true); !errors.Is(err, ErrPeerNotFound) {
		t.Fatalf("transferred peer: err = %v, want ErrPeerNotFound", err)
	}
	if cnt := countAB("dev-1"); cnt != 0 {
		t.Fatalf("transferred peer imported despite rejection: count = %d", cnt)
	}

	// (2) A collection that does not belong to the target user is rejected.
	coll := model.AddressBookCollection{UserId: bob.Id, Name: "bob-coll"}
	if err := DB.Create(&coll).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Peer{Id: "dev-2", UserId: alice.Id}).Error; err != nil {
		t.Fatal(err)
	}
	ab2 := &model.AddressBook{Id: "dev-2", UserId: alice.Id, CollectionId: coll.Id}
	if err := as.CreateAddressBooksInTx([]*model.AddressBook{ab2}, true); !errors.Is(err, ErrAddressBookCollectionNotFound) {
		t.Fatalf("foreign collection: err = %v, want ErrAddressBookCollectionNotFound", err)
	}
	if cnt := countAB("dev-2"); cnt != 0 {
		t.Fatalf("foreign-collection entry imported despite rejection: count = %d", cnt)
	}

	// (3) Admin import (requirePeerOwnership=false): a device owned by ANOTHER
	// user is allowed (admins may import cross-user devices).
	if err := DB.Create(&model.Peer{Id: "dev-3", UserId: bob.Id}).Error; err != nil {
		t.Fatal(err)
	}
	ab3 := &model.AddressBook{Id: "dev-3", UserId: alice.Id, CollectionId: 0}
	if err := as.CreateAddressBooksInTx([]*model.AddressBook{ab3}, false); err != nil {
		t.Fatalf("admin cross-user import must succeed: %v", err)
	}
	if cnt := countAB("dev-3"); cnt != 1 {
		t.Fatalf("admin cross-user entry not created: count = %d", cnt)
	}

	// (4) Personal import success: the device is owned by the user.
	if err := DB.Create(&model.Peer{Id: "dev-4", UserId: alice.Id}).Error; err != nil {
		t.Fatal(err)
	}
	ab4 := &model.AddressBook{Id: "dev-4", UserId: alice.Id, CollectionId: 0}
	if err := as.CreateAddressBooksInTx([]*model.AddressBook{ab4}, true); err != nil {
		t.Fatalf("personal import success: %v", err)
	}
	if cnt := countAB("dev-4"); cnt != 1 {
		t.Fatalf("personal entry not created: count = %d", cnt)
	}
}

// TestCreateAddressBooksInTxRequiresExistingTargetUser is a regression for
// Issue #30 re-review 564f41f3 P2-4: the batch import must verify, INSIDE the
// write transaction, that the target user actually exists. The controllers only
// checked the user ID was non-zero, so a nonexistent target user - especially
// with the default collection (CollectionId=0), which skips the collection and
// device re-checks - would otherwise create orphan address-book rows.
func TestCreateAddressBooksInTxRequiresExistingTargetUser(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_create_target_user?mode=memory&cache=shared")
	if err := DB.AutoMigrate(&model.AddressBookCollection{}); err != nil {
		t.Fatal(err)
	}
	as := &AddressBookService{}

	// A non-zero but nonexistent target user with the DEFAULT collection
	// (CollectionId=0) must be rejected - no orphan address-book row is written.
	ghostUserId := uint(99999)
	ab := &model.AddressBook{Id: "dev-ghost", UserId: ghostUserId, CollectionId: 0}
	if err := as.CreateAddressBooksInTx([]*model.AddressBook{ab}, false); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("nonexistent target user: err = %v, want ErrUserNotFound", err)
	}
	var cnt int64
	if err := DB.Model(&model.AddressBook{}).Where("id = ?", "dev-ghost").Count(&cnt).Error; err != nil {
		t.Fatal(err)
	}
	if cnt != 0 {
		t.Fatalf("orphan address-book row written for nonexistent user: count = %d", cnt)
	}
}

// TestCreateAddressBooksInTxUsesCurrentDeviceAttributes is a regression for
// Issue #30 re-review 74288a16 P2-3: when a device is deleted and recreated
// under the SAME id with different host info between the controller's read and
// the write transaction, the in-transaction re-fetch must store the device's
// CURRENT attributes, not the controller's stale snapshot.
func TestCreateAddressBooksInTxUsesCurrentDeviceAttributes(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_create_current_attrs?mode=memory&cache=shared")
	if err := DB.AutoMigrate(&model.AddressBookCollection{}); err != nil {
		t.Fatal(err)
	}
	alice := model.User{Username: "alice-attrs", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&alice).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Peer{Id: "dev-recreate", UserId: alice.Id, Hostname: "old-host"}).Error; err != nil {
		t.Fatal(err)
	}
	// The device is recreated under the same id with a NEW host before the write.
	if err := DB.Model(&model.Peer{}).Where("id = ?", "dev-recreate").Update("hostname", "new-host").Error; err != nil {
		t.Fatal(err)
	}
	as := &AddressBookService{}
	// The controller's stale snapshot carries old-host; the transaction must
	// re-fetch and store the device's current host.
	stale := &model.AddressBook{Id: "dev-recreate", UserId: alice.Id, CollectionId: 0, Hostname: "old-host"}
	if err := as.CreateAddressBooksInTx([]*model.AddressBook{stale}, true); err != nil {
		t.Fatal(err)
	}
	var stored model.AddressBook
	if err := DB.First(&stored, "id = ? AND user_id = ?", "dev-recreate", alice.Id).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Hostname != "new-host" {
		t.Fatalf("imported stale host %q; want the device's current host %q", stored.Hostname, "new-host")
	}
}
