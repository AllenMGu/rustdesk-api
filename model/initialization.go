package model

// InitializationMarker records that first-run initialization — the default
// groups, the initial admin account, and the credentials delivery — has
// completed (Issue #30 re-review b3b7138e P1-D). Exactly one row (Id=1) is
// created after the initial admin is successfully provisioned.
//
// Its presence, not the admin account's existence, gates re-creation: an
// operator who later removes or renames the default admin (while other
// administrators remain) never gets a fresh enabled local admin — with newly
// written plaintext credentials — on restart. A first-run initialization that
// failed before recording the marker stays safely retryable: the marker is
// absent, so the next startup provisions the admin again.
type InitializationMarker struct {
	Id uint `gorm:"primaryKey" json:"id"`
	TimeModel
}
