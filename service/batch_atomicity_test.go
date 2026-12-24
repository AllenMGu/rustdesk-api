package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

// TestCreateAddressBooksInTxIsAtomic 回归 Issue #30 22：批量创建是全成功
// 契约——任一插入失败时整批回滚，不留下部分创建的状态；已存在的条目幂等
// 跳过。
func TestCreateAddressBooksInTxIsAtomic(t *testing.T) {
	setupABSycTestEnv(t, "file:batch_create_atomic?mode=memory&cache=shared")
	user := model.User{Username: "batch-user", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	// Issue #30 re-review 74288a16 P2-3: CreateAddressBooksInTx re-fetches the
	// source device inside the transaction, so the batch's device IDs must resolve
	// to real peer rows.
	for _, pid := range []string{"ok-peer", "fail-peer", "other-peer"} {
		if err := DB.Create(&model.Peer{Id: pid, UserId: user.Id}).Error; err != nil {
			t.Fatal(err)
		}
	}
	peers := &AddressBookService{}

	// 批次中途失败：fail-peer 的插入被触发器拒绝 → 整批回滚。
	if err := DB.Exec(`CREATE TRIGGER reject_fail_peer BEFORE INSERT ON address_books WHEN NEW.id = 'fail-peer' BEGIN SELECT RAISE(ABORT, 'rejected'); END`).Error; err != nil {
		t.Fatal(err)
	}
	batch := []*model.AddressBook{
		{Id: "ok-peer", UserId: user.Id, CollectionId: 0, Username: "u1", Hostname: "h1"},
		{Id: "fail-peer", UserId: user.Id, CollectionId: 0, Username: "u2", Hostname: "h2"},
	}
	if err := peers.CreateAddressBooksInTx(batch, false); err == nil {
		t.Fatal("batch creation succeeded despite the mid-batch failure")
	}
	var count int64
	if err := DB.Model(&model.AddressBook{}).Where("user_id = ?", user.Id).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("partial batch state committed: %d rows survived the rollback", count)
	}

	// 移除触发器后：已存在条目幂等跳过，新条目正常创建。
	if err := DB.Exec(`DROP TRIGGER reject_fail_peer`).Error; err != nil {
		t.Fatal(err)
	}
	existing := model.AddressBook{Id: "ok-peer", UserId: user.Id, CollectionId: 0, Username: "orig", Hostname: "orig-host"}
	if err := DB.Create(&existing).Error; err != nil {
		t.Fatal(err)
	}
	batch2 := []*model.AddressBook{
		{Id: "ok-peer", UserId: user.Id, CollectionId: 0, Username: "new", Hostname: "new-host"},
		{Id: "other-peer", UserId: user.Id, CollectionId: 0, Username: "u3", Hostname: "h3"},
	}
	if err := peers.CreateAddressBooksInTx(batch2, false); err != nil {
		t.Fatal(err)
	}
	var stored model.AddressBook
	if err := DB.First(&stored, "id = ?", "ok-peer").Error; err != nil {
		t.Fatal(err)
	}
	if stored.RowId != existing.RowId || stored.Username != "orig" {
		t.Fatalf("existing entry was not skipped idempotently: %+v", stored)
	}
	if err := DB.Model(&model.AddressBook{}).Where("user_id = ?", user.Id).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("expected 2 rows after idempotent batch, got %d", count)
	}
}

// TestBatchUpdateTagsForUserIsScoped 回归 Issue #30 22：批量标签更新限定
// 目标用户——即使传入他人的 row id，也绝不修改其他用户的行；空批次无操作。
func TestBatchUpdateTagsForUserIsScoped(t *testing.T) {
	setupABSycTestEnv(t, "file:batch_tags_scoped?mode=memory&cache=shared")
	alice := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	bob := model.User{Username: "bob", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&alice).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&bob).Error; err != nil {
		t.Fatal(err)
	}
	aliceRow := model.AddressBook{Id: "alice-peer", UserId: alice.Id, CollectionId: 0}
	bobRow := model.AddressBook{Id: "bob-peer", UserId: bob.Id, CollectionId: 0}
	if err := DB.Create(&aliceRow).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&bobRow).Error; err != nil {
		t.Fatal(err)
	}
	peers := &AddressBookService{}

	// 混合批次（含 bob 的行）：事务内完整集合核对失败，返回 ErrAddressBookNotFound，
	// 整批不写任何行（alice 的行也不更新）；bob 的行自然不受影响。控制器本就拒绝
	// 含外部或缺失 ID 的批次，故对客户端仍是一致报错，但服务层不再做部分成功。
	if err := peers.BatchUpdateTagsForUser(alice.Id, []uint{aliceRow.RowId, bobRow.RowId}, []string{"t1"}); !errors.Is(err, ErrAddressBookNotFound) {
		t.Fatalf("mixed batch err = %v, want ErrAddressBookNotFound", err)
	}
	var storedAlice, storedBob model.AddressBook
	if err := DB.First(&storedAlice, "id = ?", "alice-peer").Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.First(&storedBob, "id = ?", "bob-peer").Error; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(storedAlice.Tags), "t1") {
		t.Fatalf("alice's row was written despite the failed mixed batch: %+v", storedAlice)
	}
	if strings.Contains(string(storedBob.Tags), "t1") {
		t.Fatalf("bob's row was modified by alice's batch: %+v", storedBob)
	}

	// 空批次：无操作、无错误。
	if err := peers.BatchUpdateTagsForUser(alice.Id, nil, []string{"t2"}); err != nil {
		t.Fatal(err)
	}
	if err := DB.First(&storedBob, "id = ?", "bob-peer").Error; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(storedBob.Tags), "t2") {
		t.Fatal("empty batch modified rows")
	}
}
