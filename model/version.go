package model

// DatabaseVersion 是本服务迁移到并要求的架构版本。放在 model 包（而非 cmd）
// 以便 API 健康端点能对照"运行中二进制所要求的版本"校验数据库（Issue #30
// 复审 P2-5）；cmd/apimain.go 将其别名为自己的迁移目标版本。
//
// 274：新增 initialization_markers 表并回填存量库标记（Issue #30 复审
// 1e6504d0 P1-1）。273 → 273 会让迁移整体跳过，旧库将缺少新表，启动时
// ensureInitialAdmin 查询该表直接报错终止。
//
// 275：新增 address_book_sync_snapshots 表（Issue #30 复审 fef88f63 P1）——
// 旧版地址簿写回的删除范围以 GET 记录的快照为准，存量库升级后由 AutoMigrate
// 建表；无快照的写回拒绝并提示重新同步。
//
// 276：快照表升级为"近期读取历史"（Issue #30 复审 576786b1 P1-1/P1-2）——
// 单一快照被每次 GET 覆盖会让同账号另一客户端的读取改变在途写回的删除范围，
// 且标签完全没有快照。改为保留近期多次读取（设备 row_ids + 标签 names），
// 写回按历史校验删除范围，无法确认或冲突时拒绝并提示重新同步。
const DatabaseVersion = 276

type Version struct {
	IdModel
	Version uint `json:"version" gorm:"default:0;not null;"`
	TimeModel
}
