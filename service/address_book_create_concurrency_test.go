package service

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/lejianwen/rustdesk-api/v2/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Issue #30 re-review 9ce416e7 P2-1: the two address-book creation paths lock the
// target user + non-default collection (fixed order) BEFORE writing, and collection
// deletion locks the collection BEFORE cleaning up children — so a concurrent
// user/collection deletion cannot slip in between the existence check and the
// insert (MySQL/PG migrations disable auto-FK creation, so the DB will not reject
// an orphan). These dual-connection cases cover both orderings the review asked
// for — (1) the deletion COMMITS first, (2) the import HOLDS the collection lock
// first — and assert no orphan entries remain. They run only when the CI go-tests
// job (or a local dev setup) provides real DSNs via
// RUSTDESK_TEST_MYSQL_CONCURRENCY_DSN / RUSTDESK_TEST_POSTGRES_CONCURRENCY_DSN;
// SQLite serializes writers, so the race is unobservable there.

func createRaceSetup(t *testing.T, tc crossDBCase) (model.User, model.AddressBookCollection, model.Peer) {
	t.Helper()
	setupCrossDBTestEnv(t, tc.dsn, tc.open(tc.dsn))
	// setupCrossDBTestEnv migrates User/Collection/AddressBook/Tag; the device
	// import also reads the peers table and DeleteCollection cleans the
	// collection-rules table, so migrate both here too.
	if err := DB.AutoMigrate(&model.Peer{}, &model.AddressBookCollectionRule{}); err != nil {
		t.Fatalf("migrate peers/rules: %v", err)
	}
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	user := model.User{Username: fmt.Sprintf("create-race-%s", suffix), AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	coll := model.AddressBookCollection{UserId: user.Id, Name: fmt.Sprintf("coll-%s", suffix)}
	if err := DB.Create(&coll).Error; err != nil {
		t.Fatal(err)
	}
	peer := model.Peer{Id: fmt.Sprintf("dev-create-race-%s", suffix), UserId: user.Id}
	if err := DB.Create(&peer).Error; err != nil {
		t.Fatal(err)
	}
	return user, coll, peer
}

// Ordering 1 — the collection deletion COMMITS before the import takes its
// collection lock: the import's locked check must fail and write NOTHING (no
// orphan entry), instead of inserting with the stale collection_id.
func TestAddressBookCreateDeleteCommitsFirst(t *testing.T) {
	for _, tc := range crossDBCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			user, coll, peer := createRaceSetup(t, tc)
			// A separate connection deletes + COMMITS the collection.
			conn2, err := gorm.Open(tc.open(tc.dsn), &gorm.Config{})
			if err != nil {
				t.Fatalf("open competing connection: %v", err)
			}
			sql2, err := conn2.DB()
			if err != nil {
				t.Fatalf("competing db handle: %v", err)
			}
			defer sql2.Close()
			tx2 := conn2.Begin()
			if tx2.Error != nil {
				t.Fatalf("competing begin: %v", tx2.Error)
			}
			if err := tx2.Where("id = ?", coll.Id).Delete(&model.AddressBookCollection{}).Error; err != nil {
				t.Fatalf("competing delete: %v", err)
			}
			if err := tx2.Commit().Error; err != nil {
				t.Fatalf("competing commit: %v", err)
			}
			// The import must now fail on its locked collection check.
			as := &AddressBookService{}
			req := PeerImportRequest{PeerRowIds: []uint{peer.RowId}, UserId: user.Id, CollectionId: coll.Id}
			err = as.CreatePeerImportedAddressBooksInTx(req, true)
			if !errors.Is(err, ErrAddressBookCollectionNotFound) {
				t.Fatalf("import after collection delete: err = %v, want ErrAddressBookCollectionNotFound", err)
			}
			// No orphan entry may exist.
			var cnt int64
			if err := DB.Model(&model.AddressBook{}).
				Where("id = ? AND collection_id = ?", peer.Id, coll.Id).Count(&cnt).Error; err != nil {
				t.Fatal(err)
			}
			if cnt != 0 {
				t.Fatalf("orphan entry written after collection delete: %d", cnt)
			}
		})
	}
}

// Ordering 2 — the import HOLDS the collection lock FIRST (uncommitted); the
// deletion blocks on it, then proceeds after the import commits and cleans up the
// inserted entry — leaving no orphan.
func TestAddressBookCreateImportHoldsLockFirst(t *testing.T) {
	for _, tc := range crossDBCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			user, coll, peer := createRaceSetup(t, tc)
			conn2, err := gorm.Open(tc.open(tc.dsn), &gorm.Config{})
			if err != nil {
				t.Fatalf("open competing connection: %v", err)
			}
			sql2, err := conn2.DB()
			if err != nil {
				t.Fatalf("competing db handle: %v", err)
			}
			defer sql2.Close()
			tx2 := conn2.Begin()
			if tx2.Error != nil {
				t.Fatalf("competing begin: %v", tx2.Error)
			}
			// conn2 locks the collection (as the import's fixed-order lock does)
			// and inserts the entry, WITHOUT committing.
			var locked model.AddressBookCollection
			if err := tx2.Model(&model.AddressBookCollection{}).Where("id = ?", coll.Id).
				Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked).Error; err != nil {
				t.Fatalf("competing lock: %v", err)
			}
			entry := model.AddressBook{RowId: peer.RowId, Id: peer.Id, UserId: user.Id, CollectionId: coll.Id}
			if err := tx2.Create(&entry).Error; err != nil {
				t.Fatalf("competing insert: %v", err)
			}
			// The deletion must BLOCK on the collection lock.
			as := &AddressBookService{}
			done := make(chan error, 1)
			go func() {
				done <- as.DeleteCollection(&coll)
			}()
			select {
			case err := <-done:
				t.Fatalf("delete returned before the import committed: %v", err)
			case <-time.After(300 * time.Millisecond):
			}
			// The import commits, releasing the lock.
			if err := tx2.Commit().Error; err != nil {
				t.Fatalf("competing commit: %v", err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("delete after import commit: %v", err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("delete did not proceed after the import committed")
			}
			// No orphan: the collection AND the entry it held are gone.
			var collCnt, entryCnt int64
			if err := DB.Model(&model.AddressBookCollection{}).Where("id = ?", coll.Id).Count(&collCnt).Error; err != nil {
				t.Fatal(err)
			}
			if err := DB.Model(&model.AddressBook{}).Where("collection_id = ?", coll.Id).Count(&entryCnt).Error; err != nil {
				t.Fatal(err)
			}
			if collCnt != 0 || entryCnt != 0 {
				t.Fatalf("orphan after race: collection=%d entry=%d, want 0/0", collCnt, entryCnt)
			}
		})
	}
}
