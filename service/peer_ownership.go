package service

import (
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lejianwen/rustdesk-api/v2/model"
	"gorm.io/gorm"
)

const initialDeviceClaimTTL = 5 * time.Minute

// claimDeviceOnLogin either claims a registered device by its exact identity or
// marks this new session as eligible for one initial claim after registration.
func claimDeviceOnLogin(tx *gorm.DB, session *model.UserToken) error {
	id, uuid := session.DeviceId, session.DeviceUuid
	if id == "" || uuid == "" || utf8.RuneCountInString(id) > model.PeerIDMaxRunes ||
		utf8.RuneCountInString(uuid) > model.PeerUUIDMaxRunes {
		return nil
	}
	peer, err := lookupDevice(tx, id)
	if errors.Is(err, errAmbiguousDeviceID) {
		return nil
	}
	if err != nil {
		return err
	}
	if peer != nil && !peer.AllowsSelfClaim() {
		return nil
	}
	if peer == nil || (peer.Id == id && peer.Uuid == "" && peer.UserId == 0 && !peer.InitialClaimClosed) {
		session.PendingClaimUntil = min(time.Now().Add(initialDeviceClaimTTL).Unix(), session.ExpiredAt)
		return nil
	}
	if peer.Id != id || peer.Uuid != uuid || peer.UserId != 0 {
		return nil
	}
	_, err = setDeviceOwner(tx, id, uuid, 0, session.UserId, false)
	return err
}

// FinalizeInitialDeviceClaim uses a single conditional update. Only one enabled
// user with a live, unexpired pending session can be assigned. Any previous
// assignment or administrative decision closes the automatic registration claim.
func (ps *PeerService) FinalizeInitialDeviceClaim(id, uuid string) error {
	peer, err := lookupDevice(DB, id)
	if errors.Is(err, errAmbiguousDeviceID) {
		return nil
	}
	if err != nil || peer == nil || peer.Id != id || peer.Uuid != uuid || peer.UserId != 0 || peer.InitialClaimClosed || !peer.AllowsSelfClaim() {
		return err
	}
	now := time.Now().Unix()
	eligibleOwner := DB.Table("user_tokens").Select("MIN(user_tokens.user_id)").
		Joins("JOIN users ON users.id = user_tokens.user_id AND users.status = ?", model.COMMON_STATUS_ENABLE).
		Where("device_id = ? AND device_uuid = ? AND pending_claim_until > ? AND expired_at > ?", id, uuid, now, now).
		Having("COUNT(DISTINCT user_tokens.user_id) = 1")
	if DB.Dialector.Name() == "mysql" {
		eligibleOwner = eligibleOwner.Where("CAST(device_id AS BINARY) = ? AND CAST(device_uuid AS BINARY) = ?", id, uuid)
	}
	eligibleOwner = eligibleOwner.Session(&gorm.Session{})
	var userID uint
	if err := eligibleOwner.Row().Scan(&userID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		result := matchDeviceIdentity(tx.Model(&model.Peer{}), id, uuid).
			Where("row_id = ? AND user_id = 0 AND initial_claim_closed = ? AND self_claim_allowed = ?", peer.RowId, false, true).
			Where("(?) = ?", eligibleOwner, userID).
			Updates(map[string]any{"user_id": userID, "initial_claim_closed": true})
		if result.Error != nil || result.RowsAffected == 0 {
			return result.Error
		}
		// Issue #30 finding 17: every owner assignment — including the
		// automatic initial claim — is recorded in the ownership audit trail,
		// in the same transaction as the assignment itself. A failed audit
		// write rolls the claim back, so ownership is never changed without
		// a trace.
		if err := tx.Create(&model.PeerOwnershipAudit{
			ActorID:         userID,
			DeviceID:        strings.TrimSpace(id),
			PreviousOwnerID: 0,
			NewOwnerID:      userID,
			Action:          "claim",
			Result:          "success",
			OccurredAt:      time.Now().Unix(),
		}).Error; err != nil {
			return err
		}
		return clearPendingDeviceClaims(tx, id, uuid)
	})
}

func clearPendingDeviceClaims(tx *gorm.DB, id, uuid string) error {
	query := tx.Model(&model.UserToken{}).Where("device_id = ? AND device_uuid = ? AND pending_claim_until > 0", id, uuid)
	if tx.Dialector.Name() == "mysql" {
		query = query.Where("CAST(device_id AS BINARY) = ? AND CAST(device_uuid AS BINARY) = ?", id, uuid)
	}
	return query.Update("pending_claim_until", 0).Error
}

// TransferDeviceOwner commits an administrator's ownership change and its audit
// record together. Stale or invalid requests are recorded as rejected.
func (ps *PeerService) TransferDeviceOwner(actor *model.User, deviceID, uuid string, oldOwner, newOwner uint) (bool, error) {
	if actor == nil || actor.Id == 0 || actor.IsAdmin == nil || !*actor.IsAdmin {
		return false, nil
	}
	entry := model.PeerOwnershipAudit{
		ActorID: actor.Id, DeviceID: strings.TrimSpace(deviceID), PreviousOwnerID: oldOwner,
		NewOwnerID: newOwner, Action: "transfer", Result: "rejected", OccurredAt: time.Now().Unix(),
	}
	switch {
	case newOwner == 0:
		entry.Action = "release"
	case oldOwner == 0:
		entry.Action = "assign"
	}
	var changed bool
	err := DB.Transaction(func(tx *gorm.DB) error {
		if newOwner != 0 {
			var user model.User
			if err := tx.First(&user, newOwner).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return tx.Create(&entry).Error
				}
				return err
			}
		}
		var err error
		changed, err = setDeviceOwner(tx, deviceID, uuid, oldOwner, newOwner, true)
		if err != nil {
			return err
		}
		if changed {
			if err := clearPendingDeviceClaims(tx, entry.DeviceID, strings.TrimSpace(uuid)); err != nil {
				return err
			}
			// Issue #30 finding 24: revocation policy — when ownership moves
			// away from a user, that user's peer shares for the device are
			// revoked in the same transaction (they no longer hold rights to
			// the device).
			if oldOwner != 0 {
				if err := tx.Where("user_id = ? AND peer_id = ?", oldOwner, strings.TrimSpace(deviceID)).
					Delete(&model.ShareRecord{}).Error; err != nil {
					return err
				}
			}
			entry.Result = "success"
		}
		return tx.Create(&entry).Error
	})
	if err != nil {
		Logger.WithError(err).WithFields(map[string]any{
			"actor_id": actor.Id, "device_id": entry.DeviceID, "current_user_id": oldOwner,
			"new_user_id": newOwner, "action": entry.Action, "result": "error",
		}).Error("device ownership operation failed")
	}
	return changed && err == nil, err
}

func (ps *PeerService) OwnershipAudit(page, pageSize uint) (*model.PeerOwnershipAuditList, error) {
	result := &model.PeerOwnershipAuditList{Entries: make([]model.PeerOwnershipAudit, 0)}
	if page == 0 {
		page = 1
	}
	if pageSize == 0 || pageSize > 100 {
		pageSize = 100
	}
	result.Page, result.PageSize = int64(page), int64(pageSize)
	query := DB.Model(&model.PeerOwnershipAudit{})
	if err := query.Count(&result.Total).Error; err != nil {
		return nil, err
	}
	err := query.Scopes(Paginate(page, pageSize)).Order("id DESC").Find(&result.Entries).Error
	return result, err
}
