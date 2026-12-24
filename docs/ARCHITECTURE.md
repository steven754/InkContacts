# 墨联 InkContacts 架构说明（一期骨架）

## 结构

```
cmd/inkcontacts/     入口：监听 INK_ADDR（默认 :8080），数据目录 INK_DATA（默认 ./data）
internal/store/      文件存储：每用户一目录，联系人 .vcf 文件，删除进回收站
internal/auth/       设备密码认证：users.json（SHA-256 哈希）+ HTTP Basic Auth
internal/carddav/    CardDAV 最小实现（iPhone 优先）
internal/web/        网页管理界面（embed 内嵌 HTML/CSS/JS，墨联品牌改版：侧边栏布局、联系人卡片、搜索、新建/编辑弹窗）
internal/vcard/      vCard 解析小工具（FN/TEL/EMAIL/UID，多卡拆分）
```

只用 Go 标准库、零外部依赖，方便打包为飞牛 FPK（x86_64 / ARM64 交叉编译见 Makefile）。

## 数据布局

```
data/
  users.json                       用户与设备密码哈希
  <user>/contacts/<uid>.vcf        联系人（ETag 为内容 SHA-256）
  <user>/trash/<uid>.<时间戳>.vcf  回收站（删除不真删）
```

多用户隔离：CardDAV 与网页都只能访问认证用户自己的目录。主账号可在网页「用户管理」页建号/重置密码/删用户（普通用户访问 403）；users.json 含 `primary` 主账号标记与 `created_at` 创建时间。

## 一期范围

- CardDAV 服务发现（`/.well-known/carddav` → principal → addressbook-home-set → 默认通讯录）
- PROPFIND / REPORT（addressbook-query、sync-collection 基础版）/ GET / PUT / DELETE
- PUT 前置条件校验（If-Match / If-None-Match → 412）
- 网页：联系人列表/搜索、新建/编辑（多电话多邮箱、公司、生日、备注；编辑基于原 vCard 保留 UID 与未知字段）、导入 .vcf（多卡）、导出全部、删除进回收站
- 首次启动自动生成 admin 用户并在日志打印随机初始设备密码

## 已知限制

- **HTTPS 证书**：iPhone 添加 CardDAV 账户对证书挑剔，自签名基本过不了；正式使用需 PassNAT + 域名 + 正规证书，或在飞牛网关后以 HTTPS 暴露。一期服务本身只监听 HTTP。
- **飞牛网关认证待接入**：管理界面暂用设备密码 Basic Auth；接入飞牛统一网关后应改用网关传入的用户身份，设备密码只用于 CardDAV 同步。
- sync-collection 为基础版：每次返回全部联系人，不做增量差异与删除墓碑；getctag/sync-token 为内容哈希。
- 只有一个默认通讯录（default），暂无多通讯录、家庭共享、去重合并、快照恢复（规划在二、三期）。
- vCard 原样存储，不做 3.0/4.0 转换；分组、头像等字段透传但网页不展示。
- users.json 需手动编辑增删用户/设备（密码哈希可用 `printf %s 密码 | sha256sum` 生成）。

- 网页「同步设置 → 账号设置」可修改用户名与同步密码（需验证当前密码）；users.json 中 `primary` 标记主账号，飞牛管理员网关映射与应用设置重置密码都跟随主账号，改名时数据目录一并迁移
