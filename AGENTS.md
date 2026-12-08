# 工程约定

更新日期：2026-12-09。

遵循 [StuHelper 根仓工程约定](https://github.com/StuHelper/stuhelper/blob/develop/AGENTS.md)。本模块维护学习资料、分类、多级目录、版本、资料访问权、申诉、审计与投影事件，独占 `resources` PostgreSQL 18 schema。

## 专属边界与约束

- 代码按 `httpapi/ → 模块根包 Service → postgres/` 单向分层；数据层采用 `pgx/v5` + `sqlc` 与标准迁移工具，业务写入、审计与平台标准 Outbox 同事务提交。
- 文件上传与版本引用经 `media` 操作，学术关联经 `catalog` 校验，审核决定来自 `moderation`，不跨模块直接访问数据库。
- 分类、字段、打包上限、标签数量与保留策略均通过持久化动态配置管理，严禁源码硬编码；常规资料目录与详情读接口在实时鉴权后支持 `private, no-cache` + 强 `ETag` 协商。
- 改接口先改 `contracts/resources.openapi.json`，运行 `make generate` 更新服务端代码并同步 `@stuhelper/sdk`。

## 本地验证

- 正式检查设置 `GOWORK=off`；按 [README](README.md#验证) 使用独立运行与迁移身份、合成账号和测试文件运行隔离 PostgreSQL 检查，并在 [module.yaml](module.yaml) 的 `scenario_tests` 登记真实测试函数名。
