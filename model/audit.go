package model

const (
	AuditActionNew   = "new"
	AuditActionClose = "close"
)

type AuditConn struct {
	IdModel
	Action    string `json:"action" gorm:"default:'';not null;"`
	ConnId    int64  `json:"conn_id" gorm:"default:0;not null;index"`
	PeerId    string `json:"peer_id" gorm:"default:'';not null;index"`
	FromPeer  string `json:"from_peer" gorm:"default:'';not null;"`
	FromName  string `json:"from_name" gorm:"default:'';not null;"`
	Ip        string `json:"ip" gorm:"default:'';not null;"`
	SessionId string `json:"session_id" gorm:"default:'';not null;"`
	Type      int    `json:"type" gorm:"default:0;not null;"`
	Uuid      string `json:"uuid" gorm:"default:'';not null;"`
	CloseTime int64  `json:"close_time" gorm:"default:0;not null;"`
	TimeModel
}

type AuditConnList struct {
	AuditConns []*AuditConn `json:"list"`
	Pagination
}

type AuditFile struct {
	IdModel
	FromPeer string `json:"from_peer" gorm:"default:'';not null;index"`
	Info     string `json:"info" gorm:"default:'';not null;"`
	IsFile   bool   `json:"is_file" gorm:"default:0;not null;"`
	Path     string `json:"path" gorm:"default:'';not null;"`
	PeerId   string `json:"peer_id" gorm:"default:'';not null;index"`
	Type     int    `json:"type" gorm:"default:0;not null;"`
	Uuid     string `json:"uuid" gorm:"default:'';not null;"`
	Ip       string `json:"ip" gorm:"default:'';not null;"`
	Num      int    `json:"num" gorm:"default:0;not null;"`
	FromName string `json:"from_name" gorm:"default:'';not null;"`
	TimeModel
}

type AuditFileList struct {
	AuditFiles []*AuditFile `json:"list"`
	Pagination
}

// EmergencyAuthAudit is an append-only audit record for attempts to use a
// deployment-approved local break-glass account while LDAP authentication is enabled.
type EmergencyAuthAudit struct {
	IdModel
	UserId   uint   `json:"user_id" gorm:"default:0;not null;index"`
	Username string `json:"username" gorm:"size:128;default:'';not null;index"`
	ClientIP string `json:"client_ip" gorm:"size:64;default:'';not null"`
	Client   string `json:"client" gorm:"size:32;default:'';not null"`
	Platform string `json:"platform" gorm:"size:64;default:'';not null"`
	Outcome  string `json:"outcome" gorm:"size:16;default:'';not null;index"`
	Reason   string `json:"reason" gorm:"size:64;default:'';not null"`
	TimeModel
}

type EmergencyAuthAuditList struct {
	Audits []*EmergencyAuthAudit `json:"list"`
	Pagination
}
