package admin

type AuditQuery struct {
	PeerId   string `form:"peer_id"`
	FromPeer string `form:"from_peer"`
	PageQuery
}

type AuditConnLogIds struct {
	Ids []uint `json:"ids" validate:"required"`
}
type AuditFileLogIds struct {
	Ids []uint `json:"ids" validate:"required"`
}

// EmergencyAuthAuditQuery filters read-only break-glass authentication events.
type EmergencyAuthAuditQuery struct {
	Username string `form:"username"`
	Outcome  string `form:"outcome"`
	PageQuery
}
