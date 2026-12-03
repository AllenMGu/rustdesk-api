package model

import "gorm.io/gorm"

const (
	PeerIDMaxRunes   = 128
	PeerUUIDMaxRunes = 256
)

type Peer struct {
	RowId uint `json:"row_id" gorm:"primaryKey;"`
	// Id 设备 ID 唯一：防止并发首次注册插入同 ID 的重复 peer 行
	//（重复行会使 FindById/身份校验的结果不确定）。
	// 用显式索引名：旧库可能已存在非唯一索引 idx_peers_id，
	// GORM 按名称判断"已存在"而不会重建为唯一索引，显式命名可强制新建。
	Id                 string `json:"id"  gorm:"default:'';not null;uniqueIndex:idx_peers_id_unique"`
	Cpu                string `json:"cpu"  gorm:"default:'';not null;"`
	Hostname           string `json:"hostname"  gorm:"default:'';not null;"`
	Memory             string `json:"memory"  gorm:"default:'';not null;"`
	Os                 string `json:"os"  gorm:"default:'';not null;"`
	Username           string `json:"username"  gorm:"default:'';not null;"`
	Uuid               string `json:"uuid"  gorm:"default:'';not null;index"`
	Version            string `json:"version"  gorm:"default:'';not null;"`
	UserId             uint   `json:"user_id"  gorm:"default:0;not null;index"`
	SelfClaimAllowed   *bool  `json:"-"`
	InitialClaimClosed bool   `json:"-" gorm:"default:false;not null"`
	User               *User  `json:"user,omitempty"`
	LastOnlineTime     int64  `json:"last_online_time"  gorm:"default:0;not null;"`
	LastOnlineIp       string `json:"last_online_ip"  gorm:"default:'';not null;"`
	GroupId            uint   `json:"group_id"  gorm:"default:0;not null;index"`
	Alias              string `json:"alias" gorm:"default:'';not null;index"`
	TimeModel
}

// BeforeCreate opens self-claim for new devices. A nil policy on an existing
// row is reserved for records whose upgrade has not completed.
func (p *Peer) BeforeCreate(_ *gorm.DB) error {
	if p.SelfClaimAllowed == nil {
		allowed := true
		p.SelfClaimAllowed = &allowed
	}
	return nil
}

func (p *Peer) AllowsSelfClaim() bool {
	return p.SelfClaimAllowed != nil && *p.SelfClaimAllowed
}

type PeerList struct {
	Peers []*Peer `json:"list"`
	Pagination
}
