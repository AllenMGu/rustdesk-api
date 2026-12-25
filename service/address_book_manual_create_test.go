package service

import (
	"errors"
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/model/custom_types"
)

// TestCreateAddressBooksManualInTxNoPeerRequired is the regression for Issue
// #30 re-review 04dcf086 P2-1: MANUAL batch creation must NOT require a
// registered device. The device re-fetch that protects peer imports was wrongly
// applied to the manual path, so an unregistered id was rejected with
// ErrPeerNotFound. Manual creation keeps the user/collection verification and
// the hand-entered fields verbatim.
func TestCreateAddressBooksManualInTxNoPeerRequired(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_manual_no_peer?mode=memory&cache=shared")
	if err := DB.AutoMigrate(&model.AddressBookCollection{}); err != nil {
		t.Fatal(err)
	}
	user := model.User{Username: "manual-user", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	as := &AddressBookService{}
	// An id with NO peer row at all must be created (hand-entered fields kept).
	ab := &model.AddressBook{
		Id:     "manual-unregistered",
		UserId: user.Id,
		Tags:   custom_types.AutoJson(`[]`),
	}
	if err := as.CreateAddressBooksManualInTx([]*model.AddressBook{ab}); err != nil {
		t.Fatalf("manual creation of an unregistered id must succeed: %v", err)
	}
	var stored model.AddressBook
	if err := DB.First(&stored, "id = ? AND user_id = ?", "manual-unregistered", user.Id).Error; err != nil {
		t.Fatalf("manual entry not created: %v", err)
	}
}

// TestCreateAddressBooksManualInTxKeepsHandEnteredFields is the regression for
// Issue #30 re-review 04dcf086 P2-1: when a manual id coincides with an existing
// device that has DIFFERENT attributes, the manual entry must keep the
// hand-entered username/hostname/platform — NOT be overwritten from the
// unrelated device row.
func TestCreateAddressBooksManualInTxKeepsHandEnteredFields(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_manual_fields?mode=memory&cache=shared")
	if err := DB.AutoMigrate(&model.AddressBookCollection{}); err != nil {
		t.Fatal(err)
	}
	user := model.User{Username: "manual-fields-user", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	// An existing device with its OWN attributes under the same business id.
	if err := DB.Create(&model.Peer{Id: "dev-dup", UserId: user.Id, Username: "peer-user", Hostname: "peer-host", Os: "Linux"}).Error; err != nil {
		t.Fatal(err)
	}
	as := &AddressBookService{}
	ab := &model.AddressBook{
		Id:       "dev-dup",
		UserId:   user.Id,
		Tags:     custom_types.AutoJson(`[]`),
		Username: "hand-user",
		Hostname: "hand-host",
	}
	if err := as.CreateAddressBooksManualInTx([]*model.AddressBook{ab}); err != nil {
		t.Fatal(err)
	}
	var stored model.AddressBook
	if err := DB.First(&stored, "id = ? AND user_id = ?", "dev-dup", user.Id).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Username != "hand-user" || stored.Hostname != "hand-host" {
		t.Fatalf("manual fields overwritten: username=%q hostname=%q; want hand-user/hand-host", stored.Username, stored.Hostname)
	}
}

// TestCreateAddressBooksManualInTxDuplicateSubmitIdempotent covers the
// duplicate-submission case for Issue #30 re-review 04dcf086 P2-1: resubmitting
// the same user/id/collection is an idempotent skip — the original entry is
// kept, not overwritten, and no duplicate row is created.
func TestCreateAddressBooksManualInTxDuplicateSubmitIdempotent(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_manual_dup?mode=memory&cache=shared")
	if err := DB.AutoMigrate(&model.AddressBookCollection{}); err != nil {
		t.Fatal(err)
	}
	user := model.User{Username: "manual-dup-user", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	as := &AddressBookService{}
	first := &model.AddressBook{Id: "dup", UserId: user.Id, Tags: custom_types.AutoJson(`[]`), Username: "first", Hostname: "h1"}
	if err := as.CreateAddressBooksManualInTx([]*model.AddressBook{first}); err != nil {
		t.Fatal(err)
	}
	second := &model.AddressBook{Id: "dup", UserId: user.Id, Tags: custom_types.AutoJson(`[]`), Username: "second", Hostname: "h2"}
	if err := as.CreateAddressBooksManualInTx([]*model.AddressBook{second}); err != nil {
		t.Fatalf("duplicate submission must succeed (idempotent): %v", err)
	}
	var stored model.AddressBook
	if err := DB.First(&stored, "id = ? AND user_id = ?", "dup", user.Id).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Username != "first" || stored.Hostname != "h1" {
		t.Fatalf("duplicate submission overwrote the original: username=%q hostname=%q", stored.Username, stored.Hostname)
	}
	var count int64
	if err := DB.Model(&model.AddressBook{}).Where("id = ? AND user_id = ?", "dup", user.Id).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("duplicate submission created %d rows, want 1", count)
	}
}

// TestCreateAddressBooksManualInTxRejectsZeroUserIds is the regression for Issue
// #30 re-review 9ce416e7 P2-2: a zero user id is invalid. A mixed list
// [valid, 0] must NOT partially succeed (writing only the valid user), and [0]
// must NOT report success with zero writes. The WHOLE batch is rejected with
// zero writes (defense in depth; the controller rejects these up front too).
func TestCreateAddressBooksManualInTxRejectsZeroUserIds(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_manual_zero?mode=memory&cache=shared")
	if err := DB.AutoMigrate(&model.AddressBookCollection{}); err != nil {
		t.Fatal(err)
	}
	user := model.User{Username: "manual-zero-user", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	as := &AddressBookService{}
	// [valid, 0]: the whole batch is rejected, nothing written.
	mixed := []*model.AddressBook{
		{Id: "z-mixed-1", UserId: user.Id, Tags: custom_types.AutoJson(`[]`)},
		{Id: "z-mixed-0", UserId: 0, Tags: custom_types.AutoJson(`[]`)},
	}
	if err := as.CreateAddressBooksManualInTx(mixed); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("mixed list with a zero id: err = %v, want ErrUserNotFound", err)
	}
	// [0]: rejected, zero writes.
	if err := as.CreateAddressBooksManualInTx([]*model.AddressBook{{Id: "z-only-0", UserId: 0, Tags: custom_types.AutoJson(`[]`)}}); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("zero-only list: err = %v, want ErrUserNotFound", err)
	}
	var cnt int64
	if err := DB.Model(&model.AddressBook{}).Count(&cnt).Error; err != nil {
		t.Fatal(err)
	}
	if cnt != 0 {
		t.Fatalf("zero-id batch wrote %d rows, want 0", cnt)
	}
}
