package model

type UserToken struct {
	IdModel
	UserId            uint   `json:"user_id" gorm:"default:0;not null;index"`
	DeviceUuid        string `json:"device_uuid" gorm:"default:'';omitempty;"`
	DeviceId          string `json:"device_id" gorm:"default:'';omitempty;index:idx_user_tokens_pending_device,priority:1"`
	PendingClaimUntil int64  `json:"-" gorm:"default:0;not null;index:idx_user_tokens_pending_device,priority:2"`
	Token             string `json:"token" gorm:"default:'';not null;index"`
	ExpiredAt         int64  `json:"expired_at" gorm:"default:0;not null;"`
	TimeModel
}

type UserTokenList struct {
	UserTokens []UserToken `json:"list"`
	Pagination
}
