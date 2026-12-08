# 工程约定

更新日期：2026-12-09。

遵循 [StuHelper 根仓工程约定](https://github.com/StuHelper/stuhelper/blob/develop/AGENTS.md)。本模块维护学习资料、资料分类、多级目录、文件版本关联、访问权限、侵权申诉、审计与搜索投影事件，独占 `resources` PostgreSQL 18 schema。

## 职责与技术约束

- 代码按 `httpapi/ → 根包 Service → postgres/` 单向调用；数据层使用 `pgx/v5` + `sqlc` 与统一迁移工具，业务写入、审计记录与 `stuhelper-platform` 公共 Outbox 在同一事务内提交。
- 文件上传和版本引用通过 `media` 接口操作，课程关联通过 `catalog` 接口校验，审核结果接收自 `moderation`，不跨模块直接访问数据库表。
- 分类字段、打包上限、标签数量和保留期均在后台配置中心维护，不在源码中写死；常规资料目录和详情读接口在实时鉴权后返回 `private, no-cache` 与强 `ETag`。
- 修改接口时先改 `contracts/resources.openapi.json`，运行 `make generate` 更新服务端代码并同步更新 `@stuhelper/sdk`。

## 本地验证

- 正式检查设置 `GOWORK=off`；按 [README](README.md#验证) 使用独立运行与迁移账号、合成用户和测试文件运行隔离 PostgreSQL 检查，并在 [module.yaml](module.yaml) 的 `scenario_tests` 登记真实测试函数名。
