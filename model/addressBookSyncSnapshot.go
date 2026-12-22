package model

// LegacySyncRead is one legacy address-book read (GET) recorded for write-back
// conflict detection (Issue #30 re-review 576786b1 P1). It captures exactly what
// that read returned: the device row ids and the tag names of the default
// collection. A write-back may only delete rows/tags that the read it originated
// from actually contained.
type LegacySyncRead struct {
	RowIds   []uint   `json:"row_ids"`
	TagNames []string `json:"tag_names"`
}

// AddressBookSyncSnapshot keeps a user's recent legacy reads, newest first.
//
// Issue #30 re-review 576786b1 P1-1/P1-2: a single snapshot overwritten by every
// GET let another client's read change the deletion scope of an in-flight
// write-back (a stale request could delete rows another read had just exposed),
// and tags had no snapshot at all. Keeping a short read history lets the
// write-back confirm its deletion scope against the reads it could have come
// from, and refuse — with a re-sync prompt — when no read matches the payload or
// when matching reads disagree on the scope.
type AddressBookSyncSnapshot struct {
	UserId uint             `gorm:"primaryKey" json:"user_id"`
	Reads  []LegacySyncRead `gorm:"serializer:json" json:"reads"`
	TimeModel
}
