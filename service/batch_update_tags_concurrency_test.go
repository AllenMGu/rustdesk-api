package service

import (
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/lejianwen/rustdesk-api/v2/config"
	"github.com/lejianwen/rustdesk-api/v2/lib/jwt"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/model/custom_types"
	log "github.com/sirupsen/logrus"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Issue #30 re-review 74288a16 P2-4 asked for the tag-update locking to be
// verified "with two connections on MySQL and PostgreSQL". SQLite serializes
// writers, so a lock-vs-write race is unobservable there; these cases run only
// when the CI go-tests job (or a local dev setup) provides real DSNs via
// RUSTDESK_TEST_MYSQL_CONCURRENCY_DSN /
// RUSTDESK_TEST_POSTGRES_CONCURRENCY_DSN, and skip otherwise. They use a
// DEDICATED test database: the cross-DB migration matrix (cmd package) owns
// rustdesk_test and requires it to be empty, and go test runs packages in
// parallel, so sharing a database would race the matrix's empty-DB check.

type crossDBCase struct {
	name string
	dsn  string
	open func(string) gorm.Dialector
}

func crossDBCases(t *testing.T) []crossDBCase {
	t.Helper()
	raws := []struct {
		name string
		env  string
		open func(string) gorm.Dialector
	}{
		{"mysql", "RUSTDESK_TEST_MYSQL_CONCURRENCY_DSN", mysql.Open},
		{"postgres", "RUSTDESK_TEST_POSTGRES_CONCURRENCY_DSN", postgres.Open},
	}
	var cases []crossDBCase
	for _, r := range raws {
		if dsn := os.Getenv(r.env); dsn != "" {
			cases = append(cases, crossDBCase{name: r.name, dsn: dsn, open: r.open})
		} else {
			t.Logf("%s not set; %s case skipped", r.env, r.name)
		}
	}
	if len(cases) == 0 {
		t.Skip("neither RUSTDESK_TEST_MYSQL_CONCURRENCY_DSN nor RUSTDESK_TEST_POSTGRES_CONCURRENCY_DSN is set")
	}
	return cases
}

// setupCrossDBTestEnv mirrors setupLoginTestEnv but against a real MySQL /
// PostgreSQL DSN. It swaps the same package globals so the service code under
// test runs against the external database unchanged.
func setupCrossDBTestEnv(t *testing.T, dsn string, dialector gorm.Dialector) {
	t.Helper()
	// Issue #30 re-review 31179b34 P3-1: mirror the production migration config,
	// which disables automatic foreign-key creation — the concurrency cases must
	// not depend on DB-enforced FKs the production schema does not have.
	db, err := gorm.Open(dialector, &gorm.Config{DisableForeignKeyConstraintWhenMigrating: true})
	if err != nil {
		t.Fatalf("open cross-db test env: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.AddressBookCollection{}, &model.AddressBook{}, &model.Tag{}); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	prevDB, prevConfig, prevJwt, prevLogger, prevAll := DB, Config, Jwt, Logger, AllService
	DB = db
	Config = &config.Config{}
	Jwt = &jwt.Jwt{}
	Logger = log.New()
	AllService = &Service{}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db handle: %v", err)
	}
	t.Cleanup(func() {
		DB, Config, Jwt, Logger, AllService = prevDB, prevConfig, prevJwt, prevLogger, prevAll
		_ = sqlDB.Close()
	})
}

// runTagUpdateRace drives the dual-connection race end to end:
//
//  1. a SECOND connection locks both target rows (fixed row_id order, exactly
//     like the service does) and applies mutateFn WITHOUT committing;
//  2. the batch update is started and must BLOCK on those locks;
//  3. the competing transaction commits;
//  4. the batch update must then fail with ErrAddressBookNotFound — its locked
//     set is incomplete — and must NOT write the surviving row.
//
// The pre-fix Count-then-Update could report success while updating only the
// surviving row; the FOR UPDATE locking closes that window.
func runTagUpdateRace(t *testing.T, tc crossDBCase, mutateFn func(tx *gorm.DB, userId uint)) {
	t.Helper()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	user := model.User{Username: "tag-race-" + suffix, AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	// The fixed row ids are the primary key, so clear them from any prior run
	// to keep the case re-runnable against a persistent test database.
	if err := DB.Exec("delete from address_books where row_id in (101, 102)").Error; err != nil {
		t.Fatal(err)
	}
	// MySQL/PostgreSQL enforce the collection_id foreign key that AutoMigrate
	// creates from the Collection association (SQLite does not), so the rows
	// must hang off a real collection instead of the implicit id 0.
	coll := model.AddressBookCollection{UserId: user.Id, Name: "default"}
	if err := DB.Create(&coll).Error; err != nil {
		t.Fatal(err)
	}
	for _, rowId := range []uint{101, 102} {
		ab := model.AddressBook{
			RowId:        rowId,
			Id:           fmt.Sprintf("ab-%d-%s", rowId, suffix),
			UserId:       user.Id,
			CollectionId: coll.Id,
			Tags:         custom_types.AutoJson(`["old"]`),
		}
		if err := DB.Create(&ab).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Second, INDEPENDENT connection (separate pool -> separate server session).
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
	var locked []model.AddressBook
	if err := tx2.Model(&model.AddressBook{}).
		Where("row_id in ? AND user_id = ?", []uint{101, 102}, user.Id).
		Order("row_id ASC").
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Find(&locked).Error; err != nil {
		t.Fatalf("competing lock: %v", err)
	}
	if len(locked) != 2 {
		t.Fatalf("competing tx locked %d rows, want 2", len(locked))
	}
	mutateFn(tx2, user.Id) // deletes / transfers row 102, still uncommitted

	// The batch update must block on the competing locks.
	as := &AddressBookService{}
	done := make(chan error, 1)
	go func() {
		done <- as.BatchUpdateTagsForUser(user.Id, []uint{101, 102}, []string{"new"})
	}()
	select {
	case err := <-done:
		t.Fatalf("batch update returned before the competing tx committed: %v", err)
	case <-time.After(300 * time.Millisecond):
	}

	if err := tx2.Commit().Error; err != nil {
		t.Fatalf("competing commit: %v", err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrAddressBookNotFound) {
			t.Fatalf("race result: err = %v, want ErrAddressBookNotFound", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("batch update did not return after the competing tx committed")
	}

	// No partial write: row 101 must keep its original tags.
	var ab101 model.AddressBook
	if err := DB.Where("row_id = ?", 101).First(&ab101).Error; err != nil {
		t.Fatalf("row 101 missing after the race: %v", err)
	}
	if got := string(ab101.Tags); got != `["old"]` {
		t.Fatalf("row 101 written despite the race: %q", got)
	}
}

// TestBatchUpdateTagsForUserDualConnectionDeleteRace: a competing transaction
// deletes one target row while the batch update holds its locks.
func TestBatchUpdateTagsForUserDualConnectionDeleteRace(t *testing.T) {
	for _, tc := range crossDBCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			setupCrossDBTestEnv(t, tc.dsn, tc.open(tc.dsn))
			runTagUpdateRace(t, tc, func(tx *gorm.DB, userId uint) {
				if err := tx.Model(&model.AddressBook{}).
					Where("row_id = ? AND user_id = ?", 102, userId).
					Delete(model.AddressBook{}).Error; err != nil {
					t.Fatalf("competing delete: %v", err)
				}
			})
			var count int64
			if err := DB.Model(&model.AddressBook{}).Where("row_id = ?", 102).Count(&count).Error; err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Fatalf("row 102 still present after the competing delete: %d", count)
			}
		})
	}
}

// TestBatchUpdateTagsForUserDualConnectionTransferRace: a competing transaction
// transfers one target row to another user while the batch update holds its
// locks; the transferred row no longer matches the owner filter, so the locked
// set is incomplete.
func TestBatchUpdateTagsForUserDualConnectionTransferRace(t *testing.T) {
	for _, tc := range crossDBCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			setupCrossDBTestEnv(t, tc.dsn, tc.open(tc.dsn))
			other := model.User{
				Username:   fmt.Sprintf("tag-race-other-%d", time.Now().UnixNano()),
				AuthSource: model.AuthSourceLocal,
			}
			if err := DB.Create(&other).Error; err != nil {
				t.Fatal(err)
			}
			runTagUpdateRace(t, tc, func(tx *gorm.DB, userId uint) {
				if err := tx.Model(&model.AddressBook{}).
					Where("row_id = ? AND user_id = ?", 102, userId).
					Update("user_id", other.Id).Error; err != nil {
					t.Fatalf("competing transfer: %v", err)
				}
			})
			var ab102 model.AddressBook
			if err := DB.Where("row_id = ?", 102).First(&ab102).Error; err != nil {
				t.Fatalf("row 102 missing after the transfer: %v", err)
			}
			if ab102.UserId != other.Id {
				t.Fatalf("row 102 user_id = %d, want %d", ab102.UserId, other.Id)
			}
			if got := string(ab102.Tags); got != `["old"]` {
				t.Fatalf("row 102 written despite the race: %q", got)
			}
		})
	}
}
