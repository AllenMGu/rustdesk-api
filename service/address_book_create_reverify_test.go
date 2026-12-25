package service

import (
	"errors"
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

// TestCreatePeerImportedAddressBooksReverifiesOwnership is a regression for
// Issue #30 re-review bc961bc6 P2-5: the device import re-verifies, INSIDE the
// write transaction, that the collection (when set) still belongs to the target
// user and — for the personal import — that each selected device still belongs
// to the target user. A device transferred away, or a collection deleted or
// reassigned, between the controller's read and the write is rejected (whole
// batch rolls back) instead of being imported from stale data. The admin import
// (requirePeerOwnership=false) may still import devices owned by other users.
// Issue #30 re-review 04dcf086 P2-2: the selection is now the peer PRIMARY key
// (row_id), re-locked inside the transaction.
func TestCreatePeerImportedAddressBooksReverifiesOwnership(t *testing.T) {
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
	peer1 := model.Peer{Id: "dev-1", UserId: alice.Id}
	if err := DB.Create(&peer1).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Model(&model.Peer{}).Where("row_id = ?", peer1.RowId).Update("user_id", bob.Id).Error; err != nil {
		t.Fatal(err)
	}
	req1 := PeerImportRequest{PeerRowIds: []uint{peer1.RowId}, UserId: alice.Id}
	if err := as.CreatePeerImportedAddressBooksInTx(req1, true); !errors.Is(err, ErrPeerNotFound) {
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
	peer2 := model.Peer{Id: "dev-2", UserId: alice.Id}
	if err := DB.Create(&peer2).Error; err != nil {
		t.Fatal(err)
	}
	req2 := PeerImportRequest{PeerRowIds: []uint{peer2.RowId}, UserId: alice.Id, CollectionId: coll.Id}
	if err := as.CreatePeerImportedAddressBooksInTx(req2, true); !errors.Is(err, ErrAddressBookCollectionNotFound) {
		t.Fatalf("foreign collection: err = %v, want ErrAddressBookCollectionNotFound", err)
	}
	if cnt := countAB("dev-2"); cnt != 0 {
		t.Fatalf("foreign-collection entry imported despite rejection: count = %d", cnt)
	}

	// (3) Admin import (requirePeerOwnership=false): a device owned by ANOTHER
	// user is allowed (admins may import cross-user devices).
	peer3 := model.Peer{Id: "dev-3", UserId: bob.Id}
	if err := DB.Create(&peer3).Error; err != nil {
		t.Fatal(err)
	}
	req3 := PeerImportRequest{PeerRowIds: []uint{peer3.RowId}, UserId: alice.Id}
	if err := as.CreatePeerImportedAddressBooksInTx(req3, false); err != nil {
		t.Fatalf("admin cross-user import must succeed: %v", err)
	}
	if cnt := countAB("dev-3"); cnt != 1 {
		t.Fatalf("admin cross-user entry not created: count = %d", cnt)
	}

	// (4) Personal import success: the device is owned by the user.
	peer4 := model.Peer{Id: "dev-4", UserId: alice.Id}
	if err := DB.Create(&peer4).Error; err != nil {
		t.Fatal(err)
	}
	req4 := PeerImportRequest{PeerRowIds: []uint{peer4.RowId}, UserId: alice.Id}
	if err := as.CreatePeerImportedAddressBooksInTx(req4, true); err != nil {
		t.Fatalf("personal import success: %v", err)
	}
	if cnt := countAB("dev-4"); cnt != 1 {
		t.Fatalf("personal entry not created: count = %d", cnt)
	}
}

// TestCreatePeerImportedAddressBooksRequiresExistingTargetUser is a regression
// for Issue #30 re-review 564f41f3 P2-4: the device import must verify, INSIDE
// the write transaction, that the target user actually exists, so a nonexistent
// user never creates orphan address-book rows.
func TestCreatePeerImportedAddressBooksRequiresExistingTargetUser(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_create_target_user?mode=memory&cache=shared")
	if err := DB.AutoMigrate(&model.AddressBookCollection{}); err != nil {
		t.Fatal(err)
	}
	as := &AddressBookService{}
	peer := model.Peer{Id: "dev-ghost-peer", UserId: 1}
	if err := DB.Create(&peer).Error; err != nil {
		t.Fatal(err)
	}
	// A non-zero but nonexistent target user must be rejected — no orphan row.
	req := PeerImportRequest{PeerRowIds: []uint{peer.RowId}, UserId: 99999}
	if err := as.CreatePeerImportedAddressBooksInTx(req, false); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("nonexistent target user: err = %v, want ErrUserNotFound", err)
	}
	var cnt int64
	if err := DB.Model(&model.AddressBook{}).Where("id = ?", "dev-ghost-peer").Count(&cnt).Error; err != nil {
		t.Fatal(err)
	}
	if cnt != 0 {
		t.Fatalf("orphan address-book row written for nonexistent user: count = %d", cnt)
	}
}

// TestCreatePeerImportedAddressBooksUsesCurrentDeviceAttributes is a regression
// for Issue #30 re-review 74288a16 P2-3: when the selected device's host info
// changes between the controller's read and the write transaction, the import
// stores the device's CURRENT attributes, not the controller's stale snapshot.
func TestCreatePeerImportedAddressBooksUsesCurrentDeviceAttributes(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_create_current_attrs?mode=memory&cache=shared")
	if err := DB.AutoMigrate(&model.AddressBookCollection{}); err != nil {
		t.Fatal(err)
	}
	alice := model.User{Username: "alice-attrs", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&alice).Error; err != nil {
		t.Fatal(err)
	}
	peer := model.Peer{Id: "dev-recreate", UserId: alice.Id, Hostname: "old-host"}
	if err := DB.Create(&peer).Error; err != nil {
		t.Fatal(err)
	}
	// The device's host changes (same row) before the write.
	if err := DB.Model(&model.Peer{}).Where("row_id = ?", peer.RowId).Update("hostname", "new-host").Error; err != nil {
		t.Fatal(err)
	}
	as := &AddressBookService{}
	req := PeerImportRequest{PeerRowIds: []uint{peer.RowId}, UserId: alice.Id}
	if err := as.CreatePeerImportedAddressBooksInTx(req, true); err != nil {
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

// TestCreatePeerImportedAddressBooksRejectsDeletedRecreatedPeer is the REAL
// delete-and-recreate regression for Issue #30 re-review 04dcf086 P2-2: the
// selected peer ROW is deleted and a NEW row carrying the SAME business id is
// created before the write. The import selected the original row_id, so the
// locked set is incomplete and the batch is rejected — the same-business-id
// look-alike is NOT silently imported.
func TestCreatePeerImportedAddressBooksRejectsDeletedRecreatedPeer(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_create_deleted_recreated?mode=memory&cache=shared")
	if err := DB.AutoMigrate(&model.AddressBookCollection{}); err != nil {
		t.Fatal(err)
	}
	alice := model.User{Username: "alice-recreate", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&alice).Error; err != nil {
		t.Fatal(err)
	}
	orig := model.Peer{Id: "dev-x", UserId: alice.Id, Hostname: "orig-host"}
	if err := DB.Create(&orig).Error; err != nil {
		t.Fatal(err)
	}
	origRowId := orig.RowId
	// REAL delete of the selected row, then a new row with the SAME business id.
	if err := DB.Where("row_id = ?", origRowId).Delete(&model.Peer{}).Error; err != nil {
		t.Fatal(err)
	}
	lookAlike := model.Peer{Id: "dev-x", UserId: alice.Id, Hostname: "lookalike-host"}
	if err := DB.Create(&lookAlike).Error; err != nil {
		t.Fatal(err)
	}
	if lookAlike.RowId == origRowId {
		t.Fatalf("test setup broken: recreated peer reused row_id %d", origRowId)
	}
	as := &AddressBookService{}
	// Selecting the ORIGINAL row id must be rejected (the row is gone), NOT fall
	// back to the same-business-id look-alike.
	req := PeerImportRequest{PeerRowIds: []uint{origRowId}, UserId: alice.Id}
	if err := as.CreatePeerImportedAddressBooksInTx(req, true); !errors.Is(err, ErrPeerNotFound) {
		t.Fatalf("deleted+recreated peer: err = %v, want ErrPeerNotFound", err)
	}
	var cnt int64
	if err := DB.Model(&model.AddressBook{}).Where("id = ?", "dev-x").Count(&cnt).Error; err != nil {
		t.Fatal(err)
	}
	if cnt != 0 {
		t.Fatalf("same-business-id look-alike imported despite the original selection being gone: count = %d", cnt)
	}
}
