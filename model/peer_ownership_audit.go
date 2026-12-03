package model

type PeerOwnershipAudit struct {
	IdModel
	ActorID         uint   `json:"actor_id" gorm:"not null"`
	DeviceID        string `json:"device_id" gorm:"size:128;not null;index"`
	PreviousOwnerID uint   `json:"previous_owner_id" gorm:"not null"`
	NewOwnerID      uint   `json:"new_owner_id" gorm:"not null"`
	Action          string `json:"action" gorm:"size:16;not null"`
	Result          string `json:"result" gorm:"size:16;not null"`
	OccurredAt      int64  `json:"occurred_at" gorm:"not null"`
}

type PeerOwnershipAuditList struct {
	Entries []PeerOwnershipAudit `json:"list"`
	Pagination
}
