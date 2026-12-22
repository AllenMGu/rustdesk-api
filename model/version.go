package model

// DatabaseVersion 是本服务迁移到并要求的架构版本。放在 model 包（而非 cmd）
// 以便 API 健康端点能对照"运行中二进制所要求的版本"校验数据库（Issue #30
// 复审 P2-5）；cmd/apimain.go 将其别名为自己的迁移目标版本。
//
// 274：新增 initialization_markers 表并回填存量库标记（Issue #30 复审
// 1e6504d0 P1-1）。273 → 273 会让迁移整体跳过，旧库将缺少新表，启动时
// ensureInitialAdmin 查询该表直接报错终止。
const DatabaseVersion = 274

type Version struct {
	IdModel
	Version uint `json:"version" gorm:"default:0;not null;"`
	TimeModel
}
