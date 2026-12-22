package model

// DatabaseVersion 是本服务迁移到并要求的架构版本。放在 model 包（而非 cmd）
// 以便 API 健康端点能对照"运行中二进制所要求的版本"校验数据库（Issue #30
// 复审 P2-5）；cmd/apimain.go 将其别名为自己的迁移目标版本。
const DatabaseVersion = 273

type Version struct {
	IdModel
	Version uint `json:"version" gorm:"default:0;not null;"`
	TimeModel
}
