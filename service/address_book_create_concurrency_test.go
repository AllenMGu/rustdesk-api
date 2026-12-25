package service

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/model/custom_types"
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

// TestAddressBookCreateRealImportHoldsLockAgainstDelete is the P3-1 rework the
// final re-review asked for: the REAL import function runs and pauses (via the
// test-only collection-lock hook) AFTER it acquires the collection lock, while a
// competing DeleteCollection on a second connection must BLOCK on that same lock.
// Releasing the import lets it commit; the delete then proceeds and cleans up —
// leaving no orphan entries. This verifies the CREATION side holds the lock (the
// earlier import-holds-lock case took a manual lock and only exercised the
// delete side).
func TestAddressBookCreateRealImportHoldsLockAgainstDelete(t *testing.T) {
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

			var lockOnce sync.Once
			lockAcquired := make(chan struct{})
			releaseImport := make(chan struct{})
			testCollectionLockHook = func(tx *gorm.DB) {
				lockOnce.Do(func() { close(lockAcquired) })
				<-releaseImport
			}
			t.Cleanup(func() { testCollectionLockHook = nil })

			as := &AddressBookService{}
			req := PeerImportRequest{PeerRowIds: []uint{peer.RowId}, UserId: user.Id, CollectionId: coll.Id}
			importDone := make(chan error, 1)
			go func() {
				importDone <- as.CreatePeerImportedAddressBooksInTx(req, true)
			}()

			// The real import must reach the collection lock and pause there.
			select {
			case <-lockAcquired:
			case <-time.After(5 * time.Second):
				t.Fatal("import did not reach the collection lock")
			}

			// The delete on a second connection must BLOCK on the collection lock.
			deleteDone := make(chan error, 1)
			go func() {
				deleteDone <- as.DeleteCollection(&coll)
			}()
			select {
			case err := <-deleteDone:
				t.Fatalf("delete returned before the import released the lock: %v", err)
			case <-time.After(300 * time.Millisecond):
				// good — the delete is blocked on the import's collection lock
			}

			// Release the import: it commits the entry, then releases the lock.
			close(releaseImport)
			if err := <-importDone; err != nil {
				t.Fatalf("import failed: %v", err)
			}
			// The delete now proceeds and cleans up the entry + collection.
			select {
			case err := <-deleteDone:
				if err != nil {
					t.Fatalf("delete failed after the import committed: %v", err)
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

// TestAddressBookCreateManualHoldsLockAgainstDelete is the manual-path sibling
// of the P3-1 rework: the REAL CreateAddressBooksManualInTx pauses after
// acquiring the collection lock; the competing delete blocks on it; releasing
// lets the manual create commit, then the delete cleans up — no orphans.
func TestAddressBookCreateManualHoldsLockAgainstDelete(t *testing.T) {
	for _, tc := range crossDBCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			user, coll, _ := createRaceSetup(t, tc)

			var lockOnce sync.Once
			lockAcquired := make(chan struct{})
			releaseCreate := make(chan struct{})
			testCollectionLockHook = func(tx *gorm.DB) {
				lockOnce.Do(func() { close(lockAcquired) })
				<-releaseCreate
			}
			t.Cleanup(func() { testCollectionLockHook = nil })

			as := &AddressBookService{}
			ab := &model.AddressBook{
				Id:           fmt.Sprintf("manual-hold-%d", time.Now().UnixNano()),
				UserId:       user.Id,
				CollectionId: coll.Id,
				Tags:         custom_types.AutoJson(`[]`),
			}
			createDone := make(chan error, 1)
			go func() {
				createDone <- as.CreateAddressBooksManualInTx([]*model.AddressBook{ab})
			}()

			select {
			case <-lockAcquired:
			case <-time.After(5 * time.Second):
				t.Fatal("manual create did not reach the collection lock")
			}

			deleteDone := make(chan error, 1)
			go func() {
				deleteDone <- as.DeleteCollection(&coll)
			}()
			select {
			case err := <-deleteDone:
				t.Fatalf("delete returned before the create released the lock: %v", err)
			case <-time.After(300 * time.Millisecond):
			}

			close(releaseCreate)
			if err := <-createDone; err != nil {
				t.Fatalf("manual create failed: %v", err)
			}
			select {
			case err := <-deleteDone:
				if err != nil {
					t.Fatalf("delete failed after the create committed: %v", err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("delete did not proceed after the create committed")
			}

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
