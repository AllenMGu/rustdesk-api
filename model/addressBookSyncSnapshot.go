package model

// AddressBookSyncSnapshot records the rows returned by a legacy address-book
// GET (Issue #30 re-review fef88f63 P1). One row per user (primary key =
// user_id), overwritten by every legacy read.
//
// The write-back deletes exactly "snapshot − payload": only rows the client's
// read actually returned can be deleted. Truncated reads therefore never expose
// rows the client never saw; retries of the same request are idempotent (the
// snapshot is unchanged); rows added between read and write-back are preserved;
// and deleting the newest row — or clearing the last row — still works, because
// the snapshot confirms the client read it. Without a recorded snapshot the
// deletion scope cannot be confirmed: the write-back refuses with a re-sync
// prompt instead of inferring deletions from write-back-time row numbers.
type AddressBookSyncSnapshot struct {
	UserId uint   `gorm:"primaryKey" json:"user_id"`
	RowIds []uint `gorm:"serializer:json" json:"row_ids"`
	TimeModel
}
