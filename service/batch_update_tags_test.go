package service

import (
	"errors"
	"fmt"
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/model/custom_types"
)

// TestBatchUpdateTagsForUserVerifiesCompleteSet is a regression for Issue #30
// re-review bc961bc6 P2-6: the batch tag update takes the ORIGINAL requested row
// ids and verifies, inside the transaction, that the complete set exists for the
// user. A partially-missing batch (or a foreign row id) must fail with
// ErrAddressBookNotFound and write NOTHING — a Count that succeeds while the row
// load fails must not report success while writing only part of the batch.
// Re-setting the same tag values must succeed (completeness is checked by the
// pre-update count, not RowsAffected, so no-change updates are fine across
// databases whose affected-row counts for unchanged values differ).
func TestBatchUpdateTagsForUserVerifiesCompleteSet(t *testing.T) {
	setupABSycTestEnv(t, "file:batch_update_tags_verify?mode=memory&cache=shared")
	user := model.User{Username: "tag-batch-user", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	other := model.User{Username: "tag-batch-other", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	mkAB := func(rowId uint, userId uint) {
		ab := model.AddressBook{
			RowId:  rowId,
			Id:     fmt.Sprintf("ab-%d", rowId),
			UserId: userId,
			Tags:   custom_types.AutoJson(`["old"]`),
		}
		if err := DB.Create(&ab).Error; err != nil {
			t.Fatal(err)
		}
	}
	mkAB(101, user.Id)
	mkAB(102, user.Id)
	mkAB(201, other.Id) // a foreign row, same table
	as := &AddressBookService{}

	tagsOf := func(rowId uint) string {
		var ab model.AddressBook
		if err := DB.Where("row_id = ?", rowId).First(&ab).Error; err != nil {
			t.Fatal(err)
		}
		return string(ab.Tags)
	}

	// (1) Partially missing: 999 does not exist -> error, and NOTHING is written.
	if err := as.BatchUpdateTagsForUser(user.Id, []uint{101, 999}, []string{"new"}); !errors.Is(err, ErrAddressBookNotFound) {
		t.Fatalf("partially missing: err = %v, want ErrAddressBookNotFound", err)
	}
	if got := tagsOf(101); got != `["old"]` {
		t.Fatalf("row 101 written despite the partial batch: %q", got)
	}

	// (2) Foreign row id: 201 belongs to another user -> error, NOTHING is written.
	if err := as.BatchUpdateTagsForUser(user.Id, []uint{101, 201}, []string{"new"}); !errors.Is(err, ErrAddressBookNotFound) {
		t.Fatalf("foreign row: err = %v, want ErrAddressBookNotFound", err)
	}
	if got := tagsOf(101); got != `["old"]` {
		t.Fatalf("row 101 written despite the foreign row: %q", got)
	}

	// (3) Success: both of the user's rows are updated; the foreign row is not.
	if err := as.BatchUpdateTagsForUser(user.Id, []uint{101, 102}, []string{"new"}); err != nil {
		t.Fatalf("batch update: %v", err)
	}
	if got := tagsOf(101); got != `["new"]` {
		t.Fatalf(`row 101 tags = %q, want ["new"]`, got)
	}
	if got := tagsOf(102); got != `["new"]` {
		t.Fatalf(`row 102 tags = %q, want ["new"]`, got)
	}
	if got := tagsOf(201); got != `["old"]` {
		t.Fatalf("foreign row 201 modified: %q", got)
	}

	// (4) Unchanged values: re-setting the same tags must succeed (no false
	// failure from databases that count no-change updates as 0 affected rows).
	if err := as.BatchUpdateTagsForUser(user.Id, []uint{101, 102}, []string{"new"}); err != nil {
		t.Fatalf("unchanged-value update must succeed: %v", err)
	}

	// (5) Mixed illegal id: 0 is illegal -> the WHOLE batch is rejected (even
	// though 101 exists) and nothing is written. Issue #30 re-review 564f41f3
	// P2-5: [101, 0] must not update only 101 while reporting success.
	// Issue #30 re-review 74288a16 P2-4: use a tag value DIFFERENT from row 101's
	// current value, so a write-then-error would actually change the stored tags
	// and be caught below (re-using ["new"] would mask it).
	if err := as.BatchUpdateTagsForUser(user.Id, []uint{101, 0}, []string{"reject-check"}); !errors.Is(err, ErrAddressBookNotFound) {
		t.Fatalf("mixed illegal id: err = %v, want ErrAddressBookNotFound", err)
	}
	if got := tagsOf(101); got != `["new"]` {
		t.Fatalf("row 101 modified despite the batch containing an illegal id: %q", got)
	}
}
