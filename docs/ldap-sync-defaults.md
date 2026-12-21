# LDAP 同步默认行为与兼容升级说明（Issue #30 finding 25）

本文档说明 LDAP 用户同步的两类职责（资料同步、角色同步）的默认行为、
开关边界，以及从旧版本升级时的兼容注意事项。

## 两类同步职责严格解耦

| 职责 | 控制开关 | 默认值 | 行为 |
| --- | --- | --- | --- |
| 资料同步（email / nickname） | `ldap.user.sync` | `false` | 开启时，每次登录用目录值覆盖本地 email/nickname；关闭时本地资料不被目录覆盖。 |
| 角色同步（admin 角色） | `ldap.user.admin-group` 是否配置 | 未配置 | 配置了 admin group 时，**每次登录**都按目录成员身份同步角色（与 `sync` 开关无关）；未配置时目录不授予任何角色，本地角色保持本地管理。 |

要点：

- **资料开关永远不能关闭权限同步**：只要配置了 admin group，角色同步在每次
  登录都生效（包括 `sync: false` 时）。
- **资料开关也不能劫持权限同步**：未配置 admin group 时，目录不授予角色，
  本地晋升的管理员不会因 `sync: true` 被降权（旧版本存在此耦合缺陷）。
- 角色来源标记 `ldap_admin_managed`：由目录 admin group 授予的角色会记录
  来源；之后若 admin group 配置被移除，这些账户的会话检查将 fail closed，
  直到重新配置组或本地降权。
- 新账户自动创建：目录中存在而本地不存在的用户，首次登录时自动创建
  （`auth_source=ldap`，GroupId=1）；此行为不受 `sync` 开关影响。
- 已存在账户：首次 LDAP 登录会把 `auth_source` 切换为 `ldap` 并撤销旧会话
  token（账户来源切换的安全语义）。

## 兼容升级注意事项

从旧版本（`managedRole || cfg.User.Sync` 耦合实现）升级时：

1. **依赖"sync=true + 无 admin group 自动降权 LDAP 用户"的部署**：升级后
   该行为消失——本地角色保持本地管理。若需要目录驱动的角色管理，请配置
   `ldap.user.admin-group`（推荐做法，角色来源可追溯、fail closed 语义完整）。
2. **配置了 admin group 的部署**：行为不变（角色同步始终生效）。
3. **`conf/config.yaml` 中 `sync` 的注释已更正**：旧注释描述的行为与实际
   不符（旧注释声称控制"用户何时同步到数据库"，实际只控制资料字段覆盖）。

## 相关实现与测试

- `service/ldap.go` `mapToLocalUserWithRole`：解耦后的同步入口。
- `service/ldap_role_sync_test.go`：资料开关不降权本地管理员、admin group
  角色同步不受资料开关影响。
- `service/ldap_auth_test.go`：既有角色同步/最后管理员保护/fail closed 测试。