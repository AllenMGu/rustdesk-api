package model

import "strings"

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

// MaskToken keeps only a short suffix of a session credential so operators
// can distinguish sessions without receiving the usable token
// (Issue #30 finding 06).
func MaskToken(token string) string {
	token = strings.TrimSpace(token)
	if token == "" {
		return ""
	}
	if len(token) <= 4 {
		return "****"
	}
	return "****" + token[len(token)-4:]
}

// UserTokenDTO is the admin-facing projection of a session row. The full
// credential is never serialized; management APIs return this projection
// only.
type UserTokenDTO struct {
	Id          uint   `json:"id"`
	UserId      uint   `json:"user_id"`
	DeviceUuid  string `json:"device_uuid,omitempty"`
	DeviceId    string `json:"device_id,omitempty"`
	TokenMasked string `json:"token"`
	ExpiredAt   int64  `json:"expired_at"`
	TimeModel
}

func NewUserTokenDTO(t *UserToken) UserTokenDTO {
	return UserTokenDTO{
		Id:          t.Id,
		UserId:      t.UserId,
		DeviceUuid:  t.DeviceUuid,
		DeviceId:    t.DeviceId,
		TokenMasked: MaskToken(t.Token),
		ExpiredAt:   t.ExpiredAt,
		TimeModel:   t.TimeModel,
	}
}

type UserTokenList struct {
	UserTokens []UserTokenDTO `json:"list"`
	Pagination
}
