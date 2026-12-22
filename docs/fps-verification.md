# FPS 配置端到端验证说明（Issue #30 finding 30）

本文档记录 custom-fps 配置链路的**仓库内已核对部分**、**覆盖模式语义**，
以及**各平台客户端侧的验证清单与 30 FPS 以上运行效果验证步骤**。

外部 RustDesk 客户端源码不在本仓库内——客户端侧验证属于发布门禁步骤，
需在受控环境中按下方清单执行并签署（对应 Issue 验收标准中
"Windows/Linux/macOS/Android 在所支持的构建环境中完成构建及产物安全验证"）。

## 一、仓库内链路（已核对）

| 环节 | 位置 | 状态 |
| --- | --- | --- |
| 前端表单字段 | `rdgen/rdgenerator/templates/generator.html`（"Default FPS (5–120)"） | 已核对 |
| Django 表单校验 | `rdgen/rdgenerator/forms.py`：`custom_fps = IntegerField(initial=30, min_value=5, max_value=120, required=False)` | 已核对，范围 5–120、初始 30 |
| 配置构建 | `rdgen/rdgenerator/custom_config.py` `build_custom_config`：`custom_fps` → `target["custom-fps"] = str(...)`；非数值输入跳过（类型防护，finding 30 加固） | 已核对 |
| 加密与分发 | 配置经 `ZIP_PASSWORD` 加密为构建输入，经 GitHub Actions 工作流（`.github/workflows/generator-*.yml`）进入定制客户端构建 | 已核对 |
| 客户端消费 | 客户端经 allowCustom 补丁机制加载自定义选项并读取 `custom-fps` 键 | **仓库外**，见下方清单 |

回归测试：`rdgen/rdgenerator/tests.py` `CustomConfigTests`
（`test_custom_fps_type_guard`、`test_custom_fps_follows_override_mode`
及既有 30 FPS 默认值断言）。

## 二、覆盖模式语义

`build_custom_config` 将选项写入两类目标：

- **`default-settings`**：客户端默认值——客户端首次启动应用，用户可在
  客户端设置中调整（视客户端实现而定）。
- **`override-settings`**：强制覆盖——客户端应用后用户不可更改。

`custom-fps` 与权限设置共用同一目标选择：表单 `permissionsDorO ==
"override"` 时写入 `override-settings`，否则写入 `default-settings`。
即 **FPS 的覆盖语义跟随权限覆盖选择**。验证时两种模式都需覆盖
（见清单第 4 项）。

## 三、各平台客户端验证清单（发布门禁）

对每个平台（Windows x64/x86、Linux x64/aarch64、macOS x64/aarch64、
Android arm64/armv7/x86_64）执行：

1. **构建**：用 RDGEN 以 `custom_fps=60`、`permissionsDorO` 分别为
   default/override 各构建一次，确认构建成功且产物含加密配置。
2. **安装与启动**：安装定制客户端，确认配置被加载（客户端应表现为
   定制名称/选项，视其他构建选项而定）。
3. **FPS 生效**：建立远程会话，打开客户端连接状态/性能统计面板，
   确认帧率上限为 60（或接近，取决于网络与主机性能）。
4. **覆盖模式差异**：
   - `override` 模式：客户端设置界面中 FPS 选项不可更改（或更改后
     重连仍为配置值）。
   - `default` 模式：客户端默认 FPS 为配置值；用户手动调整后行为
     符合客户端默认值语义。
5. **30 FPS 以上运行效果**：在局域网与一般 NAT 网络下各建立一次会话，
   统计面板确认稳定 ≥30 FPS（理想环境应接近配置上限）；记录丢帧/
   卡顿现象与主机分辨率、编码方式（默认/性能模式）。
6. **边界值**：`custom_fps=5` 与 `custom_fps=120` 各构建一次，确认
   客户端应用边界值且不崩溃（表单已限制 5–120，客户端侧确认解析）。
7. **无配置回退**：安装**官方**客户端（无自定义配置），确认使用客户端
自身默认帧率，不受本链路影响。

## 四、当前验证状态

| 验证层级 | 状态 | 说明 |
| --- | --- | --- |
| 代码级（仓库内链路） | ✅ 已完成（2026-12-22） | 表单校验 5–120、`build_custom_config` 类型防护、覆盖模式语义、回归测试 `CustomConfigTests` 均通过（见第一节） |
| 平台运行时（第三节清单） | ⏳ 未执行 | 发布门禁人工步骤；需在受控环境实际构建并安装客户端后按清单执行 |

**在第五节验证记录表签署之前，finding 30 不得视为完全关闭**；仅引用
代码级验证的"完成"表述必须明示其层级范围。

## 五、验证记录模板

| 平台 | 构建（fps=60） | default 模式生效 | override 模式生效 | ≥30 FPS 运行 | 边界值 5/120 | 验证人 | 日期 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Windows x64 | ☐ | ☐ | ☐ | ☐ | ☐ | | |
| Windows x86 | ☐ | ☐ | ☐ | ☐ | ☐ | | |
| Linux x64 | ☐ | ☐ | ☐ | ☐ | ☐ | | |
| Linux aarch64 | ☐ | ☐ | ☐ | ☐ | ☐ | | |
| macOS x64 | ☐ | ☐ | ☐ | ☐ | ☐ | | |
| macOS aarch64 | ☐ | ☐ | ☐ | ☐ | ☐ | | |
| Android arm64 | ☐ | ☐ | ☐ | ☐ | ☐ | | |
| Android armv7 | ☐ | ☐ | ☐ | ☐ | ☐ | | |
| Android x86_64 | ☐ | ☐ | ☐ | ☐ | ☐ | | |

全部签署后，方可在 Issue #30 中关闭 finding 30；未通过项应记录原因、
风险接受或转入独立跟踪 Issue。
